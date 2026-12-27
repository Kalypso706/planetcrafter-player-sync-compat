package desktop

import (
	"context"
	"path/filepath"
	"time"
)

// A baseline is private to the original bridge-confirmed invite. Steam log
// hints can veto a competing launch, but cannot authorize one.
type steamLaunchBaseline struct {
	target     string
	receivedAt time.Time
	original   steamLaunchObservation
}

// Caller holds App.mu. Take the baseline at first receipt of the native
// invitation so a later Play of the same target does not replace it.
func (a *App) steamRestartBaselineLocked(target string, receivedAt time.Time) steamLaunchBaseline {
	b := steamLaunchBaseline{target: target, receivedAt: receivedAt}
	hint := a.steamLaunchHint
	h := hint.observation
	if target != "" && hint.generation == "" && h.target == target && !h.at.After(receivedAt) &&
		receivedAt.Sub(h.at) < steamLaunchHintOpenWait {
		b.original = h
	}
	return b
}

func (b steamLaunchBaseline) competes(o steamLaunchObservation, now time.Time) bool {
	if o.response || o.settled || o.target == "" && !o.library ||
		!now.Before(o.at.Add(steamLaunchHintOpenWait)) {
		return false
	}
	if b.target == "" || b.receivedAt.IsZero() {
		return true
	}
	if o.competingRequest {
		return true
	}
	if o.library {
		// A prior Steam process launch belongs to the already observed game.
		// LaunchApp always includes an action ID. A library/Play request
		// after the game reported this invitation is a different intent.
		return !o.at.Before(b.receivedAt.Truncate(time.Second))
	}
	if o.target != b.target {
		return true
	}
	if b.original.at.IsZero() {
		// The watcher may have started at EOF. Use the observed bridge receipt
		// as the latest possible time of the original Steam invitation.
		return o.at.After(b.receivedAt.Truncate(time.Second))
	}
	if o.source != b.original.source {
		return true
	}
	if o.action != "" && b.original.action != "" {
		return o.action != b.original.action
	}
	if o.at.Equal(b.original.at) {
		// The native log has one-second timestamp resolution. Once the
		// initial lines are correlated, another append is a new request.
		return b.original.logEnd > 0 && o.logEnd > b.original.logEnd
	}
	// Steam can log a ShowGameArgs confirmation shortly after the original
	// URL. A later confirmed action or a new URL is a competing request.
	return !o.confirmation || o.at.After(b.receivedAt.Truncate(time.Second)) ||
		b.original.action != "" || o.at.Before(b.original.at) || o.at.Sub(b.original.at) > 2*time.Second
}

// Caller holds App.mu. The user-facing hint suppresses launch conflicts only
// while no session owns Play. Dispatch must check its evidence independently.
func (a *App) steamRestartCompetingLaunchLocked(baseline steamLaunchBaseline, now time.Time) bool {
	invite := a.currentSteamInviteLaunchLocked(now)
	return baseline.competes(invite, now) ||
		baseline.libraryCompetes(a.steamLibraryLaunch, invite.source, invite.action, now)
}

func (a *App) currentSteamInviteLaunchLocked(now time.Time) steamLaunchObservation {
	h := a.steamLaunchHint
	if h.root == a.config.Root && h.manager == selectedManager(a.config, h.root) &&
		now.Before(h.activeUntil) && h.view.Phase != "failed" {
		return h.observation
	}
	return steamLaunchObservation{}
}

// A terminal task settles only its own action. Retain the terminal record
// to avoid treating an earlier same-action event as pending after a re-read.
func advanceSteamLibraryLaunch(current *steamLaunchObservation, next steamLaunchObservation) bool {
	if next.settled && (next.source != current.source || next.action != current.action) {
		return false
	}
	if next.at.Before(current.at) || next == *current {
		return false
	}
	*current = next
	return true
}

// When the background watcher had not yet seen the invite at receipt time,
// Steam's timestamp is only an upper bound. Reconstruct at most one request
// from the recent log. A request can have two mirrored URLs and one prompt.
type steamInviteLaunchRecords struct {
	source, action string
	urlAt          time.Time
	urls           int
}

func (r *steamInviteLaunchRecords) add(o steamLaunchObservation) bool {
	if r.source == "" {
		r.source = o.source
	}
	if r.source != o.source {
		return false
	}
	if o.confirmation {
		if r.action != "" && r.action != o.action {
			return false
		}
		r.action = o.action
		return true
	}
	if r.urls == 2 || r.urls > 0 && !r.urlAt.Equal(o.at) {
		return false
	}
	r.urlAt, r.urls = o.at, r.urls+1
	return true
}

func (b steamLaunchBaseline) libraryCompetes(o steamLaunchObservation, source, action string, now time.Time) bool {
	if b.target != "" && action != "" && o.action == action && o.source == source &&
		!o.at.After(b.receivedAt.Truncate(time.Second)) {
		// The scoped action led to the original invite's ShowGameArgs prompt.
		return false
	}
	return b.competes(o, now)
}

func (a *App) peekSteamRestartCompetition(ctx context.Context, command modpackLaunchCommand, baseline steamLaunchBaseline) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	now := time.Now()
	a.mu.Lock()
	watched := a.currentSteamInviteLaunchLocked(now)
	a.mu.Unlock()
	if baseline.competes(watched, now) {
		return true, nil
	}
	observations, err := recentSteamLaunchObservations(filepath.Dir(command.executable), now)
	if err != nil {
		return false, err
	}
	var library steamLaunchObservation
	var original steamInviteLaunchRecords
	unobserved := baseline.target != "" && baseline.original.at.IsZero()
	for _, o := range observations {
		if o.library {
			advanceSteamLibraryLaunch(&library, o)
		} else if baseline.competes(o, now) {
			return true, nil
		} else if unobserved && o.target == baseline.target && !original.add(o) {
			return true, nil
		}
	}
	if unobserved && watched.target == baseline.target && watched.source != "" && original.source != "" &&
		(watched.source != original.source || watched.action != "" && original.action != "" && watched.action != original.action) {
		return true, nil
	}
	if !unobserved {
		original.source, original.action = baseline.original.source, baseline.original.action
	}
	return baseline.libraryCompetes(library, original.source, original.action, now), ctx.Err()
}
