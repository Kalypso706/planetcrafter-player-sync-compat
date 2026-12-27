package desktop

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

// Installation evidence and deployment ownership are independent. A manager
// binary can exist before its first profile. Profile folders can outlive it.
type installedManager struct {
	ID         string
	Executable string
	Args       []string
}

func discoverInstalledManagers() []installedManager {
	switch runtime.GOOS {
	case "windows":
		return discoverWindowsManagers()
	case "linux":
		home, _ := os.UserHomeDir()
		return discoverLinuxManagers(home)
	default:
		return nil
	}
}

func discoverLinuxManagers(home string) []installedManager {
	paths := []string{"/usr/bin/r2modman", "/usr/local/bin/r2modman"}
	if launcher, err := exec.LookPath("r2modman"); err == nil && filepath.IsAbs(launcher) {
		paths = append([]string{launcher}, paths...)
	}
	if filepath.IsAbs(home) {
		for _, relative := range []string{"Applications", ".local/bin", "apps", "AppImages"} {
			dir := filepath.Join(home, filepath.FromSlash(relative))
			paths = append(paths, managerAppImages(dir)...)
		}
	}
	if path := firstManagerExecutable(paths, "linux", false); path != "" {
		return []installedManager{{ID: "r2modman", Executable: path}}
	}
	if path := r2modmanFlatpakLauncher(home); path != "" {
		return []installedManager{{ID: "r2modman", Executable: path, Args: []string{"run", r2modmanFlatpakID}}}
	}
	return nil
}

func managerAppImages(dir string) []string {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	entries, err := readSteamLaunchDirectory(root, ".", 512)
	if err != nil {
		return nil
	}
	var candidates []string
	for _, entry := range entries {
		name := strings.ToLower(entry.Name())
		if (name == "r2modman.appimage" || strings.HasPrefix(name, "r2modman-") && strings.HasSuffix(name, ".appimage")) &&
			!strings.Contains(name, "arm64") && !strings.Contains(name, "aarch64") {
			candidates = append(candidates, filepath.Join(dir, entry.Name()))
		}
	}
	return candidates
}

const r2modmanFlatpakID = "io.github.ebkr.r2modman"

func r2modmanFlatpakLauncher(home string) string {
	bases := []string{"/var/lib/flatpak"}
	if filepath.IsAbs(home) {
		bases = append(bases, filepath.Join(home, ".local", "share", "flatpak"))
	}
	for _, base := range bases {
		info, err := os.Stat(filepath.Join(base, "app", r2modmanFlatpakID, "current", "active", "metadata"))
		if err == nil && info.Mode().IsRegular() && info.Size() > 0 {
			return firstManagerExecutable([]string{"/usr/bin/flatpak", "/usr/local/bin/flatpak"}, "linux", false)
		}
	}
	return ""
}

func discoverWindowsManagers() []installedManager {
	local := os.Getenv("LOCALAPPDATA")
	locations := []string{os.Getenv("ProgramFiles"), os.Getenv("ProgramFiles(x86)")}
	specs := []struct {
		id, directory, name string
	}{
		{"vortex", "Vortex", "Vortex.exe"},
		{"r2modman", "r2modman", "r2modman.exe"},
		{"thunderstore", "Thunderstore Mod Manager", "Thunderstore Mod Manager.exe"},
	}
	var installed []installedManager
	for _, app := range specs {
		paths := registeredManagerExecutables(app.directory, app.name)
		if filepath.IsAbs(local) {
			paths = append(paths, filepath.Join(local, "Programs", app.directory, app.name))
		}
		for _, location := range locations {
			if filepath.IsAbs(location) {
				paths = append(paths, filepath.Join(location, app.directory, app.name))
				if app.id == "vortex" {
					paths = append(paths, filepath.Join(location, "Black Tree Gaming Ltd", app.directory, app.name))
				}
			}
		}
		if path := firstManagerExecutable(paths, "windows", app.id == "vortex"); path != "" {
			installed = append(installed, installedManager{ID: app.id, Executable: path})
		} else if app.id == "thunderstore" && hasOverwolfThunderstore(local, locations) {
			// Overwolf requires its own app launcher. Keep its installation
			// evidence separate from any verified standalone executable.
			installed = append(installed, installedManager{ID: app.id})
		}
	}
	return installed
}

func firstManagerExecutable(paths []string, platform string, requireVortexResources bool) string {
	for _, candidate := range paths {
		if !filepath.IsAbs(candidate) {
			continue
		}
		path, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			continue
		}
		root, err := os.OpenRoot(filepath.Dir(path))
		if err != nil {
			continue
		}
		available := launchRegularFile(root, filepath.Base(path), platform == "linux")
		if available && requireVortexResources {
			available = launchRegularFile(root, "resources/app.asar", false)
		}
		root.Close()
		if available {
			return path
		}
	}
	return ""
}

func hasOverwolfThunderstore(local string, locations []string) bool {
	const appID = "ahpflogoookodlegojjphcjpjaejgghjnfcdjdmi"
	if !filepath.IsAbs(local) {
		return false
	}
	paths := registeredManagerExecutables("Overwolf", "Overwolf.exe")
	for _, base := range append([]string{local}, locations...) {
		if filepath.IsAbs(base) {
			paths = append(paths, filepath.Join(base, "Overwolf", "Overwolf.exe"))
		}
	}
	if firstManagerExecutable(paths, "windows", false) == "" {
		return false
	}
	base, err := openLocalInstallRoot(filepath.Join(local, "Overwolf", "Extensions", appID))
	if err != nil {
		return false
	}
	defer base.Close()
	entries, err := readSteamLaunchDirectory(base, ".", 64)
	if err != nil {
		return false
	}
	for _, entry := range entries {
		if !entry.IsDir() || strings.Trim(entry.Name(), "0123456789.") != "" ||
			verifySessionFolders(base, entry.Name()) != nil {
			continue
		}
		info, err := base.Lstat(filepath.Join(entry.Name(), "manifest.json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return false
		}
		if err == nil && info.Mode().IsRegular() && !bridgeReparse(info) && info.Size() > 0 {
			return true
		}
	}
	return false
}
