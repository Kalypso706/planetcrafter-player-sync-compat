package desktop

import (
	"cmp"
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"time"

	"planetcrafter-player-sync/internal/presence"
)

const (
	presenceScanInterval   = 2 * time.Second
	presenceAccountMaxAge  = 8 * time.Second
	presenceRequestTimeout = 12 * time.Second
)

type presenceTransport interface {
	Pulse(context.Context, string, string, []string) (presence.PulseResponse, error)
	Logout(context.Context, string) error
}

type presencePeerView struct {
	SteamID string `json:"steamId"`
	Name    string `json:"name"`
	State   string `json:"state"`
}

type presenceView struct {
	Phase            string             `json:"phase"`
	Message          string             `json:"message"`
	SteamID          string             `json:"steamId,omitempty"`
	FriendsAvailable bool               `json:"friendsAvailable"`
	Peers            []presencePeerView `json:"peers"`
}

// App.mu guards the binding and snapshots. Each pulse rechecks the binding
// pointer and account liveness before applying a result.
type presenceBinding struct {
	ctx         context.Context
	cancel      context.CancelFunc
	client      presenceTransport
	id          string
	lease       string
	observed    time.Time
	pulsing     bool
	unavailable bool
	nextPulse   time.Time
	lastPulse   time.Time
	sentState   string
	friends     map[string]string
	peers       []presencePeerView
}

func (a *App) getPresence(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.presenceViewLocked(time.Now())
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, view)
}

func (a *App) presenceViewLocked(now time.Time) presenceView {
	view := presenceView{
		Phase: "waitingSteam", Message: "Open Steam and sign in to see friends in Player Sync.",
		Peers: []presencePeerView{},
	}
	binding := a.presence
	if !a.presenceCurrentLocked(binding, now) {
		return view
	}
	view.SteamID = binding.id
	view.FriendsAvailable = binding.friends != nil
	if binding.unavailable {
		view.Phase, view.Message = "unavailable", "Could not refresh Steam Friends presence. Retrying."
		return view
	}
	if binding.lease == "" || now.Sub(binding.lastPulse) >= presence.PeerLifetime {
		view.Phase, view.Message = "unavailable", "Connecting to Steam Friends presence."
		return view
	}
	view.Phase, view.Message = "online", "Steam Friends presence is online."
	for _, peer := range binding.peers {
		if name, current := binding.friends[peer.SteamID]; current {
			peer.Name = friendName(name)
			view.Peers = append(view.Peers, peer)
		}
	}
	return view
}

func (a *App) presenceCurrentLocked(binding *presenceBinding, now time.Time) bool {
	return binding != nil && a.presence == binding && binding.ctx.Err() == nil &&
		now.Sub(binding.observed) < presenceAccountMaxAge
}

func (a *App) presenceAuditLocked(counter, level, message string) {
	a.counters["Steam Friends presence "+counter]++
	a.record(event{time.Now().UTC(), level, "Player Sync", message})
}

func (a *App) watchPresence(ctx context.Context) {
	detect := a.presenceDetect
	if detect == nil {
		detect = detectSteamAccount
	}
	friends := a.presenceFriends
	if friends == nil {
		friends = detectSteamFriends
	}
	client := a.presenceClient
	if client == nil {
		client = presence.NewClient(defaultService)
	}
	ticker := time.NewTicker(presenceScanInterval)
	defer ticker.Stop()
	defer func() {
		a.mu.Lock()
		a.clearPresenceLocked()
		a.mu.Unlock()
	}()
	var loadedID string
	var refresh time.Time
	var roster map[string]string
	for ctx.Err() == nil {
		scan, cancel := context.WithTimeout(ctx, presenceScanInterval)
		id, err := detect(scan)
		if err != nil || !presence.ValidSteamID(id) {
			id, loadedID, roster = "", "", nil
		}
		if id != "" && (id != loadedID || !time.Now().Before(refresh)) {
			roster = a.presenceRoster(friends(scan, id), id, time.Now())
			loadedID, refresh = id, time.Now().Add(presence.PulseInterval)
		}
		if scan.Err() != nil {
			id, loadedID, roster = "", "", nil
		}
		cancel()
		a.mu.Lock()
		a.counters["Steam Friends presence account checks"]++
		if id == "" {
			a.counters["Steam Friends presence account unavailable"]++
		}
		a.observePresenceLocked(ctx, client, id, roster, time.Now())
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) presenceRoster(local map[string]string, id string, now time.Time) map[string]string {
	roster := maps.Clone(local)
	merge := func(friends []steamFriend) {
		if roster == nil {
			roster = make(map[string]string)
		}
		for _, friend := range friends {
			if presence.ValidSteamID(friend.ID) && id != friend.ID {
				roster[friend.ID] = friend.Name
			}
		}
	}
	a.friends.mu.Lock()
	if a.friends.self == id && a.friends.online(now) {
		merge(a.friends.friends)
	}
	a.friends.mu.Unlock()
	a.play.mu.Lock()
	if attempt := a.play.attempt; attempt != nil && attempt.self == id && attempt.ended == "" &&
		now.Sub(attempt.heartbeat) <= friendHeartbeat {
		merge(attempt.friends)
	}
	a.play.mu.Unlock()
	return roster
}

// The watcher replaces the roster as an immutable snapshot. Each pulse can
// construct tags off-lock from the exact roster it was launched with.
func (a *App) observePresenceLocked(ctx context.Context, client presenceTransport, id string, roster map[string]string, now time.Time) {
	if ctx.Err() != nil || !presence.ValidSteamID(id) {
		a.clearPresenceLocked()
		return
	}
	binding := a.presence
	if binding != nil && (binding.id != id || binding.ctx.Err() != nil) {
		a.clearPresenceLocked()
		binding = nil
	}
	if binding == nil {
		lifetime, cancel := context.WithCancel(ctx)
		binding = &presenceBinding{ctx: lifetime, cancel: cancel, client: client, id: id}
		a.presence = binding
		a.presenceAuditLocked("account detected", "info", "Detected a local Steam account.")
	}
	binding.observed, binding.friends = now, roster
	state := a.presenceStateLocked(binding.id, now)
	if !binding.pulsing && (!now.Before(binding.nextPulse) || !binding.unavailable && binding.sentState != state) {
		binding.pulsing = true
		binding.nextPulse = now.Add(presence.PulseInterval)
		go a.pulsePresence(binding, binding.lease, state, roster)
	}
}

func (a *App) clearPresenceLocked() {
	binding := a.presence
	if binding == nil {
		return
	}
	a.presence = nil
	binding.cancel()
	a.presenceAuditLocked("account cleared", "info", "The local Steam account is no longer available.")
	if binding.lease != "" {
		go a.logoutPresenceLease(binding.client, binding.lease)
	}
}

func (a *App) logoutPresenceLease(client presenceTransport, lease string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := client.Logout(ctx, lease); err != nil && !errors.Is(err, presence.ErrUnauthorized) {
		a.flag("Steam Friends presence logout deferred", "warn", "Delta did not confirm offline status. The presence lease will expire.")
	}
}

func (a *App) presenceStateLocked(id string, now time.Time) string {
	bridge := a.steamInvitePresence
	if a.gameOpen && bridge.self == id && now.Sub(bridge.polled) < steamInvitePollMaxAge &&
		bridge.context.Phase == "hosting" {
		return "hosting"
	}
	if job := a.preparation; !preflightFinished(job) {
		switch job.view.Phase {
		case "guestReady":
			if a.gameOpen {
				return "ready"
			}
		case "hostReady":
			return "ready"
		default:
			return "preparing"
		}
	}
	if a.gameState == "running" {
		return "playing"
	}
	return "idle"
}

func (a *App) pulsePresence(binding *presenceBinding, lease, state string, roster map[string]string) {
	ctx, cancel := context.WithTimeout(binding.ctx, presenceRequestTimeout)
	defer cancel()
	tags, ids, omitted := presenceRosterTags(binding.id, roster)
	result, err := binding.client.Pulse(ctx, lease, state, tags)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	binding.pulsing = false
	if !a.presenceCurrentLocked(binding, now) {
		a.counters["Steam Friends presence pulse superseded"]++
		if result.Lease != "" && a.presence != binding {
			go a.logoutPresenceLease(binding.client, result.Lease)
		}
		return
	}
	a.counters["Steam Friends presence roster entries omitted"] += uint64(omitted)
	if roster == nil {
		a.counters["Steam Friends presence friend lists unavailable"]++
	}
	if err != nil {
		a.handlePresencePulseErrorLocked(binding, lease, err)
		return
	}
	wasUnavailable := binding.unavailable || binding.lease == ""
	binding.lease, binding.lastPulse, binding.sentState = result.Lease, now, state
	binding.unavailable = false
	binding.peers = nil
	for _, peer := range result.Peers {
		if id, known := ids[peer.Tag]; known {
			binding.peers = append(binding.peers, presencePeerView{SteamID: id, State: peer.State})
		} else {
			a.counters["Steam Friends presence unmatched response tags"]++
		}
	}
	slices.SortFunc(binding.peers, func(left, right presencePeerView) int { return cmp.Compare(left.SteamID, right.SteamID) })
	a.counters["Steam Friends presence pulse received"]++
	if wasUnavailable {
		a.presenceAuditLocked("online", "info", "Steam Friends presence connected.")
	}
}

func (a *App) handlePresencePulseErrorLocked(binding *presenceBinding, lease string, err error) {
	if errors.Is(err, presence.ErrUnauthorized) && lease != "" {
		binding.lease = ""
		binding.nextPulse = time.Time{}
		a.presenceAuditLocked("lease expired", "info", "The Steam Friends presence lease expired. Reconnecting.")
	} else if !binding.unavailable {
		a.presenceAuditLocked("service unavailable", "warn", "Could not refresh Steam Friends presence.")
	} else {
		a.counters["Steam Friends presence service unavailable"]++
	}
	binding.unavailable = true
	binding.peers = nil
}

func presenceRosterTags(self string, roster map[string]string) ([]string, map[string]string, int) {
	tags := make([]string, 0, min(len(roster), presence.MaxTags))
	ids := make(map[string]string, cap(tags))
	for _, friend := range slices.Sorted(maps.Keys(roster)) {
		if len(tags) == presence.MaxTags {
			break
		}
		if tag := presence.Tag(self, friend); tag != "" {
			tags = append(tags, tag)
			ids[tag] = friend
		}
	}
	return tags, ids, len(roster) - len(tags)
}
