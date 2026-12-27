package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const modManagerStopFile = "config/modconfmenu.disabled.json"

type modManagerConfigCopy struct {
	path string
	data []byte
}

// Keep the player's F7 settings across profile revisions. Package defaults are
// used for settings that did not exist in the previous profile.
func readModManagerConfigs(ctx context.Context, rootPath string) (map[string]modManagerConfigCopy, error) {
	source, err := openVortexAbsoluteDirectory(rootPath)
	if err != nil {
		return nil, errors.New("The source configuration folder cannot be verified.")
	}
	defer source.Close()
	if _, err := source.Lstat("config"); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	dir, err := openVortexDirectories(source, "config")
	if err != nil {
		return nil, errors.New("The source configuration folder is unreadable or redirected.")
	}
	defer dir.Close()
	entries, err := fs.ReadDir(dir.FS(), ".")
	if err != nil || len(entries) > 2048 {
		return nil, errors.New("The source configuration folder could not be listed within its limit.")
	}
	result := make(map[string]modManagerConfigCopy)
	total := 0
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := "config/" + entry.Name()
		key := strings.ToLower(name)
		if !strings.HasSuffix(key, ".cfg") && key != modManagerStopFile {
			continue
		}
		if !validLocalArchivePath(name) || result[key].path != "" || key == modManagerStopFile && name != key {
			return nil, errors.New("The source includes ambiguous configuration files.")
		}
		data, present, err := readF7File(source, name, 2<<20)
		if err != nil || !present || total+len(data) > 16<<20 {
			return nil, errors.New("The source configuration files could not be verified within their limits.")
		}
		total += len(data)
		if key == modManagerStopFile {
			if _, err := parseModManagerStopped(data); err != nil {
				return nil, err
			}
		}
		result[key] = modManagerConfigCopy{path: name, data: data}
	}
	return result, nil
}

func (a *App) modManagerPrepare(ctx context.Context, root, manager, instance, sourceID string) (nativeProfile, error) {
	if err := openVortexPreparationDestination(a.dir); err != nil {
		return nativeProfile{}, err
	}
	home := filepath.Join(a.dir, "Managed")
	if manager == "vortex" {
		prep, err := readVortexVerifiedPreparation(ctx, root, instance, sourceID)
		if err != nil {
			return nativeProfile{}, err
		}
		plan, _, _, err := vortexVerifiedPlan(ctx, home, prep)
		if err != nil {
			return nativeProfile{}, err
		}
		for i := range plan {
			group := prep.reconciled.groups[plan[i].Label]
			stripModManagerKeybindAsset(&plan[i], group)
			plan[i].Plugins, _, err = inspectModManagerPackage(ctx, plan[i], func(member string, _ string) ([]byte, error) {
				return group[member], nil
			})
			if err != nil {
				return nativeProfile{}, err
			}
			if err := storeVerifiedNativePackage(ctx, home, plan[i], group); err != nil {
				return nativeProfile{}, err
			}
		}
		a.mu.Lock()
		a.counters["Mod Manager Vortex ZIPs verified"] += uint64(prep.reconciled.archiveMatches)
		a.counters["Mod Manager Vortex ZIPs unavailable"] += uint64(prep.reconciled.archiveUnchecked)
		a.counters["Mod Manager Vortex plugins recovered"] += uint64(len(prep.reconciled.recovered))
		a.mu.Unlock()
		if prep.reconciled.archiveUnchecked != 0 {
			a.flag("Mod Manager archive proof incomplete", "info", "Some source packages were checked by deployment ownership and hashes without a cached ZIP.")
		}
		label := strings.TrimSpace(prep.source.label)
		runes := []rune(label)
		if len(runes) > 70 {
			label = string(runes[:70])
		}
		return a.createModManagerSnapshot(ctx, root, label+" · Managed copy", plan, nativeProfile{
			SourceID: sourceID, Instance: instance, Mods: prep.source.template.Mods, Recovered: prep.reconciled.recovered,
		})
	}
	if managedID, ok := a.modManagerProfileID(root); ok {
		dir, err := openVortexAbsoluteDirectory(home)
		if err != nil {
			return nativeProfile{}, err
		}
		defer dir.Close()
		data, err := sessionSourceFile(ctx, dir, nil, path.Join("profiles", managedID, "profile.json"), managedInventoryRecordLimit)
		var profile nativeProfile
		if err != nil || json.Unmarshal(data, &profile) != nil {
			return nativeProfile{}, errors.New("The existing Managed profile could not be verified.")
		}
		profile.Root = root
		if _, _, err := a.verifyIsolatedProfileFiles(ctx, profile); err != nil {
			return nativeProfile{}, err
		}
		profile.Name = "Mod Manager copy"
		return a.modManagerMaterialize(ctx, profile, profile.Keys)
	}
	var notes nativeImportNotes
	groups, err := readNativeImportGroups(ctx, root, manager, &notes)
	if err != nil {
		return nativeProfile{}, err
	}
	if notes.inactiveDLLs != 0 {
		a.mu.Lock()
		a.counters["Mod Manager inactive DLL copies skipped"] += uint64(notes.inactiveDLLs)
		a.mu.Unlock()
		a.flag("Mod Manager inactive source files", "info", "The source has inactive DLL backups. The managed copy includes the active DLLs.")
	}
	if err := installModManagerBridge(groups); err != nil {
		return nativeProfile{}, err
	}
	var plan []nativePackage
	for label, files := range groups {
		pkg, err := modManagerSourcePackage(ctx, label, files)
		if err != nil {
			return nativeProfile{}, err
		}
		plan = append(plan, pkg)
	}
	slices.SortFunc(plan, func(a, b nativePackage) int { return strings.Compare(a.Key, b.Key) })
	if err := verifyModManagerCore(plan); err != nil {
		return nativeProfile{}, err
	}
	for _, pkg := range plan {
		if err := storeVerifiedNativePackage(ctx, home, pkg, groups[pkg.Label]); err != nil {
			return nativeProfile{}, err
		}
	}
	label := filepath.Base(filepath.Dir(root))
	if !validPackText(label, false) || len(label) > 240 {
		label = "Planet Crafter"
	}
	return a.createModManagerSnapshot(ctx, root, label+" · Managed copy", plan, nativeProfile{})
}

func installModManagerBridge(groups map[string]nativeFiles) error {
	bundle, err := checkCompiledBridge()
	if err != nil || bundle.Version != DesktopVersion || !managedLocalDLL(bundle.DLL) {
		return errors.New("This build is missing its matching Player Sync bridge.")
	}
	found := false
	for _, files := range groups {
		for member := range files {
			if !strings.EqualFold(path.Base(member), bridgeDLL) {
				continue
			}
			if found || !runtimePluginPath(member) {
				return errors.New("The source contains ambiguous Player Sync bridge files.")
			}
			files[member] = bundle.DLL
			found = true
		}
	}
	if !found {
		groups["Player Sync bridge"] = nativeFiles{"plugins/PlayerSync/" + bridgeDLL: bundle.DLL}
	}
	return nil
}

func modManagerSourcePackage(ctx context.Context, label string, files nativeFiles) (nativePackage, error) {
	pkg := nativePackage{Label: label, Files: make(map[string]string, len(files))}
	for name, contents := range files {
		pkg.Files[name] = syncDigest(contents)
	}
	pkg.Key = nativeKey(pkg.Files)
	stripModManagerKeybindAsset(&pkg, files)
	var err error
	pkg.Plugins, _, err = inspectModManagerPackage(ctx, pkg, func(member string, _ string) ([]byte, error) {
		return files[member], nil
	})
	return pkg, err
}

func verifyModManagerCore(packages []nativePackage) error {
	var main, addon, patcher string
	for _, pkg := range packages {
		for member, digest := range pkg.Files {
			switch strings.ToLower(path.Base(member)) {
			case "modconfmenu.dll":
				main = digest
			case "modconfmenu.addon.dll":
				addon = digest
			case "modconfmenu.patcher.dll":
				patcher = digest
			}
		}
	}
	if validateSessionMenuBuild(main, addon, patcher) != nil {
		return errors.New("The selected profile needs a verified ModConfMenu build with its matching add-on and patcher.")
	}
	return nil
}

func (a *App) modManagerProfileID(root string) (string, bool) {
	rel, err := filepath.Rel(filepath.Join(a.dir, "Managed", "profiles"), root)
	if err != nil {
		return "", false
	}
	id, leaf, ok := strings.Cut(filepath.ToSlash(rel), "/")
	return id, ok && leaf == "BepInEx" && packProfileIDPattern.MatchString(id)
}

func inspectModManagerPackage(ctx context.Context, p nativePackage, read func(string, string) ([]byte, error)) ([]nativePlugin, bool, error) {
	var members []string
	for member := range p.Files {
		if runtimePluginPath(member) {
			members = append(members, member)
		}
	}
	slices.Sort(members)
	var plugins []nativePlugin
	unknown := false
	for _, member := range members {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		raw, err := read(member, p.Files[member])
		if err != nil {
			return nil, false, err
		}
		found, err := modManagerPlugins(raw, member)
		if err != nil {
			unknown = true
			for _, plugin := range p.Plugins {
				if strings.EqualFold(path.Base(plugin.File), path.Base(member)) {
					plugin.File = member
					found = append(found, plugin)
				}
			}
		}
		plugins = append(plugins, found...)
	}
	return plugins, unknown, nil
}

type modManagerPackageEvidence struct {
	pkg     nativePackage
	unknown bool
}

func (a *App) readModManagerPackages(ctx context.Context, keys []string) ([]modManagerPackageEvidence, error) {
	if len(keys) == 0 || len(keys) > modpackMaxEntries {
		return nil, errors.New("The profile package selection is empty or exceeds its limit.")
	}
	root, err := openVortexAbsoluteDirectory(filepath.Join(a.dir, "Managed"))
	if err != nil {
		return nil, err
	}
	defer root.Close()
	result := make([]modManagerPackageEvidence, 0, len(keys))
	seen := make(map[string]bool, len(keys))
	for _, key := range keys {
		if !modpackSHA256Pattern.MatchString(key) || seen[key] {
			return nil, errors.New("An invalid or repeated package was selected.")
		}
		seen[key] = true
		pkg := readManagedInventoryPackage(ctx, root, key)
		if pkg.Key == "" {
			return nil, errors.New("A selected package could not be verified in the Managed library.")
		}
		plugins, unknown, err := inspectModManagerPackage(ctx, pkg, func(member, digest string) ([]byte, error) {
			if !validLocalArchivePath(member) {
				return nil, errors.New("A stored package has an unsupported member path.")
			}
			raw, err := sessionSourceFile(ctx, root, nil, path.Join("packages", key, member), 64<<20)
			if err != nil || syncDigest(raw) != digest {
				return nil, errors.New("A stored plugin does not match its package checksum.")
			}
			return raw, nil
		})
		if err != nil {
			return nil, err
		}
		pkg.Plugins = plugins
		result = append(result, modManagerPackageEvidence{pkg, unknown})
	}
	return result, nil
}

func (a *App) modManagerMaterialize(ctx context.Context, old nativeProfile, keys []string) (nativeProfile, error) {
	evidence, err := a.readModManagerPackages(ctx, keys)
	if err != nil {
		return nativeProfile{}, err
	}
	plan := make([]nativePackage, 0, len(evidence))
	for _, item := range evidence {
		plan = append(plan, item.pkg)
	}
	if err := verifyModManagerCore(plan); err != nil {
		return nativeProfile{}, err
	}
	return a.createModManagerSnapshot(ctx, old.Root, old.Name, plan, old)
}

func (a *App) createModManagerSnapshot(ctx context.Context, configSource, name string, packages []nativePackage, meta nativeProfile) (nativeProfile, error) {
	keys := make([]string, 0, len(packages))
	for _, pkg := range packages {
		keys = append(keys, pkg.Key)
	}
	// The catalog includes only explicitly selected packages. A removed or
	// disabled dependency cannot be silently reintroduced by resolution.
	plan, err := resolveNative(nativeCatalog{Packages: packages}, keys)
	if err != nil {
		return nativeProfile{}, err
	}
	meta.Root, meta.Keys, meta.Created = "", nil, time.Now().Unix()
	return nativeMaterialize(ctx, filepath.Join(a.dir, "Managed"), configSource, name, plan, meta, true)
}

func modManagerProtected(p nativePackage) bool {
	for member := range p.Files {
		lower := strings.ToLower(member)
		if strings.HasPrefix(lower, "core/") || strings.HasPrefix(lower, "patchers/") {
			return true
		}
		switch path.Base(lower) {
		case strings.ToLower(bridgeDLL), "modconfmenu.dll", "modconfmenu.addon.dll", "modconfmenu.patcher.dll":
			return true
		}
	}
	return false
}

func (a *App) modManagerPackageRows(ctx context.Context, profile nativeProfile, selections []modManagerSelection, placement *managerPlacementFiles) ([]managerPackage, map[string]bool, string, modManagerRepairPlan, error) {
	keys := make([]string, 0, len(selections))
	for _, p := range selections {
		keys = append(keys, p.Key)
	}
	packages, err := a.readModManagerPackages(ctx, keys)
	if err != nil {
		return nil, nil, "", modManagerRepairPlan{}, err
	}
	stopped, revision, err := readModManagerStopped(ctx, profile.Root)
	if err != nil {
		return nil, nil, "", modManagerRepairPlan{}, err
	}
	rows := make([]managerPackage, 0, len(selections))
	effective := make(map[string]bool)
	for i, evidence := range packages {
		pkg := evidence.pkg
		if placement != nil && selections[i].Enabled && !evidence.unknown {
			placement.collect(pkg, stopped)
		}
		row := managerPackage{
			ID: pkg.Key, Name: pkg.Label, Version: managedInventoryPackageVersion(pkg.Plugins),
			Enabled: selections[i].Enabled, Protected: modManagerProtected(pkg), Files: []string{},
		}
		disabled := 0
		for _, plugin := range pkg.Plugins {
			guid := strings.ToLower(plugin.ID)
			if stopped[guid] {
				disabled++
			}
			effective[guid] = effective[guid] || selections[i].Enabled && !stopped[guid]
		}
		if len(pkg.Plugins) != 0 && disabled == len(pkg.Plugins) && !evidence.unknown {
			row.Enabled = false
		}
		for member := range pkg.Files {
			if runtimePluginPath(member) {
				row.Files = append(row.Files, path.Base(member))
			}
		}
		slices.Sort(row.Files)
		if len(pkg.Plugins) == 1 && validPackText(pkg.Plugins[0].Name, false) && len(pkg.Plugins[0].Name) <= 120 {
			row.Name = pkg.Plugins[0].Name
		} else if pkg.Label == "Vortex package" && len(row.Files) != 0 {
			row.Name = strings.TrimSuffix(row.Files[0], path.Ext(row.Files[0]))
		} else if pkg.Label == "Vortex package" && row.Protected {
			row.Name = "BepInEx loader"
		}
		switch {
		case row.Protected:
			row.Reason = "This package supplies the loader, Player Sync or ModConfMenu."
		case evidence.unknown:
			row.Reason = "Some plugin metadata could not be read. This package uses a desktop-only switch."
		case disabled > 0 && disabled < len(pkg.Plugins):
			row.Reason = fmt.Sprintf("F7 disabled %d of %d plugins in this package.", disabled, len(pkg.Plugins))
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b managerPackage) int {
		if n := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	plan := verifyModManagerRepairPlan(ctx, a.liveRepairs.catalog, profile, selections, packages, stopped)
	return rows, effective, revision, plan, ctx.Err()
}

func (a *App) modManagerImportZIP(ctx context.Context, _ nativeProfile, raw []byte) (string, error) {
	pkg, err := storeManagerZIP(ctx, a.dir, raw, syncDigest(raw))
	if err != nil {
		return "", err
	}
	if modManagerProtected(pkg) {
		return "", errors.New("The reviewed ZIP cannot replace a loader or bridge package.")
	}
	return pkg.Key, nil
}
