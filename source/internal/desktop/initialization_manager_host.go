package desktop

import (
	"context"
	"errors"
	"maps"
	"path/filepath"
	"runtime"
	"time"
)

// Starting a session from a mod manager never creates or activates a saved ModPack.
// The observer identifies which profile the manager will actually launch.
func (a *App) prepareInitialManagerSession(job *initializationJob, game steamGame, manager string, running bool) error {
	hint := ""
	if job.savedManager == manager {
		hint = job.savedRoot
	}
	if manager == "vortex" {
		hint = filepath.Join(game.dir, "BepInEx")
	}
	if job.form.DeployIntent != "" {
		if running {
			return reviewVortexDeployment(errors.New("Close Planet Crafter before confirming the selected Vortex deployment."))
		}
		if manager != "vortex" || job.savedManager != manager || !sameVortexDirectory(job.savedRoot, hint) {
			return reviewVortexDeployment(errManagerInitializationSelectionChanged)
		}
	}
	if running {
		observed, err := readManagerSelection(job.ctx, hint, manager)
		if err := checkInitialManagerSelection(observed, manager, err); err != nil {
			return err
		}
		if err := checkManagerInitializationIntent(job.form.Selection, observed); err != nil {
			return err
		}
		if job.form.Action != "guest" || !sameManagerSelectionRoot(observed.Root, job.savedRoot) || manager != job.savedManager {
			return errManagerGuestRunningSelection
		}
		if err := a.initialManagerSessionSuggestions(job); err != nil {
			return err
		}
		return a.prepareRunningManagerGuest(job, observed)
	}
	expected := job.form.Selection
	// Vortex may briefly have no deployed selection after a connector
	// restart. Recover the already selected profile before asking it for a
	// launch token. A changed token is accepted only after repair proves the
	// same Vortex installation, instance and profile.
	if job.form.DeployIntent != "" {
		token, err := a.confirmInitialVortexDeployment(job, job.savedRoot)
		if err != nil {
			return err
		}
		expected = token
	} else if manager == "vortex" && job.savedManager == manager && sameManagerSelectionRoot(job.savedRoot, hint) {
		token, err := a.repairVortexManagerBridge(job, job.savedRoot)
		if err != nil {
			return err
		}
		if token != "" {
			expected = token
		}
	}
	observed, err := resolveInitialManagerHost(job.ctx, hint, manager, readManagerSelection, func(ctx context.Context) (string, error) {
		if expected != "" {
			return "", errManagerInitializationSelectionChanged
		}
		if err := a.checkInitialization(job); err != nil {
			return "", err
		}
		sources := normalDependencies().withObservations(a)
		if manager == "vortex" {
			return a.bootstrapVortexProfile(ctx, game, sources)
		}
		return bootstrapR2Profile(ctx, game, manager, sources)
	})
	if err != nil {
		return err
	}
	if err := checkManagerInitializationIntent(expected, observed); err != nil {
		return err
	}
	if err := a.useInitialManagerHostSelection(job, observed, readManagerSelection); err != nil {
		return err
	}
	if err := a.initialManagerSessionSuggestions(job); err != nil {
		return err
	}
	inspection := a.launchInspect(observed.Root, observed.Manager, "")
	if observed.Manager == "r2modman" || observed.Manager == "thunderstore" {
		next, changed, err := a.repairR2ManagerBridge(job, observed, inspection)
		if err != nil {
			return err
		}
		if changed {
			if err := a.useInitialManagerHostSelection(job, next, readManagerSelection); err != nil {
				return err
			}
			observed = next
			if err := a.initialManagerSessionSuggestions(job); err != nil {
				return err
			}
			inspection = a.launchInspect(observed.Root, observed.Manager, "")
		}
	}
	if !compatibleLaunchBridge(inspection) {
		return managerHostDependencies(inspection)
	}
	if job.form.Action == "guest" {
		return a.holdInitialGuestForPayload(job)
	}
	if err := a.beginInitializationDispatch(job, "Starting the profile selected in your mod manager."); err != nil {
		return err
	}
	return a.launchInitialHost(job, hostLaunchForm{
		Action: "start", Source: "manager", Root: observed.Root, Manager: observed.Manager, Selection: observed.Selection,
	})
}

func (a *App) initialManagerSessionSuggestions(job *initializationJob) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkInitializationLocked(job); err != nil {
		return err
	}
	return a.suggestionWorkflowBlockedLocked("Manager multiplayer setup", time.Now())
}

func resolveInitialManagerHost(ctx context.Context, hint, manager string, read managerSelectionReader, bootstrap func(context.Context) (string, error)) (managerSelection, error) {
	selection, err := read(ctx, hint, manager)
	if errors.Is(err, errManagerSelectionEmpty) && (hint == "" || manager == "vortex") {
		root, bootstrapErr := bootstrap(ctx)
		if bootstrapErr != nil {
			return managerSelection{}, bootstrapErr
		}
		selection, err = read(ctx, root, manager)
		if err == nil && selection.Root != root {
			return managerSelection{}, errors.New("The mod manager selected another profile during setup. Review its selection and try again.")
		}
	}
	if err := checkInitialManagerSelection(selection, manager, err); err != nil {
		return managerSelection{}, err
	}
	return selection, nil
}

func checkInitialManagerSelection(selection managerSelection, manager string, err error) error {
	if err == nil && selection.Status == managerSelectionReady && filepath.IsAbs(selection.Root) &&
		modpackSHA256Pattern.MatchString(selection.Selection) && selection.Manager == manager {
		return nil
	}
	if err != nil && !errors.Is(err, errManagerSelectionEmpty) {
		return &initializationRecovery{error: err, action: recoveryReviewDeployment}
	}
	if selection.Message != "" {
		return &initializationRecovery{error: errors.New(selection.Message), action: recoveryReviewDeployment}
	}
	return &initializationRecovery{
		error:  errors.New("Select a profile in your mod manager and check its deployment before continuing."),
		action: recoveryReviewDeployment,
	}
}

func (a *App) useInitialManagerHostSelection(job *initializationJob, observed managerSelection, read managerSelectionReader) error {
	a.operations.Lock()
	defer a.operations.Unlock()
	if err := a.checkInitialization(job); err != nil {
		return err
	}
	if running, err := a.launchGameRunning(job.ctx); err != nil || running {
		return errors.New("Close Planet Crafter before selecting the manager profile.")
	}
	routeNote := ""
	if job.savedRoot != "" && !sameManagerSelectionRoot(job.savedRoot, observed.Root) {
		var blocked string
		routeNote, blocked = a.reviewManagerFollowSteamRoute(job.ctx, nativeSteamRoots(), runtime.GOOS)
		if blocked != "" {
			return errors.New(blocked)
		}
	}
	current, err := read(job.ctx, observed.Root, observed.Manager)
	if err := checkInitialManagerSelection(current, observed.Manager, err); err != nil {
		return err
	}
	if !sameReadyManagerSelection(current, observed) {
		return errors.New("The selected mod manager profile changed during setup. Check it and try again.")
	}

	a.mu.Lock()
	if err := a.checkInitializationLocked(job); err != nil {
		a.mu.Unlock()
		return err
	}
	selection := a.config
	owner := selectedManager(selection, observed.Root)
	if owner != "unknown" && owner != observed.Manager {
		a.mu.Unlock()
		return errors.New("Another manager is already selected for that installation folder. Review Game setup before continuing.")
	}
	a.counters["Manager session selections verified"]++
	job.view.Root, job.view.Selection = current.Root, current.Selection
	if selection.Root == observed.Root && owner == observed.Manager {
		if a.managerFollow.applied != current.Selection || a.managerFollow.scope != a.selectedManagerScopeLocked() {
			a.recordAppliedManagerSelectionLocked(current, a.managerFollow.routeNote)
			a.invalidateManagerDeploymentLocked()
		}
		a.mu.Unlock()
		return nil
	}
	// An atomic settings save is the only write. Once it starts, suppress
	// cancellation until it completes, just as with other installation saves.
	job.view.CanCancel = false
	a.mu.Unlock()

	selection.Root = observed.Root
	selection.Managers = maps.Clone(selection.Managers)
	if selection.Managers == nil {
		selection.Managers = make(map[string]string)
	}
	selection.Managers[observed.Root] = observed.Manager
	if err := a.save(selection); err != nil {
		return err
	}
	a.publishInitializationSelection(job, selection, &current, routeNote)
	a.flag("Manager session installations selected", "info", "Saved the installation selected by the mod manager.")
	return nil
}

func managerHostDependencies(inspection setupInspection) error {
	bundle, _ := checkCompiledBridge()
	if inspection.Manager == "vortex" {
		profile, view := currentVortexProfileGame(filepath.Dir(inspection.Root))
		if view.Fresh && !profile.HostBusy && profile.ActiveID != "" && profile.ActiveID == profile.DeployedID {
			if err := reviewVortexDependencies(inspection, bundle.Version, profile); err != nil {
				return err
			}
		}
	}
	kind, message := launchRepair(inspection)
	action := recoveryReviewDeployment
	if kind == "bridge" && inspection.Manager != "vortex" && bundle.Version != "" {
		setup, _, _ := setupAction(setupView{setupInspection: inspection, Version: bundle.Version})
		if setup == "export" {
			action = recoveryReviewBridge
		}
	}
	return &initializationRecovery{error: errors.New(message), action: action}
}
