package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/assembly"
)

var errVortexNoMisplacedDLLs = errors.New("The verified Vortex profile has no misplaced BepInEx plugins.")

type vortexReconcileSource struct {
	template templateSource
	game     vortexGameProfiles
	label    string
	archives map[string]vortexReconcileArchive
}

func readVortexReconcileSource(ctx context.Context, directory, root, instance, profileID string, now time.Time) (vortexReconcileSource, error) {
	var result vortexReconcileSource
	if !vortexInventoryAbsolute(root) || !strings.EqualFold(filepath.Base(root), "BepInEx") ||
		!vortexProfileIDPattern.MatchString(instance) || !vortexProfileIDPattern.MatchString(profileID) {
		return result, errors.New("Select the exact Vortex profile and installation before preparing a copy.")
	}
	game, view := loadVortexProfileGame(directory, filepath.Dir(root), now)
	if !view.Fresh || game.Instance != instance || game.ActiveID != profileID ||
		game.HostBusy || !isVortexInventoryInstallation(game) {
		return result, errors.New("Open Vortex and wait for the selected active profile inventory to refresh.")
	}
	snapshot, err := readVortexInventorySnapshot(ctx, directory, game, view)
	if err != nil {
		return result, errors.New("The Vortex package selection could not be verified against a fresh connector snapshot.")
	}
	scope, ok := scopedVortexInventoryGame(game, snapshot)
	if !ok {
		return result, errors.New("The Vortex package selection does not match this installation and instance.")
	}
	var selected *vortexProfileInventoryProfile
	for i := range scope.Profiles {
		row := &scope.Profiles[i]
		if !strings.EqualFold(row.ID, profileID) {
			continue
		}
		if selected != nil || row.ID != profileID || row.Omitted != 0 || row.Mods == nil {
			return result, errors.New("The Vortex connector reported an ambiguous or incomplete selection.")
		}
		selected = row
	}
	if selected == nil {
		return result, errors.New("The selected Vortex profile has no current package inventory.")
	}
	matchingName := false
	for _, row := range game.Profiles {
		if row.ID == profileID && row.Name == selected.Name {
			matchingName = true
		}
	}
	if !matchingName {
		return result, errors.New("The selected Vortex profile changed while reading the connector.")
	}
	packages := make(map[string]vortexProfileInventoryPackage, len(scope.Packages))
	folders := make(map[string]int)
	for _, pkg := range scope.Packages {
		key := strings.ToLower(pkg.ID)
		if !vortexInventoryPackageID(pkg.ID) || packages[key].ID != "" {
			return result, errors.New("Vortex reported ambiguous package IDs.")
		}
		packages[key] = pkg
		folders[strings.ToLower(pkg.InstallationPath)]++
	}
	result.game, result.label = game, selected.Name
	result.template = templateSource{Schema: 1, Updated: snapshot.UpdatedMS, Instance: instance, Profile: profileID, Scope: game.HostScope}
	result.archives = make(map[string]vortexReconcileArchive)
	seen := make(map[string]bool)
	for _, choice := range selected.Mods {
		key := strings.ToLower(choice.ID)
		if !vortexInventoryPackageID(choice.ID) || seen[key] || choice.Enabled == nil {
			return vortexReconcileSource{}, errors.New("Vortex reported ambiguous package selections.")
		}
		seen[key] = true
		if !*choice.Enabled {
			continue
		}
		pkg := packages[key]
		folder := strings.ToLower(pkg.InstallationPath)
		if pkg.ID != choice.ID || folders[folder] != 1 || !vortexRelative(pkg.InstallationPath) ||
			strings.ContainsAny(pkg.InstallationPath, "/\\:") {
			return vortexReconcileSource{}, errors.New("An enabled Vortex package lacks an unambiguous local staging folder.")
		}
		result.template.Mods = append(result.template.Mods, templateMod{ID: pkg.ID, Folder: pkg.InstallationPath, Version: pkg.Version})
		result.archives[folder] = vortexReconcileArchive{packageID: pkg.ID, archiveID: pkg.ArchiveID}
	}
	if len(result.template.Mods) == 0 || len(result.template.Mods) > modpackMaxEntries {
		return vortexReconcileSource{}, errors.New("Select a supported, nonempty Vortex profile to prepare a copy.")
	}
	slices.SortFunc(result.template.Mods, func(a, b templateMod) int { return strings.Compare(a.ID, b.ID) })
	return result, nil
}

type vortexVerifiedPreparation struct {
	source        vortexReconcileSource
	reconciled    vortexReconciledFiles
	catalogueHome string
}

func readVortexVerifiedPreparation(ctx context.Context, root, instance, profileID string) (vortexVerifiedPreparation, error) {
	var prep vortexVerifiedPreparation
	config, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(config) {
		return prep, errors.New("The local Vortex connector directory is unavailable.")
	}
	directory := filepath.Join(config, "PlanetCrafterPlayerSync")
	prep.catalogueHome = filepath.Join(directory, "Managed")
	prep.source, err = readVortexReconcileSource(ctx, directory, root, instance, profileID, time.Now())
	if err != nil {
		return prep, err
	}
	downloads, err := openVortexArchiveDownloads()
	if err != nil {
		return prep, err
	}
	if downloads != nil {
		defer downloads.Close()
	}
	prep.reconciled, err = reconcileVortexFiles(ctx, root, prep.source.template, prep.source.game, prep.source.archives, downloads)
	if err != nil {
		return prep, err
	}
	now, err := readVortexReconcileSource(ctx, directory, root, instance, profileID, time.Now())
	if err != nil || !sameHostVortexProfile(prep.source.game, now.game) ||
		prep.source.template.Scope != now.template.Scope || !slices.Equal(prep.source.template.Mods, now.template.Mods) ||
		!maps.Equal(prep.source.archives, now.archives) {
		return prep, errors.New("The Vortex selection changed during verification. Refresh it and try again.")
	}
	return prep, nil
}

func (a *App) prepareVortexVerifiedProfile(ctx context.Context, root, instance, profileID string, requireRecovery ...bool) (nativeProfile, error) {
	var empty nativeProfile
	prep, err := readVortexVerifiedPreparation(ctx, root, instance, profileID)
	if err != nil {
		a.flag("Vortex isolated preparations refused", "warn", "An isolated Vortex preparation could not verify current source files.")
		return empty, err
	}
	if len(requireRecovery) > 0 && requireRecovery[0] && len(prep.reconciled.recovered) == 0 {
		a.flag("Vortex isolated preparations unnecessary", "info", "No misplaced plugins required an isolated Vortex preparation.")
		return empty, errVortexNoMisplacedDLLs
	}
	home := filepath.Join(a.dir, "Managed")
	plan, keys, unknown, err := vortexVerifiedPlan(ctx, home, prep)
	if err != nil {
		return empty, err
	}
	if err := openVortexPreparationDestination(a.dir); err != nil {
		return empty, err
	}
	if stored, ok := reusedVortexPreparation(ctx, home, prep, keys, plan); ok {
		a.flag("Vortex isolated preparations reused", "info", "Reused the verified isolated Vortex profile.")
		return stored, nil
	}
	for i, item := range plan {
		if err := storeVortexPreparationPackage(ctx, home, item, prep.reconciled.groups[item.Label]); err != nil {
			return empty, err
		}
		// The label identifies the selected Vortex package until its files are stored.
		plan[i].Label = "Vortex package"
	}
	now := time.Now()
	label := strings.TrimSpace(prep.source.label)
	if runes := []rune(label); len(runes) > 38 {
		label = string(runes[:38])
	}
	result := nativeProfile{SourceID: profileID, Instance: instance, Mods: prep.source.template.Mods,
		Recovered: prep.reconciled.recovered, Created: now.Unix()}
	result, err = nativeMaterialize(ctx, home, "", label+" · "+now.Format("2006-01-02 15:04:05"), plan, result)
	if err != nil {
		a.flag("Vortex isolated preparations failed", "warn", "The staged Vortex package set could not be materialized.")
		return empty, err
	}
	a.mu.Lock()
	a.counters["Vortex staged packages matched local archives"] += uint64(prep.reconciled.archiveMatches)
	a.counters["Vortex staged packages without a local archive"] += uint64(prep.reconciled.archiveUnchecked)
	a.counters["Vortex staged packages without stored plugin metadata"] += uint64(unknown)
	a.counters["Vortex misplaced plugins recovered"] += uint64(len(result.Recovered))
	a.counters["Vortex identical overlapping staged DLLs verified"] += uint64(prep.reconciled.overlaps)
	a.mu.Unlock()
	if prep.reconciled.archiveUnchecked != 0 {
		a.flag("Vortex archive proof incomplete", "info", "Some Vortex packages were verified by staging ownership and deployed bytes without a matching local ZIP.")
	}
	if unknown != 0 {
		a.flag("Vortex dependency metadata incomplete", "info", "Some staged packages could not be checked against stored plugin dependency metadata. Runtime verification is still required.")
	}
	a.flag("Vortex isolated preparations completed", "info", "Prepared a verified inactive Vortex snapshot without changing Vortex or the game installation.")
	return result, nil
}

func (a *App) verifyVortexVerifiedProfile(ctx context.Context, root, instance, profileID string, prepared nativeProfile) error {
	prep, err := readVortexVerifiedPreparation(ctx, root, instance, profileID)
	if err != nil {
		return err
	}
	_, keys, _, err := vortexVerifiedPlan(ctx, filepath.Join(a.dir, "Managed"), prep)
	if err != nil {
		return err
	}
	storedKeys := slices.Clone(prepared.Keys)
	slices.Sort(storedKeys)
	if prepared.Instance != instance || prepared.SourceID != profileID || !slices.Equal(keys, storedKeys) ||
		!slices.Equal(prep.source.template.Mods, prepared.Mods) || !slices.Equal(prep.reconciled.recovered, prepared.Recovered) {
		return errors.New("The Vortex profile or staged contents changed. Prepare a new snapshot before launching.")
	}
	return ctx.Err()
}

func vortexVerifiedPlan(ctx context.Context, home string, prep vortexVerifiedPreparation) ([]nativePackage, []string, int, error) {
	bundle, err := checkCompiledBridge()
	if err != nil || bundle.Version != DesktopVersion || !managedLocalDLL(bundle.DLL) {
		return nil, nil, 0, errors.New("This build does not have a matching verified Player Sync bridge to stage.")
	}
	var plan []nativePackage
	var keys []string
	var replaced, unknown int
	var menu, addon, patcher string
	for _, mod := range prep.source.template.Mods {
		owner := strings.ToLower(mod.Folder)
		files := prep.reconciled.groups[owner]
		if len(files) == 0 {
			continue
		}
		item := nativePackage{Label: owner, Base: true, Files: make(map[string]string, len(files))}
		for member, data := range files {
			digest := setupDigest(data)
			item.Files[member] = digest
			switch strings.ToLower(path.Base(member)) {
			case "modconfmenu.dll":
				menu = digest
			case "modconfmenu.addon.dll":
				addon = digest
			case "modconfmenu.patcher.dll":
				patcher = digest
			}
		}
		item.Key = nativeKey(item.Files)
		item.Plugins = cachedVortexPackageMetadata(ctx, item, home, prep.catalogueHome)
		var declaresPlugin bool
		for member, data := range files {
			if !strings.HasPrefix(strings.ToLower(member), "plugins/") || !strings.EqualFold(path.Ext(member), ".dll") {
				continue
			}
			if plugin, err := assembly.Inspect(data); err != nil || plugin {
				declaresPlugin = true
			}
			if !strings.EqualFold(path.Base(member), bridgeDLL) {
				continue
			}
			files[member] = bundle.DLL
			item.Files[member] = bundle.DLLSHA
			item.Plugins = slices.DeleteFunc(item.Plugins, func(plugin nativePlugin) bool { return strings.EqualFold(plugin.ID, "local.planetcrafter.playersync") })
			item.Plugins = append(item.Plugins, nativePlugin{File: bridgeDLL, ID: "local.planetcrafter.playersync", Name: "PlanetCrafter Player Sync", Version: DesktopVersion})
			replaced++
		}
		item.Key = nativeKey(item.Files)
		if declaresPlugin && len(item.Plugins) == 0 {
			unknown++
		}
		plan = append(plan, item)
		keys = append(keys, item.Key)
	}
	if replaced != 1 || menu == "" || validateSessionMenuBuild(menu, addon, patcher) != nil {
		return nil, nil, 0, errors.New("The selected Vortex profile does not contain one Player Sync bridge and a consistent ModConfMenu build.")
	}
	slices.Sort(keys)
	for i := 1; i < len(keys); i++ {
		if keys[i] == keys[i-1] {
			return nil, nil, 0, errors.New("The Vortex profile includes duplicate portable package contents.")
		}
	}
	ordered, err := resolveNative(nativeCatalog{Packages: plan}, keys)
	return ordered, keys, unknown, err
}

func cachedVortexPackageMetadata(ctx context.Context, item nativePackage, homes ...string) []nativePlugin {
	for _, home := range homes {
		dir, err := openVortexAbsoluteDirectory(home)
		if err != nil {
			continue
		}
		cached := readManagedInventoryPackage(ctx, dir, item.Key)
		dir.Close()
		if cached.Key == item.Key && maps.Equal(cached.Files, item.Files) {
			if _, err := nativeVerify(filepath.Join(home, "packages", item.Key), cached); err == nil {
				return cached.Plugins
			}
		}
	}
	return nil
}

func openVortexPreparationDestination(dir string) error {
	app, err := openVortexAbsoluteDirectory(dir)
	if err != nil {
		return errors.New("The Player Sync application directory is unavailable or redirected.")
	}
	defer app.Close()
	for _, name := range []string{"Managed", "Managed/packages", "Managed/profiles"} {
		if err := localInstallDirectory(app, name, true); err != nil {
			return errors.New("The Managed profile storage is unavailable or redirected.")
		}
	}
	return nil
}

func storeVortexPreparationPackage(ctx context.Context, home string, item nativePackage, files nativeFiles) error {
	item.Label = "Vortex package"
	return storeVerifiedNativePackage(ctx, home, item, files)
}

// Callers verify their package source and prepare the private Managed folder.
// Publishing adds an immutable package indexed by the exact reviewed files.
func storeVerifiedNativePackage(ctx context.Context, home string, item nativePackage, files nativeFiles) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(files) == 0 || len(files) != len(item.Files) || item.Key != nativeKey(item.Files) {
		return errors.New("The verified package changed before it could be staged.")
	}
	target := filepath.Join(home, "packages", item.Key)
	if _, err := os.Lstat(target); !errors.Is(err, os.ErrNotExist) {
		dir, err := openVortexAbsoluteDirectory(home)
		if err != nil {
			return err
		}
		defer dir.Close()
		stored := readManagedInventoryPackage(ctx, dir, item.Key)
		if stored.Key != item.Key || !maps.Equal(stored.Files, item.Files) {
			return errors.New("A stored package index does not match the reviewed files.")
		}
		_, err = nativeVerify(target, stored)
		return err
	}
	temp, err := os.MkdirTemp(home, "package-stage-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp)
	dest, err := os.OpenRoot(temp)
	if err != nil {
		return err
	}
	defer dest.Close()
	for member, data := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		if syncDigest(data) != item.Files[member] {
			return errors.New("The verified package changed before it could be staged.")
		}
		if err := nativeWrite(dest, member, data); err != nil {
			return err
		}
	}
	raw, err := json.Marshal(item)
	if err != nil {
		return err
	}
	if err := nativeWrite(dest, "package.json", raw); err != nil {
		return err
	}
	if err := dest.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return publishNative(temp, target)
}

func reusedVortexPreparation(ctx context.Context, home string, prep vortexVerifiedPreparation, keys []string, plan []nativePackage) (nativeProfile, bool) {
	dir, err := openVortexAbsoluteDirectory(home)
	if err != nil {
		return nativeProfile{}, false
	}
	defer dir.Close()
	profiles, err := dir.Open("profiles")
	if err != nil {
		return nativeProfile{}, false
	}
	defer profiles.Close()
	entries, err := profiles.ReadDir(modpackMaxEntries)
	if len(entries) == 0 && err != nil {
		return nativeProfile{}, false
	}
	for _, row := range entries {
		if ctx.Err() != nil {
			break
		}
		if !row.IsDir() || !packProfileIDPattern.MatchString(row.Name()) {
			continue
		}
		folder := "profiles/" + row.Name()
		raw, err := sessionSourceFile(ctx, dir, nil, folder+"/profile.json", managedInventoryRecordLimit)
		var found nativeProfile
		if err != nil || json.Unmarshal(raw, &found) != nil ||
			found.SourceID != prep.source.template.Profile || found.Instance != prep.source.template.Instance ||
			!slices.Equal(found.Mods, prep.source.template.Mods) || !slices.Equal(found.Recovered, prep.reconciled.recovered) {
			continue
		}
		selected := slices.Clone(found.Keys)
		slices.Sort(selected)
		if !slices.Equal(selected, keys) {
			continue
		}
		found.Root = filepath.Join(home, filepath.FromSlash(folder), "BepInEx")
		root, err := openVortexAbsoluteDirectory(found.Root)
		if err != nil {
			continue
		}
		_, valid := verifyManagedInventory(ctx, root, found.Root, plan)
		root.Close()
		if valid {
			return found, true
		}
	}
	return nativeProfile{}, false
}
