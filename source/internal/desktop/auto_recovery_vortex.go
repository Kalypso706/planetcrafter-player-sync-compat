package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

const automaticVortexExitWait = 2 * time.Minute
const automaticVortexCapabilityWait = 25 * time.Second

type automaticVortexRecovery struct {
	job         *initializationJob
	root        string
	bundle      setupBundle
	revision    configRevision
	manager     installedManager
	profile     vortexGameProfiles
	profileSeen int64
	process     vortexBootstrapProcess
}

func vortexConnectorReviewMessage(version string) string {
	return "In Vortex Extensions, review Player Sync Profiles. Use PlanetCrafter-Player-Sync-Vortex-Profiles-" +
		version + ".zip from the Full-Auto download if you need to install it. Restart Vortex, deploy the active profile, then check dependencies again."
}

// A multiplayer request or a confirmed desktop activation can repair this
// profile. Inspecting Game setup cannot start a repair or close the manager.
func (a *App) repairVortexManagerBridge(job *initializationJob, root string) (string, error) {
	if runtime.GOOS != "windows" {
		return "", nil
	}
	bundle, err := verifiedBundledBridge()
	if err != nil || !validVortexPrerequisiteBridge(bundle) {
		return "", nil
	}
	a.operations.Lock()
	setup, revision := a.setupPlan(bundle), a.diskRevision
	a.operations.Unlock()
	canFinish := job.bridgeProfile != "" && setup.Action == "finish-vortex"
	if !(setup.AutomaticRepair || canFinish) || setup.Manager != "vortex" || !sameManagerSelectionRoot(setup.Root, root) {
		return "", nil
	}
	a.flag("Automatic Vortex repairs started", "info", "Checking the supported Vortex prerequisites in the selected profile.")
	repair := automaticVortexRecovery{job: job, root: root, bundle: bundle, revision: revision}
	token, err := a.runAutomaticVortexRepair(&repair)
	if err == nil {
		a.flag("Automatic Vortex repairs verified", "info", "The selected Vortex profile and Player Sync prerequisites now match.")
		return token, nil
	}
	if errors.Is(err, context.Canceled) {
		a.flag("Automatic Vortex repairs cancelled", "info", "Stopped the automatic Vortex recovery.")
		return "", err
	}
	a.flag("Automatic Vortex repairs blocked", "warn", err.Error())
	if errors.Is(err, errSuggestionsPending) || errors.Is(err, errSuggestionDeployment) {
		return "", err
	}
	var recovery *initializationRecovery
	if errors.As(err, &recovery) {
		return "", err
	}
	return "", &initializationRecovery{error: err, action: recoveryReviewBridge}
}

func (a *App) runAutomaticVortexRepair(repair *automaticVortexRecovery) (string, error) {
	job, root := repair.job, repair.root
	gamePath := filepath.Dir(root)
	if err := a.setAutomaticRepairPhase(job, "Checking the Player Sync prerequisites in Vortex."); err != nil {
		return "", err
	}
	if err := a.setRepairSelection(job, root, job.form.Selection); err != nil {
		return "", err
	}
	if err := a.checkAutomaticVortexRecovery(repair, job.ctx); err != nil {
		return "", err
	}
	if err := verifyProvisionGameBinary(gamePath); err != nil {
		return "", errors.New("Player Sync could not verify the Windows game executable.")
	}
	manager, err := installedVortexManager()
	if err != nil {
		return "", err
	}
	repair.manager = manager
	original, view := currentVortexProfileGame(gamePath)
	selected, _ := vortexManagerSelection(root, original, view)
	if err := checkManagerInitializationIntent(job.form.Selection, selected); err != nil {
		return "", err
	}
	process := runningVortexBootstrapProcess(manager.Executable)
	if process.pid == 0 && !view.Fresh {
		original, _, err = lastAutomaticVortexProfile(gamePath)
		if err != nil {
			return "", err
		}
	}
	if job.bridgeProfile != "" && job.bridgeProfile != managedVortexBridgeProfile(root, original) {
		return "", errManagerInitializationSelectionChanged
	}
	if process.pid == 0 {
		if err := a.setAutomaticRepairPhase(job, "Opening Vortex to verify the selected profile."); err != nil {
			return "", err
		}
		dir, active, started, err := openVortexBootstrapProfile(job.ctx, gamePath, manager)
		if err != nil {
			return "", err
		}
		dir.Close()
		if !sameHostVortexProfile(original, active) {
			return "", errManagerInitializationSelectionChanged
		}
		process = started
		original, view = currentVortexProfileGame(gamePath)
		if !sameHostVortexProfile(active, original) {
			return "", errManagerInitializationSelectionChanged
		}
	}
	if !validAutomaticVortexProfile(original, view, process, time.Now()) {
		return "", errors.New("Open the selected Planet Crafter profile in Vortex and wait for it to finish before trying again.")
	}
	repair.profile, repair.profileSeen, repair.process = original, view.UpdatedMS, process
	selected, _ = vortexManagerSelection(root, original, view)
	if err := a.setRepairSelection(job, root, selected.Selection); err != nil {
		return "", err
	}
	if err := a.repairVortexConnector(repair); err != nil {
		return "", err
	}

	// Confirm deployment after a Vortex restart, then use the same native
	// prerequisite update and receipt verification used by manual recovery.
	for attempt := 0; attempt < 2; attempt++ {
		if err := a.checkAutomaticVortexRecovery(repair, job.ctx); err != nil {
			return "", err
		}
		a.operations.Lock()
		setup := a.setupPlan(repair.bundle)
		a.operations.Unlock()
		current, view := currentVortexProfileGame(gamePath)
		if runningVortexBootstrapProcess(manager.Executable) != repair.process ||
			!validAutomaticVortexProfile(current, view, repair.process, time.Now()) ||
			!sameHostVortexProfile(repair.profile, current) || repair.profile.HostScope != current.HostScope {
			return "", errManagerInitializationSelectionChanged
		}
		waitingForPins := job.bridgeProfile != "" && (setup.Action == "finish-vortex" || setup.vortexReview)
		if !waitingForPins && compatibleLaunchBridge(setup.setupInspection) && current.DeployedID == current.ActiveID {
			return a.verifiedVortexRepairSelection(repair, current, view)
		}
		plan := setup.upgradePlan
		if plan == nil {
			if setup.Reason == "" {
				return "", errors.New("Player Sync could not verify the prerequisite update. Check the active Vortex profile.")
			}
			return "", errors.New(setup.Reason)
		}
		if !sameHostVortexProfile(plan.profile, current) || plan.profile.HostScope != current.HostScope ||
			plan.process != repair.process || !sameVortexExecutable(plan.manager, manager) {
			return "", errManagerInitializationSelectionChanged
		}
		phase, message := "deployment", "Vortex is updating Player Sync in the selected profile."
		if plan.confirm {
			phase, message = "confirmation", "Vortex is confirming the selected profile deployment."
		}
		if err := a.setAutomaticRepairPhase(job, message); err != nil {
			return "", err
		}
		a.flag("Automatic Vortex "+phase+" started", "info", message)
		plan.initialization = job
		var verified vortexUpgradeVerification
		plan.verified = &verified
		ctx, cancel := context.WithTimeout(job.ctx, vortexBootstrapWait+30*time.Second)
		err := a.runVortexUpgrade(ctx, root, repair.revision, *plan, repair.bundle)
		cancel()
		if err != nil {
			a.flag("Automatic Vortex "+phase+" blocked", "warn", err.Error())
			return "", err
		}
		a.flag("Automatic Vortex "+phase+" verified", "info", "Vortex confirmed the operation for the selected profile.")
		// A deployment can rotate the profile token. Accept the scope only
		// from the native worker that just validated this operation's receipt.
		repair.profile, repair.revision = verified.profile, verified.revision
		if !plan.confirm {
			break
		}
	}
	current, view := currentVortexProfileGame(gamePath)
	return a.verifiedVortexRepairSelection(repair, current, view)
}

func validAutomaticVortexProfile(profile vortexGameProfiles, view vortexProfilesView, process vortexBootstrapProcess, now time.Time) bool {
	return view.Fresh && vortexBootstrapStamp(now, process, view.UpdatedMS) && profile.GameID == "planetcrafter" &&
		sameHostVortexProfile(profile, profile) && vortexHostNonce.MatchString(profile.HostScope) && !profile.HostBusy
}

func sameVortexExecutable(left, right installedManager) bool {
	return left.ID == "vortex" && right.ID == "vortex" &&
		steamPathKey(left.Executable) == steamPathKey(right.Executable)
}

// The deployment intent can authorize confirming an otherwise current
// profile. It never authorizes installing a mod or serves as a launch token.
func (a *App) confirmInitialVortexDeployment(job *initializationJob, root string) (string, error) {
	a.flag("Vortex session deployment confirmations started", "info", "Checking Vortex deployment for this multiplayer request.")
	selection, err := a.confirmInitialVortexDeploymentChecked(job, root)
	switch {
	case err == nil:
		a.flag("Vortex session deployment confirmations verified", "info", "Vortex verified the same selected profile for multiplayer.")
		return selection, nil
	case job.ctx.Err() != nil:
		a.flag("Vortex session deployment confirmations cancelled", "info", "Stopped the Vortex deployment confirmation and withheld game launch.")
		return "", job.ctx.Err()
	default:
		a.flag("Vortex session deployment confirmations blocked", "warn", err.Error())
		if errors.Is(err, errSuggestionsPending) || errors.Is(err, errSuggestionDeployment) {
			return "", err
		}
		var recovery *initializationRecovery
		if errors.As(err, &recovery) {
			return "", err
		}
		return "", reviewVortexDeployment(err)
	}
}

func (a *App) confirmInitialVortexDeploymentChecked(job *initializationJob, root string) (string, error) {
	if runtime.GOOS != "windows" {
		return "", errors.New("Vortex deployment confirmation is available on Windows.")
	}
	a.operations.Lock()
	revision := a.diskRevision
	a.operations.Unlock()
	repair := automaticVortexRecovery{job: job, root: root, revision: revision}
	if err := a.setAutomaticRepairPhase(job, "Checking the selected Vortex profile before confirming deployment."); err != nil {
		return "", err
	}
	if err := a.setRepairSelection(job, root, ""); err != nil {
		return "", err
	}
	if err := a.checkAutomaticVortexRecovery(&repair, job.ctx); err != nil {
		return "", err
	}
	game := filepath.Dir(root)
	if err := verifyProvisionGameBinary(game); err != nil {
		return "", errors.New("Player Sync could not verify the Windows game executable.")
	}
	manager, err := installedVortexManager()
	if err != nil {
		return "", err
	}
	process := runningVortexBootstrapProcess(manager.Executable)
	dir, err := vortexHostFolder()
	if err != nil {
		return "", err
	}
	defer dir.Close()
	check := func() (vortexGameProfiles, vortexProfilesView, error) {
		now := time.Now()
		current, view := currentVortexProfileGame(game)
		if runningVortexBootstrapProcess(manager.Executable) != process ||
			!vortexConfirmationMatches(root, job.form.DeployIntent, current, view, process, now) {
			return vortexGameProfiles{}, vortexProfilesView{}, errManagerInitializationSelectionChanged
		}
		var support vortexBootstrapSupport
		if readVortexHostJSON(dir, vortexBootstrapVersionFile, &support) != nil ||
			support.Schema != 1 || !vortexBootstrapStamp(now, process, support.UpdatedMS) {
			return vortexGameProfiles{}, vortexProfilesView{}, errors.New("Vortex has not confirmed its Player Sync extension. Open Extensions in Vortex and check the selected profile.")
		}
		dependencies := a.launchInspect(root, "vortex", "")
		if !compatibleLaunchBridge(dependencies) {
			return vortexGameProfiles{}, vortexProfilesView{}, managerHostDependencies(dependencies)
		}
		setup := setupView{setupInspection: dependencies}
		a.reportSetupLoader(&setup, runtime.GOOS)
		if setup.LoaderProblem != "" {
			return vortexGameProfiles{}, vortexProfilesView{}, errors.New(setup.LoaderProblem)
		}
		if err := a.checkAutomaticVortexRecovery(&repair, job.ctx); err != nil {
			return vortexGameProfiles{}, vortexProfilesView{}, err
		}
		return current, view, nil
	}

	profile, view, err := check()
	if err != nil {
		return "", err
	}
	if vortexMustConfirmDeployment(profile) {
		if err := a.setAutomaticRepairPhase(job, "Vortex is confirming deployment for the selected profile."); err != nil {
			return "", err
		}
		ctx, cancel := context.WithTimeout(job.ctx, vortexHostTimeout+time.Second)
		_, err := a.confirmVortexDeployment(ctx, dir, root, manager, profile, process)
		cancel()
		if err != nil {
			return "", err
		}
		profile, view, err = check()
		if err != nil {
			return "", err
		}
	} else {
		a.flag("Vortex session deployment confirmations already settled", "info", "Vortex had already confirmed the selected deployment.")
	}
	selection, err := vortexManagerSelection(root, profile, view)
	if err := checkInitialManagerSelection(selection, "vortex", err); err != nil {
		return "", err
	}
	if err := a.setRepairSelection(job, root, selection.Selection); err != nil {
		return "", err
	}
	return selection.Selection, nil
}

func vortexConfirmationMatches(root, token string, profile vortexGameProfiles, view vortexProfilesView, process vortexBootstrapProcess, now time.Time) bool {
	return token != "" && validAutomaticVortexProfile(profile, view, process, now) &&
		(profile.DeployedID == "" || profile.DeployedID == profile.ActiveID) &&
		sameVortexDirectory(filepath.Dir(root), profile.Path) && vortexDeploymentIntent(root, profile) == token
}

func (a *App) checkAutomaticVortexRecovery(repair *automaticVortexRecovery, ctx context.Context) error {
	if err := a.checkAutomaticRepairJob(repair.job, ctx); err != nil {
		return err
	}
	if err := a.checkAutomaticRepairSettings(repair.root, "vortex", repair.revision); err != nil {
		return err
	}
	if err := hostVortexLaunchGuard(repair.root); err != nil {
		return err
	}
	dir, err := vortexHostFolder()
	if err != nil {
		return errors.New("Player Sync could not verify whether Vortex is busy with another request.")
	}
	defer dir.Close()
	// Bootstrap may be executing even though this process does not own it.
	for _, name := range []string{vortexBootstrapRequestFile, "vortex-bootstrap-claim.json"} {
		if _, err := dir.Lstat(name); !errors.Is(err, os.ErrNotExist) {
			return errors.New("Vortex is still preparing dependencies. Wait for that operation before trying again.")
		}
	}
	return ctx.Err()
}

func (a *App) verifiedVortexRepairSelection(repair *automaticVortexRecovery, current vortexGameProfiles, view vortexProfilesView) (string, error) {
	if err := a.checkAutomaticVortexRecovery(repair, repair.job.ctx); err != nil {
		return "", err
	}
	if runningVortexBootstrapProcess(repair.manager.Executable) != repair.process ||
		!validAutomaticVortexProfile(current, view, repair.process, time.Now()) ||
		!sameHostVortexProfile(repair.profile, current) || repair.profile.HostScope != current.HostScope {
		return "", errManagerInitializationSelectionChanged
	}
	dir, err := vortexHostFolder()
	if err != nil {
		return "", err
	}
	currentConnector := vortexUpgradeCapability(dir, repair.process, time.Now())
	dir.Close()
	if !currentConnector {
		return "", errors.New("Vortex has not reported its updated Player Sync extension. Review Extensions before launching.")
	}
	selection, err := vortexManagerSelection(repair.root, current, view)
	if err := checkInitialManagerSelection(selection, "vortex", err); err != nil {
		return "", err
	}
	if !compatibleLaunchBridge(a.launchInspect(repair.root, "vortex", "")) {
		return "", errors.New("Vortex finished, but Player Sync could not verify the deployed bridge. Review the profile before launching.")
	}
	if err := a.setRepairSelection(repair.job, repair.root, selection.Selection); err != nil {
		return "", err
	}
	return selection.Selection, nil
}

func (a *App) repairVortexConnector(repair *automaticVortexRecovery) error {
	dir, err := vortexHostFolder()
	if err != nil {
		return err
	}
	current := vortexUpgradeCapability(dir, repair.process, time.Now())
	dir.Close()
	if current {
		a.flag("Automatic Vortex connector already current", "info", "Vortex has the connector required for this update.")
		return nil
	}
	a.flag("Automatic Vortex connector repairs started", "info", "Checking whether the existing Player Sync connector can be updated in place.")
	if !a.desktopProvisionAllowed() {
		return errors.New("Confirm the Player Sync desktop update before updating its Vortex connector.")
	}
	extension, err := prepareVortexConnectorRepair(repair.manager)
	if err != nil {
		if errors.Is(err, errVortexConnectorReview) {
			return errors.New(vortexConnectorReviewMessage(repair.bundle.Version))
		}
		return err
	}
	if extension == nil {
		return a.waitAutomaticVortexCapability(repair, repair.process, repair.profile)
	}
	if err := a.checkAutomaticVortexRecovery(repair, repair.job.ctx); err != nil {
		return err
	}
	active, view := currentVortexProfileGame(filepath.Dir(repair.root))
	if !validAutomaticVortexProfile(active, view, repair.process, time.Now()) ||
		!sameHostVortexProfile(repair.profile, active) || active.HostScope != repair.profile.HostScope {
		return errManagerInitializationSelectionChanged
	}
	ctx, cancel := context.WithTimeout(repair.job.ctx, automaticVortexExitWait)
	defer cancel()
	if err := a.setAutomaticRepairPhase(repair.job, "Closing idle Vortex to update its Player Sync extension. If its tray icon stays open, quit Vortex from there."); err != nil {
		return err
	}
	requested, err := extension.requestIdleExit(ctx, repair.process)
	if err != nil {
		return err
	}
	if !requested {
		if err := a.setAutomaticRepairPhase(repair.job, "Quit Vortex to continue. Use Quit in its tray menu if the window is hidden."); err != nil {
			return err
		}
	}
	confirm := func() error {
		if err := a.checkAutomaticVortexRecovery(repair, ctx); err != nil {
			return err
		}
		if err := checkLastVortexRepairProfile(repair); err != nil {
			return err
		}
		return a.setAutomaticRepairPhase(repair.job, "Updating the existing Player Sync extension for Vortex.")
	}
	if err := extension.awaitExitAndInstall(ctx, confirm); err != nil {
		if errors.Is(err, errVortexConnectorInUse) || errors.Is(err, context.DeadlineExceeded) && repair.job.ctx.Err() == nil {
			if repair.job.bridgeProfile != "" {
				return errors.New("Vortex did not quit in time. Quit Vortex, then retry the bridge update in Game setup.")
			}
			return errors.New("Vortex did not quit in time. Quit Vortex, then start Host or Join again.")
		}
		return err
	}
	a.flag("Automatic Vortex connector files updated", "info", "Updated the Player Sync extension in its existing Vortex location.")
	if err := a.checkAutomaticVortexRecovery(repair, repair.job.ctx); err != nil {
		return err
	}
	if err := a.setAutomaticRepairPhase(repair.job, "Reopening Vortex and verifying its updated Player Sync extension."); err != nil {
		return err
	}
	gamePath := filepath.Dir(repair.root)
	dir, active, restarted, err := openVortexBootstrapProfile(repair.job.ctx, gamePath, repair.manager)
	if err != nil {
		return err
	}
	dir.Close()
	if restarted == repair.process || !sameHostVortexProfile(repair.profile, active) {
		return errManagerInitializationSelectionChanged
	}
	if err := a.waitAutomaticVortexCapability(repair, restarted, active); err != nil {
		return err
	}
	a.flag("Automatic Vortex connector restart verified", "info", "Verified the updated extension and the same selected profile in Vortex.")
	return nil
}

func (a *App) waitAutomaticVortexCapability(repair *automaticVortexRecovery, process vortexBootstrapProcess, expected vortexGameProfiles) error {
	ctx, cancel := context.WithTimeout(repair.job.ctx, automaticVortexCapabilityWait)
	defer cancel()
	dir, err := vortexHostFolder()
	if err != nil {
		return err
	}
	defer dir.Close()
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()
	a.flag("Automatic Vortex connector heartbeat waits", "info", "Waiting for Vortex to confirm the required Player Sync extension.")
	for {
		now := time.Now()
		if runningVortexBootstrapProcess(repair.manager.Executable) != process {
			return errors.New("Vortex closed or restarted while Player Sync was waiting for its extension.")
		}
		current, view := currentVortexProfileGame(filepath.Dir(repair.root))
		fresh := view.Fresh && vortexBootstrapStamp(now, process, view.UpdatedMS)
		if fresh && (!sameHostVortexProfile(expected, current) || expected.HostScope != current.HostScope) {
			return errManagerInitializationSelectionChanged
		}
		if validAutomaticVortexProfile(current, view, process, now) && vortexUpgradeCapability(dir, process, now) {
			if err := a.checkAutomaticVortexRecovery(repair, ctx); err != nil {
				return err
			}
			repair.profile, repair.profileSeen, repair.process = current, view.UpdatedMS, process
			return nil
		}
		select {
		case <-ctx.Done():
			if err := repair.job.ctx.Err(); err != nil {
				return err
			}
			return errors.New(vortexConnectorReviewMessage(repair.bundle.Version))
		case <-ticker.C:
		}
	}
}

// The last snapshot can age while the player quits Vortex. Check it for a
// changed profile before touching the connector, but require a new live
// heartbeat before asking Vortex to deploy or starting the game.
func checkLastVortexRepairProfile(repair *automaticVortexRecovery) error {
	profile, updated, err := lastAutomaticVortexProfile(filepath.Dir(repair.root))
	if err != nil {
		return err
	}
	if updated < repair.profileSeen || !sameHostVortexProfile(repair.profile, profile) ||
		repair.profile.HostScope != profile.HostScope {
		return errManagerInitializationSelectionChanged
	}
	return nil
}

func lastAutomaticVortexProfile(gamePath string) (vortexGameProfiles, int64, error) {
	invalid := errors.New("Player Sync could not verify the last Vortex profile. Open the selected profile in Vortex, then try Host or Join again.")
	config, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(config) {
		return vortexGameProfiles{}, 0, invalid
	}
	raw, err := readVortexProfiles(filepath.Join(config, "PlanetCrafterPlayerSync"))
	if err != nil {
		return vortexGameProfiles{}, 0, invalid
	}
	snapshot, err := decodeVortexProfiles(raw, time.Now())
	if err != nil {
		return vortexGameProfiles{}, 0, invalid
	}
	var selected vortexGameProfiles
	for _, profile := range snapshot.Games {
		if sameVortexDirectory(gamePath, profile.Path) {
			if selected.ActiveID != "" || profile.GameID != "planetcrafter" || profile.HostBusy ||
				!sameHostVortexProfile(profile, profile) || !vortexHostNonce.MatchString(profile.HostScope) {
				return vortexGameProfiles{}, 0, invalid
			}
			selected = profile
		}
	}
	if selected.ActiveID == "" {
		return vortexGameProfiles{}, 0, invalid
	}
	return selected, snapshot.UpdatedMS, nil
}
