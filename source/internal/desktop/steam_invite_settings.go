package desktop

import (
	"context"
	"errors"
	"maps"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

const (
	steamInviteStackingPath = "config/com.frozenshtoldts.inventorystacking.cfg"
	steamInviteStackingID   = "com.frozenshtoldts.inventorystacking"
	steamInviteStackingDLL  = "planetcrafterinventorystacking"
	steamInviteStackingHash = "72d47d883099f72d7c13a6b4359aa9305f4e546c81bd6b626353ba6e770de184"
	steamSettingsColdWait   = 90 * time.Second
	steamSettingsMenuWait   = 30 * time.Second
	steamSettingsMenuPoll   = 200 * time.Millisecond
	steamSettingsApplyWait  = 12 * time.Second
	steamSettingsLifetime   = 65 * time.Second
)

var (
	steamSettingsNonce          = regexp.MustCompile(`^[0-9a-f]{32}$`)
	errSteamSettingsUnavailable = errors.New("Planet Crafter could not confirm the temporary host settings. Ask for a fresh Steam invitation.")
	errSteamSettingsMenuTimeout = errors.New("Planet Crafter did not confirm the invitation at the main menu. Ask for a fresh Steam invitation once the menu is ready.")
)

type steamInviteSettingsOffer struct {
	Action     string `json:"action"`
	Nonce      string `json:"nonce"`
	ID         string `json:"id"`
	Peer       string `json:"peer"`
	Session    string `json:"session"`
	Target     string `json:"target"`
	Manifest   string `json:"manifest"`
	Generation string `json:"generation"`
	Expires    int64  `json:"expires,omitempty"`
	Share      bool   `json:"share"`
	Before     string `json:"before,omitempty"`
	After      string `json:"after,omitempty"`
}

type steamInviteSettingsObservation struct {
	Nonce     string `json:"nonce"`
	Status    string `json:"status"`
	Effective string `json:"effective,omitempty"`
}

func validSteamInviteSettingsObservation(report *steamInviteSettingsObservation) bool {
	if report == nil {
		return true
	}
	if !steamSettingsNonce.MatchString(report.Nonce) {
		return false
	}
	switch report.Status {
	case "active":
		return sessionDigest.MatchString(report.Effective)
	case "released", "failed":
		return report.Effective == ""
	default:
		return false
	}
}

// The worker owns the transfer; all of its fields stay immutable after review.
type steamInviteSettingsTransfer struct {
	baseline, wanted sessionFile
	manifest         string
	expected         map[string]bool
}

type steamSettingsPhase uint8

const (
	steamSettingsAwaiting steamSettingsPhase = iota + 1
	steamSettingsActive
	steamSettingsReleasing
	steamSettingsReleased
)

// App.mu guards the lease and its observations. The wire offer grants no
// connection authority. A native join still needs the usual host challenge.
type steamInviteSettingsState struct {
	transfer  *steamInviteSettingsTransfer
	offer     steamInviteSettingsOffer
	self      string
	effective string
	wake      chan struct{}
	phase     steamSettingsPhase
	seen      time.Time
	menuAt    time.Time
	releaseBy time.Time
	supported bool
}

// Match the entire profile apart from the supported live settings change.
func steamStackingSettingsOnly(local, offered sessionManifest) (sessionFile, sessionFile, bool) {
	if len(local.Files) != len(offered.Files) {
		return sessionFile{}, sessionFile{}, false
	}
	installed := make(map[string]sessionFile, len(local.Files))
	for _, f := range local.Files {
		installed[f.Path] = f
	}
	var before, after sessionFile
	var reviewedDLL bool
	for _, f := range offered.Files {
		localFile, ok := installed[f.Path]
		if !ok {
			return sessionFile{}, sessionFile{}, false
		}
		if f == localFile {
			if runtimePluginPath(f.Path) && modpackID(path.Base(f.Path)) == steamInviteStackingDLL {
				reviewedDLL = f.SHA256 == steamInviteStackingHash
			}
			continue
		}
		if f.Path != steamInviteStackingPath {
			return sessionFile{}, sessionFile{}, false
		}
		before, after = localFile, f
	}
	return before, after, reviewedDLL && after.Path != ""
}

func steamInviteSettingsReview(offered, baseline sessionManifest, expected map[string]bool) *steamInviteSettingsTransfer {
	digest, err := sessionManifestDigest(offered)
	if err != nil || validateSessionManifest(baseline) != nil || validateSessionConfigCoverage(offered) != nil ||
		validateSessionConfigCoverage(baseline) != nil || !expected[steamInviteStackingHash] {
		return nil
	}
	before, after, ok := steamStackingSettingsOnly(baseline, offered)
	if !ok {
		return nil
	}
	return &steamInviteSettingsTransfer{before, after, digest, maps.Clone(expected)}
}

func (a *App) steamInviteSettingsScopeLocked(s *guestSession, x *steamInviteSettingsTransfer, now time.Time) bool {
	if s == nil || s.steam == nil || s.view.Role != "guest" || !steamInviteCurrentPhase(s.view.Phase) ||
		!a.sessionScopeLocked(s) || a.runtimeRoot != "" {
		return false
	}
	i := s.steam
	return i.native.Connect != "" && i.manifest == x.manifest && !i.resumed &&
		i.grantGame == "" && i.settings.phase == 0 && now.Before(i.deadline)
}

func (a *App) steamInviteSettingsMenuVerifiedLocked(s *guestSession, x *steamInviteSettingsTransfer, now time.Time) bool {
	if !a.steamInviteSettingsScopeLocked(s, x, now) || !a.currentSteamGameEvidenceLocked(now) {
		return false
	}
	i, p := s.steam, a.steamInvitePresence
	return p.hasInventory && p.context.World == "other" && p.context.Phase == "menu" &&
		p.session == i.originalGame && p.session == i.game && p.self == i.self && p.root == s.root &&
		p.polled.Equal(i.heartbeat) && p.polled.Equal(i.settings.menuAt) &&
		(!i.requiresShare || p.context.Share) && steamInviteMatches(i.loaded, x.expected)
}

func (a *App) steamInviteSettingsCanOfferLocked(s *guestSession, x *steamInviteSettingsTransfer, now time.Time) bool {
	return a.steamInvitePresence.settingsCapable && a.steamInviteSettingsMenuVerifiedLocked(s, x, now)
}

// The bridge can verify the plugin hashes while Steam is still opening the
// title screen. Temporary settings can wait for a fresh held menu ticket.
// Losing that evidence never authorizes a separate temporary launch.
func (a *App) awaitSteamInviteSettingsMenu(ctx context.Context, s *guestSession, x *steamInviteSettingsTransfer) (bool, error) {
	started := time.Now()
	menuLimit, coldLimit := started.Add(steamSettingsMenuWait), started.Add(steamSettingsColdWait)
	waitUntil := menuLimit
	poll := time.NewTicker(steamSettingsMenuPoll)
	defer poll.Stop()
	var waiting, coldStartup bool
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		a.mu.Lock()
		now := time.Now()
		if !a.steamInviteSettingsScopeLocked(s, x, now) {
			a.mu.Unlock()
			return false, errGuestSessionChanged
		}
		i, p := s.steam, a.steamInvitePresence
		if a.currentSteamGameEvidenceLocked(now) {
			phase := p.context.Phase
			if p.session != i.originalGame || p.self != i.self || p.root != s.root ||
				phase == "joining" || phase == "connected" || phase == "hosting" || phase == "solo" ||
				phase == "loading" && i.observedMenu {
				a.mu.Unlock()
				return false, errGuestSessionChanged
			}
			if i.requiresShare && !p.context.Share {
				a.mu.Unlock()
				return false, errSteamGuestSharingDisabled
			}
			if !i.observedMenu && p.polled.Equal(i.heartbeat) {
				switch {
				case p.heldTicket && i.settings.supported && (phase == "loading" || phase == "unknown") && now.Before(waitUntil):
					// Fresh startup polls keep one fixed window. A later
					// invitation or a missing ticket cannot renew it.
					coldStartup, waitUntil = true, coldLimit
				case !p.heldTicket && coldStartup:
					coldStartup, waitUntil = false, menuLimit
				}
			}
		}
		if i.observedMenu && coldStartup {
			coldStartup, waitUntil = false, minTime(waitUntil, now.Add(steamSettingsMenuWait))
		}
		if !now.Before(waitUntil) {
			a.steamSettingsAuditLocked("unavailable", "warn", "The current Steam invitation was not confirmed at the main menu.", now)
			a.mu.Unlock()
			return false, errSteamSettingsMenuTimeout
		}
		if a.steamInviteSettingsMenuVerifiedLocked(s, x, now) {
			if p.settingsCapable {
				a.mu.Unlock()
				return true, nil
			}
			if !i.settings.supported {
				// Only a verified idle ticket can establish that this bridge
				// lacks support for applying these settings in the running game.
				a.mu.Unlock()
				return false, nil
			}
		}
		if !waiting {
			waiting = true
			s.view.Message = "Waiting for Planet Crafter’s main menu to verify the temporary host settings."
			a.steamSettingsAuditLocked("waiting for menu", "info", s.view.Message, now)
		}
		a.mu.Unlock()
		select {
		case <-ctx.Done():
			return false, ctx.Err()
		case <-s.ctx.Done():
			return false, s.ctx.Err()
		case <-poll.C:
		}
	}
}

// Only canonical projected bytes enter this function. This follows BepInEx's
// reviewed schema order and restricts the float to integral values so Go
// and the Unity runtime compute the same exact effective vector.
func steamStackingSettingsVector(config []byte) (string, bool) {
	fields := []string{"MaxStackSize", "DroneItemsPerTrip", "LaunchPlatformMultiRocket", "RemoteCraftEnabled", "RemoteCraftRadius"}
	values := make([]string, 0, len(fields))
	for _, line := range strings.Split(string(config), "\n") {
		if line == "" || strings.HasPrefix(line, "[") {
			continue
		}
		key, value, ok := strings.Cut(line, " = ")
		if !ok || len(values) == len(fields) || key != fields[len(values)] {
			return "", false
		}
		switch value {
		case "true":
			value = "1"
		case "false":
			value = "0"
		}
		values = append(values, value)
	}
	if len(values) != len(fields) || strings.ContainsAny(values[4], ".eE") {
		return "", false
	}
	vector := "I1:" + strings.Join(values, ",")
	return vector, validSessionSettings(steamInviteStackingID, vector)
}

func steamStackingSettingsDelta(before, after []byte) (string, string, bool) {
	original, beforeOK := steamStackingSettingsVector(before)
	desired, afterOK := steamStackingSettingsVector(after)
	if !beforeOK || !afterOK || original == desired {
		return "", "", false
	}
	prior, next := strings.Split(original, ","), strings.Split(desired, ",")
	if prior[2] != next[2] || prior[3] != next[3] {
		return "", "", false
	}
	return original, desired, true
}

func readSteamStackingSettings(ctx context.Context, root string) ([]byte, error) {
	folder, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer folder.Close()
	raw, err := sessionSourceFile(ctx, folder, nil, steamInviteStackingPath, sessionConfigLimit)
	if err != nil {
		return nil, err
	}
	return canonicalSessionConfig(sessionConfigForPath(steamInviteStackingPath), raw)
}

func (a *App) applySteamInviteSettings(ctx context.Context, s *guestSession, x *steamInviteSettingsTransfer, cached, downloads map[string][]byte, revalidate func(context.Context) error) (bool, error) {
	if x == nil {
		return false, nil
	}
	after := downloads[x.wanted.SHA256]
	if after == nil {
		after = cached[x.wanted.SHA256]
	}
	if !x.wanted.matches(after) {
		return false, errSessionData
	}
	before, err := readSteamStackingSettings(ctx, s.root)
	if err != nil || !x.baseline.matches(before) {
		return false, errGuestSessionChanged
	}
	original, desired, ok := steamStackingSettingsDelta(before, after)
	if !ok {
		// An unsupported change needs the host profile before startup.
		return false, nil
	}
	supported, err := a.awaitSteamInviteSettingsMenu(ctx, s, x)
	if err != nil || !supported {
		return false, err
	}
	if revalidate != nil {
		if err := revalidate(ctx); err != nil {
			return false, err
		}
	}
	nonce, err := newFriendID()
	if err != nil {
		return false, errSteamSettingsUnavailable
	}
	a.mu.Lock()
	now := time.Now()
	if ctx.Err() != nil || !a.steamInviteSettingsCanOfferLocked(s, x, now) {
		a.mu.Unlock()
		return false, errGuestSessionChanged
	}
	i := s.steam
	wake := make(chan struct{}, 1)
	i.settings = steamInviteSettingsState{
		transfer: x, self: i.self, effective: syncDigest([]byte(desired)), wake: wake, phase: steamSettingsAwaiting,
		offer: steamInviteSettingsOffer{
			Action: "apply", Nonce: nonce, ID: i.native.ID, Peer: i.native.Peer, Session: i.originalGame,
			Target: i.target, Manifest: i.manifest, Generation: s.view.Generation,
			Expires: min(i.deadline.Unix(), now.Add(steamSettingsLifetime).Unix()), Share: a.steamInvitePresence.context.Share,
			Before: original, After: desired,
		},
	}
	a.steamSettingsAuditLocked("offered", "info", "Waiting for Planet Crafter to verify temporary host settings without changing the saved profile.", now)
	a.mu.Unlock()

	wait, cancel := context.WithTimeout(ctx, steamSettingsApplyWait)
	defer cancel()
	select {
	case <-wait.Done():
	case <-wake:
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now = time.Now()
	if wait.Err() == nil && a.verifySteamInviteSettingsLocked(s, x, now) {
		return true, nil
	}
	a.endSteamInviteSettingsLocked(&i.settings, true, now)
	return false, errSteamSettingsUnavailable
}

func (a *App) steamSettingsAuditLocked(result, level, message string, now time.Time) {
	counter := "Temporary session Steam guest temporary settings " + result
	a.counters[counter]++
	a.workflowCaptureLocked(counter, now)
	a.record(event{now.UTC(), level, "Player Sync", message})
}

func (a *App) endSteamInviteSettingsLocked(l *steamInviteSettingsState, failed bool, now time.Time) {
	if l.phase != steamSettingsAwaiting && l.phase != steamSettingsActive {
		return
	}
	l.phase = steamSettingsReleasing
	l.releaseBy = now.Add(steamInvitePollMaxAge)
	l.offer.Before, l.offer.After = "", ""
	if failed {
		a.steamSettingsAuditLocked("unavailable", "warn", "Planet Crafter could not verify temporary host settings.", now)
	}
	select {
	case l.wake <- struct{}{}:
	default:
	}
}

func (a *App) verifySteamInviteSettings(ctx context.Context, s *guestSession, x *steamInviteSettingsTransfer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.verifySteamInviteSettingsLocked(s, x, time.Now()) {
		return errSteamSettingsUnavailable
	}
	return nil
}

func (a *App) verifySteamInviteSettingsLocked(s *guestSession, x *steamInviteSettingsTransfer, now time.Time) bool {
	l, p := &s.steam.settings, a.steamInvitePresence
	return l.transfer == x && l.phase == steamSettingsActive && a.sessionScopeLocked(s) &&
		a.currentSteamGameEvidenceLocked(now) && a.runtimeRoot == "" && p.session == l.offer.Session &&
		p.self == l.self && p.root == s.root && p.settingsCapable && p.context.Share == l.offer.Share &&
		(s.steam.resumed || now.Unix() < l.offer.Expires) && !l.seen.IsZero() &&
		!l.seen.After(now) && now.Sub(l.seen) < steamInvitePollMaxAge && steamInviteMatches(s.steam.loaded, x.expected)
}

func (a *App) steamInviteSettingsReadyLocked(s *guestSession, f steamInviteBridgeForm, now time.Time) bool {
	l := &s.steam.settings
	if l.phase == 0 {
		return true
	}
	return a.verifySteamInviteSettingsLocked(s, l.transfer, now) && steamSettingsReportActive(l, f) &&
		(f.Context.Phase == "menu" && f.Pending != nil && *f.Pending == s.steam.native ||
			s.steam.grantGame == f.Session && len(f.Applied) == 1 && f.Applied[0] == l.offer.ID)
}

func steamSettingsReportActive(l *steamInviteSettingsState, f steamInviteBridgeForm) bool {
	return f.Settings != nil && f.Settings.Nonce == l.offer.Nonce &&
		f.Settings.Status == "active" && f.Settings.Effective == l.effective &&
		f.Context.Share == l.offer.Share && steamInviteMatches(f.Loaded, l.transfer.expected)
}

func steamInviteSettingsNonce(s *guestSession) string {
	if s.steam.settings.phase == steamSettingsActive {
		return s.steam.settings.offer.Nonce
	}
	return ""
}

// A new ticket cannot replace an unconfirmed lease in this process. If the
// process changed, its new binding proves these in-memory values are gone.
func steamInviteSettingsCleanupPending(previous *guestSession, f steamInviteBridgeForm, now time.Time) (pending, expired bool) {
	if previous == nil || previous.steam == nil {
		return false, false
	}
	l := &previous.steam.settings
	if l.phase == 0 || l.phase == steamSettingsReleased || l.offer.Session != f.Session || l.self != f.Self {
		return false, false
	}
	if report := f.Settings; f.SettingsCapable && report != nil && report.Nonce == l.offer.Nonce &&
		(report.Status == "failed" || report.Status == "released") {
		// The deferred observer will record the restoration before the next poll.
		return true, false
	}
	return true, !l.releaseBy.IsZero() && !now.Before(l.releaseBy)
}

func steamSettingsHeldMenu(i *steamInviteState, f steamInviteBridgeForm) bool {
	return f.Context.World == "other" && f.Context.Phase == "menu" && f.Pending != nil &&
		*f.Pending == i.native && len(f.Applied) == 0 && (len(f.Cancelled) == 0 || f.Cancelled[0] != i.native.ID)
}

func (a *App) noteSteamInviteSettingsMenuLocked(s *guestSession, f steamInviteBridgeForm, now time.Time) {
	i := s.steam
	l := &i.settings
	if l.phase != 0 || f.Session != i.originalGame || f.Self != i.self || !a.sessionScopeLocked(s) {
		return
	}
	l.supported = l.supported || f.SettingsSupported || f.SettingsCapable
	l.menuAt = time.Time{}
	if steamSettingsHeldMenu(i, f) {
		l.menuAt = now
	}
}

func (a *App) observeSteamInviteSettingsLocked(s *guestSession, f steamInviteBridgeForm, view *steamInviteBridgeView, now time.Time) {
	if s == nil || s.steam == nil {
		return
	}
	i := s.steam
	l := &i.settings
	if l.phase == 0 || !f.SettingsCapable || l.phase == steamSettingsReleased || f.Session != l.offer.Session || f.Self != l.self {
		return
	}
	menu := f.Context.World == "other" && f.Context.Phase == "menu"
	validMenu := steamSettingsHeldMenu(i, f)
	report := f.Settings
	if report != nil && report.Nonce == l.offer.Nonce {
		switch report.Status {
		case "released", "failed":
			// Both terminal reports are published only after the saved values
			// fully own the game's settings again.
			a.endSteamInviteSettingsLocked(l, report.Status == "failed" || !i.resumed, now)
			l.phase = steamSettingsReleased
			a.steamSettingsAuditLocked("restored", "info", "Planet Crafter confirmed that no temporary gameplay settings remain active.", now)
			return
		}
	}
	if !a.sessionScopeLocked(s) || !steamInviteCurrentPhase(s.view.Phase) ||
		s.view.Generation != l.offer.Generation || a.runtimeRoot != "" || i.manifest != l.offer.Manifest {
		a.endSteamInviteSettingsLocked(l, !i.resumed, now)
	}

	// Once a native join could have been consumed, the game owns the
	// in-memory settings until the connection ends. Never interrupt loading
	// or an active world to clean up a desktop receipt or grant.
	joining := i.resumed || i.grantGame == f.Session && i.grantUntil > now.Unix()
	if !joining && (!validMenu || f.Context.Share != l.offer.Share || now.Unix() >= l.offer.Expires) {
		a.endSteamInviteSettingsLocked(l, true, now)
	}
	if l.phase == steamSettingsReleasing {
		if menu {
			release := l.offer
			release.Action, release.Expires = "release", 0
			view.Settings = &release
		}
		return
	}
	if (validMenu || joining) && steamSettingsReportActive(l, f) {
		l.seen = now
		if l.phase == steamSettingsAwaiting {
			l.phase = steamSettingsActive
			l.offer.Before, l.offer.After = "", ""
			a.steamSettingsAuditLocked("verified", "info", "Planet Crafter verified the temporary host settings in the running game.", now)
			select {
			case l.wake <- struct{}{}:
			default:
			}
		}
	} else if l.phase == steamSettingsAwaiting && validMenu && steamInviteMatches(f.Loaded, l.transfer.expected) {
		offer := l.offer
		view.Settings = &offer
	}
}
