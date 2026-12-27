package desktop

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/preflight"
)

const steamPrepareRequestPrefix = "PSPRE1 "
const steamPrepareReplyPrefix = "PSREADY1 "

// Each live world shares one encrypted preparation. Retries only fetch its
// link and never reserve an additional peer or authorize admission.
type steamHostPreparation struct {
	client  preflightTransport
	enforce bool
	running bool
	retry   time.Time
	link    string
	expires time.Time
	loaded  map[string]bool
}

// Caller holds App.mu. The game bridge authenticates incoming Steam identities.
func (a *App) steamHostPrepareRequestLocked(s *guestSession, packet friendPacket, loaded []string, now time.Time) (*friendPacket, bool) {
	raw, err := base64.StdEncoding.Strict().DecodeString(packet.Data)
	if err != nil {
		return nil, false
	}
	code, handled := strings.CutPrefix(string(raw), steamPrepareRequestPrefix)
	if !handled {
		return nil, false
	}
	host := s.steam.host
	current, _, err := a.preflightHostConnectLocked(s.root, now)
	if err != nil || current != code || !validSteamInviteConnect(code) ||
		!friendSteamID(packet.Peer) || packet.Peer == s.steam.self {
		a.counters["Steam native preparation requests rejected"]++
		return nil, true
	}
	if a.steamSuggestionDeploymentBlockedLocked("Steam host requests", now) != nil {
		a.counters["Steam native preparation requests deferred"]++
		return nil, true
	}
	enforce := a.steamInvitePresence.context.Enforce
	if job := host.preparation; job != nil && job.enforce == enforce {
		if job.running || now.Before(job.retry) {
			return nil, true
		}
		if job.link != "" && now.Before(job.expires) && steamInviteMatches(loaded, job.loaded) {
			id, err := newFriendID()
			if err != nil {
				a.counters["Steam native preparation replies failed"]++
				return nil, true
			}
			a.counters["Steam native preparation replies sent"]++
			return &friendPacket{ID: id, Peer: packet.Peer,
				Data: base64.StdEncoding.EncodeToString([]byte(steamPrepareReplyPrefix + job.link))}, true
		}
	}
	a.retireSteamHostPreparationLocked(host)
	client := a.preparationClient
	if client == nil {
		client = preflight.NewClient(defaultService)
	}
	job := &steamHostPreparation{client: client, enforce: enforce, running: true}
	host.preparation = job
	a.counters["Steam native preparation jobs started"]++
	go a.prepareSteamHost(s, job, code, slices.Clone(loaded))
	return nil, true
}

func (a *App) retireSteamHostPreparationLocked(host *steamInviteHost) {
	if job := host.preparation; job != nil {
		host.preparation = nil
		if job.link != "" {
			go a.revokePreflight(job.client, job.link)
		}
	}
}

func (a *App) prepareSteamHost(s *guestSession, job *steamHostPreparation, code string, loaded []string) {
	ctx, cancel := context.WithTimeout(s.ctx, 90*time.Second)
	defer cancel()
	link, expires, expected, err := a.publishSteamHostPreparation(ctx, s, job, code, loaded)
	a.mu.Lock()
	now := time.Now()
	current, _, scopeErr := a.preflightHostConnectLocked(s.root, now)
	currentJob := a.guestSession == s && s.steam.host.preparation == job && scopeErr == nil &&
		current == code && a.steamInvitePresence.context.Enforce == job.enforce
	if currentJob {
		job.running = false
		if err == nil && link != "" && now.Before(expires) {
			job.link, job.expires, job.loaded = link, expires, expected
			a.counters["Steam native preparation published"]++
			a.record(event{now.UTC(), "info", "Player Sync", "The host’s temporary session is ready for a Steam guest."})
			a.mu.Unlock()
			return
		}
		job.retry = now.Add(5 * time.Second)
		a.counters["Steam native preparation failed"]++
		a.record(event{now.UTC(), "warn", "Player Sync", "Could not prepare this host’s mods for the Steam invitation."})
	} else {
		if s.steam.host.preparation == job {
			s.steam.host.preparation = nil
		}
		a.counters["Steam native preparation superseded"]++
	}
	a.mu.Unlock()
	if link != "" {
		a.revokePreflight(job.client, link)
	}
}

func (a *App) publishSteamHostPreparation(ctx context.Context, s *guestSession, job *steamHostPreparation, code string, loaded []string) (string, time.Time, map[string]bool, error) {
	manager, err := hostReconcileManager(s.root, s.manager)
	if err != nil {
		return "", time.Time{}, nil, err
	}
	var items []packItem
	if supportedInitializationManager(s.manager) {
		target, err := a.reviewManagerHostTarget(ctx, s.root, s.manager)
		if err != nil {
			return "", time.Time{}, nil, err
		}
		items = target.profile.Items
	} else {
		lib, _, err := loadPackLibrary(a.dir)
		if err != nil {
			return "", time.Time{}, nil, err
		}
		profile := lib.Activations[s.root].Active
		if profile == nil {
			return "", time.Time{}, nil, errors.New("the host has no active mod profile")
		}
		items = profile.Items
	}
	manifest, files, err := a.snapshotHostSession(ctx, s.root, manager, items)
	if err != nil {
		return "", time.Time{}, nil, err
	}
	proof, _, err := snapshotSteamHostInventory(ctx, s.root, manager, items)
	if err != nil || !steamInviteMatches(loaded, proof.expected) {
		return "", time.Time{}, nil, errSteamInventory
	}
	a.auditRuntimeInventory("The Steam native preparation host", proof)
	private := preflightPrivateFiles(manifest, files, nil)
	offer := preflightOffer{Version: preflightOfferVersion, Manifest: manifest,
		Private: slices.Sorted(maps.Keys(private)), RequiresShare: job.enforce, Connect: code}
	if _, _, err := preflightFilePlan(offer); err != nil {
		return "", time.Time{}, nil, err
	}
	raw, err := json.Marshal(offer)
	if err != nil {
		return "", time.Time{}, nil, err
	}
	a.mu.Lock()
	liveCode, _, scopeErr := a.preflightHostConnectLocked(s.root, time.Now())
	current := a.guestSession == s && s.steam.host.preparation == job && scopeErr == nil &&
		liveCode == code && a.steamInvitePresence.context.Enforce == job.enforce
	a.mu.Unlock()
	if !current {
		return "", time.Time{}, nil, errGuestSessionChanged
	}
	link, expires, err := job.client.Publish(ctx, raw, private)
	return link, expires, proof.expected, err
}
