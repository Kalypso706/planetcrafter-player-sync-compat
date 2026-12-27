package desktop

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

var errVortexLink = errors.New("the Vortex deployment link could not be verified")

type vortexDeployment struct {
	Version          int    `json:"version"`
	Instance         string `json:"instance"`
	GameID           string `json:"gameId"`
	TargetPath       string `json:"targetPath"`
	StagingPath      string `json:"stagingPath"`
	DeploymentMethod string `json:"deploymentMethod"`
	Files            []struct {
		Source  string `json:"source"`
		Target  string `json:"target"`
		RelPath string `json:"relPath"`
	} `json:"files"`
}

// The Vortex profile snapshot or the paired BepInEx deployment manifests
// establish the staging directory. Only matching entries can supply bytes.
// This reader exposes no staging paths or file handles suitable for writes.
type vortexLinkInventory struct {
	root, staging *os.Root
	files         map[string]string
	paths         map[string]string
	gameBootstrap bool
	deployment    []vortexManifestStamp
	profileDir    string
}

func vortexManifestName(name string) bool {
	name = strings.ToLower(name)
	return name == ".vortex.deployment.json" ||
		strings.HasPrefix(name, "vortex.deployment.") && strings.HasSuffix(name, ".json")
}

func currentVortexLinks(root *os.Root) *vortexLinkInventory {
	if !setupVortexMarkers(root.Name()) {
		return nil
	}
	dir, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(dir) {
		return nil
	}
	dir = filepath.Join(dir, "PlanetCrafterPlayerSync")
	raw, err := readVortexProfiles(dir)
	if errors.Is(err, os.ErrNotExist) {
		return readVortexDeployedLinks(root, dir)
	}
	if err != nil {
		return nil
	}
	game, view := vortexProfileGameFromJSON(raw, filepath.Dir(root.Name()), time.Now())
	if !view.Fresh {
		return nil
	}
	return loadVortexLinks(root, game)
}

// Windows can give Vortex an 8.3 path while Steam discovery returns the long
// path. Accept an alias only if both ordinary local directories have the same
// file identity. No junction or symlink traversal is permitted for this check.
func sameVortexDirectory(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if steamPathKey(a) == steamPathKey(b) {
		return true
	}
	if runtime.GOOS != "windows" || (!strings.Contains(a, "~") && !strings.Contains(b, "~")) ||
		!strings.EqualFold(filepath.VolumeName(a), filepath.VolumeName(b)) {
		return false
	}
	left, err := openVortexAbsoluteDirectory(a)
	if err != nil {
		return false
	}
	defer left.Close()
	right, err := openVortexAbsoluteDirectory(b)
	if err != nil {
		return false
	}
	defer right.Close()
	x, ex := left.Stat(".")
	y, ey := right.Stat(".")
	return ex == nil && ey == nil && os.SameFile(x, y)
}

func loadVortexLinks(root *os.Root, game vortexGameProfiles) *vortexLinkInventory {
	if !strings.EqualFold(filepath.Base(root.Name()), "BepInEx") {
		return nil
	}
	return loadVortexLinkScope(root, game, false)
}

func loadVortexLinkScope(root *os.Root, game vortexGameProfiles, gameBootstrap bool) *vortexLinkInventory {
	gameDir := root.Name()
	if !gameBootstrap {
		gameDir = filepath.Dir(gameDir)
	}
	if game.DeployedID == "" || game.DeployedID != game.ActiveID ||
		game.GameID == "" || game.Instance == "" ||
		!sameVortexDirectory(game.Path, gameDir) {
		return nil
	}
	parent, err := openVortexAbsoluteDirectory(gameDir)
	if err != nil {
		return nil
	}
	defer parent.Close()
	deployment := parent
	if !gameBootstrap {
		deployment, err = openVortexDirectories(parent, filepath.Base(root.Name()))
		if err != nil {
			return nil
		}
		defer deployment.Close()
	}
	original, origErr := root.Stat(".")
	opened, openErr := deployment.Stat(".")
	if origErr != nil || openErr != nil || !os.SameFile(original, opened) {
		return nil
	}
	staging, err := openVortexAbsoluteDirectory(game.StagingPath)
	if err != nil {
		return nil
	}
	v := &vortexLinkInventory{root: root, staging: staging, files: map[string]string{}, gameBootstrap: gameBootstrap}
	type manifestDirectory struct {
		root *os.Root
		dir  string
	}
	dirs := []manifestDirectory{{parent, "."}}
	if !gameBootstrap {
		dirs = append(dirs, manifestDirectory{root, "."}, manifestDirectory{root, "plugins"})
		for _, relative := range []string{"core", "patchers"} {
			if _, err := root.Lstat(relative); errors.Is(err, fs.ErrNotExist) {
				continue
			}
			dirs = append(dirs, manifestDirectory{root, relative})
		}
	}
	for _, dir := range dirs {
		if err := v.readManifests(dir.root, dir.dir, game); err != nil {
			v.close()
			return nil
		}
	}
	return v
}

func (v *vortexLinkInventory) close() {
	if v != nil {
		v.staging.Close()
	}
}

func (v *vortexLinkInventory) readManifests(base *os.Root, dir string, game vortexGameProfiles) error {
	folder, err := openVortexDirectories(base, dir)
	if err != nil {
		return err
	}
	defer folder.Close()
	names, err := vortexManifestNames(folder)
	if err != nil {
		return err
	}
	for _, name := range names {
		if err := v.readManifest(folder, name, game); err != nil {
			return err
		}
	}
	return nil
}

func vortexManifestNames(folder *os.Root) ([]string, error) {
	handle, err := folder.Open(".")
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	var found []string
	for batch := 0; batch < 48; batch++ {
		names, err := handle.Readdirnames(256)
		for _, name := range names {
			if !vortexManifestName(name) {
				continue
			}
			if len(found) >= 16 || !vortexRelative(name) {
				return nil, errVortexLink
			}
			found = append(found, name)
		}
		if errors.Is(err, io.EOF) {
			return found, nil
		}
		if err != nil {
			return nil, err
		}
	}
	return nil, errVortexLink
}

func (v *vortexLinkInventory) readManifest(folder *os.Root, name string, game vortexGameProfiles) error {
	manifest, err := readVortexDeployment(folder, name)
	if err != nil || manifest.GameID != game.GameID ||
		manifest.Instance != game.Instance ||
		!sameVortexDirectory(manifest.StagingPath, v.staging.Name()) {
		return errVortexLink
	}
	if !manifest.symlinkDeployment() {
		return nil
	}
	return v.addManifestFiles(folder, manifest)
}

func readVortexDeployment(folder *os.Root, name string) (vortexDeployment, error) {
	data, present, err := readF7File(folder, name, 2<<20)
	var manifest vortexDeployment
	if err != nil || !present || json.Unmarshal(data, &manifest) != nil ||
		manifest.Version != 1 || !filepath.IsAbs(manifest.TargetPath) ||
		!sameVortexDirectory(manifest.TargetPath, folder.Name()) {
		return vortexDeployment{}, errVortexLink
	}
	return manifest, nil
}

func (m vortexDeployment) symlinkDeployment() bool {
	return m.DeploymentMethod == "symlink_activator" || m.DeploymentMethod == "symlink_activator_elevated"
}

func (v *vortexLinkInventory) addManifestFiles(folder *os.Root, manifest vortexDeployment) error {
	for _, f := range manifest.Files {
		if !vortexRelative(f.RelPath) || !vortexRelative(f.Source) || filepath.Base(f.Source) != f.Source ||
			f.Target != "" && !vortexRelative(f.Target) {
			return errVortexLink
		}
		target, err := filepath.Rel(v.root.Name(), filepath.Join(folder.Name(), f.Target, f.RelPath))
		if err != nil || !vortexRelative(target) {
			continue // The game-level manifest can include files outside BepInEx.
		}
		key := steamPathKey(target)
		if !v.allowedLeaf(key) {
			continue
		}
		if _, exists := v.files[key]; exists || len(v.files) >= 12000 {
			return errVortexLink
		}
		v.files[key] = filepath.Join(f.Source, f.RelPath)
		if v.paths == nil {
			v.paths = make(map[string]string)
		}
		v.paths[key] = filepath.ToSlash(target)
	}
	return nil
}

func vortexGameBootstrapLeaf(name string) bool {
	return name == "winhttp.dll" || name == "doorstop_config.ini"
}

func vortexCoreLoaderLeaf(name string) bool {
	for _, leaf := range sessionLoaderFiles {
		if name == steamPathKey(filepath.Join("core", leaf)) {
			return true
		}
	}
	return false
}

func vortexMenuPatcherLeaf(name string) bool {
	return name == steamPathKey(filepath.Join("patchers", "ModConfMenu.Patcher.dll")) ||
		name == steamPathKey(filepath.Join("patchers", "Nexus-ModConfMenu", "ModConfMenu.Patcher.dll"))
}

func (v *vortexLinkInventory) allowedLeaf(name string) bool {
	if v.gameBootstrap {
		return vortexGameBootstrapLeaf(name)
	}
	return vortexCoreLoaderLeaf(name) || vortexMenuPatcherLeaf(name) ||
		strings.HasPrefix(name, "plugins"+string(filepath.Separator))
}

// Only native bootstrap files at the game root and the known loader files
// inside BepInEx may be read through this entry point. Callers validate format
// and contents independently before launching or staging the files.
func readVerifiedVortexBootstrap(root *os.Root, name string, limit int64) ([]byte, error) {
	if root == nil || !vortexRelative(name) || limit <= 0 {
		return nil, errVortexLink
	}
	name = filepath.FromSlash(name)
	key := steamPathKey(name)
	gameBootstrap := vortexGameBootstrapLeaf(key)
	if !gameBootstrap && (!strings.EqualFold(filepath.Base(root.Name()), "BepInEx") || !vortexCoreLoaderLeaf(key)) {
		return nil, errVortexLink
	}
	gameDir := root.Name()
	if !gameBootstrap {
		gameDir = filepath.Dir(gameDir)
	}
	game, err := readVortexProfileGame(gameDir)
	if err != nil {
		return nil, errVortexLink
	}
	links := loadVortexLinkScope(root, game, gameBootstrap)
	defer links.close()
	var contents []byte
	_, err = links.read(name, limit, func(r io.Reader, size int64) error {
		if size <= 0 {
			return errVortexLink
		}
		data, err := io.ReadAll(io.LimitReader(r, size+1))
		if err != nil || int64(len(data)) != size {
			return errVortexLink
		}
		contents = data
		return nil
	})
	if err != nil {
		return nil, err
	}
	return contents, nil
}

func vortexRelative(path string) bool {
	path = filepath.FromSlash(path)
	if !filepath.IsLocal(path) || filepath.Clean(path) != path || path == "." {
		return false
	}
	for _, part := range strings.Split(filepath.ToSlash(path), "/") {
		if part == "." || part == ".." || !filepath.IsLocal(part) ||
			strings.ContainsAny(part, "\\:\x00") || part != strings.TrimRight(part, " .") {
			return false
		}
	}
	return true
}

func openVortexAbsoluteDirectory(path string) (*os.Root, error) {
	if !filepath.IsAbs(path) || !vortexLocalVolume(path) {
		return nil, errVortexLink
	}
	volume := filepath.VolumeName(path) + string(filepath.Separator)
	base, err := os.OpenRoot(volume)
	if err != nil {
		return nil, err
	}
	defer base.Close()
	relative, err := filepath.Rel(volume, filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	return openVortexDirectories(base, relative)
}

// Pin each verified ordinary component before looking below it. The staging
// root and all DLL parents must stay within the local volume.
func openVortexDirectories(base *os.Root, relative string) (*os.Root, error) {
	current, err := base.OpenRoot(".")
	if err != nil || relative == "." {
		return current, err
	}
	if !vortexRelative(relative) {
		current.Close()
		return nil, errVortexLink
	}
	for _, part := range strings.Split(filepath.ToSlash(relative), "/") {
		expected, err := current.Lstat(part)
		if err != nil || !expected.IsDir() || bridgeReparse(expected) {
			current.Close()
			return nil, errVortexLink
		}
		next, err := current.OpenRoot(part)
		current.Close()
		if err != nil {
			return nil, err
		}
		opened, err := next.Stat(".")
		if err != nil || !os.SameFile(expected, opened) {
			next.Close()
			return nil, errVortexLink
		}
		current = next
	}
	return current, nil
}

func (v *vortexLinkInventory) target(path string) (*os.Root, string, fs.FileInfo, error) {
	if v == nil {
		return nil, "", nil, errVortexLink
	}
	relative := v.files[steamPathKey(filepath.FromSlash(path))]
	if relative == "" {
		return nil, "", nil, errVortexLink
	}
	folder, err := openVortexDirectories(v.root, filepath.Dir(path))
	if err != nil {
		return nil, "", nil, errVortexLink
	}
	defer folder.Close()
	linked, err := folder.Readlink(filepath.Base(path))
	if err != nil {
		return nil, "", nil, errVortexLink
	}
	linked = filepath.FromSlash(linked)
	key := steamPathKey(filepath.FromSlash(path))
	if (v.gameBootstrap || v.deployment != nil || vortexCoreLoaderLeaf(key) || vortexMenuPatcherLeaf(key)) &&
		(filepath.Clean(linked) != linked || (!filepath.IsAbs(linked) && !vortexRelative(linked))) {
		return nil, "", nil, errVortexLink
	}
	if !filepath.IsAbs(linked) {
		if filepath.VolumeName(linked) != "" || strings.HasPrefix(linked, "\\") || strings.HasPrefix(linked, "/") {
			return nil, "", nil, errVortexLink
		}
		linked = filepath.Join(v.root.Name(), filepath.Dir(path), linked)
	}
	want := filepath.Join(v.staging.Name(), relative)
	if steamPathKey(filepath.Base(linked)) != steamPathKey(filepath.Base(want)) ||
		!sameVortexDirectory(filepath.Dir(linked), filepath.Dir(want)) {
		return nil, "", nil, errVortexLink
	}
	parent, err := openVortexDirectories(v.staging, filepath.Dir(relative))
	if err != nil {
		return nil, "", nil, errVortexLink
	}
	leaf := filepath.Base(relative)
	info, err := parent.Lstat(leaf)
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) {
		parent.Close()
		return nil, "", nil, errVortexLink
	}
	return parent, leaf, info, nil
}

// Read an attested file through its pinned staging directory. Re-resolve both
// ends afterward to detect a redeploy or replacement during inspection.
func (v *vortexLinkInventory) read(path string, ceiling int64, read func(io.Reader, int64) error) (int64, error) {
	return v.readLeaf(path, ceiling, false, read)
}

func (v *vortexLinkInventory) readLeaf(path string, ceiling int64, verifiedPackageMember bool, read func(io.Reader, int64) error) (int64, error) {
	if v == nil || (v.deployment != nil && ((!verifiedPackageMember && !v.deployedReadAllowed(path)) || !v.deploymentMatches())) {
		return 0, errVortexLink
	}
	before, err := v.root.Lstat(path)
	if err != nil || !vortexFileSymlink(before) {
		return 0, errVortexLink
	}
	parent, leaf, info, err := v.target(path)
	if err != nil {
		return 0, errVortexLink
	}
	defer parent.Close()
	if info.Size() > ceiling || info.Size() > addonDLLLimit {
		return 0, errVortexLink
	}
	f, err := setupOpenDLL(parent, leaf, info)
	if err != nil {
		return 0, errVortexLink
	}
	defer f.Close()
	if err := read(f, info.Size()); err != nil {
		return 0, err
	}
	after, err := v.root.Lstat(path)
	if err != nil || !vortexFileSymlink(after) || !sameVortexFile(before, after) {
		return 0, errVortexLink
	}
	newParent, _, current, err := v.target(path)
	if err != nil {
		return 0, errVortexLink
	}
	newParent.Close()
	if !sameVortexFile(info, current) || (v.deployment != nil && !v.deploymentMatches()) {
		return 0, errVortexLink
	}
	return info.Size(), nil
}

func sameVortexFile(before, after fs.FileInfo) bool {
	return os.SameFile(before, after) && before.Size() == after.Size() && before.ModTime().Equal(after.ModTime())
}

func (v *vortexLinkInventory) knownLeaf(path string, info fs.FileInfo) bool {
	if v == nil || !vortexFileSymlink(info) {
		return false
	}
	parent, _, _, err := v.target(path)
	if err != nil {
		return false
	}
	parent.Close()
	return true
}
