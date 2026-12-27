package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// Written only for profiles created by the startup coordinator. The digest
// distinguishes the last captured snapshot from a profile edited locally.
type initializedManagerProfile struct {
	Manager         string `json:"manager"`
	Profile         string `json:"profile"`
	Digest          string `json:"digest"`
	ManagerProfile  string `json:"manager_profile"`
	ManagerMetadata string `json:"manager_metadata,omitempty"`
}

type initializedDeployment struct {
	profile  string
	metadata string
	vortex   vortexGameProfiles
}

func initializedProfileDigest(profile *packProfile) string {
	raw, _ := json.Marshal(profile)
	return setupDigest(raw)
}

// The caller holds operations and has verified the selected manager and loader.
// Direct provisioning still accepts only the reviewed dependency set.
func (a *App) captureInitialManagerProfile(job *initializationJob, root, manager string, library *packLibrary, revision string) (initializedDeployment, string, error) {
	ctx := job.ctx
	deployment, err := readInitializedDeployment(ctx, root, manager)
	if err != nil {
		return initializedDeployment{}, "", err
	}
	inventory, err := scanModpackWithLinks(root, nil, manager == "vortex")
	if err != nil || inventory.incomplete || len(inventory.warnings) != 0 || len(inventory.files) == 0 {
		return initializedDeployment{}, "", errors.New("Cannot create the initial profile until its deployed inventory is verified.")
	}
	pins, _, err := nextInitializedPins(nil, inventory)
	if err != nil {
		return initializedDeployment{}, "", err
	}
	existingPack := false
	for i := range pins {
		if pins[i].ID == modpackID(bridgeDLL) {
			pins[i].Version = DesktopVersion
		}
		existingPack = existingPack || !startupDependency(pins[i].ID)
	}
	if existingPack {
		if err := a.attestInitializedPins(ctx, root, manager, initializedManagerProfile{}, deployment, nil, pins, inventory); err != nil {
			a.flag("Initial manager pack rejected", "warn", err.Error())
			return initializedDeployment{}, "", err
		}
	}
	now, err := readInitializedDeployment(ctx, root, manager)
	if err != nil || now.profile != deployment.profile || now.metadata != deployment.metadata {
		return initializedDeployment{}, "", errors.New("The manager changed its deployment during startup verification.")
	}
	recheck, err := scanModpackWithLinks(root, nil, manager == "vortex")
	if err != nil || recheck.incomplete || len(recheck.warnings) != 0 || !maps.Equal(recheck.files, inventory.files) {
		return initializedDeployment{}, "", errors.New("The manager plugin files changed during startup verification.")
	}
	if err := a.checkInitialization(job); err != nil {
		return initializedDeployment{}, "", err
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return initializedDeployment{}, "", errors.New("Planet Crafter opened while the manager profile was being verified.")
	}
	if err := addInitialPackProfile(library, root, pins); err != nil {
		return initializedDeployment{}, "", err
	}
	newRevision, err := savePackLibrary(a.dir, revision, *library)
	if err != nil {
		return initializedDeployment{}, "", err
	}
	if existingPack {
		a.flag("Initial manager packs captured", "info", "Created a startup profile from the verified manager deployment.")
	} else {
		a.flag("Initial profiles created", "info", "Created a profile for the verified Player Sync installation.")
	}
	return deployment, newRevision, nil
}

func readInitializedDeployment(ctx context.Context, root, manager string) (initializedDeployment, error) {
	switch manager {
	case "vortex":
		game, state := currentVortexProfileGame(filepath.Dir(root))
		if !state.Fresh || game.ActiveID == "" || game.ActiveID != game.DeployedID || game.HostBusy {
			return initializedDeployment{}, errors.New("Wait until Vortex finishes deploying the active Planet Crafter profile.")
		}
		return initializedDeployment{profile: game.ActiveID, metadata: game.HostScope, vortex: game}, nil
	case "r2modman", "thunderstore":
		profile, err := hostR2ReadProfile(ctx, root, manager)
		if err != nil {
			return initializedDeployment{}, err
		}
		return initializedDeployment{profile: profile.profile, metadata: profile.metadata}, nil
	default:
		return initializedDeployment{}, errors.New("The startup profile has no supported manager.")
	}
}

func (a *App) refreshInitializedManagerProfile(ctx context.Context, form modpackLaunchForm, profileID string) (string, error) {
	a.mu.Lock()
	owner, manager := a.config.StartupProfiles[form.Root], selectedManager(a.config, form.Root)
	a.mu.Unlock()
	if owner.Profile == "" || owner.Profile != profileID || owner.Manager != manager {
		return form.Revision, nil
	}
	env, active, _, err := a.readLaunchTarget(form)
	if err != nil {
		return "", err
	}
	if initializedProfileDigest(active.Active) != owner.Digest {
		return form.Revision, nil
	}
	inventory, err := scanModpackWithLinks(form.Root, nil, manager == "vortex")
	if err != nil || inventory.incomplete || len(inventory.warnings) != 0 {
		if len(inventory.warnings) > 0 {
			return "", errors.New("Manager profile refresh: " + inventory.warnings[0])
		}
		return "", errors.New("The manager deployment could not be fully verified for hosting.")
	}
	pins, delta, err := nextInitializedPins(active.Active.Items, inventory)
	if err != nil || !delta {
		return form.Revision, err
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return "", errors.New("Close Planet Crafter before updating its manager profile.")
	}
	deployment, err := readInitializedDeployment(ctx, form.Root, manager)
	if err != nil {
		return "", err
	}
	if deployment.profile != owner.ManagerProfile {
		return "", errors.New("The deployed manager profile changed. Capture and select the new profile in Game setup.")
	}
	if err := a.attestInitializedPins(ctx, form.Root, manager, owner, deployment, active.Active.Items, pins, inventory); err != nil {
		a.flag("Manager profile refresh deferred", "warn", err.Error())
		return "", err
	}
	return a.commitInitializedProfile(ctx, form, env, owner, deployment, inventory, pins)
}

func nextInitializedPins(old []packItem, inventory modpackInventory) ([]packItem, bool, error) {
	previous := packItemsByID(old)
	pins := inventoryPackRows(inventory)
	for i := range pins {
		item := &pins[i]
		if item.SHA256 == "" {
			return nil, false, errors.New("The manager deployment has an unverified plugin.")
		}
		if prior, exists := previous[item.ID]; exists && prior.SHA256 == item.SHA256 {
			*item = prior
			continue
		}
		item.Role = capturedPackRole(*item)
	}
	pins, err := normalizePackItems(pins)
	return pins, !slices.Equal(old, pins), err
}

func (a *App) attestInitializedPins(ctx context.Context, root, manager string, owner initializedManagerProfile, deployment initializedDeployment, old, next []packItem, inventory modpackInventory) error {
	bridge := inventory.files[modpackID(bridgeDLL)]
	bundle, err := checkCompiledBridge()
	if err != nil || bridge.digest != bundle.DLLSHA || inventory.files["modconfmenu"].digest == "" {
		return errors.New("Keep the matching Player Sync bridge and ModConfMenu enabled in the manager profile.")
	}
	if manager != "r2modman" && manager != "thunderstore" {
		return attestInitializedManagerFiles(ctx, root, manager, owner, deployment, old, next, inventory)
	}
	if err := validateInitializedR2Transition(owner, deployment, old, inventory); err != nil {
		return err
	}
	receiptProof, err := attestR2DeployedPlugins(ctx, a.dir, root, manager, old, next, inventory)
	if err != nil {
		return err
	}
	if receiptProof.local > 0 || receiptProof.pruned > 0 {
		a.mu.Lock()
		a.counters["Manager local receipt proofs accepted"] += uint64(receiptProof.local)
		a.counters["Manager pinned deployments with pruned cache accepted"] += uint64(receiptProof.pruned)
		a.mu.Unlock()
	}
	return nil
}

func attestInitializedManagerFiles(ctx context.Context, root, manager string, owner initializedManagerProfile, deployment initializedDeployment, old, next []packItem, inventory modpackInventory) error {
	prior := packItemsByID(old)
	if manager == "vortex" {
		dir, err := os.OpenRoot(root)
		if err != nil {
			return err
		}
		defer dir.Close()
		links := loadVortexLinks(dir, deployment.vortex)
		defer links.close()
		if links == nil {
			return errors.New("Vortex deployment manifests could not be bound to the active profile.")
		}
		hardlinks, err := initializedVortexHardlinks(links, deployment.vortex)
		if err != nil {
			return err
		}
		for file := range links.files {
			if initializedPluginMissing(file, inventory) {
				return errors.New("A plugin declared by Vortex is missing. Deploy the selected profile again.")
			}
		}
		for file := range hardlinks.files {
			if initializedPluginMissing(file, inventory) {
				return errors.New("A plugin declared by Vortex is missing. Deploy the selected profile again.")
			}
		}
		for _, item := range next {
			if prior[item.ID].SHA256 == item.SHA256 {
				continue
			}
			file := inventory.files[item.ID].path
			info, err := dir.Lstat(file)
			if err != nil || !links.knownLeaf(file, info) && !initializedVortexHardlink(hardlinks, file, info) {
				return errors.New("A changed plugin is outside the verified Vortex deployment. Deploy it through Vortex before hosting.")
			}
		}
		return nil
	}
	if err := validateInitializedR2Transition(owner, deployment, old, inventory); err != nil {
		return err
	}
	// Reuse the exact-version cache proof with the installed hash as the
	// requested hash. The returned repair function is never executed.
	target := packPlan{}
	for _, item := range next {
		if prior[item.ID].SHA256 != item.SHA256 {
			target.Entries = append(target.Entries, packPlanEntry{modpackEntry: modpackEntry{
				ID: item.ID, Status: "mismatch", SHA256: item.SHA256, InstalledSHA256: item.SHA256,
			}})
		}
	}
	_, err := prepareR2HostReconcile(ctx, root, manager, next, target)
	return err
}

func validateInitializedR2Transition(owner initializedManagerProfile, deployment initializedDeployment, old []packItem, inventory modpackInventory) error {
	if deployment.metadata == owner.ManagerMetadata {
		return errors.New("The package manager has no record of an installation change. Review changed files before hosting.")
	}
	for _, item := range old {
		if inventory.files[item.ID].copies == 0 {
			return errors.New("A plugin was removed from the manager deployment. Review and capture the new inventory before hosting.")
		}
	}
	return nil
}

func initializedPluginMissing(file string, inventory modpackInventory) bool {
	if !strings.HasPrefix(file, "plugins"+string(filepath.Separator)) ||
		!strings.EqualFold(filepath.Ext(file), ".dll") {
		return false
	}
	entry := inventory.files[modpackID(filepath.Base(file))]
	if entry.aliases != "" {
		for _, p := range strings.Split(entry.aliases, "\x00") {
			if steamPathKey(filepath.FromSlash(p)) == file {
				return false
			}
		}
	}
	return steamPathKey(filepath.FromSlash(entry.path)) != file
}

// Vortex's hardlink deployment can use an ordinary DLL at the destination.
// Scope the proof to the active manager manifest and require identical file
// identity between staging and deployment.
func initializedVortexHardlinks(links *vortexLinkInventory, game vortexGameProfiles) (*vortexLinkInventory, error) {
	hardlinks := &vortexLinkInventory{root: links.root, staging: links.staging, files: map[string]string{}}
	parent, err := openVortexAbsoluteDirectory(filepath.Dir(links.root.Name()))
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	plugins, err := openVortexDirectories(links.root, "plugins")
	if err != nil {
		return nil, err
	}
	defer plugins.Close()
	for _, folder := range []*os.Root{parent, links.root, plugins} {
		names, err := vortexManifestNames(folder)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			manifest, err := readVortexDeployment(folder, name)
			if err != nil || manifest.GameID != game.GameID || manifest.Instance != game.Instance ||
				!sameVortexDirectory(manifest.StagingPath, links.staging.Name()) {
				return nil, errVortexLink
			}
			if manifest.DeploymentMethod == "hardlink_activator" {
				if err := hardlinks.addManifestFiles(folder, manifest); err != nil {
					return nil, err
				}
			}
		}
	}
	return hardlinks, nil
}

func initializedVortexHardlink(links *vortexLinkInventory, file string, info fs.FileInfo) bool {
	if !info.Mode().IsRegular() || bridgeReparse(info) {
		return false
	}
	relative := links.files[steamPathKey(filepath.FromSlash(file))]
	if relative == "" {
		return false
	}
	dir, err := openVortexDirectories(links.staging, filepath.Dir(relative))
	if err != nil {
		return false
	}
	defer dir.Close()
	staged, err := dir.Lstat(filepath.Base(relative))
	return err == nil && staged.Mode().IsRegular() && !bridgeReparse(staged) && sameVortexFile(info, staged)
}

func (a *App) commitInitializedProfile(ctx context.Context, form modpackLaunchForm, env packEnvironment, owner initializedManagerProfile, deployment initializedDeployment, inventory modpackInventory, pins []packItem) (string, error) {
	a.operations.Lock()
	defer a.operations.Unlock()
	current, activation, _, err := a.readLaunchTargetLocked(form)
	if err != nil || !samePackEnvironment(env, current) || initializedProfileDigest(activation.Active) != owner.Digest {
		return "", errors.New("The selected profile changed while the manager deployment was being checked.")
	}
	now, err := readInitializedDeployment(ctx, form.Root, owner.Manager)
	if err != nil || now.profile != deployment.profile || now.metadata != deployment.metadata {
		return "", errors.New("The manager deployment changed during verification.")
	}
	recheck, err := scanModpackWithLinks(form.Root, nil, owner.Manager == "vortex")
	if err != nil || recheck.incomplete || len(recheck.warnings) != 0 || !maps.Equal(recheck.files, inventory.files) {
		return "", errors.New("The manager plugin files changed during verification.")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return "", errors.New("Planet Crafter opened while the manager profile was being verified.")
	}
	library, revision, err := loadPackLibrary(a.dir)
	index := findPackProfile(library.Profiles, owner.Profile)
	if err != nil || revision != form.Revision || index == -1 || initializedProfileDigest(&library.Profiles[index]) != owner.Digest {
		return "", errors.New("The saved startup profile was edited. Review the active ModPack before hosting.")
	}
	update := *activation.Active
	update.Items = pins
	library.Profiles[index] = update
	library.Activations[form.Root] = packActivation{Active: &update, Previous: activation.Active}
	newRevision, err := savePackLibrary(a.dir, revision, library)
	if err != nil {
		return "", err
	}
	a.mu.Lock()
	selection := a.config
	a.mu.Unlock()
	owner.Digest = initializedProfileDigest(&update)
	owner.ManagerMetadata = now.metadata
	selection.StartupProfiles = maps.Clone(selection.StartupProfiles)
	selection.StartupProfiles[form.Root] = owner
	if err := a.save(selection); err != nil {
		a.flag("Manager profile ownership record failed", "warn", "The profile was updated, but Player Sync could not save its ownership record. Automatic refresh is paused.")
		return "", err
	}
	a.mu.Lock()
	a.config = selection
	a.mu.Unlock()
	a.flag("Manager profile refreshed", "info", "Updated the startup ModPack to match the verified manager deployment.")
	a.signalRefresh()
	return newRevision, nil
}
