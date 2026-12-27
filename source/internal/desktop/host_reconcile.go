package desktop

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"time"
)

type hostReconcileApply func(context.Context) error

type hostReconcileInventory struct {
	deployed modpackInventory
	plan     packPlan
}

type hostReconcileEvidence struct {
	vortex vortexGameProfiles
	r2     hostR2Profile
}

// A completed reconcile retains the exact reviewed deployment. The launch
// boundary compares it again instead of trusting a later, different profile.
type hostDispatchReview struct {
	manager, owner string
	profile        packProfile
	evidence       hostReconcileEvidence
	files          map[string]modpackLocal
}

func (r hostDispatchReview) verifyManager(ctx context.Context, root, selected string) error {
	manager, err := hostReconcileManager(root, selected)
	if err != nil || manager != r.manager {
		return errors.New("Deployment ownership changed before Steam launch. Review Game setup and retry Host.")
	}
	evidence, err := readHostReconcileEvidence(ctx, root, manager)
	if err != nil || !r.evidence.sameAs(evidence, manager) {
		return errors.New("The manager's active profile or package records changed before Steam launch.")
	}
	if manager == "vortex" && evidence.vortex.DeployedID != evidence.vortex.ActiveID {
		return errors.New("Vortex no longer shows the reviewed profile as deployed. Finish deployment before retrying Host.")
	}
	return ctx.Err()
}

func (r hostDispatchReview) verify(ctx context.Context, root string, env packEnvironment, active packActivation, owner string) error {
	if owner != r.owner || active.Active == nil || !samePackTarget(r.profile, *active.Active) {
		return errors.New("The selected ModPack profile or bridge owner changed before Steam launch.")
	}
	if err := r.verifyManager(ctx, root, env.manager); err != nil {
		return err
	}
	current, err := scanModpackWithLinks(root, nil, r.manager == "vortex")
	if err != nil || current.incomplete || len(current.warnings) != 0 || !maps.Equal(r.files, current.files) {
		return errors.New("The exact host inventory changed before Steam launch. Check the deployment and retry Host.")
	}
	return r.verifyManager(ctx, root, env.manager)
}

func readHostReconcileEvidence(ctx context.Context, root, manager string) (result hostReconcileEvidence, err error) {
	switch manager {
	case "vortex":
		result.vortex, err = readVortexProfileGame(filepath.Dir(root))
		if err == nil && result.vortex.ActiveID == "" {
			err = errors.New("Vortex did not report an active Planet Crafter profile.")
		}
	case "r2modman", "thunderstore":
		result.r2, err = hostR2ReadProfile(ctx, root, manager)
	}
	return result, err
}

func (e hostReconcileEvidence) sameAs(now hostReconcileEvidence, manager string) bool {
	switch manager {
	case "vortex":
		return sameHostVortexProfile(e.vortex, now.vortex) && e.vortex.HostScope == now.vortex.HostScope
	case "r2modman", "thunderstore":
		return e.r2.identity != nil && now.r2.identity != nil && os.SameFile(e.r2.identity, now.r2.identity) &&
			e.r2.location == now.r2.location && e.r2.profile == now.r2.profile && e.r2.metadata == now.r2.metadata
	}
	return true
}

func hostImplicitPlugin(row packPlanEntry) bool {
	if row.Status != "extra" || !modpackSHA256Pattern.MatchString(row.InstalledSHA256) {
		return false
	}
	if approvedViewer(row.ID, row.InstalledSHA256) {
		return true
	}
	dest := sessionHostDir + row.ID + ".dll"
	switch row.ID {
	case modpackID(bridgeDLL):
		return launchBridgeVersion(setupInspection{InstalledSHA256: row.InstalledSHA256}) != ""
	case "modconfmenu":
		return true
	case "modconfmenu.addon":
		dest = sessionMenuDir + row.ID + ".dll"
	}
	return sessionKnownCompanion(sessionFile{Path: dest, SHA256: row.InstalledSHA256})
}

// Manager choice controls ownership. ModConfMenu can sit on top of Vortex;
// the Vortex deployment still owns the files in that case.
func hostReconcileManager(root, selected string) (string, error) {
	switch selected {
	case "vortex":
		return selected, nil
	case "modconfmenu":
		if setupVortexMarkers(root) {
			return "vortex", nil
		}
		if _, facts := currentVortexProfileGame(filepath.Dir(root)); facts.Fresh || len(facts.Profiles) != 0 {
			return "vortex", nil
		}
	case "r2modman", "thunderstore":
		if setupVortexMarkers(root) {
			return "", errors.New("Vortex deployment evidence conflicts with the selected manager. Review Game setup.")
		}
		return selected, nil
	case "manual":
		if _, facts := currentVortexProfileGame(filepath.Dir(root)); facts.Fresh || len(facts.Profiles) != 0 {
			return "", errors.New("Vortex lists this game folder. Confirm its deployment ownership in Game setup before hosting.")
		}
	default:
		return "", errors.New("Choose the manager that owns this installation before hosting.")
	}
	if err := checkManagerEvidence(root); err != nil {
		return "", errors.New("The selected installation has another manager's deployment metadata. Review Game setup.")
	}
	return selected, nil
}

func inspectHostReconcile(root, manager string, target []packItem, bindings bindingView) (hostReconcileInventory, error) {
	deployed, err := scanModpackWithLinks(root, nil, manager == "vortex")
	if err != nil {
		return hostReconcileInventory{}, errors.New("The deployed host DLLs could not be read.")
	}
	actual := make([]packItem, 0, len(deployed.files))
	for _, id := range sortedModpackIDs(deployed.files) {
		actual = append(actual, packItem{ID: id, SHA256: deployed.files[id].digest})
	}
	plan := withPackScanWarnings(buildPackPlan(target, actual, manager, bindings), deployed.warnings)
	for _, row := range plan.Entries {
		// The ordinary comparison view reports extras without blocking. A
		// host needs the full deployed set to match the active profile.
		switch {
		case row.Status == "installed", row.Status == "excluded", row.Status == "missing" && row.Role == "optional", hostImplicitPlugin(row):
		default:
			plan.Ready = false
		}
	}
	return hostReconcileInventory{deployed, plan}, nil
}

func (a *App) reconcileHostProfile(ctx context.Context, form modpackLaunchForm) (packEnvironment, packActivation, string, error) {
	return a.reconcileHostProfileWith(ctx, form, a.prepareHostReconcile)
}

type hostReconcilePrepare func(context.Context, string, string, []packItem, hostReconcileInventory) (hostReconcileApply, error)

func (a *App) reconcileHostProfileWith(ctx context.Context, form modpackLaunchForm, prepare hostReconcilePrepare) (env packEnvironment, active packActivation, owner string, result error) {
	return a.reconcileHostWithDispatchReview(ctx, form, prepare, nil)
}

func (a *App) reconcileHostWithDispatchReview(ctx context.Context, form modpackLaunchForm, prepare hostReconcilePrepare, reviewed *hostDispatchReview) (env packEnvironment, active packActivation, owner string, result error) {
	a.flag("Host profile checks started", "info", "Checking deployed host DLLs against the active profile.")
	defer func() {
		if result != nil {
			a.flag("Host profile reconciliation blocked", "warn", "The host installation did not reach the verified active profile. See the host launch status.")
		}
	}()
	if err := ctx.Err(); err != nil {
		return env, active, owner, err
	}
	env, active, owner, result = a.readLaunchTarget(form)
	if result != nil {
		return env, active, owner, result
	}
	manager, err := hostReconcileManager(form.Root, env.manager)
	if err != nil {
		return env, active, owner, err
	}
	evidence, err := readHostReconcileEvidence(ctx, form.Root, manager)
	if err != nil {
		return env, active, owner, err
	}
	target := *active.Active
	target.Items = slices.Clone(target.Items)
	current, err := inspectHostReconcile(form.Root, manager, target.Items, env.bindings)
	if err != nil {
		return env, active, owner, err
	}
	confirm := func() error {
		now, activation, currentOwner, err := a.readLaunchTargetLocked(form)
		if err != nil || !samePackEnvironment(env, now) || activation.Active == nil ||
			!samePackTarget(target, *activation.Active) || currentOwner != owner {
			return errors.New("The selected installation or active host profile changed. Select Host again.")
		}
		currentManager, err := hostReconcileManager(form.Root, env.manager)
		if err != nil || currentManager != manager {
			return errors.New("Deployment ownership changed during the host profile check.")
		}
		currentEvidence, err := readHostReconcileEvidence(ctx, form.Root, manager)
		if err != nil || !evidence.sameAs(currentEvidence, manager) {
			return errors.New("The manager's active profile or package records changed during the host profile check.")
		}
		return ctx.Err()
	}
	managerNeedsDeploy := manager == "vortex" && evidence.vortex.DeployedID != evidence.vortex.ActiveID
	if !current.plan.Ready || managerNeedsDeploy {
		a.flag("Host profile repair planned", "info", "The deployed host profile needs exact-build reconciliation.")
		change, err := prepare(ctx, form.Root, manager, target.Items, current)
		if err != nil {
			return env, active, owner, err
		}
		if err := a.applyHostReconcile(ctx, manager, confirm, change); err != nil {
			return env, active, owner, err
		}
		current, err = inspectHostReconcile(form.Root, manager, target.Items, env.bindings)
		if err != nil {
			return env, active, owner, err
		}
		if !current.plan.Ready {
			return env, active, owner, errors.New("The manager did not deploy the exact active host profile. Review missing, mismatched, or extra DLLs before launching.")
		}
		a.flag("Host profile repairs verified", "info", "Read back the exact active host profile after repair.")
	}
	// A cache failure should not block an already verified deployment.
	if err := a.cacheHostPinnedDLLs(ctx, form.Root, manager, target.Items, current.deployed); err != nil {
		a.flag("Host profile cache incomplete", "warn", "Some verified host builds could not be retained for future repairs.")
	}
	a.operations.Lock()
	err = confirm()
	if err == nil && manager == "vortex" {
		if deployed, deployErr := readVortexProfileGame(filepath.Dir(form.Root)); deployErr != nil ||
			deployed.DeployedID != evidence.vortex.ActiveID || !sameHostVortexProfile(evidence.vortex, deployed) ||
			evidence.vortex.HostScope != deployed.HostScope {
			err = errors.New("Vortex did not verify that its selected active profile is deployed.")
		}
	}
	a.operations.Unlock()
	if err != nil {
		return env, active, owner, err
	}
	if reviewed != nil {
		*reviewed = hostDispatchReview{manager: manager, owner: owner, profile: target, evidence: evidence, files: current.deployed.files}
	}
	a.flag("Host profiles verified", "info", "Verified all deployed host DLLs against the active profile.")
	return env, active, owner, nil
}

func (a *App) prepareHostReconcile(ctx context.Context, root, manager string, target []packItem, inventory hostReconcileInventory) (hostReconcileApply, error) {
	switch manager {
	case "vortex":
		return a.prepareVortexHostReconcile(ctx, root, target, inventory.plan)
	case "r2modman", "thunderstore":
		if inventory.deployed.incomplete || len(inventory.deployed.warnings) != 0 {
			return nil, errors.New("Host deployment is incomplete or ambiguous. Review the selected manager profile before repairing it.")
		}
		for _, row := range inventory.plan.Entries {
			switch {
			case row.Status == "installed", row.Status == "missing", row.Status == "mismatch", row.Status == "excluded", hostImplicitPlugin(row):
			default:
				return nil, fmt.Errorf("The selected manager must resolve %s (%s) before repairing pinned DLLs.", row.ID, row.Status)
			}
		}
		if a.checkHostManager != nil {
			return prepareR2HostReconcileWithProcessCheck(ctx, root, manager, target, inventory.plan, a.checkHostManager)
		}
		return prepareR2HostReconcile(ctx, root, manager, target, inventory.plan)
	case "manual", "modconfmenu":
		return a.prepareDirectHostReconcile(ctx, root, target, inventory)
	default:
		return nil, errors.New("There is no verified automatic repair for the selected manager.")
	}
}

func (a *App) applyHostReconcile(ctx context.Context, manager string, confirm func() error, change hostReconcileApply) error {
	if change == nil {
		return errors.New("The manager did not prepare a verified repair.")
	}
	if !a.launchMu.TryLock() {
		return errors.New("A launch is already being checked. Retry hosting once it completes.")
	}
	defer a.launchMu.Unlock()
	a.operations.Lock()
	unlock := true
	defer func() {
		if unlock {
			a.operations.Unlock()
		}
	}()
	if err := confirm(); err != nil {
		return err
	}
	if a.sessionOwnsLaunch() || !a.lastLaunch.IsZero() && time.Since(a.lastLaunch) < modpackLaunchCooldown {
		return errors.New("Finish the existing launch or temporary session before preparing the host profile.")
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return errors.New("Close Planet Crafter before repairing the host profile.")
	}
	if err := confirm(); err != nil {
		return err
	}
	if manager == "vortex" {
		// Vortex revalidates its active deployment when consuming the
		// request. Keep launch serialized during the external operation,
		// without blocking polling or local setup status.
		unlock = false
		a.operations.Unlock()
	}
	if err := change(ctx); err != nil {
		return err
	}
	if !unlock {
		a.operations.Lock()
		unlock = true
	}
	return confirm()
}

func (a *App) hostPinnedDLL(ctx context.Context, item packItem) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if item.ID == "" || !modpackSHA256Pattern.MatchString(item.SHA256) || modpackID(item.ID+".dll") != item.ID {
		return nil, errors.New("The host profile does not pin an exact plugin build.")
	}
	if item.ID == modpackID(bridgeDLL) {
		if bundled, err := checkCompiledBridge(); err == nil && bundled.DLLSHA == item.SHA256 && bundled.Version == DesktopVersion {
			return slices.Clone(bundled.DLL), nil
		}
		return nil, errors.New("The active host profile pins a different Player Sync bridge. Review the profile before hosting.")
	}
	cache, err := a.privateSessionDir(sessionCacheDir, false)
	if err == nil {
		defer cache.Close()
		raw, err := sessionSourceFile(ctx, cache, nil, item.SHA256+".blob", addonDLLLimit)
		if err == nil && syncDigest(raw) == item.SHA256 && managedLocalDLL(raw) {
			return raw, nil
		}
	}
	return nil, fmt.Errorf("No verified copy of the exact pinned %s build is available in Player Sync's local cache.", item.ID)
}

func (a *App) cacheHostPinnedDLLs(ctx context.Context, root, manager string, items []packItem, deployed modpackInventory) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	dir, err := openLocalInstallRoot(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	var links *vortexLinkInventory
	if manager == "vortex" {
		links = currentVortexLinks(dir)
		defer links.close()
	}
	cached := make(map[string][]byte)
	var total int64
	skipped := 0
	for _, item := range items {
		file := deployed.files[item.ID]
		if !packItemEnabled(item, false) || !file.verifiedRead() || file.digest != item.SHA256 ||
			modpackID(path.Base(file.path)) != item.ID || cached[file.digest] != nil {
			continue
		}
		raw, err := sessionSourceFile(ctx, dir, links, file.path, min(addonDLLLimit, sessionMaxBytes-total))
		if err != nil {
			skipped++
			continue
		}
		if !managedLocalDLL(raw) || syncDigest(raw) != item.SHA256 {
			skipped++
			continue
		}
		cached[item.SHA256] = raw
		total += int64(len(raw))
	}
	if len(cached) != 0 {
		if err := a.saveSessionCache(ctx, cached); err != nil {
			return err
		}
		a.flag("Host profile builds cached", "info", fmt.Sprintf("Retained %d exact host DLL builds in the private Player Sync cache.", len(cached)))
	}
	if skipped != 0 {
		return errors.New("some host DLLs changed or are unavailable as portable managed assemblies")
	}
	return nil
}
