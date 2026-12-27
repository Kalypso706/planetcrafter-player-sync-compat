package desktop

import (
	"context"
	"errors"
	"time"
)

const gameLaunchConfirmWindow = 2 * time.Second

var (
	errGameLaunchPending  = errors.New("Steam already received a launch request. Wait for Planet Crafter to open.")
	errGameLaunchOpen     = errors.New("Planet Crafter is already open.")
	errGameLaunchProcess  = errors.New("Player Sync could not verify that Planet Crafter is closed.")
	errGameLaunchSteam    = errors.New(steamLaunchInProgress)
	errGameLaunchLog      = errors.New("Player Sync could not verify the recent Steam launch activity. Check Steam and try again.")
	errGameLaunchDispatch = errors.New("Steam could not be started.")
)

// App.mu protects the reservation. launchMu serializes every local dispatch.
// Steam's helper may exit before the game appears, so it cannot release this.
type gameLaunchReservation struct {
	dispatched, expires, firstRunning time.Time
	runtimeRoot, priorBinding         string
}

func (a *App) gameLaunchAwaitingStartupLocked(root string, now time.Time) bool {
	p := a.gameLaunch
	return p != nil && p.runtimeRoot == root && now.Before(p.expires)
}

func (a *App) observeGameLaunchLocked(running bool, processErr error, now time.Time) {
	p := a.gameLaunch
	if p == nil || now.Before(p.dispatched) {
		return
	}
	if !now.Before(p.expires) {
		a.gameLaunch = nil
		a.counters["Game launch startup unconfirmed"]++
		a.record(event{now.UTC(), "warn", "Player Sync", "Steam did not confirm game startup before Player Sync’s launch check expired."})
		return
	}
	if !running || processErr != nil {
		p.firstRunning = time.Time{}
		return
	}
	if p.firstRunning.IsZero() {
		p.firstRunning = now
		return
	}
	if now.Sub(p.firstRunning) >= gameLaunchConfirmWindow {
		a.gameLaunch = nil
		a.counters["Game launch startup observed"]++
	}
}

// Caller holds App.mu and has verified the active bridge and game process.
// A fresh binding proves the original startup even before a second native
// process observation, so an immediately accepted invite can proceed.
func (a *App) observeGameLaunchBridgeLocked(session string, now time.Time) {
	p := a.gameLaunch
	b := a.bindings
	if p == nil || now.Before(p.dispatched) || !now.Before(p.expires) ||
		!a.gameOpen || a.runtimeRootLocked() != p.runtimeRoot ||
		session == "" || session == p.priorBinding || b.Session != session || b.Stale ||
		b.Status != "ready" || b.Generated < p.dispatched.Unix() {
		return
	}
	a.gameLaunch = nil
	a.counters["Game launch startup observed"]++
	a.counters["Game launch startup confirmed by bridge"]++
}

// Caller holds App.mu. Active in-process and Steam-log observations are both
// checked even when a temporary session has exclusive desktop ownership.
func (a *App) gameLaunchBlockedLocked(baseline steamLaunchBaseline, now time.Time) error {
	if a.vortexUpgrade.view.Phase == "pending" {
		return errors.New("Wait for Vortex to finish updating Player Sync before launching the game.")
	}
	if u := a.desktopUpdater; u != nil {
		u.mu.Lock()
		restarting := u.restartingLocked(now)
		u.mu.Unlock()
		if restarting {
			return errors.New("Wait for the Player Sync desktop restart before launching the game.")
		}
	}
	if p := a.gameLaunch; p != nil && !now.Before(p.expires) {
		a.observeGameLaunchLocked(false, nil, now)
	}
	if a.gameLaunch != nil || a.nativeGuestPreparingLocked() {
		return errGameLaunchPending
	}
	if a.steamRestartCompetingLaunchLocked(baseline, now) {
		return errGameLaunchSteam
	}
	if baseline.target != "" && !baseline.receivedAt.IsZero() {
		return a.steamSuggestionDeploymentBlockedLocked("Steam guest relaunches", now)
	}
	return a.suggestionWorkflowBlockedLocked("Game launches", now)
}

func (a *App) gameLaunchDecision(err error) error {
	if err == nil {
		return nil
	}
	switch {
	case errors.Is(err, errSuggestionsPending), errors.Is(err, errSuggestionsChecking), errors.Is(err, errSuggestionDeployment):
		// The gate records deferral at the decision point.
	case errors.Is(err, errGameLaunchPending):
		a.flag("Game launch pending requests deferred", "info", err.Error())
	case errors.Is(err, errGameLaunchOpen):
		a.flag("Game launch active process deferred", "info", err.Error())
	case errors.Is(err, errGameLaunchSteam):
		a.flag("Game launch Steam requests deferred", "info", err.Error())
	case errors.Is(err, errGameLaunchProcess):
		a.flag("Game launch process check errors", "warn", err.Error())
	case errors.Is(err, errGameLaunchLog):
		a.flag("Game launch Steam log checks unresolved", "warn", err.Error())
	case errors.Is(err, errVortexUpgradeReview):
		a.flag("Game launch Vortex updates require review", "warn", err.Error())
	default:
		a.flag("Game launch authorization changed", "info", "The local launch review ended before dispatch.")
	}
	return err
}

// Caller holds launchMu and operations. The optional commit runs under App.mu
// after the final process and Steam checks. It may validate and publish an
// in-memory runtime owner without doing I/O. Steam itself is external and can
// still start a process after the checks.
func (a *App) dispatchGameLaunch(ctx context.Context, command modpackLaunchCommand, baseline steamLaunchBaseline, commit func(time.Time) error, exited func(error)) error {
	return a.dispatchGameLaunchWithReview(ctx, command, baseline, nil, commit, exited)
}

// recheck can inspect a manager's external selection at the launch boundary
// without doing filesystem or process reads under App.mu.
func (a *App) dispatchGameLaunchWithReview(ctx context.Context, command modpackLaunchCommand, baseline steamLaunchBaseline,
	recheck func() error, commit func(time.Time) error, exited func(error)) error {
	a.mu.Lock()
	a.counters["Game launch final checks"]++
	err := a.gameLaunchBlockedLocked(baseline, time.Now())
	a.mu.Unlock()
	if err != nil {
		return a.gameLaunchDecision(err)
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil {
		return a.gameLaunchDecision(errGameLaunchProcess)
	}
	if running {
		return a.gameLaunchDecision(errGameLaunchOpen)
	}
	processChecked := time.Now()
	competing, err := a.peekSteamRestartCompetition(ctx, command, baseline)
	if err != nil {
		return a.gameLaunchDecision(errGameLaunchLog)
	}
	if competing {
		return a.gameLaunchDecision(errGameLaunchSteam)
	}
	// Steam can publish Play while the process list is being read. The log
	// comes after that check, and a slow log read warrants a fresh sample.
	if time.Since(processChecked) >= steamLaunchHintScan {
		a.flag("Game launch process rechecks", "info", "Player Sync repeated its process check after a slow Steam log read.")
		running, err = a.launchGameRunning(ctx)
		if err != nil {
			return a.gameLaunchDecision(errGameLaunchProcess)
		}
		if running {
			return a.gameLaunchDecision(errGameLaunchOpen)
		}
	}
	if err := durableVortexUpgradeLaunchGuard(); err != nil {
		return a.gameLaunchDecision(err)
	}
	if recheck != nil {
		if err := recheck(); err != nil {
			return a.gameLaunchDecision(err)
		}
	}
	a.mu.Lock()
	now := time.Now()
	priorBinding := a.bindings.Session
	err = ctx.Err()
	if err == nil {
		err = a.gameLaunchBlockedLocked(baseline, now)
	}
	if err == nil {
		a.managerFollow.solo = nil
	}
	if err == nil && commit != nil {
		err = commit(now)
	}
	if err != nil {
		a.mu.Unlock()
		return a.gameLaunchDecision(err)
	}
	p := &gameLaunchReservation{
		dispatched: now, expires: now.Add(nativeStartupTimeout),
		runtimeRoot: a.runtimeRootLocked(), priorBinding: priorBinding,
	}
	a.gameLaunch = p
	a.mu.Unlock()
	if err := a.startLaunch(command, func(err error) {
		if err != nil {
			a.flag("Game launch helper errors", "warn", "The Steam launcher returned an error. Player Sync is still checking for the game.")
		}
		if exited != nil {
			exited(err)
		}
	}); err != nil {
		a.mu.Lock()
		if a.gameLaunch == p {
			a.gameLaunch = nil
			a.managerFollow.solo = nil
		}
		a.mu.Unlock()
		a.flag("Game launch dispatch errors", "warn", errGameLaunchDispatch.Error())
		return errGameLaunchDispatch
	}
	a.lastLaunch = now
	a.flag("Game launch dispatch accepted", "info", "Player Sync sent one launch request to Steam.")
	return nil
}
