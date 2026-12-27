package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestManagerDiscoveryWindowsBeforeProfile(t *testing.T) {
	local := t.TempDir()
	manager := filepath.Join(local, "Programs", "Vortex", "Vortex.exe")
	writeSteamFixture(t, manager, "Vortex executable")
	writeSteamFixture(t, filepath.Join(filepath.Dir(manager), "resources", "app.asar"), "Vortex package")
	t.Setenv("LOCALAPPDATA", local)
	discovered := discoverWindowsManagers()
	if !slices.ContainsFunc(discovered, func(m installedManager) bool {
		return m.ID == "vortex" && filepath.IsAbs(m.Executable)
	}) {
		t.Fatalf("Vortex absent from %v", discovered)
	}
}

func TestManagerDiscoveryRejectsIncompleteVortex(t *testing.T) {
	launcher := filepath.Join(t.TempDir(), "Vortex.exe")
	writeSteamFixture(t, launcher, "application launcher")
	if path := firstManagerExecutable([]string{launcher}, "windows", true); path != "" {
		t.Fatal("Vortex discovered without required application resources")
	}
}

func TestManagerDiscoveryLinuxAppImage(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("The AppImage must have POSIX execute permission.")
	}
	dir := t.TempDir()
	app := filepath.Join(dir, "r2modman-3.2.18.AppImage")
	writeSteamFixture(t, app, "appimage fixture")
	writeSteamFixture(t, filepath.Join(dir, "r2modman-3.2.18-arm64.AppImage"), "other architecture")
	writeSteamFixture(t, filepath.Join(dir, "r2modman-3.2.18.AppImage.zip"), "download archive")
	candidates := managerAppImages(dir)
	if !slices.Equal(candidates, []string{app}) {
		t.Fatalf("image candidates = %v", candidates)
	}
	if got := firstManagerExecutable(candidates, "linux", false); got != "" {
		t.Fatalf("unexecutable AppImage selected: %v", got)
	}
	if err := os.Chmod(app, 0700); err != nil {
		t.Fatal(err)
	}
	if got := firstManagerExecutable(candidates, "linux", false); got == "" {
		t.Fatal("r2modman AppImage was not found without a manager profile")
	}
}
