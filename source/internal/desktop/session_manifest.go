package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	sessionMaxFiles     = 256
	sessionMaxBytes     = 256 << 20
	sessionSidecarLimit = 2 << 20
	sessionFontLimit    = 20 << 20 // ModConfMenu includes a 16 MB CJK font.
	sessionHostDir      = "plugins/HostSession/"
	sessionMenuDir      = "plugins/ModConfMenu/"
	sessionUIDir        = "plugins/PersonalUI/"
	sessionHudDigest    = "615231c805afc90d035e9b76da8506d0f4aa82be2f52bbd0d20541b90fde2b5a"
	sessionMenuPatcher  = "patchers/ModConfMenu.Patcher.dll"
	sessionMenuPatchSHA = "b3ba51130cf2ac8323a520f20f326520769edb3455827bd36a333b623b34adfb"
	sessionMenuV5SHA    = "08344d525fa47bb2ca3c3d7a7605c8d74cfb58fa1bbb120f036adb97a627eb2d"
)

type sessionFile struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

type sessionManifest struct {
	Files []sessionFile `json:"files"`
}

func (f sessionFile) matches(data []byte) bool {
	if schema := sessionConfigForPath(f.Path); schema != nil {
		return f.matchesConfig(schema, data)
	}
	if int64(len(data)) != f.Size || syncDigest(data) != f.SHA256 {
		return false
	}
	return !strings.EqualFold(path.Ext(f.Path), ".dll") || managedLocalDLL(data)
}

func (f sessionFile) matchesConfig(schema *sessionConfigSchema, data []byte) bool {
	if schema == nil || schema.path != f.Path || int64(len(data)) != f.Size || syncDigest(data) != f.SHA256 {
		return false
	}
	canonical, err := canonicalSessionConfig(schema, data)
	return err == nil && bytes.Equal(data, canonical)
}

func sessionFileRecord(name string, data []byte) sessionFile {
	return sessionFile{Path: name, SHA256: syncDigest(data), Size: int64(len(data))}
}

func sessionManifestDigest(m sessionManifest) (string, error) {
	if err := validateSessionManifest(m); err != nil {
		return "", err
	}
	return sessionFilesDigest(m.Files), nil
}

func sessionFilesDigest(files []sessionFile) string {
	canonical := slices.Clone(files)
	slices.SortFunc(canonical, func(a, b sessionFile) int {
		return strings.Compare(strings.ToLower(a.Path), strings.ToLower(b.Path))
	})
	raw, _ := json.Marshal(canonical)
	return syncDigest(raw)
}

func sessionAssetLimit(dest string) int64 {
	if _, _, ok := sessionPackagePath(dest); ok {
		return maxLocalZIPFileBytes
	}
	if asset := sessionPluginAssetForPath(dest); asset != nil {
		return asset.size
	}
	if sessionConfigForPath(dest) != nil {
		return sessionConfigLimit
	}
	if strings.HasPrefix(dest, sessionMenuDir+"fonts/") && sessionManifestPath(dest) {
		return sessionFontLimit
	}
	return sessionSidecarLimit
}

func validateSessionManifest(m sessionManifest) error {
	if len(m.Files) < 2 || len(m.Files) > sessionMaxFiles {
		return errors.New("the host session file count is outside the supported range")
	}
	ids := make(map[string]string)
	assets := make(map[string]sessionFile)
	digests := make(map[string]int64)
	paths := make(map[string]bool)
	var total int64
	for _, f := range m.Files {
		if !sessionManifestPath(f.Path) || !modpackSHA256Pattern.MatchString(f.SHA256) || f.Size <= 0 ||
			f.Size > addonDLLLimit || (!strings.EqualFold(path.Ext(f.Path), ".dll") && f.Size > sessionAssetLimit(f.Path)) {
			return errors.New("the host session contains an invalid file entry")
		}
		key := strings.ToLower(f.Path)
		if paths[key] {
			return errors.New("the host session repeats a destination")
		}
		paths[key] = true
		if sessionMenuLocalDigest(f.SHA256) && !sessionMenuLocalFile(f) {
			return errors.New("the local ModConfMenu set contains a file at an unsupported destination")
		}
		if (f.SHA256 == sessionMenuNexusV5SHA || f.SHA256 == sessionMenuNexusV5Addon) && !sessionMenuNexusReviewedFile(f) {
			return errors.New("the reviewed Nexus ModConfMenu set contains an invalid file entry")
		}
		if asset := sessionPluginAssetForPath(f.Path); asset != nil {
			assets[asset.leaf] = f
		}
		id := modpackID(path.Base(f.Path))
		if id != "" {
			if ids[id] != "" {
				return errors.New("the host session repeats a plugin ID")
			}
			ids[id] = f.SHA256
		}
		if size, ok := digests[f.SHA256]; ok && size != f.Size {
			return errors.New("the host session lists inconsistent file sizes")
		}
		digests[f.SHA256] = f.Size
		if id == modpackID(bridgeDLL) && launchBridgeVersion(setupInspection{InstalledSHA256: f.SHA256}) == "" {
			return errors.New("the host session requires the exact Player Sync bridge bundled with this desktop")
		}
		total += f.Size
	}
	if total > sessionMaxBytes {
		return errors.New("the host session exceeds the transfer size limit")
	}
	if ids[modpackID(bridgeDLL)] == "" || ids["modconfmenu"] == "" {
		return errors.New("the host session requires Player Sync and ModConfMenu")
	}
	if err := validateSessionPackages(m.Files, ids); err != nil {
		return err
	}
	packageDLLs := make(map[string]string)
	for _, f := range m.Files {
		if owner, member, ok := sessionPackagePath(f.Path); ok && modpackID(path.Base(member)) == owner {
			packageDLLs[owner] = f.Path
		}
	}
	for _, asset := range sessionPluginAssets {
		dll := packageDLLs[asset.pluginID]
		if dll == "" {
			continue
		}
		if _, flat := assets[asset.leaf]; flat {
			return errors.New("the host session lists a reviewed package asset outside its owning package")
		}
		want := path.Join(path.Dir(dll), asset.leaf)
		for _, f := range m.Files {
			if f.Path == want {
				assets[asset.leaf] = f
				break
			}
		}
	}
	var patcher string
	var menuHasFonts bool
	for _, f := range m.Files {
		if schema := sessionConfigForPath(f.Path); schema != nil && sessionConfigForBuild(f.Path, ids[schema.pluginID]) == nil {
			return errors.New("the host gameplay settings do not match a reviewed mod build")
		}
		if f.Path == sessionMenuPatcher {
			patcher = f.SHA256
		}
		if strings.HasPrefix(f.Path, sessionMenuDir+"fonts/") && f.Path != sessionMenuDir+sessionMenuFontLicense {
			menuHasFonts = true
		}
	}
	if err := validateSessionMenuBuild(ids["modconfmenu"], ids["modconfmenu.addon"], patcher); err != nil {
		return err
	}
	if _, hasLicense := assets[sessionMenuFontLicense]; menuHasFonts && !hasLicense &&
		(sessionMenuPublishedV5(ids["modconfmenu"]) || ids["modconfmenu"] == sessionMenuLocalSHA) {
		return errors.New("the deployed ModConfMenu fonts are missing their reviewed license")
	}
	return validateSessionPluginAssets(ids, assets)
}

func sessionManifestPath(name string) bool {
	if !fs.ValidPath(name) || len(name) > 176 || strings.ContainsAny(name, "\\:") {
		return false
	}
	if leaf, ok := strings.CutPrefix(name, sessionHostDir); ok {
		if sessionPluginAssetForPath(name) != nil {
			return true
		}
		id := modpackID(leaf)
		return id != "" && id != "modconfmenu" && id != "modconfmenu.addon"
	}
	if leaf, ok := strings.CutPrefix(name, sessionMenuDir); ok {
		id := modpackID(leaf)
		return id == "modconfmenu" || id == "modconfmenu.addon" || sessionMenuSidecar(leaf)
	}
	if _, _, ok := sessionPackagePath(name); ok {
		return true
	}
	return name == sessionMenuPatcher || sessionConfigForPath(name) != nil
}

func sessionMenuSidecar(name string) bool {
	if name == "theme.json" || name == sessionMenuFontLicense {
		return true
	}
	parent, leaf := path.Split(name)
	ext := strings.ToLower(path.Ext(leaf))
	validName := modpackID(strings.TrimSuffix(leaf, path.Ext(leaf))+".dll") != ""
	if !validName {
		return false
	}
	if parent == "fonts/" {
		return ext == ".otf" || ext == ".ttf"
	}
	if ext != ".cfg" {
		return false
	}
	if parent == "translation/" {
		return true
	}
	id, ok := strings.CutPrefix(strings.TrimSuffix(parent, "/"), "translation/")
	return ok && modpackID(id+".dll") != ""
}

var (
	errSessionSourceBounds   = errors.New("the session file is empty or oversized")
	errSessionSourceUnstable = errors.New("the session file changed during inspection")
)

// Keep the original error available to callers without exposing filesystem
// paths or config content in host launch messages and local event records.
type sessionFileProblem struct {
	message string
	cause   error
}

func (e *sessionFileProblem) Error() string { return e.message }
func (e *sessionFileProblem) Unwrap() error { return e.cause }

func sessionManifestReadError(err error) error {
	message := "A package file or directory could not be verified"
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		message = "Verification expired before the file check finished"
	case errors.Is(err, errSessionPackageReceipt):
		message = "No matching local installation receipt was found"
	case errors.Is(err, errLocalArchiveChanged):
		message = "The installed package differs from its reviewed receipt or file set"
	case errors.Is(err, errSessionSourceUnstable):
		message = "A file changed while Player Sync was reading it"
	case errors.Is(err, errSessionSourceBounds):
		message = "A required file is empty or exceeds the size limit"
	case errors.Is(err, errVortexLink):
		message = "A deployed Vortex file could not be verified against its staging record"
	case errors.Is(err, fs.ErrNotExist):
		message = "A required file is missing"
	case errors.Is(err, fs.ErrPermission):
		message = "A required file could not be read due to file permissions"
	}
	return &sessionFileProblem{message: message, cause: err}
}

// Only an observed write to the same regular leaf can authorize a second read.
type sessionSourceInPlaceWrite struct{ leaf fs.FileInfo }

func (*sessionSourceInPlaceWrite) Error() string { return errSessionSourceUnstable.Error() }
func (*sessionSourceInPlaceWrite) Unwrap() error { return errSessionSourceUnstable }

func sessionSourceFile(ctx context.Context, root *os.Root, links *vortexLinkInventory, name string, limit int64) ([]byte, error) {
	return sessionSourceFileWithIdentity(ctx, root, links, name, limit, nil)
}

func sessionSourceFileWithIdentity(ctx context.Context, root *os.Root, links *vortexLinkInventory, name string, limit int64, requiredLeaf fs.FileInfo) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := verifySessionFolders(root, path.Dir(name)); err != nil {
		return nil, err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	var data []byte
	read := func(r io.Reader, size int64) error {
		if size <= 0 || size > limit {
			return errSessionSourceBounds
		}
		var err error
		data, err = io.ReadAll(io.LimitReader(r, size+1))
		if err != nil {
			return errors.New("the session file could not be read")
		}
		if int64(len(data)) != size {
			return errSessionSourceUnstable
		}
		return ctx.Err()
	}
	if requiredLeaf == nil && vortexFileSymlink(info) && links != nil {
		_, err = links.read(name, limit, read)
		return data, err
	}
	if !info.Mode().IsRegular() || bridgeReparse(info) {
		return nil, errors.New("the session file is not a regular file")
	}
	if requiredLeaf != nil && !os.SameFile(requiredLeaf, info) {
		return nil, errSessionSourceUnstable
	}
	f, err := setupOpenDLL(root, name, info)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	readErr := read(f, info.Size())
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A staged config can be empty while the game rewrites it. Check the
	// pinned inode and its link count before allowing the caller to wait.
	if readErr != nil && !errors.Is(readErr, errSessionSourceUnstable) &&
		!(requiredLeaf != nil && info.Size() == 0 && errors.Is(readErr, errSessionSourceBounds)) {
		return nil, readErr
	}
	after, err := root.Lstat(name)
	if err != nil || !after.Mode().IsRegular() || bridgeReparse(after) || !os.SameFile(info, after) {
		return nil, errSessionSourceUnstable
	}
	if !sameVortexFile(info, after) {
		if linked, err := bridgeHardLink(f, after); err != nil || linked {
			return nil, errSessionSourceUnstable
		}
		return nil, &sessionSourceInPlaceWrite{leaf: after}
	}
	if requiredLeaf != nil {
		if linked, err := bridgeHardLink(f, after); err != nil || linked {
			return nil, errSessionSourceUnstable
		}
	}
	if readErr != nil {
		return nil, readErr
	}
	return data, ctx.Err()
}

func (a *App) snapshotHostSession(ctx context.Context, root, manager string, items []packItem) (sessionManifest, map[string][]byte, error) {
	m, files, err := snapshotSessionManifestWithPackages(ctx, root, manager, items, true, a.dir)
	if err != nil {
		a.sessionAudit("host inventory blocked", "warn", "The host deployment did not pass the temporary session inventory checks.")
		return m, files, err
	}
	if err := validateSessionConfigCoverage(m); err != nil {
		a.sessionAudit("host gameplay settings missing", "warn", err.Error())
		return sessionManifest{}, nil, err
	}
	if sessionMenuHasLocalBuild(m.Files) {
		a.sessionAudit("host local menu verified", "info", "Verified a matching local ModConfMenu plugin, add-on and patcher on the host.")
	}
	if hasSessionPackages(m.Files) {
		owners := make(map[string]bool)
		members := 0
		for _, file := range m.Files {
			if owner, _, ok := sessionPackagePath(file.Path); ok {
				owners[owner] = true
				members++
			}
		}
		a.sessionAudit("host local packages verified", "info", fmt.Sprintf("Verified %d independently sourced session files across %d locally approved packages.", members, len(owners)))
	}
	configured := make(map[string]bool)
	installed := make(map[string]string)
	var assetCount int64
	for _, f := range m.Files {
		if sessionPluginAssetForPath(f.Path) != nil {
			assetCount++
		}
		if schema := sessionConfigForPath(f.Path); schema != nil {
			configured[schema.pluginID] = true
		}
		if id := modpackID(path.Base(f.Path)); id != "" {
			installed[id] = f.SHA256
		}
	}
	if assetCount > 0 {
		a.sessionAudit("plugin assets verified", "info", fmt.Sprintf("Verified %d reviewed assets beside their owning plugins.", assetCount))
	}
	if len(configured) > 0 {
		a.sessionAudit("gameplay settings collected", "info", fmt.Sprintf("Prepared reviewed gameplay settings for %d mods.", len(configured)))
	}
	for _, schema := range sessionConfigSchemas {
		if digest := installed[schema.pluginID]; digest != "" && !schema.acceptsBuild(digest) {
			a.sessionAudit("gameplay settings unsupported build", "warn", fmt.Sprintf("The deployed %s build has no reviewed settings to transfer.", schema.pluginID))
		}
	}
	return m, files, nil
}

func (a *App) verifyHostSession(ctx context.Context, root, manager string, items []packItem, expected sessionManifest) error {
	current, _, err := snapshotSessionManifestWithPackages(ctx, root, manager, items, false, a.dir)
	if err != nil {
		return err
	}
	if sessionFilesDigest(current.Files) != sessionFilesDigest(expected.Files) {
		return errors.New("the host session files changed after review")
	}
	return nil
}

func snapshotSessionManifest(ctx context.Context, rootPath, manager string, items []packItem, keepBytes bool) (sessionManifest, map[string][]byte, error) {
	return snapshotSessionManifestWithPackages(ctx, rootPath, manager, items, keepBytes, "")
}

func snapshotSessionManifestWithPackages(ctx context.Context, rootPath, manager string, items []packItem, keepBytes bool, appDir string) (sessionManifest, map[string][]byte, error) {
	var m sessionManifest
	if err := ctx.Err(); err != nil {
		return m, nil, err
	}
	required := map[string]bool{modpackID(bridgeDLL): true, "modconfmenu": true}
	target := packItemsByID(items)
	selection := make(map[string]bool)
	if packItemEnabled(target["modconfmenu.addon"], true) {
		selection["modconfmenu.addon"] = true
	}
	for _, item := range items {
		if packItemRequiresTransfer(item) {
			required[item.ID] = true
		}
	}
	for id := range required {
		if !packItemEnabled(target[id], true) {
			return m, nil, fmt.Errorf("a required session dependency is excluded from guests: %s", id)
		}
		selection[id] = true
	}
	inventory, err := scanModpackWithLinks(rootPath, selection, allowVortexRead(manager))
	if err != nil || inventory.incomplete {
		return m, nil, errors.New("the host plugin inventory could not be verified")
	}
	src, err := os.OpenRoot(rootPath)
	if err != nil {
		return m, nil, errors.New("could not open the host deployment")
	}
	defer src.Close()
	var links *vortexLinkInventory
	if allowVortexRead(manager) {
		links = currentVortexLinks(src)
		defer links.close()
	}
	var total int64
	files := make(map[string][]byte)
	appendFile := func(data []byte, dest, expected string) error {
		if len(m.Files) >= sessionMaxFiles || !sessionManifestPath(dest) || int64(len(data)) > sessionMaxBytes-total {
			return errors.New("the host session file list cannot be shared")
		}
		rec := sessionFileRecord(dest, data)
		if expected != "" && expected != rec.SHA256 || !rec.matches(data) {
			return errors.New("the host file changed or is not a managed plugin")
		}
		total += rec.Size
		m.Files = append(m.Files, rec)
		if keepBytes {
			files[rec.SHA256] = data
		}
		return nil
	}
	add := func(source, dest string, limit int64, expected string) error {
		data, err := sessionSourceFile(ctx, src, links, source, min(limit, sessionMaxBytes-total))
		if err != nil {
			return sessionManifestReadError(err)
		}
		return appendFile(data, dest, expected)
	}
	appendPackage := func(entries map[string]sessionFile, data map[string][]byte) error {
		for _, dest := range slices.Sorted(maps.Keys(entries)) {
			entry := entries[dest]
			if len(m.Files) >= sessionMaxFiles || entry.Size > sessionMaxBytes-total {
				return errors.New("the host session file list cannot be shared")
			}
			if !entry.matches(data[entry.SHA256]) || entry.Path != dest {
				return errLocalArchiveChanged
			}
			total += entry.Size
			// Guests must independently source these files. Keep them
			// out of the host's transferable payloads.
			m.Files = append(m.Files, entry)
		}
		return nil
	}
	packageDLLs := make(map[string]bool)
	for _, packageID := range []string{sessionFieldTerminal, sessionWarningSounds} {
		if inventory.files[packageID].copies == 0 {
			continue
		}
		entries, data, err := readLocalSessionSidecarPackage(ctx, src, links, inventory.files, packageID)
		if err != nil {
			return m, nil, err
		}
		for _, name := range slices.Sorted(maps.Keys(entries)) {
			entry := entries[name]
			if id := modpackID(path.Base(entry.Path)); id != "" {
				if target[id].SHA256 != entry.SHA256 {
					return m, nil, fmt.Errorf("%s requires an exact active profile pin for %s", localSessionPackageName(packageID), id)
				}
				packageDLLs[id] = true
			}
		}
		if err := appendPackage(entries, data); err != nil {
			return m, nil, err
		}
	}
	for _, id := range sortedModpackIDs(inventory.files) {
		if packageDLLs[id] {
			continue
		}
		file := inventory.files[id]
		if !file.verifiedRead() {
			return m, nil, fmt.Errorf("could not verify one deployed copy of %s", id)
		}
		if pin := target[id].SHA256; pin != "" && pin != file.digest {
			return m, nil, fmt.Errorf("the deployed plugin does not match the active profile pin: %s", id)
		}
		local, err := isLocalSessionPackage(ctx, src, links, id, file)
		if err != nil {
			return m, nil, fmt.Errorf("the deployed package for %s could not be verified. %w", id, sessionManifestReadError(err))
		}
		var packageEntries map[string]sessionFile
		var packageData map[string][]byte
		if local {
			if appDir == "" || target[id].SHA256 != file.digest {
				return m, nil, fmt.Errorf("the installed package for %s requires an exact local profile pin", id)
			}
			packageEntries, packageData, err = readSessionPackage(ctx, appDir, rootPath, src, manager, id, file.digest, target[id].SourceRef)
		} else {
			packageEntries, packageData, err = vortexSessionPackage(ctx, links, inventory.files, id, file.path, file.digest, false)
		}
		if err != nil {
			if local {
				err = sessionManifestReadError(err)
			}
			return m, nil, fmt.Errorf("could not verify the full package for %s: %w", id, err)
		}
		if len(packageEntries) != 0 {
			if target[id].SHA256 != file.digest {
				return m, nil, fmt.Errorf("the installed package for %s requires an exact local profile pin", id)
			}
			if err := appendPackage(packageEntries, packageData); err != nil {
				return m, nil, err
			}
			continue
		}
		dest := sessionHostDir + path.Base(file.path)
		if id == "modconfmenu" || id == "modconfmenu.addon" {
			dest = sessionMenuDir + path.Base(file.path)
		}
		if err := add(file.path, dest, addonDLLLimit, file.digest); err != nil {
			return m, nil, fmt.Errorf("could not prepare %s for the host session: %w", id, err)
		}
		if err := collectSessionPluginAssets(src, id, file.path, file.digest, add); err != nil {
			return m, nil, err
		}
	}
	for id := range required {
		if inventory.files[id].copies == 0 {
			return m, nil, fmt.Errorf("a required host plugin is not deployed: %s", id)
		}
	}
	menuPath := inventory.files["modconfmenu"].path
	if err := collectSessionMenuSidecars(src, path.Dir(menuPath), add); err != nil {
		return m, nil, err
	}
	if err := collectSessionMenuPatcher(src, sessionMenuExpectedPatcher(inventory.files["modconfmenu"].digest), add); err != nil {
		return m, nil, err
	}
	for i := range sessionConfigSchemas {
		schema := &sessionConfigSchemas[i]
		schema = sessionConfigForBuild(schema.path, inventory.files[schema.pluginID].digest)
		if schema == nil {
			continue
		}
		if _, err := src.Lstat(schema.path); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return m, nil, fmt.Errorf("could not inspect local gameplay settings for %s", schema.pluginID)
		}
		data, err := sessionSourceFile(ctx, src, nil, schema.path, sessionConfigLimit)
		if err != nil {
			return m, nil, fmt.Errorf("could not read local gameplay settings for %s", schema.pluginID)
		}
		data, err = canonicalSessionConfig(schema, data)
		if err != nil {
			return m, nil, fmt.Errorf("could not prepare gameplay settings for %s: %w", schema.pluginID, err)
		}
		if err := appendFile(data, schema.path, ""); err != nil {
			return m, nil, err
		}
	}
	slices.SortFunc(m.Files, func(a, b sessionFile) int { return strings.Compare(a.Path, b.Path) })
	if err := validateSessionManifest(m); err != nil {
		return m, nil, err
	}
	return m, files, nil
}

func collectSessionMenuPatcher(src *os.Root, expected string, add func(source, dest string, limit int64, expected string) error) error {
	var source string
	for _, candidate := range []string{sessionMenuPatcher, "patchers/Nexus-ModConfMenu/ModConfMenu.Patcher.dll"} {
		if _, err := src.Lstat(candidate); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil || source != "" {
			return errors.New("could not identify one deployed ModConfMenu patcher")
		}
		source = candidate
	}
	if source == "" {
		return nil
	}
	if err := add(source, sessionMenuPatcher, addonDLLLimit, expected); err != nil {
		return errors.New("the deployed ModConfMenu patcher does not match the reviewed build")
	}
	return nil
}

func collectSessionMenuSidecars(src *os.Root, dir string, add func(source, dest string, limit int64, expected string) error) error {
	for _, base := range []string{"theme.json", "fonts", "translation"} {
		root := path.Join(dir, base)
		if _, err := src.Lstat(root); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return errors.New("the ModConfMenu assets could not be inspected")
		}
		if base == "theme.json" {
			if err := add(root, sessionMenuDir+base, sessionSidecarLimit, ""); err != nil {
				return errors.New("the ModConfMenu theme could not be verified")
			}
			continue
		}
		if err := collectSessionMenuAssetFolder(src, dir, base, add); err != nil {
			return err
		}
	}
	return nil
}

func collectSessionMenuAssetFolder(src *os.Root, dir, rel string, add func(source, dest string, limit int64, expected string) error) error {
	folder := path.Join(dir, rel)
	if err := verifySessionFolders(src, folder); err != nil {
		return errors.New("the ModConfMenu assets folder is unreadable or redirected")
	}
	f, err := src.Open(folder)
	if err != nil {
		return errors.New("the ModConfMenu assets folder could not be opened")
	}
	defer f.Close()
	entries, err := f.ReadDir(sessionMaxFiles + 1)
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > sessionMaxFiles {
		return errors.New("the ModConfMenu assets could not be listed within the file limit")
	}
	for _, entry := range entries {
		name := path.Join(rel, entry.Name())
		if entry.IsDir() && rel == "translation" && modpackID(entry.Name()+".dll") != "" {
			if err := collectSessionMenuAssetFolder(src, dir, name, add); err != nil {
				return err
			}
			continue
		}
		if sessionMenuSidecar(name) && sessionPluginAssetForPath(sessionMenuDir+name) == nil {
			if err := add(path.Join(dir, name), sessionMenuDir+name, sessionAssetLimit(sessionMenuDir+name), ""); err != nil {
				return fmt.Errorf("could not verify ModConfMenu asset %s: %w", name, err)
			}
		}
	}
	return nil
}
