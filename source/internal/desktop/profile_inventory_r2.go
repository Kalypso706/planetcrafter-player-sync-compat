package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const r2InventoryProfileLimit = 256

type r2InventoryRecord struct {
	hostR2Package `yaml:",inline"`
	Dependencies  []string `yaml:"dependencies"`
}

func (a *App) scanR2ProfileInventory(ctx context.Context, scope profileInventoryScope) ([]profileInventoryEntry, []string) {
	var entries []profileInventoryEntry
	var notes []string
	locations := localSetupLocations()
	if scope.manager == "r2modman" || scope.manager == "thunderstore" {
		profile := filepath.Dir(scope.root)
		profiles := filepath.Dir(profile)
		if filepath.IsAbs(scope.root) && strings.EqualFold(filepath.Base(scope.root), "BepInEx") &&
			strings.EqualFold(filepath.Base(profiles), "profiles") &&
			strings.EqualFold(filepath.Base(filepath.Dir(profiles)), "ThePlanetCrafter") {
			locations = append(locations, setupLocation{filepath.Join(profiles, "*"), scope.manager})
		}
	}
	seen := make(map[string]bool)
	for _, location := range locations {
		if ctx.Err() != nil {
			break
		}
		folder := filepath.Dir(location.pattern)
		key := location.manager + "\x00" + steamPathKey(folder)
		if seen[key] {
			continue
		}
		seen[key] = true
		if _, err := os.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		discovered, err := scanR2InventoryFolder(ctx, folder, location.manager, scope.root)
		entries = append(entries, discovered...)
		if err != nil && ctx.Err() == nil {
			notes = append(notes, location.manager+" could not enumerate every local profile. A directory was redirected or unreadable, or the profile limit was reached.")
		}
	}
	return entries, notes
}

func scanR2InventoryFolder(ctx context.Context, folder, manager, selected string) ([]profileInventoryEntry, error) {
	dir, err := openVortexAbsoluteDirectory(folder)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	profiles, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	names, readErr := profiles.ReadDir(r2InventoryProfileLimit + 1)
	profiles.Close()
	slices.SortFunc(names, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	if len(names) > r2InventoryProfileLimit {
		names = names[:r2InventoryProfileLimit]
		readErr = errors.New("too many manager profiles")
	}
	var result []profileInventoryEntry
	for _, name := range names {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		info, err := name.Info()
		if err == nil && !info.IsDir() && !bridgeReparse(info) {
			continue
		}
		entry := profileInventoryEntry{
			profileInventoryProfile: profileInventoryProfile{
				Name: name.Name(), Source: manager, Manager: manager, Evidence: "manager", Status: "incomplete",
				Packages: []profileInventoryPackage{},
			},
			root: filepath.Join(folder, name.Name(), "BepInEx"), nativeID: name.Name(),
		}
		entry.Active = sameR2InventoryPath(entry.root, selected)
		if err != nil || bridgeReparse(info) || !vortexRelative(name.Name()) || !validPackText(name.Name(), false) {
			entry.Note = "The profile directory is unreadable, redirected, or has an unsupported name."
		} else {
			profile, err := openVortexDirectories(dir, name.Name())
			if err != nil {
				entry.Note = "The profile directory could not be opened safely."
			} else {
				inspectR2InventoryProfile(ctx, profile, &entry)
				if current, err := dir.Lstat(name.Name()); err != nil || bridgeReparse(current) || !os.SameFile(info, current) {
					entry.Status = "incomplete"
					entry.cloneable = false
					entry.Note = "The manager profile directory changed during inspection. Refresh and try again."
				}
				profile.Close()
			}
		}
		result = append(result, entry)
	}
	if errors.Is(readErr, io.EOF) {
		readErr = nil
	}
	return result, readErr
}

func sameR2InventoryPath(a, b string) bool {
	if b == "" {
		return false
	}
	return steamPathKey(a) == steamPathKey(b) || steamPathKey(filepath.Dir(a)) == steamPathKey(b)
}

func r2InventoryRecords(raw []byte) ([]r2InventoryRecord, error) {
	var document yaml.Node
	if err := yaml.Unmarshal(raw, &document); err != nil || len(document.Content) != 1 {
		return nil, errors.New("invalid manager package list")
	}
	list := document.Content[0]
	if list.Kind != yaml.SequenceNode || len(list.Content) > 512 {
		return nil, errors.New("invalid manager package list")
	}
	records := make([]r2InventoryRecord, 0, len(list.Content))
	seen := make(map[string]bool)
	for _, node := range list.Content {
		var record r2InventoryRecord
		if node.Kind != yaml.MappingNode || node.Decode(&record) != nil ||
			!hostR2PackageName.MatchString(record.Name) || seen[strings.ToLower(record.Name)] ||
			record.Version == nil || record.Version.Major < 0 || record.Version.Minor < 0 || record.Version.Patch < 0 ||
			!modpackVersionPattern.MatchString(r2InventoryVersion(record)) {
			return nil, errors.New("ambiguous manager package record")
		}
		enabled := false
		for i := 0; i < len(node.Content); i += 2 {
			if node.Content[i].Value == "enabled" && node.Content[i+1].ShortTag() == "!!bool" {
				enabled = true
			}
		}
		if !enabled {
			return nil, errors.New("manager package record lacks a boolean enabled flag")
		}
		seen[strings.ToLower(record.Name)] = true
		records = append(records, record)
	}
	return records, nil
}

func r2InventoryVersion(record r2InventoryRecord) string {
	return fmt.Sprintf("%d.%d.%d", record.Version.Major, record.Version.Minor, record.Version.Patch)
}

func inspectR2InventoryProfile(ctx context.Context, dir *os.Root, entry *profileInventoryEntry) {
	var notes []string
	raw, readErr := sessionSourceFile(ctx, dir, nil, "mods.yml", hostR2MetadataCap)
	records, parseErr := r2InventoryRecords(raw)
	complete := readErr == nil && parseErr == nil
	if !complete {
		notes = append(notes, "The manager package list is missing, unreadable, or ambiguous.")
	}
	state, statePresent, stateErr := hostR2InstallationState(ctx, dir, ".")
	if stateErr != nil {
		complete = false
		notes = append(notes, "The manager reported an unfinished installation or unreadable installation state.")
	}
	byOwner := make(map[string][]r2InventoryDLL)
	var files []r2InventoryDLL
	if info, err := dir.Lstat("BepInEx"); errors.Is(err, fs.ErrNotExist) {
		entry.Status = "unverified"
		notes = append(notes, "This profile has no BepInEx directory.")
	} else if root, err := openVortexDirectories(dir, "BepInEx"); err != nil {
		complete = false
		notes = append(notes, "This profile's BepInEx directory is unreadable or redirected.")
	} else {
		var err error
		files, err = r2InventoryDLLs(ctx, root)
		if err != nil {
			complete = false
			notes = append(notes, "Some plugin files could not be verified or had conflicting DLL names.")
		} else {
			entry.Evidence = "staged"
		}
		for _, file := range files {
			byOwner[file.owner] = append(byOwner[file.owner], file)
		}
		// The loader lives outside plugins and is not a portable gameplay pin.
		if loader, err := sessionSourceFile(ctx, root, nil, "core/BepInEx.dll", addonDLLLimit); err == nil {
			byOwner["bepinex-bepinexpack"] = []r2InventoryDLL{{id: "bepinex", digest: syncDigest(loader)}}
		}
		if current, err := dir.Lstat("BepInEx"); err != nil || bridgeReparse(current) || info == nil || !os.SameFile(info, current) {
			complete = false
			notes = append(notes, "The BepInEx directory changed during inspection. Refresh and try again.")
		}
		root.Close()
	}
	owners := make(map[string]r2InventoryRecord, len(records))
	sources := make(map[string]r2InventorySource)
	sourceUses := make(map[string]int)
	unresolved, disabledDLLs := 0, 0
	for _, record := range records {
		id := strings.ToLower(record.Name)
		owners[id] = record
		pkg := profileInventoryPackage{
			ID: id, Name: record.Name, Version: r2InventoryVersion(record),
			Status: "enabled", Disabled: !record.Enabled, ManagerRecord: true,
		}
		if sourceID, ref, err := canonicalPackSource(record.WebsiteURL); err == nil {
			pkg.Source, pkg.ModID, _ = strings.Cut(strings.TrimPrefix(sourceID, "@"), ":")
			sources[id] = r2InventorySource{sourceID, ref}
			sourceUses[sourceID]++
		}
		members := byOwner[id]
		if len(members) == 1 {
			pkg.SHA256, pkg.FileID = members[0].digest, members[0].id
		}
		if !record.Enabled {
			pkg.Status = "disabled"
			if len(members) > 0 {
				complete = false
				disabledDLLs++
			}
		} else if len(members) == 0 {
			pkg.Status = "unresolved"
			complete = false
			unresolved++
		}
		entry.Packages = append(entry.Packages, pkg)
	}
	if unresolved > 0 {
		notes = append(notes, fmt.Sprintf("%d enabled packages have no verified DLL at their manager-owned path.", unresolved))
	}
	if disabledDLLs > 0 {
		notes = append(notes, fmt.Sprintf("%d disabled packages still have a DLL under the plugins folder.", disabledDLLs))
	}
	if unresolved := r2InventoryMissingDependencies(records, owners); unresolved > 0 {
		complete = false
		notes = append(notes, fmt.Sprintf("%d declared package dependencies have no enabled manager record.", unresolved))
	}
	for _, file := range files {
		item := packItem{ID: file.id, SHA256: file.digest}
		item.Role = capturedPackRole(item)
		if owner, ok := owners[file.owner]; ok {
			item.Version = r2InventoryVersion(owner)
			if !owner.Enabled {
				item.Role = "excluded"
			}
			// A saved entry can carry one source reference per listing. Preserve
			// it only when the package maps to one DLL and one source identity.
			if source, found := sources[file.owner]; found && sourceUses[source.id] == 1 &&
				len(byOwner[file.owner]) == 1 && validPackSourceLabel(owner.Name) {
				item.SourceRef, item.Label = source.ref, owner.Name
			}
		} else {
			if release, ok := findModpackRelease(file.id, file.digest); ok {
				item.Version = release.version
			}
			entry.Packages = append(entry.Packages, profileInventoryPackage{
				ID: file.id, Name: file.id, FileID: file.id, SHA256: file.digest, Version: item.Version, Status: "enabled",
			})
		}
		entry.items = append(entry.items, item)
	}
	if complete {
		after, err := sessionSourceFile(ctx, dir, nil, "mods.yml", hostR2MetadataCap)
		if err != nil || !bytes.Equal(raw, after) {
			complete = false
			notes = append(notes, "The manager package list changed during inspection. Refresh and try again.")
		}
		afterState, afterPresent, err := hostR2InstallationState(ctx, dir, ".")
		if err != nil || statePresent != afterPresent || !bytes.Equal(state, afterState) {
			complete = false
			notes = append(notes, "The manager installation state changed during inspection. Refresh and try again.")
		}
	}
	if !complete {
		entry.Status = "incomplete"
	} else if entry.Evidence == "staged" {
		entry.Status = "ready"
		entry.cloneable = len(entry.items) > 0
	}
	entry.Note = strings.Join(notes, " ")
}

type r2InventorySource struct {
	id, ref string
}

func r2InventoryMissingDependencies(records []r2InventoryRecord, owners map[string]r2InventoryRecord) int {
	missing := make(map[string]bool)
	for _, record := range records {
		if !record.Enabled {
			continue
		}
		for _, dependency := range record.Dependencies {
			i := strings.LastIndexByte(dependency, '-')
			if i > 0 && hostR2PackageName.MatchString(dependency[:i]) {
				id := strings.ToLower(dependency[:i])
				if !owners[id].Enabled {
					missing[id] = true
				}
			}
		}
	}
	return len(missing)
}

type r2InventoryDLL struct {
	id, digest, owner string
}

func r2InventoryDLLs(ctx context.Context, root *os.Root) ([]r2InventoryDLL, error) {
	if err := verifySessionFolders(root, "plugins"); err != nil {
		return nil, err
	}
	objects := 0
	bytesLeft := int64(256 << 20)
	var result []r2InventoryDLL
	byID := make(map[string]r2InventoryDLL)
	ambiguous := make(map[string]bool)
	skipped := false
	walkErr := fs.WalkDir(root.FS(), "plugins", func(relative string, entry fs.DirEntry, walkErr error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		objects++
		if objects > 12000 {
			return errors.New("the plugin scan reached the file count limit")
		}
		if walkErr != nil {
			skipped = true
			return nil
		}
		info, err := entry.Info()
		if err != nil || bridgeReparse(info) {
			skipped = true
			if entry.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if entry.IsDir() || !strings.HasSuffix(strings.ToLower(entry.Name()), ".dll") {
			return nil
		}
		id := modpackID(entry.Name())
		if id == "" || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > addonDLLLimit ||
			verifySessionFolders(root, filepath.ToSlash(filepath.Dir(relative))) != nil {
			skipped = true
			return nil
		}
		if info.Size() > bytesLeft {
			return errors.New("the plugin scan reached the byte limit")
		}
		bytesLeft -= info.Size()
		digest, err := modpackFileDigest(root, relative, info)
		if err != nil {
			ambiguous[id] = true
			return nil
		}
		component, _, nested := strings.Cut(strings.TrimPrefix(relative, "plugins/"), "/")
		file := r2InventoryDLL{id: id, digest: digest}
		if nested {
			file.owner = strings.ToLower(component)
		}
		if prior, exists := byID[id]; exists && prior != file {
			// Keep same-byte aliases only when ownership is unambiguous.
			ambiguous[id] = true
		} else {
			byID[id] = file
		}
		return nil
	})
	for id, file := range byID {
		if !ambiguous[id] {
			result = append(result, file)
		}
	}
	slices.SortFunc(result, func(a, b r2InventoryDLL) int { return strings.Compare(a.id, b.id) })
	if walkErr != nil {
		return result, walkErr
	}
	if skipped || len(ambiguous) != 0 {
		return result, errors.New("plugin files were skipped or their IDs were ambiguous")
	}
	return result, nil
}
