package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const managedInventoryRecordLimit = 1 << 20

func (a *App) scanNativeProfileInventory(ctx context.Context, scope profileInventoryScope) ([]profileInventoryEntry, []string) {
	managed, err := openLocalInstallRoot(filepath.Join(a.dir, "Managed"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, []string{"The Managed snapshot library could not be opened."}
	}
	defer managed.Close()
	if err := verifySessionFolders(managed, "profiles"); err != nil {
		if _, statErr := managed.Lstat("profiles"); errors.Is(statErr, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, []string{"The Managed snapshots folder is unreadable or redirected."}
	}
	profiles, err := fs.ReadDir(managed.FS(), "profiles")
	if err != nil {
		return nil, []string{"The Managed snapshots folder could not be listed."}
	}
	packages := make(map[string]nativePackage)
	var entries []profileInventoryEntry
	var unreadable int
	for _, profile := range profiles {
		if ctx.Err() != nil {
			return entries, []string{"The Managed snapshot scan was interrupted."}
		}
		id := profile.Name()
		if strings.HasPrefix(id, ".") {
			continue
		}
		if !packProfileIDPattern.MatchString(id) || len(entries) >= modpackMaxEntries {
			unreadable++
			continue
		}
		folder := path.Join("profiles", id)
		entry := profileInventoryEntry{
			profileInventoryProfile: profileInventoryProfile{
				Source: "managed", Manager: "manual", Name: "Managed snapshot",
				Evidence: "manager", Status: "incomplete",
			},
			root: filepath.Join(managed.Name(), filepath.FromSlash(folder), "BepInEx"), nativeID: id,
		}
		entry.Active = steamPathKey(entry.root) == steamPathKey(scope.root)
		record, readErr := sessionSourceFile(ctx, managed, nil, folder+"/profile.json", managedInventoryRecordLimit)
		var snapshot nativeProfile
		if readErr != nil || json.Unmarshal(record, &snapshot) != nil ||
			strings.TrimSpace(snapshot.Name) == "" || len(snapshot.Name) > 320 || !validPackText(snapshot.Name, false) {
			entry.Note = "The Managed snapshot record could not be read."
		} else {
			entry.Name = snapshot.Name
			inspectManagedInventory(ctx, managed, folder, snapshot, packages, &entry)
		}
		entries = append(entries, entry)
	}
	if unreadable > 0 {
		return entries, []string{fmt.Sprintf("Skipped %d unsupported Managed snapshot records.", unreadable)}
	}
	return entries, nil
}

func inspectManagedInventory(ctx context.Context, managed *os.Root, folder string, snapshot nativeProfile,
	cache map[string]nativePackage, entry *profileInventoryEntry) {
	if len(snapshot.Keys) == 0 || len(snapshot.Keys) > modpackMaxEntries {
		entry.Note = "The Managed snapshot does not contain a supported package selection."
		return
	}
	var catalog nativeCatalog
	seen := make(map[string]bool, len(snapshot.Keys))
	missing := false
	for _, key := range snapshot.Keys {
		if ctx.Err() != nil {
			return
		}
		if !modpackSHA256Pattern.MatchString(key) || seen[key] {
			missing = true
			continue
		}
		seen[key] = true
		p, cached := cache[key]
		if !cached {
			p = readManagedInventoryPackage(ctx, managed, key)
			cache[key] = p
		}
		row := profileInventoryPackage{ID: key, Name: "Unavailable package", Status: "unverified", Source: "managed"}
		if p.Key == "" {
			missing = true
		} else {
			row.Name = p.Label
			row.Version = managedInventoryPackageVersion(p.Plugins)
			catalog.Packages = append(catalog.Packages, p)
		}
		entry.Packages = append(entry.Packages, row)
	}
	if missing {
		entry.Note = "One or more Managed package records are missing, repeated or invalid."
		return
	}
	// Only the snapshot's own pinned packages may satisfy a dependency. Other
	// cached builds are available to a future deployment, not to this snapshot.
	plan, resolveErr := resolveNative(catalog, snapshot.Keys)
	if resolveErr != nil {
		entry.Note = "Managed dependency or conflict check failed. " + resolveErr.Error()
		plan = catalog.Packages
	}
	if verifySessionFolders(managed, folder+"/BepInEx") != nil {
		entry.Note = "The Managed snapshot files are unavailable or redirected."
		return
	}
	root, err := managed.OpenRoot(folder + "/BepInEx")
	if err != nil {
		entry.Note = "The Managed snapshot files could not be opened."
		return
	}
	defer root.Close()
	verified, complete := verifyManagedInventory(ctx, root, entry.root, plan)
	entry.items = verified
	if !complete {
		if entry.Note == "" {
			entry.Note = "The Managed snapshot files do not match the stored package pins."
		}
		return
	}
	for i := range entry.Packages {
		entry.Packages[i].Status = "verified"
		entry.Packages[i].SHA256 = entry.Packages[i].ID
	}
	entry.Evidence = "staged"
	if resolveErr != nil {
		return
	}
	entry.Status = "ready"
	entry.cloneable = len(entry.items) > 0
}

func readManagedInventoryPackage(ctx context.Context, root *os.Root, key string) nativePackage {
	var p nativePackage
	record, err := sessionSourceFile(ctx, root, nil, "packages/"+key+"/package.json", managedInventoryRecordLimit)
	if err != nil || json.Unmarshal(record, &p) != nil || p.Key != key || len(p.Files) == 0 || nativeKey(p.Files) != key {
		return nativePackage{}
	}
	if strings.TrimSpace(p.Label) == "" || len(p.Label) > 320 || !validPackText(p.Label, false) {
		p.Label = "Managed package"
	}
	return p
}

func managedInventoryPackageVersion(plugins []nativePlugin) string {
	if len(plugins) == 0 || !modpackVersionPattern.MatchString(plugins[0].Version) {
		return ""
	}
	version := plugins[0].Version
	for _, p := range plugins[1:] {
		if p.Version != version {
			return ""
		}
	}
	return version
}

func verifyManagedInventory(ctx context.Context, root *os.Root, rootPath string, plan []nativePackage) ([]packItem, bool) {
	_, localKeybinds := modManagerArchitectKeybindPath(plan)
	if localKeybinds != "" {
		if _, err := readModManagerKeybindFile(ctx, root, localKeybinds); err != nil {
			return nil, false
		}
	}
	members := make(map[string]string)
	pins := make(map[string]string)
	versions := make(map[string]string)
	var supportingBytes int64
	for _, p := range plan {
		for _, plugin := range p.Plugins {
			if modpackVersionPattern.MatchString(plugin.Version) {
				versions[modpackID(plugin.File)] = plugin.Version
			}
		}
		for member, digest := range p.Files {
			if ctx.Err() != nil || !validLocalArchivePath(member) || !modpackSHA256Pattern.MatchString(digest) {
				return nil, false
			}
			key := strings.ToLower(member)
			if previous := members[key]; previous != "" {
				if previous != digest {
					return nil, false
				}
				continue
			}
			members[key] = digest
			if strings.HasPrefix(key, "plugins/") && strings.HasSuffix(key, ".dll") {
				id := modpackID(path.Base(key))
				if id == "" || (pins[id] != "" && pins[id] != digest) {
					return nil, false
				}
				pins[id] = digest
				continue
			}
			// Snapshot creation allows players' settings to override packaged settings.
			if strings.HasPrefix(key, "config/") || member == localKeybinds {
				continue
			}
			info, err := root.Lstat(member)
			if err != nil || verifySessionFolders(root, path.Dir(member)) != nil || !info.Mode().IsRegular() ||
				bridgeReparse(info) || info.Size() <= 0 || info.Size() > (512<<20)-supportingBytes {
				return nil, false
			}
			actual, err := modpackFileDigest(root, member, info)
			if err != nil || actual != digest {
				return nil, false
			}
			supportingBytes += info.Size()
		}
	}
	if ctx.Err() != nil {
		return nil, false
	}
	inventory, err := scanModpackWithLinks(rootPath, nil, false)
	if err != nil || ctx.Err() != nil {
		return nil, false
	}
	items := inventoryPackRows(inventory)
	complete := !inventory.incomplete && len(inventory.warnings) == 0 && len(inventory.files) == len(pins)
	for i := range items {
		item := &items[i]
		item.Role = capturedPackRole(*item)
		file := inventory.files[item.ID]
		if file.copies != 1 || item.SHA256 == "" || item.SHA256 != pins[item.ID] || members[strings.ToLower(file.path)] != item.SHA256 {
			complete = false
		} else if item.Version == "" {
			item.Version = versions[item.ID]
		}
	}
	if _, err := normalizePackItems(items); err != nil {
		complete = false
	}
	original, firstErr := root.Stat(".")
	current, lastErr := os.Lstat(rootPath)
	return items, complete && firstErr == nil && lastErr == nil && !bridgeReparse(current) && os.SameFile(original, current)
}
