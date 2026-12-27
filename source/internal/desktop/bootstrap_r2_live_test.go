package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// The installed profiles and approved archives are read only. This test
// permits any current game deployment because it checks the profile and
// package caches separately from the game directory's loader ownership.
func TestR2BootstrapInstalledRetry(t *testing.T) {
	bepinex := os.Getenv("PLAYER_SYNC_TEST_R2_INSTALLED_BEPINEX")
	menu := os.Getenv("PLAYER_SYNC_TEST_R2_INSTALLED_MODCONFMENU")
	if runtime.GOOS != "windows" || bepinex == "" || menu == "" {
		t.Skip("set PLAYER_SYNC_TEST_R2_INSTALLED_BEPINEX and PLAYER_SYNC_TEST_R2_INSTALLED_MODCONFMENU on the Windows lab")
	}
	configPath, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	config, err := openVortexAbsoluteDirectory(configPath)
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	plan := r2BootstrapPlan{
		profile: "profiles/PlayerSync Startup " + DesktopVersion,
		files:   map[string][]byte{},
		loader:  map[string][]byte{},
	}
	add := func(release dependencyRelease, data []byte) {
		t.Helper()
		files, err := unpackProvisionRelease(release, data)
		if err != nil {
			t.Fatal(err)
		}
		if err := plan.add(release, files); err != nil {
			t.Fatal(err)
		}
	}
	read := func(name string, size int64) []byte {
		t.Helper()
		info, err := os.Stat(name)
		if err != nil || !info.Mode().IsRegular() || info.Size() != size {
			t.Fatalf("the test archive is missing or does not have its approved size: %v", err)
		}
		raw, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	add(dependencyRelease{ID: dependencyBepInEx, Version: bepInExBootstrapVersion, SHA256: bepInExBootstrapSHA256},
		read(bepinex, bepInExBootstrapSize))
	menuRelease, ok := approvedNexusMenuRelease("5")
	if !ok {
		t.Fatal("the lab ModConfMenu release is no longer approved")
	}
	add(menuRelease, read(menu, menuRelease.Size))
	bundle, err := verifiedBundledBridge()
	if err != nil || bundle.Version != DesktopVersion {
		t.Fatalf("no matching bundled bridge: %v", err)
	}
	bridge := bundle.Archives["thunderstore"]
	add(dependencyRelease{ID: dependencyBridge, Version: bundle.Version, SHA256: setupDigest(bridge)}, bridge)
	for _, manager := range []string{"r2modman", "thunderstore"} {
		t.Run(manager, func(t *testing.T) {
			directory, err := r2BootstrapDataDirectory(manager, configPath)
			if err != nil {
				t.Fatal(err)
			}
			relative, err := filepath.Rel(configPath, directory)
			if err != nil || !filepath.IsLocal(relative) {
				t.Fatal("manager directory is outside the lab settings")
			}
			root := filepath.Join(directory, filepath.FromSlash(plan.profile), "BepInEx")
			profile, err := hostR2ReadProfile(t.Context(), root, manager)
			if err != nil {
				t.Fatal(err)
			}
			if len(profile.packages) <= len(plan.records) {
				t.Fatal("import the lab package in the installed manager before running the test")
			}
			if err := verifyR2BootstrapRetry(t.Context(), config, filepath.ToSlash(relative), plan, root, manager); err != nil {
				t.Fatal(err)
			}
			t.Logf("verified startup profile and version caches for %d packages", len(profile.packages))
		})
	}
}
