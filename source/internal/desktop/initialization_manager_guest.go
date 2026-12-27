package desktop

import (
	"context"
	"errors"
	"runtime"
	"time"
)

var errManagerGuestRunningSelection = errors.New("The running game could belong to another manager profile. Close Planet Crafter, then accept a fresh Steam invitation.")

func (a *App) prepareRunningManagerGuest(job *initializationJob, selected managerSelection) error {
	ctx := job.ctx
	a.flag("Manager Join reviews started", "info", "Checking the selected manager profile before joining through Steam.")
	a.operations.Lock()
	err := a.reviewInitialManagerGuestRoute(ctx)
	a.operations.Unlock()
	if err != nil {
		return err
	}
	target, err := a.reviewManagerTarget(ctx, selected.Root, selected.Manager, selected.Selection, false)
	if err != nil {
		if managerLaunchRepair(err) != "" {
			return &initializationRecovery{error: err, action: recoveryReviewDeployment}
		}
		return err
	}
	if err := a.checkProvisionLaunch(selected.Root, selected.Manager); err != nil {
		return err
	}
	files := make([]sessionFile, 0, len(target.profile.Items))
	for _, pin := range target.profile.Items {
		files = append(files, sessionFile{Path: sessionHostDir + pin.ID + ".dll", SHA256: pin.SHA256})
	}
	proof, err := proveDeployedRuntime(ctx, selected.Root, selected.Manager, target.files, files)
	if err != nil {
		return errors.New("The selected manager profile has an unexpected or unreadable deployed plugin. Check its deployment before joining.")
	}
	a.auditRuntimeInventory("The reviewed manager Join deployment", proof)
	if err := a.armRunningManagerGuest(job, target, proof); err != nil {
		return err
	}
	return a.waitInitialManagerGuestMenu(job, target)
}

// Caller holds operations. A managed Join can only read the currently
// authorized Steam Play route. The explicit route controls authorize writes.
func (a *App) reviewInitialManagerGuestRoute(ctx context.Context) error {
	return initialManagerGuestRouteError(a.planSteamRoute(ctx, nativeSteamRoots(), runtime.GOOS).steamRouteView)
}

func initialManagerGuestRouteError(view steamRouteView) error {
	if err := initialGuestSteamRouteRecovery(view); err != nil {
		return err
	}
	if view.CanEnable {
		return &initializationRecovery{
			error:  errors.New("Enable Steam Play for the selected profile before joining."),
			action: recoveryEnableSteamRoute,
		}
	}
	if view.State == "ready" || view.State == "enabled" {
		return nil
	}
	if view.Message == "" {
		view.Message = "Player Sync could not verify Steam Play for the selected profile. Check the Steam route before joining."
	}
	return &initializationRecovery{error: errors.New(view.Message), action: recoveryReviewSteamRoute}
}

func (a *App) armRunningManagerGuest(job *initializationJob, target *managerHostTarget, proof runtimeInventory) error {
	if !a.launchMu.TryLock() {
		return errors.New("Another launch is already in progress.")
	}
	defer a.launchMu.Unlock()
	a.operations.Lock()
	defer a.operations.Unlock()
	if err := a.verifyManagerHostTargetLocked(job.ctx, target); err != nil {
		return err
	}
	if err := checkVortexDispatchIdle(target.selection.Root, target.selection.Manager); err != nil {
		return err
	}
	if err := a.reviewInitialManagerGuestRoute(job.ctx); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkInitializationLocked(job); err != nil {
		return err
	}
	now := time.Now()
	game, err := a.currentManagerGuestMenuLocked(target.selection, now)
	if err != nil {
		return err
	}
	a.armInitialManagerGuestLocked(job, game, proof, now)
	return nil
}

// An existing game must remain in the main menu, on its normal installation,
// with a still-fresh bridge. A previously verified conflicting launch cannot
// be reused even when the new profile happens to deploy identical DLLs.
func (a *App) currentManagerGuestMenuLocked(selection managerSelection, now time.Time) (string, error) {
	if a.config.Root != selection.Root || selectedManager(a.config, selection.Root) != selection.Manager || a.runtimeRoot != "" {
		return "", errManagerGuestRunningSelection
	}
	p := a.steamInvitePresence
	if a.managerFollow.loadedGame == p.session && p.session != "" &&
		!sameReadyManagerSelection(a.managerFollow.loaded, selection) {
		return "", errManagerGuestRunningSelection
	}
	if a.gameLaunch != nil || p.heldTicket || !a.currentSteamGameEvidenceLocked(now) ||
		a.steamInviteBridgeStatusLocked(now) != "ready" || p.context.Phase != "menu" {
		return "", errors.New("Return to the main menu of the selected modded game. Wait for its Player Sync bridge, then retry Join through Steam.")
	}
	return p.session, nil
}

func (a *App) armInitialManagerGuestLocked(job *initializationJob, existingGame string, proof runtimeInventory, now time.Time) {
	job.guestStarted, job.guestExpected = now, proof.expected
	job.guestExistingGame = existingGame
	a.counters["Manager Join existing games checked"]++
	a.initializationPhaseLocked(job, "launching", "Verifying the selected profile in the running game.")
}

func (a *App) waitInitialManagerGuestMenu(job *initializationJob, target *managerHostTarget) error {
	selected := target.selection
	ctx, cancel := context.WithTimeout(job.ctx, initialManagedHostVerifyWait)
	defer cancel()
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return errors.New("Player Sync could not verify the selected profile at the main menu. Check the game and its invitation bridge.")
		case <-tick.C:
			a.mu.Lock()
			now := time.Now()
			current := a.initializationScopeLocked(job)
			if current {
				game, err := a.currentManagerGuestMenuLocked(selected, now)
				if err != nil || game != job.guestExistingGame || job.guestMismatch {
					a.mu.Unlock()
					return errManagerGuestRunningSelection
				}
			}
			game := a.verifiedManagerGuestMenuLocked(job, now)
			a.mu.Unlock()
			if !current {
				return errors.New("The selected installation changed before the guest menu was verified.")
			}
			if game == "" {
				continue
			}
			a.operations.Lock()
			if err := a.verifyManagerHostTargetLocked(ctx, target); err != nil {
				a.operations.Unlock()
				return errors.New("The selected mod manager profile or its deployed files changed before joining. Check the profile and retry Join.")
			}
			err := a.reviewInitialManagerGuestRoute(ctx)
			a.operations.Unlock()
			if err != nil {
				return err
			}
			a.mu.Lock()
			if err := a.checkInitializationLocked(job); err != nil {
				a.mu.Unlock()
				return err
			}
			if a.verifiedManagerGuestMenuLocked(job, time.Now()) == game {
				a.recordLoadedManagerSelectionLocked(selected, game)
				job.view.Root, job.view.Selection = selected.Root, selected.Selection
				a.counters["Manager Join loaded profiles verified"]++
				a.initializationPhaseLocked(job, "guest-ready", "The selected profile is ready. Choose Play Game on your friend’s Steam invitation.")
				a.mu.Unlock()
				return nil
			}
			a.mu.Unlock()
		}
	}
}

func (a *App) verifiedManagerGuestMenuLocked(job *initializationJob, now time.Time) string {
	p := a.steamInvitePresence
	if p.session != "" && p.session == job.guestExistingGame && p.session == job.guestVerifiedGame &&
		!p.polled.Before(job.guestStarted) && p.context.Phase == "menu" && !p.heldTicket &&
		a.currentSteamGameEvidenceLocked(now) && a.steamInviteBridgeStatusLocked(now) == "ready" {
		return p.session
	}
	return ""
}
