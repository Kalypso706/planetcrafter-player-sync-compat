package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"planetcrafter-player-sync/internal/assembly"
)

const managerZIPDir = "plugins/PlayerSyncMods"

type managerZIP struct {
	review  managerReview
	pkg     nativePackage
	payload nativeFiles
}

func reviewManagerZIP(ctx context.Context, data []byte) (managerReview, error) {
	archive, err := inspectManagerZIP(ctx, data)
	return archive.review, err
}

func storeManagerZIP(ctx context.Context, appDir string, data []byte, digest string) (nativePackage, error) {
	archive, err := inspectManagerZIP(ctx, data)
	if err != nil {
		return nativePackage{}, err
	}
	if archive.review.Digest != digest {
		return nativePackage{}, errors.New("The ZIP changed since review. Review the exact ZIP before installing.")
	}
	if err := openVortexPreparationDestination(appDir); err != nil {
		return nativePackage{}, err
	}
	if err := storeVerifiedNativePackage(ctx, filepath.Join(appDir, "Managed"), archive.pkg, archive.payload); err != nil {
		return nativePackage{}, err
	}
	return archive.pkg, nil
}

func inspectManagerZIP(ctx context.Context, data []byte) (managerZIP, error) {
	reader, err := openLocalZIP(data)
	if err != nil {
		return managerZIP{}, err
	}
	members, dlls, err := localArchiveMembers(reader)
	if err != nil {
		return managerZIP{}, err
	}

	slices.Sort(dlls)
	var anchor, prefix, metadataPrefix string
	binaries := make(nativeFiles, len(dlls))
	plugins := make(map[string][]nativePlugin, len(dlls))
	identities := make(map[string]bool, len(dlls))
	guids := make(map[string]bool)
	for _, name := range dlls {
		if err := ctx.Err(); err != nil {
			return managerZIP{}, err
		}
		id := modpackID(path.Base(name))
		if identities[id] {
			return managerZIP{}, errors.New("The ZIP contains duplicate DLL names.")
		}
		identities[id] = true
		raw, err := readLocalArchiveFile(members[name])
		if err != nil {
			return managerZIP{}, err
		}
		declared, err := modManagerPlugins(raw, name)
		if err != nil {
			return managerZIP{}, err
		}
		binaries[name], plugins[name] = raw, declared
		if len(declared) == 0 {
			continue
		}
		for _, plugin := range declared {
			guid := strings.ToLower(plugin.ID)
			if guid == bridgeGUID || guid == "modconfmenu" {
				return managerZIP{}, errors.New("Player Sync and ModConfMenu are part of the profile setup.")
			}
			if guids[guid] {
				return managerZIP{}, errors.New("The ZIP declares the same BepInEx plugin in multiple DLLs.")
			}
			guids[guid] = true
		}
		folder, metadata := localArchiveLayout(name)
		if anchor == "" {
			anchor, prefix, metadataPrefix = id, folder, metadata
		} else if folder != prefix || metadata != metadataPrefix {
			return managerZIP{}, errors.New("The ZIP must keep its plugins and assets in one mod directory.")
		}
	}
	if anchor == "" {
		return managerZIP{}, errors.New("The ZIP does not declare a BepInEx plugin.")
	}

	pkg := nativePackage{Files: make(map[string]string, len(members))}
	payload := make(nativeFiles, len(members))
	var manifest localArchive
	runtimeDir := path.Join(managerZIPDir, anchor)
	for _, name := range slices.Sorted(maps.Keys(members)) {
		if err := ctx.Err(); err != nil {
			return managerZIP{}, err
		}
		if !strings.HasPrefix(name, prefix) {
			rel, found := strings.CutPrefix(name, metadataPrefix)
			if !found || !localManifestAsset(rel) {
				return managerZIP{}, errors.New("The ZIP contains files outside its plugin directory.")
			}
			raw, err := readLocalArchiveFile(members[name])
			if err != nil {
				return managerZIP{}, err
			}
			if strings.EqualFold(rel, "manifest.json") {
				if err := manifest.readManifest(raw); err != nil {
					return managerZIP{}, err
				}
			}
			continue
		}
		dest := path.Join(runtimeDir, strings.TrimPrefix(name, prefix))
		if !validLocalArchivePath(dest) {
			return managerZIP{}, errors.New("The ZIP contains a path too long for the managed profile.")
		}
		raw, binary := binaries[name]
		if !binary {
			raw, err = readLocalArchiveFile(members[name])
			if err != nil {
				return managerZIP{}, err
			}
		}
		if prefix == metadataPrefix && strings.EqualFold(strings.TrimPrefix(name, prefix), "manifest.json") &&
			isManagerZIPManifest(raw) {
			if err := manifest.readManifest(raw); err != nil {
				return managerZIP{}, err
			}
			continue
		}
		payload[dest] = raw
		pkg.Files[dest] = syncDigest(raw)
		for _, plugin := range plugins[name] {
			plugin.File = dest
			pkg.Plugins = append(pkg.Plugins, plugin)
		}
	}
	first := pkg.Plugins[0]
	if modManagerProtected(pkg) {
		return managerZIP{}, errors.New("Player Sync and ModConfMenu are part of the profile setup.")
	}
	pkg.Label = first.Name
	if n := len(pkg.Plugins); n > 1 {
		pkg.Label = fmt.Sprintf("%s and %d more", pkg.Label, n-1)
	}
	pkg.Key = nativeKey(pkg.Files)
	var excluded []string
	if local := stripModManagerKeybindAsset(&pkg, payload); local != "" {
		excluded = []string{path.Base(local)}
	}
	return managerZIP{
		review: managerReview{
			Name: pkg.Label, Version: first.Version, Files: slices.Sorted(maps.Keys(pkg.Files)),
			Digest: localArchiveDigest(data), PackageSHA256: pkg.Key, Dependencies: manifest.dependencies,
			ExcludedLocalSettings: excluded,
		},
		pkg: pkg, payload: payload,
	}, nil
}

func isManagerZIPManifest(data []byte) bool {
	if len(data) > 64<<10 {
		return false
	}
	var marker struct {
		Version json.RawMessage `json:"version_number"`
	}
	return json.Unmarshal(data, &marker) == nil && marker.Version != nil
}

func modManagerPlugins(data []byte, file string) ([]nativePlugin, error) {
	plugins, err := assembly.Metadata(data)
	if err != nil {
		return nil, fmt.Errorf("Cannot read BepInEx metadata from %s", path.Base(file))
	}
	var out []nativePlugin
	for _, declared := range plugins {
		if strings.TrimSpace(declared.Name) == "" || len(declared.Name) > 240 || !validPackText(declared.Name, false) ||
			!modpackVersionPattern.MatchString(declared.Version) {
			return nil, fmt.Errorf("Invalid BepInEx plugin metadata in %s", path.Base(file))
		}
		entry := nativePlugin{
			File: file, ID: declared.GUID, Name: declared.Name, Version: declared.Version,
			Conflicts: slices.Clone(declared.Incompatibilities),
		}
		for _, dependency := range declared.Dependencies {
			if dependency.Soft {
				continue
			}
			if entry.Requires == nil {
				entry.Requires = make(map[string]string)
			}
			id := strings.ToLower(dependency.GUID)
			min := dependency.MinimumVersion
			prior := entry.Requires[id]
			if prior == "" || nativeSatisfies(min, prior) {
				entry.Requires[id] = min
			}
		}
		out = append(out, entry)
	}
	return out, nil
}
