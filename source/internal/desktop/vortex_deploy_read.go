package desktop

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

type vortexManifestStamp struct {
	relative string
	info     fs.FileInfo
}

// Recover the deployed file inventory when the Vortex extension has never
// published a profile snapshot. Both typed manifests must agree. This does
// not assert an active Vortex profile or authorize bootstrap or manager writes.
func readVortexDeployedLinks(root *os.Root, profileDir string) *vortexLinkInventory {
	if !strings.EqualFold(filepath.Base(root.Name()), "BepInEx") {
		return nil
	}
	parent, err := openVortexAbsoluteDirectory(filepath.Dir(root.Name()))
	if err != nil {
		return nil
	}
	defer parent.Close()
	deployed, err := openVortexDirectories(parent, filepath.Base(root.Name()))
	if err != nil {
		return nil
	}
	defer deployed.Close()
	original, origErr := root.Stat(".")
	opened, openErr := deployed.Stat(".")
	if origErr != nil || openErr != nil || !os.SameFile(original, opened) {
		return nil
	}
	plugins, err := openVortexDirectories(deployed, "plugins")
	if err != nil {
		return nil
	}
	defer plugins.Close()
	main, mainStamp, err := typedVortexDeployment(deployed, ".", "vortex.deployment.bepinex-root.json")
	if err != nil || !vortexProfileIDPattern.MatchString(main.Instance) ||
		main.GameID != "planetcrafter" || !main.symlinkDeployment() || !vortexPlanetCrafterStaging(main.StagingPath) {
		return nil
	}
	mod, modStamp, err := typedVortexDeployment(plugins, "plugins", "vortex.deployment.bepinex-plugin.json")
	if err != nil || mod.GameID != main.GameID || mod.Instance != main.Instance ||
		mod.DeploymentMethod != main.DeploymentMethod || !sameVortexDirectory(mod.StagingPath, main.StagingPath) {
		return nil
	}
	staging, err := openVortexAbsoluteDirectory(main.StagingPath)
	if err != nil {
		return nil
	}
	links := &vortexLinkInventory{
		root: root, staging: staging, files: map[string]string{},
		deployment: []vortexManifestStamp{mainStamp, modStamp},
		profileDir: profileDir,
	}
	if links.addManifestFiles(deployed, main) != nil || links.addManifestFiles(plugins, mod) != nil ||
		!links.deploymentMatches() {
		links.close()
		return nil
	}
	return links
}

func typedVortexDeployment(folder *os.Root, dir, expected string) (vortexDeployment, vortexManifestStamp, error) {
	names, err := vortexManifestNames(folder)
	if err != nil || len(names) != 1 || !strings.EqualFold(names[0], expected) {
		return vortexDeployment{}, vortexManifestStamp{}, errVortexLink
	}
	name := names[0]
	before, err := folder.Lstat(name)
	if err != nil {
		return vortexDeployment{}, vortexManifestStamp{}, err
	}
	manifest, err := readVortexDeployment(folder, name)
	if err != nil {
		return vortexDeployment{}, vortexManifestStamp{}, err
	}
	after, err := folder.Lstat(name)
	if err != nil || !sameVortexFile(before, after) {
		return vortexDeployment{}, vortexManifestStamp{}, errVortexLink
	}
	return manifest, vortexManifestStamp{filepath.Join(dir, name), after}, nil
}

func vortexPlanetCrafterStaging(directory string) bool {
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory || !vortexLocalVolume(directory) {
		return false
	}
	return strings.EqualFold(filepath.Base(directory), "mods") &&
		strings.EqualFold(filepath.Base(filepath.Dir(directory)), "planetcrafter")
}

func (v *vortexLinkInventory) deploymentMatches() bool {
	if _, err := os.Lstat(filepath.Join(v.profileDir, vortexProfilesFile)); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	for _, directory := range []*os.Root{v.root, v.staging} {
		opened, openedErr := directory.Stat(".")
		current, currentErr := os.Lstat(directory.Name())
		if openedErr != nil || currentErr != nil || !current.IsDir() ||
			bridgeReparse(current) || !os.SameFile(opened, current) {
			return false
		}
	}
	for _, stamp := range v.deployment {
		info, err := v.root.Lstat(stamp.relative)
		if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || !sameVortexFile(stamp.info, info) {
			return false
		}
	}
	return true
}

func (v *vortexLinkInventory) deployedReadAllowed(name string) bool {
	key := steamPathKey(filepath.FromSlash(name))
	if vortexMenuPatcherLeaf(key) {
		return true
	}
	if !strings.HasPrefix(filepath.ToSlash(key), "plugins/") {
		return false
	}
	leaf := filepath.Base(name)
	if modpackID(leaf) != "" {
		return true
	}
	// The session collector binds reviewed assets to the owning DLL and
	// verifies their exact bytes after resolving the manifest-backed link.
	for dir := filepath.Dir(name); dir != "."; dir = filepath.Dir(dir) {
		relative, err := filepath.Rel(dir, name)
		if err != nil {
			return false
		}
		relative = filepath.ToSlash(relative)
		if sessionPluginAssetForPath(sessionHostDir+relative) != nil ||
			(v.files[steamPathKey(filepath.Join(dir, "ModConfMenu.dll"))] != "" && sessionMenuSidecar(relative)) {
			return true
		}
	}
	return false
}
