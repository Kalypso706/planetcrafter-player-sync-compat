package desktop

import (
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/preflight"
)

type nativeGuestRelease struct {
	Assembly   string
	Generation string
	Err        error
}

// The Steam helper is waiting to start the game. It owns that start; this
// worker supplies the prepared profile and reports actual admission later.
func (a *App) startNativeGuest(connect, link string) (<-chan nativeGuestRelease, context.CancelFunc, error) {
	link = strings.TrimSpace(link)
	if !validSteamInviteConnect(connect) || link == "" || len(link) > 4096 {
		return nil, nil, errors.New("The Steam invitation did not include a valid Player Sync preparation.")
	}
	generation, err := newFriendID()
	if err != nil {
		return nil, nil, errors.New("Could not identify the Steam preparation.")
	}
	a.mu.Lock()
	root := a.config.Root
	manager := selectedManager(a.config, root)
	if root == "" || manager == "unknown" || a.sessionParent == nil || a.sessionParent.Err() != nil {
		a.mu.Unlock()
		return nil, nil, errors.New("Select your Planet Crafter installation in Player Sync before joining.")
	}

	now := time.Now()
	job := &preflightJob{root: root, manager: manager, targetKey: syncDigest([]byte(connect))}
	if !preflightFinished(a.preparation) || a.gameOpen || a.gameLaunch != nil ||
		a.hostLaunchActiveLocked() || a.sessionOwnsLaunchLocked() || a.preparationSteamLaunchConflictsLocked(job, now) {
		a.mu.Unlock()
		return nil, nil, errors.New("Finish the current launch or close Planet Crafter before accepting another Steam invitation.")
	}
	if err := a.steamSuggestionDeploymentBlockedLocked("Steam guest preparation", now); err != nil {
		a.mu.Unlock()
		return nil, nil, err
	}
	job.ctx, job.cancel = context.WithCancel(a.sessionParent)
	job.client = a.preparationClient
	if job.client == nil {
		job.client = preflight.NewClient(defaultService)
	}
	job.link = link
	job.started, job.phaseAt, job.expires = now, now, now.Add(20*time.Minute)
	job.view = preflightView{OK: true, Role: "guest", Generation: generation,
		AutoJoin: true, Expires: job.expires.Unix(), TimingMS: make(map[string]int64)}
	job.nativeRelease = make(chan nativeGuestRelease, 1)
	a.preparation = job
	a.preflightPhaseLocked(job, "reviewing", "Opening the host’s Steam invitation.")
	a.mu.Unlock()

	go func() {
		a.reviewPreflightGuest(job, link)
		a.mu.Lock()
		a.finishNativeGuestReleaseLocked(job, nativeGuestRelease{Err: errors.New("Steam preparation ended before the game could start.")})
		a.mu.Unlock()
	}()
	cancel := func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.preparation == job && !preflightFinished(job) {
			a.endPreflightLocked(job, "canceled", "The Steam launch was canceled.")
		}
	}
	return job.nativeRelease, cancel, nil
}

// Caller holds App.mu. The original invitation may appear in Steam's launch
// log while its own helper waits. A different pending invitation may not use
// this preparation.
func (a *App) preparationSteamLaunchConflictsLocked(job *preflightJob, now time.Time) bool {
	if job == nil {
		return a.pendingSteamLaunchLocked(now)
	}
	target := a.currentSteamInviteLaunchLocked(now).target
	return target != "" && target != job.targetKey
}

func (a *App) nativeGuestPreparingLocked() bool {
	job := a.preparation
	return job != nil && job.nativeRelease != nil && a.preflightCurrentLocked(job)
}

// The result channel is buffered and has one producer at a time under App.mu.
func (a *App) finishNativeGuestReleaseLocked(job *preflightJob, release nativeGuestRelease) {
	if job.nativeRelease == nil || job.nativeSent {
		return
	}
	job.nativeSent = true
	job.nativeRelease <- release
	close(job.nativeRelease)
}

func (a *App) releaseNativeGuest(ctx context.Context, s *guestSession, job *preflightJob) error {
	if !a.launchMu.TryLock() {
		return errGameLaunchPending
	}
	defer a.launchMu.Unlock()
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	stage := s.stage
	a.mu.Unlock()

	if !supportedSteamLaunchPlatform(runtime.GOOS) || runtime.GOARCH != "amd64" ||
		stage.Root == "" || !filepath.IsAbs(stage.Root) || !safeSteamLaunchArgument(stage.Root) ||
		verifySteamPreloader(stage.Root) != nil {
		return errors.New("Could not prepare the guest’s BepInEx loader.")
	}
	assembly := steamDoorstopAssembly(filepath.Join(stage.Root, "core", "BepInEx.Preloader.dll"), runtime.GOOS)
	if err := a.verifySavedManager(s.root, s.manager); err != nil {
		return err
	}
	if err := a.checkProvisionLaunch(s.root, s.manager); err != nil {
		return err
	}
	policy, err := readSessionSharingPolicy(ctx, s.root)
	if err != nil || policy.share != s.shareManifest {
		return errors.New("Your saved inventory sharing setting changed before launch. Accept a fresh Steam invitation.")
	}
	if err := a.verifySessionStage(ctx, stage); err != nil {
		return errors.New("The prepared host files changed before Steam could start them.")
	}
	if err := a.recheckSessionReportingBeforeLaunch(ctx, stage, s.root); err != nil {
		return errors.New("Could not verify the temporary profile’s reporting permissions.")
	}
	if err := a.markSessionRecoveryLaunch(ctx, stage); err != nil {
		return errors.New("Could not record the temporary profile for crash recovery.")
	}
	var startup startupModBaseline
	a.mu.Lock()
	scope := a.startupModScopeLocked()
	scope.root = stage.Root
	a.mu.Unlock()
	if a.allowGameSend != nil && a.allowGameSend(scope.server) {
		startup = takeStartupModBaseline(ctx, scope, time.Now())
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil {
		return errGameLaunchProcess
	}
	if running {
		return errGameLaunchOpen
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if ctx.Err() != nil || !a.preflightCurrentLocked(job) || !a.sessionScopeLocked(s) ||
		job.view.Phase != "launching" || s.view.Phase != "preparing" || job.nativeSent {
		return errGuestSessionChanged
	}
	if a.gameOpen || a.gameLaunch != nil || a.hostLaunchActiveLocked() || a.preparationSteamLaunchConflictsLocked(job, now) {
		return errGameLaunchPending
	}
	if err := a.steamSuggestionDeploymentBlockedLocked("Steam guest preparation", now); err != nil {
		return err
	}
	priorBinding := a.bindings.Session
	s.launch = sessionLaunch{configuredRoot: s.root, runtimeRoot: stage.Root}
	a.managerFollow.solo = nil
	a.commitSessionLaunchLocked(reviewedSessionLaunch{session: s, launch: s.launch}, now)
	a.gameLaunch = &gameLaunchReservation{
		dispatched: now, expires: now.Add(nativeStartupTimeout), runtimeRoot: stage.Root, priorBinding: priorBinding,
	}
	if !startup.at.IsZero() && startup.scope == a.startupModScopeLocked() {
		a.cancelStartupModLocked()
		a.startupMod.running = false
		a.startupMod.baseline = startup
	}
	a.lastLaunch = now
	a.finishNativeGuestReleaseLocked(job, nativeGuestRelease{Assembly: assembly, Generation: s.view.Generation})
	return nil
}
