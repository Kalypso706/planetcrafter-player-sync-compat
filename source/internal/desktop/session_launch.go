package desktop

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"time"
)

// sessionLaunch is prepared before a peer advertises readiness. Paths are
// entirely local and never come from a launch request or receipt.
type sessionLaunch struct {
	command                     modpackLaunchCommand
	configuredRoot, runtimeRoot string
}

func (a *App) prepareSessionLaunch(configuredRoot, manager, runtimeRoot, owner string) (sessionLaunch, error) {
	if err := a.checkProvisionLaunch(configuredRoot, manager); err != nil {
		return sessionLaunch{}, err
	}
	host := configuredRoot == runtimeRoot
	inspectionManager := manager
	if !host {
		inspectionManager, owner = "manual", ""
	}
	inspection := a.launchInspect(runtimeRoot, inspectionManager, owner)
	if !compatibleLaunchBridge(inspection) {
		_, reason := launchRepair(inspection)
		return sessionLaunch{}, errors.New(reason)
	}
	command, err := a.launchCommand(configuredRoot, manager)
	if err != nil {
		return sessionLaunch{}, err
	}
	if !host {
		command, err = redirectSessionLaunch(command, runtimeRoot, runtime.GOOS)
		if err != nil {
			return sessionLaunch{}, err
		}
	}
	return sessionLaunch{command, configuredRoot, runtimeRoot}, nil
}

func redirectSessionLaunch(command modpackLaunchCommand, root, platform string) (modpackLaunchCommand, error) {
	if !supportedSteamLaunchPlatform(platform) {
		return modpackLaunchCommand{}, errors.New("Temporary Steam launch requires Windows or Linux with Proton.")
	}
	if !filepath.IsAbs(root) || !safeSteamLaunchArgument(root) {
		return modpackLaunchCommand{}, errors.New("The temporary BepInEx preloader could not be verified.")
	}
	if err := verifySteamPreloader(root); err != nil {
		return modpackLaunchCommand{}, fmt.Errorf("Temporary session: %w", err)
	}
	// Preserve verified Steam launcher and Doorstop compatibility. Construct new
	// arguments so the manager profile cannot override the temporary preloader.
	assembly := filepath.Join(root, "core", "BepInEx.Preloader.dll")
	return makeModpackLaunchCommand(command.executable, "", assembly, platform), nil
}

func (a *App) launchPreparedSession(ctx context.Context, form modpackLaunchForm) (string, string) {
	a.operations.Lock()
	defer a.operations.Unlock()
	var baseline steamLaunchBaseline
	if !form.DryRun {
		a.mu.Lock()
		blocked := a.gameLaunchBlockedLocked(baseline, time.Now())
		a.mu.Unlock()
		if blocked != nil {
			return modpackDispatchError(a.gameLaunchDecision(blocked))
		}
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil {
		return "blocked", "Player Sync could not verify that Planet Crafter is closed."
	}
	if running {
		return "running", "Planet Crafter is already open."
	}
	if ctx.Err() != nil {
		return "blocked", "The launch request expired."
	}
	review, err := a.reviewSessionLaunch(ctx, form)
	if err != nil {
		return "blocked", err.Error()
	}
	if form.DryRun {
		return "ready", "The temporary session is ready. Select Play to start the game."
	}
	var startup startupModBaseline
	stage, prepared := review.stage, review.launch
	if stage.Root != "" && stage.Root == prepared.runtimeRoot {
		if err := a.recheckSessionReportingBeforeLaunch(ctx, stage, prepared.configuredRoot); err != nil {
			a.sessionAudit("reporting launch verification failed", "warn", "Player Sync could not verify the temporary profile’s reporting permissions before launch.")
			return "blocked", "Player Sync could not verify the temporary profile’s reporting permissions. Review the invitation again."
		}
		a.mu.Lock()
		scope := a.startupModScopeLocked()
		scope.root = stage.Root
		a.mu.Unlock()
		if a.allowGameSend != nil && a.allowGameSend(scope.server) {
			startup = takeStartupModBaseline(ctx, scope, time.Now())
		}
		if err := a.markSessionRecoveryLaunch(ctx, stage); err != nil {
			a.sessionAudit("recovery launch marker failed", "warn", "Player Sync could not record the temporary launch for safe crash recovery.")
			return "blocked", "Player Sync could not record the temporary launch for safe crash recovery."
		}
	}
	err = a.dispatchGameLaunch(ctx, prepared.command, baseline, func(now time.Time) error {
		if !a.reviewedSessionLaunchCurrentLocked(review, form, now) {
			return errSessionLaunchReview
		}
		a.commitSessionLaunchLocked(review, now)
		if !startup.at.IsZero() && startup.scope == a.startupModScopeLocked() {
			a.cancelStartupModLocked()
			a.startupMod.running = false
			a.startupMod.baseline = startup
		}
		return nil
	}, func(err error) {
		if err != nil {
			a.sessionLaunchResult(form.Generation, false)
			a.flag("Temporary session launcher exit failure", "warn", "Steam returned an error while starting the temporary session.")
		}
	})
	if err != nil {
		switch {
		case errors.Is(err, errGameLaunchDispatch):
			a.sessionLaunchResult(form.Generation, false)
			return "manager", "Steam could not be started for this temporary session."
		case errors.Is(err, errSessionLaunchReview):
			a.sessionAudit("launch authority expired", "warn", "The temporary session authorization ended before dispatch.")
		}
		return modpackDispatchError(err)
	}
	a.play.mu.Lock()
	a.play.attempt = nil
	a.play.mu.Unlock()
	a.sessionLaunchResult(form.Generation, true)
	return "requested", "Steam received the temporary session launch request. Waiting for the game and Player Sync bridge."
}

// Caller holds a.mu. Runtime reads follow the launched session until the
// coordinator confirms that the game closed. Manager operations use config.Root.
func (a *App) runtimeRootLocked() string {
	if a.runtimeRoot != "" {
		return a.runtimeRoot
	}
	return a.config.Root
}
