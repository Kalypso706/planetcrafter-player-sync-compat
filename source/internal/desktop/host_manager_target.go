package desktop

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// A manager Host job owns the reviewed deployment in memory. It never
// substitutes a saved ModPack for the manager's current selection.
type managerHostTarget struct {
	hostDispatchReview
	root        string
	selection   managerSelection
	environment packEnvironment
	manifest    sessionManifest
	forSharing  bool
}

var errManagerHostSelectionChanged = errors.New("The manager's selected or deployed profile changed. Review the active profile and retry Host.")

type managerLaunchDependencyError struct {
	repair  string
	message string
}

func (e *managerLaunchDependencyError) Error() string { return e.message }

func managerLaunchRepair(err error) string {
	var problem *managerLaunchDependencyError
	if errors.As(err, &problem) {
		return problem.repair
	}
	return ""
}

// Diagnose the current installation without accepting a partial installation
// as a reviewed target. Setup decides which operations the manager supports.
func managerDependencyIssue(inspection setupInspection) error {
	if compatibleLaunchBridge(inspection) {
		return nil
	}
	repair, message := launchRepair(inspection)
	switch repair {
	case "loader":
		message = "BepInEx 5 is missing from the selected manager profile. Enable it in the mod manager, or open Game setup and select Check dependencies for setup options."
	case "menu":
		message = "ModConfMenu.dll is missing from the selected manager profile. Enable ModConfMenu in the mod manager, or open Game setup and select Check dependencies to find it."
	case "bridge":
		if inspection.InstalledSHA256 != "" {
			message = fmt.Sprintf("The deployed Player Sync bridge does not match desktop %s. Open Game setup and select Check dependencies to review the matching bridge update.", DesktopVersion)
		} else {
			message = "PlayerSyncPlugin.dll is missing from the selected manager profile. Open Game setup and select Check dependencies to review the installation options."
		}
	}
	return &managerLaunchDependencyError{repair: repair, message: message}
}

func validManagerHostForm(form hostLaunchForm) bool {
	return form.Source == "manager" && form.Root != "" &&
		supportedInitializationManager(form.Manager) && modpackSHA256Pattern.MatchString(form.Selection) &&
		form.Profile == "" && form.Revision == "" && form.Generation == ""
}

func (a *App) managerHostEnvironmentLocked(root, manager string) (packEnvironment, string, initializedManagerProfile, error) {
	env, err := a.packEnvironment(root, true)
	if err != nil {
		return env, "", initializedManagerProfile{}, err
	}
	if env.manager != manager || !supportedInitializationManager(manager) {
		return env, "", initializedManagerProfile{}, errManagerHostSelectionChanged
	}
	effective, err := hostReconcileManager(root, env.manager)
	if err != nil || effective != manager {
		return env, "", initializedManagerProfile{}, errors.New("Player Sync could not verify that the selected manager owns this installation.")
	}
	a.mu.Lock()
	owner := a.config.F7Owners[root][bridgeID]
	startup := a.config.StartupProfiles[root]
	a.mu.Unlock()
	return env, owner, startup, nil
}

func readReadyManagerHostSelection(ctx context.Context, root, manager, expected string) (managerSelection, error) {
	observed, err := readManagerSelection(ctx, root, manager)
	if err != nil {
		return managerSelection{}, err
	}
	if observed.Status != "ready" || observed.Root != root || observed.Manager != manager ||
		!modpackSHA256Pattern.MatchString(observed.Selection) {
		return managerSelection{}, errors.New("Player Sync could not verify the manager's current deployment. Finish deployment in the manager and refresh the selection.")
	}
	if expected != "" && observed.Selection != expected {
		return managerSelection{}, errManagerHostSelectionChanged
	}
	return observed, nil
}

// Saved choices can narrow sharing. They cannot supply DLLs, hashes, or
// dependencies for a manager-based launch.
func managerHostRoles(pins []packItem, active *packProfile, startup initializedManagerProfile, manager, managerProfile string) ([]packItem, error) {
	result := slices.Clone(pins)
	if active == nil {
		return result, nil
	}
	// An r2-style activation root belongs to a single named manager profile.
	// A Vortex game root is shared by every Vortex profile for that game.
	sameProfile := manager == "r2modman" || manager == "thunderstore" ||
		startup.Manager == manager && startup.ManagerProfile == managerProfile && startup.Profile == active.ID
	previous := packItemsByID(active.Items)
	for index := range result {
		pin := &result[index]
		prior := previous[pin.ID]
		if prior.Role == "" || prior.Role == "required" || prior.Role == pin.Role {
			continue
		}
		if !sameProfile {
			return nil, fmt.Errorf("The saved ModPack has a sharing restriction for %s whose Vortex profile could not be verified. Review the restriction before hosting.", pin.ID)
		}
		pin.Role = prior.Role
	}
	return result, nil
}

func (a *App) managerHostRolesLocked(root string, pins []packItem, startup initializedManagerProfile, manager, managerProfile string) ([]packItem, error) {
	library, _, err := loadPackLibrary(a.dir)
	if err != nil {
		return nil, errors.New("Player Sync could not verify the saved sharing restrictions for this installation.")
	}
	return managerHostRoles(pins, library.Activations[root].Active, startup, manager, managerProfile)
}

func managerHostDeployment(evidence hostReconcileEvidence, manager string) initializedDeployment {
	if manager == "vortex" {
		return initializedDeployment{profile: evidence.vortex.ActiveID, metadata: evidence.vortex.HostScope, vortex: evidence.vortex}
	}
	return initializedDeployment{profile: evidence.r2.profile, metadata: evidence.r2.metadata}
}

func (a *App) reviewManagerHostTarget(ctx context.Context, root, manager string) (*managerHostTarget, error) {
	return a.reviewManagerHostTargetForSelection(ctx, root, manager, "")
}

func (a *App) reviewManagerHostTargetForSelection(ctx context.Context, root, manager, expected string) (*managerHostTarget, error) {
	return a.reviewManagerTarget(ctx, root, manager, expected, true)
}

func (a *App) reviewManagerTarget(ctx context.Context, root, manager, expected string, forSharing bool) (*managerHostTarget, error) {
	a.operations.Lock()
	env, owner, startup, err := a.managerHostEnvironmentLocked(root, manager)
	a.operations.Unlock()
	if err != nil {
		return nil, err
	}
	selection, err := readReadyManagerHostSelection(ctx, root, manager, expected)
	if err != nil {
		return nil, err
	}
	evidence, err := readHostReconcileEvidence(ctx, root, manager)
	if err != nil {
		return nil, err
	}
	if manager == "vortex" && (evidence.vortex.ActiveID != evidence.vortex.DeployedID || evidence.vortex.HostBusy) {
		return nil, errManagerHostSelectionChanged
	}
	if err := managerDependencyIssue(a.launchInspect(root, manager, owner)); err != nil {
		return nil, err
	}
	inventory, err := scanModpackWithLinks(root, nil, manager == "vortex")
	if err != nil || inventory.incomplete || len(inventory.warnings) != 0 || len(inventory.files) == 0 {
		return nil, errors.New("Player Sync could not verify the manager's deployed plugins. Review duplicate or unreadable files before hosting.")
	}
	pins, _, err := nextInitializedPins(nil, inventory)
	if err != nil {
		return nil, err
	}
	deployment := managerHostDeployment(evidence, manager)
	if forSharing {
		a.operations.Lock()
		pins, err = a.managerHostRolesLocked(root, pins, startup, manager, deployment.profile)
		a.operations.Unlock()
		if err != nil {
			return nil, err
		}
	}
	if err := a.attestInitializedPins(ctx, root, manager, initializedManagerProfile{}, deployment, nil, pins, inventory); err != nil {
		return nil, err
	}
	review := hostDispatchReview{
		manager: manager, owner: owner, evidence: evidence, files: inventory.files,
		profile: packProfile{ID: "manager-launch", Name: "Manager deployment", Items: pins},
	}
	var manifest sessionManifest
	if forSharing {
		manifest, err = a.reviewHostInvitationManifest(ctx, root, manager, pins)
		if err != nil {
			return nil, errors.New(hostManifestBlocker(err))
		}
	}
	target := &managerHostTarget{
		hostDispatchReview: review, root: root, selection: selection, environment: env, manifest: manifest, forSharing: forSharing,
	}
	if err := a.verifyManagerHostTarget(ctx, target); err != nil {
		return nil, err
	}
	if forSharing {
		a.flag("Manager Host targets verified", "info", "Verified the current manager deployment and its Steam invitation files.")
	} else {
		a.flag("Manager Play targets verified", "info", "Verified the current manager deployment for local play.")
	}
	return target, nil
}

func (a *App) verifyManagerHostTarget(ctx context.Context, target *managerHostTarget) error {
	a.operations.Lock()
	defer a.operations.Unlock()
	return a.verifyManagerHostTargetLocked(ctx, target)
}

func (a *App) verifyManagerHostTargetLocked(ctx context.Context, target *managerHostTarget) error {
	root := target.root
	env, owner, startup, err := a.managerHostEnvironmentLocked(root, target.manager)
	if err != nil || !samePackEnvironment(target.environment, env) || target.owner != owner {
		return errManagerHostSelectionChanged
	}
	if err := managerDependencyIssue(a.launchInspect(root, target.manager, owner)); err != nil {
		return err
	}
	if err := target.verify(ctx, root, env, packActivation{Active: &target.profile}, owner); err != nil {
		return err
	}
	if target.forSharing {
		basePins := slices.Clone(target.profile.Items)
		for index := range basePins {
			basePins[index].Role = capturedPackRole(basePins[index])
		}
		roles, err := a.managerHostRolesLocked(root, basePins, startup, target.manager, managerHostDeployment(target.evidence, target.manager).profile)
		if err != nil {
			return err
		}
		if !slices.Equal(roles, target.profile.Items) {
			return errors.New("The saved sharing restrictions changed. Review the active profile and retry Host.")
		}
	}
	if _, err := readReadyManagerHostSelection(ctx, root, target.manager, target.selection.Selection); err != nil {
		return err
	}
	return nil
}

func (a *App) dispatchManagerHostLaunch(ctx context.Context, job *hostLaunchJob) (string, string) {
	root, manager := job.form.Root, job.form.Manager
	a.flag("Manager Host reviews started", "info", "Checking the mod manager's active deployment before hosting.")
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return "blocked", "Close Planet Crafter before starting Host from the manager profile."
	}
	var target *managerHostTarget
	if job.prepared != nil {
		target = job.prepared.review
	} else {
		var err error
		target, err = a.reviewManagerHostTargetForSelection(ctx, root, manager, job.form.Selection)
		if err != nil {
			a.noteManagerHostRepair(job, err)
			a.flag("Manager Host reviews blocked", "warn", err.Error())
			return "blocked", err.Error()
		}
	}
	if err := a.checkProvisionLaunch(root, manager); err != nil {
		return "blocked", err.Error()
	}
	proof, err := proveHostRuntime(ctx, root, manager, target.profile.Items, target.files)
	if err != nil {
		return "blocked", err.Error()
	}
	a.auditRuntimeInventory("The reviewed manager Host launch", proof)
	if !a.launchMu.TryLock() {
		return "blocked", "A Steam launch or deployment is already in progress. Retry Host when it finishes."
	}
	defer a.launchMu.Unlock()
	if !a.lastLaunch.IsZero() && time.Since(a.lastLaunch) < modpackLaunchCooldown {
		return "blocked", "Steam recently received a launch. Wait for Planet Crafter to open."
	}
	command, err := a.launchCommand(root, manager)
	if err != nil {
		return "blocked", err.Error()
	}
	read := func() (packEnvironment, packActivation, string, error) {
		env, owner, _, err := a.managerHostEnvironmentLocked(root, manager)
		return env, packActivation{Active: &target.profile}, owner, err
	}
	guard := func(context.Context, packEnvironment, packActivation, string) error {
		if err := managerDependencyIssue(a.launchInspect(root, manager, target.owner)); err != nil {
			a.noteManagerHostRepair(job, err)
			return err
		}
		if job.prepared != nil {
			if err := a.verifyPreflightHost(ctx, root, manager, &target.profile, job.prepared.offer); err != nil {
				return err
			}
		} else if err := a.verifyHostSession(ctx, root, manager, target.profile.Items, target.manifest); err != nil {
			return errors.New(hostLaunchManifestChanged)
		}
		if err := a.verifyManagerHostTargetLocked(ctx, target); err != nil {
			a.noteManagerHostRepair(job, err)
			a.flag("Manager Host dispatch rechecks blocked", "warn", err.Error())
			return err
		}
		return checkVortexDispatchIdle(root, manager)
	}
	recheck := func() error {
		if err := target.verifyManager(ctx, root, manager); err != nil {
			a.flag("Manager Host dispatch rechecks blocked", "warn", err.Error())
			return err
		}
		if _, err := readReadyManagerHostSelection(ctx, root, manager, target.selection.Selection); err != nil {
			a.flag("Manager Host dispatch rechecks blocked", "warn", err.Error())
			return err
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if !a.hostLaunchScopeLocked(job) || ctx.Err() != nil || a.sessionOwnsLaunchLocked() {
			return errManagerHostSelectionChanged
		}
		job.managerReview = target
		job.expected, job.priorSession, job.dispatched = proof.expected, a.bindings.Session, time.Now()
		job.assistantFiles = target.files
		a.counters["Manager Host dispatch rechecks passed"]++
		a.hostLaunchPhaseLocked(job, "starting", fmt.Sprintf("Verified %d expected plugin hashes from the active manager profile. Starting Planet Crafter through Steam.", len(proof.expected)))
		return nil
	}
	return a.finishModpackLaunchWithTarget(ctx, modpackLaunchForm{Root: root}, target.environment, command, nil, guard, read, recheck, nil)
}

type soloManagerLaunchProof struct {
	selection    managerSelection
	expected     map[string]bool
	priorSession string
	deadline     time.Time
}

func validManagerSoloLaunch(form modpackLaunchForm) bool {
	return form.Source == "manager" && form.Root != "" && supportedInitializationManager(form.Manager) &&
		modpackSHA256Pattern.MatchString(form.Selection) && form.Revision == "" && form.Generation == "" &&
		!form.Guest && !form.Play
}

// The launch handler already holds launchMu. Local Play uses the same
// read-only ownership and deployment proof without creating an invite target.
func (a *App) launchManagerSolo(ctx context.Context, form modpackLaunchForm) (string, string, string) {
	a.mu.Lock()
	sessionBusy := a.hostLaunchActiveLocked() || !preflightFinished(a.preparation)
	a.mu.Unlock()
	if sessionBusy {
		return "blocked", "Finish multiplayer preparation before starting local Play.", ""
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return "running", "Close Planet Crafter before starting local Play from the selected manager profile.", ""
	}
	if !form.DryRun && !a.lastLaunch.IsZero() && time.Since(a.lastLaunch) < modpackLaunchCooldown {
		return "blocked", "Steam recently received a launch. Wait for Planet Crafter to open.", ""
	}
	target, err := a.reviewManagerTarget(ctx, form.Root, form.Manager, form.Selection, false)
	if err != nil {
		return "blocked", err.Error(), managerLaunchRepair(err)
	}
	if err := a.checkProvisionLaunch(form.Root, form.Manager); err != nil {
		return "blocked", err.Error(), ""
	}
	if err := managerDependencyIssue(a.launchInspect(form.Root, form.Manager, target.owner)); err != nil {
		return "blocked", err.Error(), managerLaunchRepair(err)
	}
	command, err := a.launchCommand(form.Root, form.Manager)
	if err != nil {
		return "manager", err.Error(), ""
	}

	var proof runtimeInventory
	if !form.DryRun {
		files := make([]sessionFile, 0, len(target.profile.Items))
		for _, pin := range target.profile.Items {
			files = append(files, sessionFile{Path: sessionHostDir + pin.ID + ".dll", SHA256: pin.SHA256})
		}
		proof, err = proveDeployedRuntime(ctx, form.Root, form.Manager, target.files, files)
		if err != nil {
			return "blocked", err.Error(), "inventory"
		}
		a.auditRuntimeInventory("The reviewed manager Play launch", proof)
	}
	read := func() (packEnvironment, packActivation, string, error) {
		env, owner, _, err := a.managerHostEnvironmentLocked(form.Root, form.Manager)
		return env, packActivation{Active: &target.profile}, owner, err
	}
	repair := ""
	guard := func(context.Context, packEnvironment, packActivation, string) error {
		if err := a.verifyManagerHostTargetLocked(ctx, target); err != nil {
			repair = managerLaunchRepair(err)
			return err
		}
		return checkVortexDispatchIdle(form.Root, form.Manager)
	}
	recheck := func() error {
		if err := target.verifyManager(ctx, form.Root, form.Manager); err != nil {
			return err
		}
		_, err := readReadyManagerHostSelection(ctx, form.Root, form.Manager, target.selection.Selection)
		return err
	}
	publish := func(now time.Time) error {
		if a.hostLaunchActiveLocked() || !preflightFinished(a.preparation) {
			return errors.New("Multiplayer preparation started before local Play. Finish that preparation first.")
		}
		a.managerFollow.solo = &soloManagerLaunchProof{
			selection: target.selection, expected: proof.expected, priorSession: a.bindings.Session,
			deadline: now.Add(nativeStartupTimeout),
		}
		return nil
	}
	status, message := a.finishModpackLaunchWithTarget(ctx, form, target.environment, command, nil, guard, read, recheck, publish)
	return status, message, repair
}

// The Steam bridge route has authenticated the game and installation.
// Never label a launch as loaded merely because Steam opened a process.
func (a *App) observeSoloManagerLaunchBridgeLocked(bridge steamInviteBridgeForm, now time.Time) {
	solo := a.managerFollow.solo
	if solo == nil {
		return
	}
	root := a.config.Root
	if !now.Before(solo.deadline) || root != solo.selection.Root ||
		selectedManager(a.config, root) != solo.selection.Manager || a.runtimeRoot != "" {
		a.managerFollow.solo = nil
		a.counters["Manager Play loaded proof unresolved"]++
		return
	}
	if bridge.Session == "" || bridge.Session == solo.priorSession || len(bridge.Loaded) == 0 {
		return
	}
	if !steamInviteMatches(bridge.Loaded, solo.expected) {
		a.counters["Manager Play loaded proof mismatches"]++
		return
	}
	a.managerFollow.solo = nil
	a.recordLoadedManagerSelectionLocked(solo.selection, bridge.Session)
	a.counters["Manager Play loaded proofs verified"]++
	a.record(event{now.UTC(), "info", "Player Sync", "Planet Crafter reported the verified manager profile's loaded plugins."})
}
