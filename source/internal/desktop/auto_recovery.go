package desktop

import (
	"context"
	"errors"
	"time"
)

var errManagerInitializationSelectionChanged = errors.New("Your mod manager selected a different profile. Start Host or Join again for that profile.")

func checkManagerInitializationIntent(expected string, observed managerSelection) error {
	if expected == "" || expected == observed.Selection && observed.Status == managerSelectionReady {
		return nil
	}
	return &initializationRecovery{error: errManagerInitializationSelectionChanged, action: recoveryReviewDeployment}
}

func (a *App) setAutomaticRepairPhase(job *initializationJob, message string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkInitializationLocked(job); err != nil {
		return err
	}
	if job.view.Phase != "repairing" || job.view.Message != message {
		a.initializationPhaseLocked(job, "repairing", message)
		if job.bridgeProfile != "" {
			job.view.CanCancel = false
		}
	}
	return nil
}

// Check the process outside App.mu. A pending Steam launch would race an
// update even when Planet Crafter has not opened yet.
func (a *App) checkAutomaticRepairJob(job *initializationJob, ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		if err := ctx.Err(); err != nil {
			return err
		}
		return errors.New("Close Planet Crafter before repairing the selected profile.")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkInitializationLocked(job); err != nil {
		return err
	}
	if job.form.Source != "manager" || job.form.Vanilla || job.view.Phase != "repairing" ||
		a.gameLaunch != nil || a.pendingSteamLaunchLocked(time.Now()) || a.isolatedPlay != nil ||
		a.guestPackageRecoveryActiveLocked() || a.vortexUpgrade.view.Phase == "pending" {
		return errors.New("Finish or cancel the competing operation before repairing the selected profile.")
	}
	return a.automaticRepairSuggestionsLocked(job, "Automatic prerequisite recovery")
}

func (a *App) automaticRepairSuggestionsLocked(job *initializationJob, workflow string) error {
	if job.bridgeProfile != "" {
		// Optional offers do not interrupt an activated desktop's bridge update.
		if a.suggestionDeploymentActiveLocked() {
			return errSuggestionDeployment
		}
		return nil
	}
	return a.suggestionWorkflowBlockedLocked(workflow, time.Now())
}

// Every mutation belongs to the explicitly selected installation at the
// beginning of the request, even if the manager can prepare other profiles.
func (a *App) checkAutomaticRepairSettings(root, manager string, revision configRevision) error {
	a.operations.Lock()
	defer a.operations.Unlock()
	if a.diskRevision != revision {
		return errors.New("Game setup changed. Start Host or Join again for the current installation.")
	}
	return a.verifySavedManager(root, manager)
}

func (a *App) setRepairSelection(job *initializationJob, root, token string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkInitializationLocked(job); err != nil {
		return err
	}
	if !sameManagerSelectionRoot(job.savedRoot, root) {
		return errManagerInitializationSelectionChanged
	}
	job.view.Root, job.view.Selection = root, token
	return nil
}
