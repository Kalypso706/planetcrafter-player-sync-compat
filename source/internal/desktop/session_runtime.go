package desktop

import (
	"context"
	"errors"
	"slices"
	"time"
)

type reviewedSessionLaunch struct {
	session       *guestSession
	launch        sessionLaunch
	stage         sessionStage
	retainedStage sessionStage
	readyUntil    int64
	sharing       bool
}

// Caller owns launchMu and operations. The file checks take a snapshot without
// changing the current game, bindings, or ownership of either temporary stage.
func (a *App) reviewSessionLaunch(ctx context.Context, form modpackLaunchForm) (reviewedSessionLaunch, error) {
	var review reviewedSessionLaunch
	a.mu.Lock()
	s := a.guestSession
	if ctx.Err() != nil || !a.sessionLaunchReadyLocked(s, form, time.Now()) {
		a.mu.Unlock()
		return review, errSessionLaunchReview
	}
	review = reviewedSessionLaunch{
		session: s, launch: s.launch, stage: s.stage, retainedStage: s.retainedStage,
		readyUntil: s.view.ReadyUntil, sharing: s.shareManifest,
	}
	a.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if err := a.verifySavedManager(s.root, s.manager); err != nil {
		return review, err
	}
	stage := review.stage
	if stage.Root != "" {
		policy, err := readSessionSharingPolicy(ctx, stage.Root)
		if err != nil || policy.share != review.sharing {
			if cancel := ctx.Err(); cancel != nil {
				return review, cancel
			}
			a.sessionAudit("sharing settings changed", "warn", "The private session’s inventory sharing choice changed before launch.")
			return review, errors.New("The temporary session’s inventory sharing setting changed. Review the invitation again")
		}
		if !form.DryRun {
			if err := a.verifySessionStage(ctx, stage); err != nil {
				if ctx.Err() == nil {
					a.sessionAudit("launch file verification failed", "warn", "The approved temporary files did not pass verification before launch.")
				}
				return review, err
			}
			a.sessionAudit("launch files verified", "info", "Verified the approved temporary files immediately before launch.")
		}
	}
	if err := ctx.Err(); err != nil {
		return review, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || !a.reviewedSessionLaunchCurrentLocked(review, form, time.Now()) {
		return review, errSessionLaunchReview
	}
	return review, nil
}

func (a *App) reviewedSessionLaunchCurrentLocked(review reviewedSessionLaunch, form modpackLaunchForm, now time.Time) bool {
	s, stage := review.session, review.stage
	return a.sessionLaunchReadyLocked(s, form, now) &&
		s.view.ReadyUntil == review.readyUntil && s.launch.runtimeRoot == review.launch.runtimeRoot &&
		s.launch.command.executable == review.launch.command.executable &&
		slices.Equal(s.launch.command.args, review.launch.command.args) &&
		s.stage.Root == stage.Root && s.stage.Digest == stage.Digest &&
		s.stage.launched == stage.launched && s.shareManifest == review.sharing &&
		s.retainedStage.Root == review.retainedStage.Root && s.retainedStage.Digest == review.retainedStage.Digest &&
		(s.retainedStage.Root == "" || !s.cleaning && s.retainedStage.Root != stage.Root)
}

func (a *App) commitSessionLaunchLocked(review reviewedSessionLaunch, now time.Time) {
	s := review.session
	s.view.Phase, s.view.Message = "launching", "Waiting for Planet Crafter to open…"
	s.launchUntil = now.Add(guestSessionLaunchWait)
	if runtimeRoot := review.launch.runtimeRoot; runtimeRoot != review.launch.configuredRoot {
		s.stage.launched = true
		a.setSessionRuntimeRootLocked(runtimeRoot)
	}
}

func (a *App) sessionLaunchReadyLocked(s *guestSession, form modpackLaunchForm, now time.Time) bool {
	if s == nil || a.guestSession != s || !a.sessionScopeLocked(s) || s.view.Generation != form.Generation ||
		s.root != form.Root || s.view.Phase != "ready" || s.view.ReadyUntil <= now.Unix() ||
		s.launch.configuredRoot != form.Root || s.launch.runtimeRoot == "" ||
		!(s.stage.Root != "" && s.stage.Root == s.launch.runtimeRoot ||
			s.stage.Root == "" && s.view.Role == "host" && s.launch.runtimeRoot == form.Root) {
		return false
	}
	return s.steam == nil
}

var errSessionLaunchReview = errors.New("This temporary session is no longer ready to launch. Review the invitation again.")

func (a *App) setSessionRuntimeRootLocked(root string) {
	if a.runtimeRoot == root {
		return
	}
	a.runtimeRoot = root
	a.invalidateLiveRepairScopeLocked()
	a.clearSteamInvitePresenceLocked()
	a.mods, a.drafts = nil, nil
	a.bindings, a.f7 = bindingView{}, f7View{}
	a.friendDiagnostics = friendDiagnostics{}
	a.sessionCompatibility = sessionCompatibilityView{}
}

func (a *App) selectedRuntimeRoot() (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	root := a.runtimeRootLocked()
	if root == "" {
		return "", errors.New("select a BepInEx installation first")
	}
	return root, nil
}

func (a *App) sessionLaunchResult(generation string, launched bool) {
	if launched {
		a.sessionAudit("launch dispatched", "info", "The desktop sent the approved temporary session to Steam.")
		return
	}
	a.mu.Lock()
	s := a.guestSession
	if s != nil && s.view.Generation == generation && s.view.Phase == "launching" {
		s.view.Message = "Steam reported a launch problem. Checking whether the game opened."
	}
	a.mu.Unlock()
}

func (a *App) watchGuestSession(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			a.reconcileGuestSession(ctx)
		}
	}
}

func (a *App) reconcileGuestSession(ctx context.Context) {
	a.mu.Lock()
	if a.isolatedPlay != nil {
		a.mu.Unlock()
		return
	}
	a.expireSteamHostPresenceLocked(time.Now())
	s := a.guestSession
	if s == nil {
		a.mu.Unlock()
		return
	}
	a.expireSteamInviteLocked(s, time.Now())
	if !a.gameOpen && s.steam != nil && s.view.Role == "host" &&
		steamInviteCurrentPhase(s.view.Phase) && s.view.Phase != "running" {
		s.view.Phase, s.view.Message = "ended", "Planet Crafter closed. Load a multiplayer world and send a fresh invitation."
		s.view.ReadyUntil = 0
		s.steam.forget()
		s.cancel()
		a.mu.Unlock()
		a.sessionAudit("Steam host game closed", "info", "The pending Steam invitation ended when the host closed Planet Crafter.")
		return
	}
	phase := s.view.Phase
	if s.preparation != nil && s.steam == nil && !a.sessionScopeLocked(s) &&
		(phase == "preparing" || phase == "launching" || phase == "running" || phase == "ready") {
		s.view.Phase, s.view.Message = "ended", "Guest preparation expired or the selected installation changed."
		s.view.ReadyUntil = 0
		s.cancel()
		phase = "ended"
	}
	if phase == "ready" && (s.view.ReadyUntil <= time.Now().Unix() || !a.sessionScopeLocked(s)) {
		s.view.Phase, s.view.Message = "ended", "The launch authorization expired or the installation changed."
		s.cancel()
		phase = "ended"
	}
	final := phase == "failed" || phase == "ended"
	cleanupDue := final && s.workerDone && !s.cleaning && !s.revalidating &&
		(s.stage.Root != "" || s.retainedStage.Root != "" || a.runtimeRoot != "" || s.view.RetryPending) &&
		!time.Now().Before(s.cleanupAfter)
	if phase != "launching" && phase != "running" && !cleanupDue {
		a.mu.Unlock()
		return
	}
	a.mu.Unlock()
	// Serializing lifecycle reconciliation with dispatch prevents an older
	// closed observation from freeing the current launch's files.
	a.operations.Lock()
	a.mu.Lock()
	root, binding, lastLive := a.runtimeRootLocked(), a.bindings.Session, a.lastLiveBinding
	a.mu.Unlock()
	running, err := a.launchGameRunning(ctx)
	a.mu.Lock()
	if a.guestSession != s || err != nil || (!running &&
		(a.runtimeRootLocked() != root || a.bindings.Session != binding || a.lastLiveBinding != lastLive)) {
		a.mu.Unlock()
		a.operations.Unlock()
		return
	}
	phase = s.view.Phase
	final = phase == "failed" || phase == "ended"
	if !running && a.gameLaunchAwaitingStartupLocked(root, time.Now()) {
		a.counters["Game launch temporary runtime exits deferred"]++
		a.mu.Unlock()
		a.operations.Unlock()
		return
	}
	if !running {
		a.observeConfirmedGameExitLocked(time.Now())
		phase = s.view.Phase
		final = phase == "failed" || phase == "ended"
	}
	switch {
	case running && phase == "launching":
		s.view.Phase, s.view.Message = "running", "Planet Crafter opened with the prepared session."
		if s.steam != nil && !s.steam.resumed {
			s.view.Message = "Verifying the loaded mods before joining the Steam host."
		}
		s.launchUntil = time.Time{}
	case running && final:
		s.launchUntil = time.Time{}
	}
	if final && s.workerDone && !s.revalidating && !s.cleaning && !s.inboxCapturing &&
		!time.Now().Before(s.cleanupAfter) && !time.Now().Before(s.launchUntil) {
		if !running {
			if s.view.RetryPending {
				s.view.RetryPending, s.view.Message = false, s.retryMessage
				s.retryTicket, s.retryMessage = "", ""
			}
			a.setSessionRuntimeRootLocked("")
			a.cleanupEndedGuestStagesLocked(s, s.stage, s.retainedStage)
			return
		}
		// An unlaunched candidate cannot be the active runtime. It can be
		// retired while the previous approved process remains at the menu.
		if s.stage.Root != "" && !s.stage.launched && s.stage.Root != a.runtimeRoot &&
			(s.retainedStage.Root == "" || s.retainedStage.Root == a.runtimeRoot) {
			a.cleanupEndedGuestStagesLocked(s, s.stage, sessionStage{})
			return
		}
	}
	if running || time.Now().Before(s.launchUntil) {
		a.mu.Unlock()
		a.operations.Unlock()
		return
	}
	if s.steam != nil && !final && (phase == "launching" || phase == "running") {
		s.view.Phase, s.view.Message = "ended", "Planet Crafter closed. The Steam invitation ended."
		s.view.Admission = ""
		s.view.ReadyUntil = 0
		s.cancel()
		a.mu.Unlock()
		a.operations.Unlock()
		a.sessionAudit("Steam game closed", "info", "The Steam invitation session ended when Planet Crafter closed.")
		return
	}
	if s.preparation != nil && !final && (phase == "launching" || phase == "running") {
		s.view.Phase, s.view.Message = "ended", "Planet Crafter closed. Ask the host for a fresh Steam invitation to join again."
		s.preparation.connect = ""
		s.view.ReadyUntil = 0
		s.cancel()
		a.mu.Unlock()
		a.operations.Unlock()
		a.sessionAudit("prepared game closed", "info", "Closed the prepared game and released its launch authorization.")
		return
	}
	if !final && (phase == "launching" || phase == "running") && !s.revalidating {
		s.revalidating = true
		s.view.Phase, s.view.Message = "syncing", "Rechecking the prepared session for restart…"
		validate := s.validate
		a.setSessionRuntimeRootLocked("")
		a.mu.Unlock()
		a.operations.Unlock()
		a.recheckGuestSession(s, validate)
		return
	}
	a.mu.Unlock()
	a.operations.Unlock()
}

// Caller holds a.mu and has verified game exit.
func (a *App) observeConfirmedGameExitLocked(now time.Time) {
	if a.gameLaunchAwaitingStartupLocked(a.runtimeRootLocked(), now) {
		a.counters["Game launch binding retirement deferred"]++
		return
	}
	a.endAssistantGameLocked()
	if a.liveRepairs.root != "" || a.liveRepairs.binding != "" {
		a.invalidateLiveRepairScopeLocked()
	}
	a.retireBindingLocked(a.lastLiveBinding)
	a.retireBindingLocked(a.bindings.Session)
	a.lastLiveBinding = ""
	a.clearSteamInvitePresenceLocked()
	if s := a.guestSession; s != nil && s.steam != nil && s.view.Role == "guest" &&
		s.steam.resumed && steamInviteCurrentPhase(s.view.Phase) {
		a.retireSteamGuestRuntimeLocked(s, "Planet Crafter closed. The Steam invitation ended.", "Steam guest runtime closures", now)
	}
}

// Caller holds operations and mu. Keep ownership until filesystem cleanup
// is complete, while allowing bridge polls to retain any fresh native ticket.
func (a *App) cleanupEndedGuestStagesLocked(s *guestSession, stage, retained sessionStage) {
	s.cleaning = true
	a.mu.Unlock()
	a.operations.Unlock()
	failed := false
	for _, item := range []struct {
		stage    sessionStage
		retained bool
	}{{stage, false}, {retained, true}} {
		if item.stage.Root == "" {
			continue
		}
		if err := a.removeSessionStage(item.stage); err != nil {
			failed = true
			continue
		}
		a.mu.Lock()
		if item.retained {
			s.retainedStage = sessionStage{}
		} else {
			s.stage = sessionStage{}
		}
		a.mu.Unlock()
		a.sessionAudit("runtime cleaned", "info", "Removed a retired temporary session's plugin directory.")
	}
	a.mu.Lock()
	s.cleaning = false
	if failed {
		s.cleanupAfter = time.Now().Add(30 * time.Second)
	}
	a.mu.Unlock()
	if failed {
		a.sessionAudit("cleanup failed", "warn", "The private runtime could not be removed and will be checked again.")
	}
}

func (a *App) recheckGuestSession(s *guestSession, validate func(context.Context) error) {
	if validate != nil {
		if err := validate(s.ctx); err != nil {
			a.mu.Lock()
			s.revalidating = false
			if a.sessionScopeLocked(s) {
				s.view.Phase, s.view.Message = "failed", "The approved files changed. Create or join a new temporary session."
				s.cancel()
			}
			a.mu.Unlock()
			a.sessionAudit("restart verification failed", "warn", "Temporary session files did not pass restart verification.")
			return
		}
	}
	generation, err := newFriendID()
	a.mu.Lock()
	s.revalidating = false
	ready := err == nil && a.sessionScopeLocked(s) && s.view.ReadyUntil > time.Now().Unix()
	if ready {
		s.view.Phase, s.view.Message = "ready", "Session files verified. Select Play to restart."
		s.view.Generation = generation
	} else if a.sessionScopeLocked(s) {
		s.view.Phase, s.view.Message = "ended", "The temporary session is no longer available."
		s.cancel()
	}
	a.mu.Unlock()
	if ready {
		a.sessionAudit("restart verified", "info", "Verified the prepared temporary session for restart.")
	}
}
