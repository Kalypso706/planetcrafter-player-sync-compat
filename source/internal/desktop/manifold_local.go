package desktop

import (
	"context"
	"encoding/json"
	"io/fs"
	"path"
	"strings"
)

func preparationInstalledFiles(ctx context.Context, rootPath, manager string, wanted map[string]sessionFile, have map[string][]byte) map[string][]byte {
	files := make(map[string][]byte)
	wantedDLLs := make(map[string]bool)
	owners := make(map[string]string)
	for _, file := range wanted {
		if id := modpackID(path.Base(file.Path)); id != "" && runtimePluginPath(file.Path) {
			owners[id] = file.SHA256
		}
		if id := preparationOwningDLL(file); id != "" {
			wantedDLLs[id] = true
		}
		// The resolver groups the add-on with ModConfMenu, but the local
		// inventory indexes each assembly by its own DLL name.
		if strings.EqualFold(file.Path, sessionMenuDir+"ModConfMenu.Addon.dll") {
			wantedDLLs["modconfmenu.addon"] = true
		}
	}
	root, err := openVortexAbsoluteDirectory(rootPath)
	if err != nil || ctx.Err() != nil {
		if root != nil {
			root.Close()
		}
		return files
	}
	defer root.Close()
	inventory, err := scanModpackWithLinks(rootPath, wantedDLLs, allowVortexRead(manager))
	if err != nil || inventory.incomplete {
		return files
	}
	var links *vortexLinkInventory
	if allowVortexRead(manager) {
		links = currentVortexLinks(root)
		defer links.close()
	}
	wantedPaths := make(map[string]sessionFile)
	for _, file := range wanted {
		if !file.matches(have[file.SHA256]) {
			wantedPaths[file.Path] = file
		}
	}
	read := func(source, dest string, limit int64, _ string) error {
		file, ok := wantedPaths[dest]
		if !ok {
			return nil
		}
		data, err := sessionSourceFile(ctx, root, links, source, limit)
		if err == nil && file.matches(data) {
			files[file.SHA256] = data
		}
		return err
	}
	for dest, file := range wantedPaths {
		if ctx.Err() != nil {
			break
		}
		if schema := sessionConfigForPath(dest); schema != nil {
			owner := inventory.files[schema.pluginID]
			schema = sessionConfigForOwner(dest, owners)
			if schema == nil || !owner.verifiedRead() || owner.digest != owners[schema.pluginID] {
				continue
			}
			data, err := sessionSourceFile(ctx, root, nil, dest, sessionConfigLimit)
			if err != nil {
				continue
			}
			data, err = canonicalSessionConfig(schema, data)
			if err == nil && file.matchesConfig(schema, data) {
				files[file.SHA256] = data
			}
			continue
		}
		if id := modpackID(path.Base(dest)); id != "" && dest != sessionMenuPatcher {
			dll := inventory.files[id]
			if dll.copies == 1 && dll.digest == file.SHA256 {
				_ = read(dll.path, dest, file.Size, file.SHA256)
			}
			continue
		}
		if asset := sessionPluginAssetForPath(dest); asset != nil {
			dll := inventory.files[asset.pluginID]
			if dll.copies == 1 && asset.matchesOwner(dll.digest) {
				_ = read(path.Join(path.Dir(dll.path), asset.leaf), dest, file.Size, file.SHA256)
			}
		}
	}
	if menu := inventory.files["modconfmenu"]; menu.copies == 1 {
		_ = collectSessionMenuSidecars(root, path.Dir(menu.path), read)
		_ = collectSessionMenuPatcher(root, sessionMenuExpectedPatcher(menu.digest), read)
	}
	return files
}

func preparationManagerFiles(ctx context.Context, rootPath, manager string, packages []preparationPackage, wanted map[string]sessionFile, have map[string][]byte) map[string][]byte {
	files := make(map[string][]byte)
	profile, err := hostR2ReadProfile(ctx, rootPath, manager)
	if err != nil {
		return files
	}
	root, err := openVortexAbsoluteDirectory(profile.location)
	if err != nil {
		return files
	}
	defer root.Close()
	objects := 0
	for _, pkg := range packages {
		if ctx.Err() != nil || objects >= 12000 {
			return files
		}
		if !hostR2PackageName.MatchString(pkg.CacheName) || !localVersionPattern.MatchString(pkg.Version) {
			continue
		}
		waiting := preparationFiles(pkg.Digests, wanted, have)
		awaiting := make(map[string][]sessionFile)
		for _, file := range waiting {
			if files[file.SHA256] == nil && sessionConfigForPath(file.Path) == nil {
				leaf := strings.ToLower(path.Base(file.Path))
				awaiting[leaf] = append(awaiting[leaf], file)
			}
		}
		if len(awaiting) == 0 {
			continue
		}
		cache := path.Join("cache", pkg.CacheName, pkg.Version)
		raw, err := sessionSourceFile(ctx, root, nil, path.Join(cache, "manifest.json"), hostR2MetadataCap)
		var manifest localArchiveManifest
		_, short, _ := strings.Cut(pkg.CacheName, "-")
		if err != nil || json.Unmarshal(raw, &manifest) != nil ||
			(manifest.Name != short && manifest.Name != pkg.CacheName) || manifest.Version != pkg.Version {
			continue
		}
		if err := verifySessionFolders(root, cache); err != nil {
			continue
		}
		_ = fs.WalkDir(root.FS(), cache, func(name string, member fs.DirEntry, err error) error {
			objects++
			if ctx.Err() != nil || objects >= 12000 {
				return fs.SkipAll
			}
			if err != nil || member.IsDir() {
				return nil
			}
			key := strings.ToLower(member.Name())
			for _, file := range awaiting[key] {
				if files[file.SHA256] != nil {
					continue
				}
				data, err := sessionSourceFile(ctx, root, nil, name, file.Size)
				if err == nil && file.matches(data) {
					files[file.SHA256] = data
				}
			}
			return nil
		})
	}
	return files
}
