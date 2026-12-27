package desktop

import "time"

// Session preparation, the actual game world and admission are distinct.
// A transport receipt or a running process cannot confirm a player joined.
type lifecycleView struct {
	Role      string `json:"role"`
	Phase     string `json:"phase"`
	Source    string `json:"source"`
	Admission string `json:"admission"`
	Reason    string `json:"reason"`
}

func (a *App) currentSteamGameEvidenceLocked(now time.Time) bool {
	p, b := a.steamInvitePresence, a.bindings
	return a.gameOpen && a.gameState != "unknown" && p.root != "" && p.root == a.runtimeRootLocked() &&
		p.session != "" && p.session == b.Session && !a.bindingRetiredLocked(b.Session) &&
		!b.Stale && b.Status == "ready" && now.Sub(time.Unix(b.Generated, 0)) <= bindingMaxAge &&
		!p.polled.After(now) && now.Sub(p.polled) < steamInvitePollMaxAge
}

func (a *App) currentSteamGuestAdmissionLocked(s *guestSession, now time.Time) bool {
	if s.root != a.config.Root || s.steam == nil || s.view.Role != "guest" || s.view.Phase != "running" ||
		s.view.Admission != "connected" || !a.currentSteamGameEvidenceLocked(now) {
		return false
	}
	p, i := a.steamInvitePresence, s.steam
	return i.resumed && i.grantGame == p.session && i.self == p.self && i.admitted != "" &&
		p.context.Phase == "connected" && p.context.Admitted != "" && p.context.Admitted == i.native.ID &&
		p.context.Epoch == i.admitted
}

// Caller holds a.mu. Only use a poll belonging to this process's current
// bindings, including when the game uses a private guest deployment.
func (a *App) lifecycleLocked(now time.Time) lifecycleView {
	v := lifecycleView{"unassigned", "closed", "none", "unconfirmed", "Waiting for a world or invitation."}
	if a.config.Root == "" {
		v.Phase, v.Reason = "setup", "Checking the game installation."
	}
	if a.gameOpen {
		v.Phase, v.Reason = "unverified", "Waiting for the current game to report its world."
	}
	if s := a.guestSession; s != nil && s.root == a.config.Root && s.root != "" &&
		steamInviteCurrentPhase(s.view.Phase) && (s.view.Phase != "ready" || s.view.ReadyUntil > now.Unix()) &&
		(s.view.Role == "host" || s.view.Role == "guest") {
		v.Role, v.Source = s.view.Role, "session"
		v.Phase, v.Reason = s.view.Phase, "Session role assigned. Waiting for the game world."
		if v.Role == "guest" {
			v.Admission = "pending"
		}
	}
	if !a.currentSteamGameEvidenceLocked(now) {
		return v
	}
	p := a.steamInvitePresence
	switch p.context.Phase {
	case "menu":
		if v.Source == "none" {
			v.Phase, v.Source, v.Reason = "menu", "game", "Main menu. No world loaded."
		}
	case "loading":
		v.Phase, v.Reason = "loading", "Waiting for the local player to load."
	case "solo":
		return lifecycleView{"solo", "solo", "game", "unconfirmed", "Offline world loaded."}
	case "joining":
		return lifecycleView{"guest", "joining", "game", "pending", "Waiting for the host and local player."}
	case "connected":
		if s := a.guestSession; s != nil && s.steam != nil && s.view.Role == "guest" &&
			steamInviteCurrentPhase(s.view.Phase) {
			if !a.currentSteamGuestAdmissionLocked(s, now) {
				return lifecycleView{"guest", "joining", "game", "unconfirmed", "Waiting for confirmation of the invited world."}
			}
			return lifecycleView{"guest", "connected", "game", "connected", "Entered the invited world."}
		}
		return lifecycleView{"guest", "connected", "game", "connected", "Connected to a multiplayer world."}
	}
	if p.context.World == "hosting" {
		v = lifecycleView{"host", "hosting", "game", "unconfirmed", "Online world loaded."}
		if p.context.Refusal != "" {
			v.Admission, v.Reason = "declined", "The latest guest request was declined."
		}
	}
	return v
}

func (a *App) observeLifecycleLocked(now time.Time) {
	next := a.lifecycleLocked(now)
	if next == a.lastLifecycle {
		return
	}
	a.lastLifecycle = next
	a.counters["Session role "+next.Role]++
	a.counters["Session phase "+next.Phase]++
	a.record(event{now.UTC(), "info", "Player Sync", "Session role " + next.Role + " · " + next.Phase + ". " + next.Reason})
}
