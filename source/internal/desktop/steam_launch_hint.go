package desktop

import (
	"context"
	"path/filepath"
	"time"
)

const (
	steamLaunchHintOpenWait = 70 * time.Second
	steamLaunchHintTTL      = 2 * time.Minute
	steamLaunchHintScan     = 1500 * time.Millisecond
)

type steamLaunchHintView struct {
	Phase   string `json:"phase"`
	Message string `json:"message"`
}

type steamLaunchProgress struct {
	steamLaunchHintView
	PendingLaunch    bool   `json:"pending_launch"`
	Preflight        string `json:"preflight,omitempty"`
	PreflightMessage string `json:"preflight_message,omitempty"`
}

type steamLaunchObservation struct {
	target, action, source string
	at                     time.Time
	promptAt               time.Time
	logEnd                 int64
	logDuplicate           bool
	competingRequest       bool
	confirmation, response bool
	library, settled       bool
}

// Steam has started a launch. Defer competing local launches and check the
// route read-only. Only the game bridge can supply an invitation.
type steamLaunchHintState struct {
	observation         steamLaunchObservation
	root, generation    string
	manager             string
	preflight           steamRouteView
	activeUntil, forget time.Time
	view                steamLaunchHintView
}

func (a *App) watchSteamLaunchHints(ctx context.Context) {
	tick := time.NewTicker(steamLaunchHintScan)
	defer tick.Stop()
	var nextDiscovery time.Time
	var logs map[string]*steamLaunchTail
	for ctx.Err() == nil {
		now := time.Now()
		if !now.Before(nextDiscovery) {
			logs = discoverSteamLaunchLogs(logs)
			nextDiscovery = now.Add(30 * time.Second)
		}
		var scanIssue bool
		for client, cursor := range logs {
			if ctx.Err() != nil {
				return
			}
			observations, scan, err := cursor.read(client, now)
			a.mu.Lock()
			a.counters["Steam launch log scans"]++
			a.counters["Steam launch log rotations"] += scan.rotations
			a.counters["Steam launch log windows dropped"] += scan.dropped
			a.counters["Steam oversized runtime diagnostics skipped"] += scan.runtimeDiagnostics
			a.counters["Steam launch log entries rejected"] += scan.rejected
			if err != nil {
				a.counters["Steam launch log read errors"]++
			}
			scanIssue = scanIssue || err != nil || scan.dropped > 0
			for _, observation := range observations {
				if observation.library {
					if advanceSteamLibraryLaunch(&a.steamLibraryLaunch, observation) && !observation.settled {
						a.counters["Steam library launch requests observed"]++
					}
					continue
				}
				a.announceSteamLaunchLocked(observation, now)
			}
			a.mu.Unlock()
		}
		a.noteOnce("Steam launch log coverage incomplete", "warn", "Player Sync could not scan all new Steam launch log entries.", scanIssue)
		a.checkSteamLaunchRoute(ctx, a.steamRouteView)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

const steamLaunchInProgress = "Steam is opening Planet Crafter. Finish the Steam prompt or wait for the launch check to end before trying Play again."

// This short reservation is separate from sessionOwnsLaunchLocked. A real
// bridge ticket must be able to take over even without a matching log entry.
func (a *App) pendingSteamLaunchLocked(now time.Time) bool {
	h := &a.steamLaunchHint
	return h.observation.target != "" && h.generation == "" && h.root != "" &&
		h.root == a.config.Root && h.manager == selectedManager(a.config, h.root) &&
		now.Before(h.activeUntil) && !a.sessionOwnsLaunchLocked()
}

func (a *App) deferForSteamLaunch() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.pendingSteamLaunchLocked(time.Now()) {
		return false
	}
	a.counters["Competing launches deferred for Steam invitation"]++
	return true
}

// Run on the background log watcher. A manager change or bridge arrival
// during disk inspection invalidates the result, even for the same target.
func (a *App) checkSteamLaunchRoute(ctx context.Context, inspect func(context.Context) steamRouteView) {
	a.mu.Lock()
	h := a.steamLaunchHint
	if !a.pendingSteamLaunchLocked(time.Now()) || h.preflight.State != "" || a.gameOpen {
		a.mu.Unlock()
		return
	}
	a.counters["Steam guest preflight checks"]++
	a.mu.Unlock()
	check, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result := inspect(check)
	a.mu.Lock()
	defer a.mu.Unlock()
	current := &a.steamLaunchHint
	if check.Err() != nil || !a.pendingSteamLaunchLocked(time.Now()) ||
		h.root != current.root || h.manager != current.manager ||
		h.observation.at != current.observation.at || h.observation.target != current.observation.target {
		a.counters["Steam guest preflight discarded"]++
		return
	}
	current.preflight = steamRouteView{State: result.State, Message: redact(result.Message)}
	level := "info"
	if result.State != "ready" && result.State != "enabled" {
		level = "warn"
	}
	a.counters["Steam guest preflight "+result.State]++
	now := time.Now().UTC()
	a.record(event{now, level, "Player Sync", "Steam invitation route check: " + result.State + "."})
	a.workflowCaptureLocked("Steam guest preflight "+result.State, now)
}

func discoverSteamLaunchLogs(old map[string]*steamLaunchTail) map[string]*steamLaunchTail {
	result := make(map[string]*steamLaunchTail)
	for _, candidate := range discoverySteamRoots() {
		root, err := filepath.EvalSymlinks(candidate)
		if err != nil || !filepath.IsAbs(root) || len(result) >= 8 {
			continue
		}
		key := steamPathKey(root)
		if _, present := result[key]; present {
			continue
		}
		if games, _ := steamGames(root); len(games) == 0 {
			continue
		}
		cursor := old[key]
		if cursor == nil {
			cursor = &steamLaunchTail{}
		}
		result[key] = cursor
	}
	return result
}

// Caller holds a.mu. Deduplicate Steam's direct URL and confirmation lines
// while preserving advancement from the request to the confirmation prompt.
func (a *App) announceSteamLaunchLocked(o steamLaunchObservation, now time.Time) {
	h := &a.steamLaunchHint
	if o.response {
		if o.action != "" && h.observation.action == o.action && h.observation.confirmation &&
			h.root == a.config.Root && !o.at.Before(h.observation.at) && now.Before(h.activeUntil) {
			h.observation.confirmation = false
			h.observation.response = true
			a.counters["Steam launch prompt responses observed"]++
			a.workflowCaptureLocked("Steam launch prompt responses observed", now)
			a.refreshSteamLaunchHintLocked(now)
		}
		return
	}
	action := a.steamLibraryLaunch
	samePrompt := o.confirmation && h.observation.action == "" && h.generation == "" &&
		!o.at.Before(h.observation.at) && now.Before(h.activeUntil) &&
		(o.at.Sub(h.observation.at) <= 2*time.Second ||
			action.action == o.action && action.source == o.source && !action.settled &&
				!action.at.Before(h.observation.at) && !action.at.After(o.at))
	same := h.observation.target == o.target && h.observation.source == o.source &&
		h.root == a.config.Root && (h.observation.at.Equal(o.at) || samePrompt) &&
		(h.observation.action == "" || o.action == "" || h.observation.action == o.action)
	newURL := same && !o.confirmation && o.logEnd > h.observation.logEnd && h.observation.logEnd > 0 &&
		(h.observation.logDuplicate || h.observation.confirmation || h.observation.response)
	if newURL {
		same = false
	}
	if (h.view.Phase == "failed" || h.view.Phase == "expired") && o.at.After(h.observation.at) {
		same = false
	}
	if same {
		if o.confirmation && !h.observation.confirmation && !h.observation.response {
			h.observation.confirmation, h.observation.action = true, o.action
			h.observation.promptAt = o.at
			h.observation.logEnd = o.logEnd
			a.counters["Steam launch confirmations observed"]++
			a.refreshSteamLaunchHintLocked(now)
		} else {
			if !o.confirmation && !h.observation.confirmation && !h.observation.response && o.logEnd > h.observation.logEnd {
				h.observation.logEnd, h.observation.logDuplicate = o.logEnd, true
			}
			a.counters["Steam launch log duplicates"]++
		}
		return
	}
	if h.observation.at.After(o.at) && now.Before(h.forget) {
		a.counters["Steam launch log entries superseded"]++
		return
	}
	if h.root == a.config.Root && h.observation.target == o.target &&
		(o.at.Equal(h.observation.at) || o.at.Equal(h.observation.promptAt)) {
		o.competingRequest = true
		a.counters["Steam launch competing requests in the same second"]++
	}
	if o.confirmation {
		o.promptAt = o.at
	}
	*h = steamLaunchHintState{observation: o, root: a.config.Root,
		manager:     selectedManager(a.config, a.config.Root),
		activeUntil: o.at.Add(steamLaunchHintOpenWait), forget: o.at.Add(steamLaunchHintTTL)}
	a.workflowCaptureLocked("Steam launch requests observed", now)
	if o.confirmation {
		a.counters["Steam launch confirmations observed"]++
	} else {
		a.counters["Steam launch requests observed"]++
	}
	a.refreshSteamLaunchHintLocked(now)
}

func (a *App) refreshSteamLaunchHintLocked(now time.Time) {
	h := &a.steamLaunchHint
	if h.observation.target == "" {
		return
	}
	if h.root != a.config.Root || h.manager != selectedManager(a.config, h.root) || !now.Before(h.forget) {
		if h.root != a.config.Root || h.manager != selectedManager(a.config, h.root) {
			a.counters["Steam launch hints cleared on profile change"]++
		}
		*h = steamLaunchHintState{}
		return
	}
	s := a.guestSession
	p := a.steamInvitePresence
	fresh := a.gameOpen && p.root == a.runtimeRootLocked() && p.session != "" && p.session == a.bindings.Session &&
		a.bindings.Status == "ready" && !a.bindings.Stale && !p.polled.After(now) && now.Sub(p.polled) < steamInvitePollMaxAge
	unlinked := h.generation == "" || h.view.Phase == "failed" && s != nil && h.generation != s.view.Generation
	if unlinked && fresh && s != nil && s.steam != nil && s.view.Role == "guest" &&
		s.steam.target == h.observation.target && !s.steam.receivedAt.Before(h.observation.at.Add(-time.Second)) {
		h.generation = s.view.Generation
		a.counters["Steam launch hints correlated to game invitations"]++
	}
	var view steamLaunchHintView
	switch {
	case h.generation != "" && s != nil && s.view.Generation == h.generation:
		if fresh && p.self != s.steam.self {
			*h = steamLaunchHintState{}
			a.counters["Steam launch hints cleared on account change"]++
			return
		}
		fresh = fresh && p.session == s.steam.game
		switch {
		case s.view.Phase == "failed" && s.steam.failedAtMenu:
			view = steamLaunchHintView{"failed", steamInviteMenuFailure}
		case s.view.Phase == "ended" || s.view.Phase == "failed" || s.view.Admission == "disconnected":
			view = steamLaunchHintView{"failed", "The game invitation ended. Check Multiplayer session for details."}
		case fresh && s.view.Admission == "connected":
			view = steamLaunchHintView{"connected", "Planet Crafter entered the invited host’s world."}
		case fresh && s.steam.resumed:
			view = steamLaunchHintView{"joining", "Planet Crafter is joining the invited host."}
		case fresh && s.steam.grantGame != "" && s.steam.grantUntil > now.Unix():
			view = steamLaunchHintView{"host_proof", "The host confirmed the invited world."}
		case fresh:
			view = steamLaunchHintView{"bridge_verified", "Player Sync matched the invitation reported by Planet Crafter."}
		default:
			view = steamLaunchHintView{"game_unverified", "Waiting for the modded game to report the invitation."}
		}
	case h.generation == "" && a.gameOpen && a.gameState == "running" &&
		!now.Before(h.activeUntil) && (s == nil || !steamInviteCurrentPhase(s.view.Phase)):
		// The launch reservation is over, but a slow first menu can still
		// deliver the original Steam command. Do not suggest starting again.
		// This hint has no authority to reserve Play or admit a guest.
		view = steamLaunchHintView{"game_unverified", "Keep Planet Crafter open. Player Sync is waiting for the game to confirm the Steam invitation."}
	case !now.Before(h.activeUntil):
		view = steamLaunchHintView{"expired", "No matching game invitation was verified. Start Planet Crafter modded and ask for a fresh invitation."}
	case a.gameOpen && a.gameState == "running":
		view = steamLaunchHintView{"game_unverified", "Planet Crafter is open. Waiting for the matching invitation from the game bridge."}
	case h.observation.confirmation:
		view = steamLaunchHintView{"confirmation", "Confirm Play Game in Steam to continue."}
	case h.observation.response:
		view = steamLaunchHintView{"requested", "Steam processed the invitation prompt. Waiting for Planet Crafter to open."}
	default:
		view = steamLaunchHintView{"requested", "Steam received a Planet Crafter invitation. Waiting for the game to open."}
	}
	if view != h.view {
		h.view = view
		a.counters["Steam launch hints "+view.Phase]++
		if (view.Phase != "failed" && view.Phase != "expired") || a.workflow.active[workflowGuest] != nil {
			a.workflowCaptureLocked("Steam launch hints "+view.Phase, now)
		}
		// The session may include diagnostics. Keep this log-specific event
		// independent of any Steam URI, arguments or account identity.
		a.record(event{now.UTC(), "info", "Player Sync", "Steam launch status changed to " + view.Phase + "."})
	}
}
