package desktop

import (
	"context"
	"errors"
	"time"
)

// A live host link binds the staged profile and join target to the same
// launch. A preparation without a target stops at the menu.
type guestPreparationRuntime struct {
	manifest     string
	connect      string
	joinOffered  bool
	expected     map[string]bool
	ownerDone    <-chan struct{}
	game         string
	self         string
	menuVerified bool
}

// Run from the preparation worker. The supplied bytes are keyed by SHA-256
// and include all required files. The ordinary session stage verifies them
// again and retains the immutable bytes in the bounded session cache.
func (a *App) launchPreparationGuest(ctx context.Context, root, manager string, manifest sessionManifest, files map[string][]byte, share bool, connect ...string) error {
	if len(connect) > 1 {
		return errors.New("The host’s join code is invalid.")
	}
	var target string
	if len(connect) == 1 {
		target = connect[0]
	}
	return a.prepareGuestForPlay(ctx, root, manager, manifest, files, share, target, nil)
}

func (a *App) prepareGuestForPlay(ctx context.Context, root, manager string, manifest sessionManifest, files map[string][]byte, share bool, target string, native *preflightJob) (err error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	if target != "" && !validSteamInviteConnect(target) {
		return errors.New("The host’s join code is invalid.")
	}
	digest, err := sessionManifestDigest(manifest)
	if err != nil {
		return err
	}
	s, err := a.reservePreparationGuest(root, manager, digest, target, share, ctx.Done(), native)
	if err != nil {
		return err
	}
	defer func() {
		if err == nil {
			return
		}
		a.mu.Lock()
		if a.guestSession == s && s.view.Phase != "ended" {
			s.view.Phase, s.view.Message = "failed", "The prepared game could not be verified. Close it before preparing another session."
			s.view.ReadyUntil = 0
			s.cancel()
		}
		s.preparation.connect = ""
		s.workerDone = true
		a.mu.Unlock()
		a.sessionAudit("preparation game verification failed", "warn", "Could not launch or verify the prepared guest game.")
	}()

	owner := ctx
	ctx, cancel := context.WithCancel(owner)
	defer cancel()
	stop := context.AfterFunc(s.ctx, cancel)
	defer stop()
	if err = a.verifySessionInstallation(s, true); err != nil {
		return err
	}
	stage, err := a.prepareSessionStageWithUI(ctx, root, manager, manifest, nil, files, nil, true)
	if err != nil {
		return err
	}
	a.mu.Lock()
	s.stage = stage
	a.mu.Unlock()
	proof, err := a.proveStagedRuntime(ctx, stage)
	if err != nil {
		return err
	}
	a.auditRuntimeInventory("The prepared guest deployment", proof)
	a.mu.Lock()
	s.preparation.expected = proof.expected
	a.mu.Unlock()
	if err = a.applyGuestSharing(stage, share); err != nil {
		return err
	}
	if native != nil {
		if err = a.releaseNativeGuest(ctx, s, native); err != nil {
			return err
		}
		a.sessionAudit("native guest launch released", "info", "Steam can now start Planet Crafter with the prepared host profile.")
	} else {
		command, err := a.prepGuestSessionLaunch(s, stage.Root)
		if err != nil {
			return err
		}
		if target != "" {
			// Only the local preparation ID is visible in Steam’s command line.
			command.command.args = append(command.command.args, "+connect", "playersync-"+s.view.Generation)
		}
		if err = a.dispatchPreparationGuest(ctx, s, command); err != nil {
			return err
		}
		a.sessionAudit("preparation launch dispatched", "info", "Steam received the verified preparation profile. Waiting for the game menu and loaded mods.")
	}
	if err = a.waitPreparedMenu(ctx, s); err != nil || target == "" {
		return err
	}
	// The native ticket adopts the same preparation in a new session and
	// cancels the menu session. The original caller owns the rest of the join.
	return a.waitPreparedGuestAdmission(owner, s.preparation, syncDigest([]byte(target)))
}

func (a *App) reservePreparationGuest(root, manager, digest, connect string, share bool, ownerDone <-chan struct{}, native *preflightJob) (*guestSession, error) {
	generation, err := newFriendID()
	if err != nil {
		return nil, err
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessionParent == nil || a.sessionParent.Err() != nil ||
		root == "" || root != a.config.Root || manager == "unknown" || manager != selectedManager(a.config, root) {
		return nil, errGuestSessionChanged
	}
	if native != nil && !a.preflightCurrentLocked(native) {
		return nil, errGuestSessionChanged
	}
	if a.gameOpen || a.hostLaunchActiveLocked() || a.preparationSteamLaunchConflictsLocked(native, time.Now()) ||
		a.sessionOwnsLaunchLocked() || (a.guestSession != nil &&
		(!a.guestSession.workerDone || a.guestSession.stage.Root != "" || a.guestSession.retainedStage.Root != "")) {
		return nil, errors.New("Close Planet Crafter and finish the current session before preparing this guest")
	}
	ctx, cancel := context.WithTimeout(a.sessionParent, sessionLifetime)
	s := &guestSession{
		root: root, manager: manager, owner: a.config.F7Owners[root][bridgeID],
		ctx: ctx, cancel: cancel, shareManifest: share,
		preparation: &guestPreparationRuntime{manifest: digest, connect: connect, ownerDone: ownerDone},
		view: guestSessionView{OK: true, Role: "guest", Phase: "preparing", Generation: generation,
			Message: "Staging the verified preparation profile."},
	}
	a.replaceGuestSessionLocked(s)
	return s, nil
}

func (a *App) dispatchPreparationGuest(ctx context.Context, s *guestSession, command sessionLaunch) error {
	if !a.launchMu.TryLock() {
		return errors.New("Another Steam launch is already in progress")
	}
	defer a.launchMu.Unlock()
	now := time.Now()
	if !a.lastLaunch.IsZero() && now.Sub(a.lastLaunch) < modpackLaunchCooldown {
		return errors.New("Steam recently received another launch")
	}
	if a.deferForSteamLaunch() {
		return errors.New(steamLaunchInProgress)
	}
	a.mu.Lock()
	if ctx.Err() != nil || !a.sessionScopeLocked(s) || s.view.Phase != "preparing" {
		a.mu.Unlock()
		return errGuestSessionChanged
	}
	s.launch = command
	s.view.Phase, s.view.ReadyUntil = "ready", now.Add(guestSessionLaunchWait).Unix()
	generation := s.view.Generation
	a.mu.Unlock()
	status, message := a.launchPreparedSession(ctx, modpackLaunchForm{Root: s.root, Generation: generation})
	if status != "requested" {
		return errors.New(message)
	}
	return nil
}

func (a *App) waitPreparedMenu(ctx context.Context, s *guestSession) error {
	wait, cancel := context.WithTimeout(ctx, guestSessionLaunchWait)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		a.mu.Lock()
		active := a.sessionScopeLocked(s) && (s.view.Phase == "launching" || s.view.Phase == "running")
		p := a.steamInvitePresence
		now := time.Now()
		ready := active && wait.Err() == nil && s.preparation.menuVerified &&
			s.preparation.game != "" && p.session == s.preparation.game &&
			p.root == s.stage.Root && p.context.Phase == "menu" && now.Sub(p.polled) < steamInvitePollMaxAge
		if ready {
			s.view.Phase, s.view.Message = "running", "Game ready. Accept a fresh Steam invitation from the host."
			if s.preparation.connect != "" {
				s.view.Message = "Game ready. Joining the host’s world."
			}
			s.launchUntil = time.Time{}
			s.view.ReadyUntil = 0
			s.workerDone = true
		}
		a.mu.Unlock()
		if ready {
			a.sessionAudit("preparation game verified", "info", "The prepared game reported its menu, exact loaded inventory and approved sharing setting.")
			return nil
		}
		if !active {
			return errGuestSessionChanged
		}
		select {
		case <-wait.Done():
			return errors.New("The prepared game did not report its menu and matching loaded mods in time")
		case <-tick.C:
		}
	}
}

func (a *App) waitPreparedGuestAdmission(ctx context.Context, preparation *guestPreparationRuntime, target string) error {
	wait, cancel := context.WithTimeout(ctx, guestSessionLaunchWait)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		a.mu.Lock()
		s := a.guestSession
		active := s != nil && s.preparation == preparation && a.sessionScopeLocked(s) &&
			(s.steam == nil || s.steam.target == target)
		admitted := active && a.currentSteamGuestAdmissionLocked(s, time.Now())
		a.mu.Unlock()
		if admitted {
			return nil
		}
		if !active {
			return errors.New("The prepared guest invitation ended before joining the host.")
		}
		select {
		case <-wait.Done():
			return errors.New("Planet Crafter did not enter the host’s world in time.")
		case <-tick.C:
		}
	}
}

// Caller holds a.mu after validating the bridge binding and scope. Remember
// one process only after its menu reports every reviewed loaded hash.
func (a *App) observePreparationMenuLocked(s *guestSession, f steamInviteBridgeForm) {
	p := s.preparation
	if p == nil || s.steam != nil {
		return
	}
	wasVerified := p.menuVerified
	p.menuVerified = false
	if !a.sessionScopeLocked(s) ||
		s.stage.Root == "" || s.stage.Root != a.runtimeRoot || !s.stage.launched ||
		(s.view.Phase != "launching" && s.view.Phase != "running") ||
		(p.game != "" && (p.game != f.Session || p.self != f.Self)) ||
		f.Context.Phase != "menu" || f.Context.Share != s.shareManifest ||
		!steamInviteMatches(f.Loaded, p.expected) {
		return
	}
	p.game, p.self = f.Session, f.Self
	p.menuVerified = true
	if !wasVerified {
		a.counters["Prepared guest menu matches"]++
	}
}

// The prepared profile is already running. Supply the join code to its
// matching bridge after the first menu report. Repeat until the bridge
// reports the staged ticket so a missed local response cannot lose the join.
func (a *App) offerPreparedConnectLocked(s *guestSession, f steamInviteBridgeForm, view *steamInviteBridgeView, now time.Time) {
	p := s.preparation
	if p == nil || p.connect == "" || s.steam != nil || !s.workerDone ||
		!p.menuVerified || p.game != f.Session || p.self != f.Self ||
		s.view.Phase != "running" || !a.sessionScopeLocked(s) {
		return
	}
	if f.Pending != nil {
		if p.joinOffered {
			if f.Pending.Connect == p.connect {
				a.counters["Prepared guest direct join acknowledged"]++
			} else {
				a.counters["Prepared guest direct join superseded"]++
			}
			p.connect = ""
		}
		return
	}
	if f.PreparedJoin != s.view.Generation {
		if f.PreparedJoin != "" {
			a.counters["Prepared guest direct join marker rejected"]++
		}
		return
	}
	if !p.joinOffered {
		p.joinOffered = true
		a.record(event{now.UTC(), "info", "Player Sync", "Sent the host’s join code to the prepared game."})
	}
	a.counters["Prepared guest direct join offers"]++
	view.PreparedJoin, view.PreparedConnect = f.PreparedJoin, p.connect
}

func (a *App) cancelPreparationGuest(root, manifestDigest string, ownerDone <-chan struct{}) {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.guestSession
	if s == nil || s.steam != nil || s.preparation == nil || s.root != root ||
		s.preparation.manifest != manifestDigest || s.preparation.ownerDone != ownerDone || !a.sessionScopeLocked(s) {
		return
	}
	s.view.Phase, s.view.Message = "ended", "Guest preparation ended. Close Planet Crafter to release the temporary files."
	s.preparation.connect = ""
	s.view.ReadyUntil = 0
	s.cancel()
	a.counters["Prepared guest launch cancellations"]++
}

// The native ticket has already passed Steam identity checks. Reuse also
// requires this process, the reviewed install, and every staged file to match.
func (a *App) verifyPreparedGuestReuse(ctx context.Context, s *guestSession, manifest string, requireMenu bool) (sessionStage, error) {
	a.mu.Lock()
	p := s.preparation
	presence := a.steamInvitePresence
	stage := s.stage
	menu := presence.context.Phase == "menu"
	active := p != nil && s.steam != nil && a.sessionScopeLocked(s) &&
		manifest == p.manifest && stage.launched && stage.Root != "" && a.runtimeRoot == stage.Root &&
		a.gameOpen && !a.bindings.Stale && presence.root == stage.Root &&
		presence.session == a.bindings.Session && presence.session == p.game &&
		presence.session == s.steam.game && presence.self == p.self &&
		presence.context.Share == s.shareManifest &&
		(!s.steam.requiresShare || s.shareManifest) &&
		!presence.polled.IsZero() && time.Since(presence.polled) < steamInvitePollMaxAge
	a.mu.Unlock()
	if !active || (requireMenu && !menu) || !a.steamLoadedMatches(s, p.expected) {
		return sessionStage{}, errors.New("The prepared guest no longer matches the accepted Steam invitation")
	}
	if err := a.verifySessionStage(ctx, stage); err != nil {
		return sessionStage{}, err
	}
	return stage, nil
}
