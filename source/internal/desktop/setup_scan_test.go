package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetupDiscoversProfilesBeforeAndAfterLoaderInstallation(t *testing.T) {
	dir := t.TempDir()
	profile := filepath.Join(dir, "profiles", "Example")
	if err := os.MkdirAll(profile, 0700); err != nil {
		t.Fatal(err)
	}
	locations := []setupLocation{
		{filepath.Join(dir, "profiles", "*"), "r2modman"},
		{profile, "r2modman"},
		{dir, "unknown"},
	}
	pre := scanSetupLocations(locations)
	if len(pre) != 1 || pre[0] != (setupCandidate{Path: profile, Manager: "r2modman"}) {
		t.Fatalf("discovered unexpected pre-install candidates: %+v", pre)
	}
	bepInEx := filepath.Join(profile, "BepInEx")
	for _, subdir := range []string{"core", "plugins"} {
		if err := os.MkdirAll(filepath.Join(bepInEx, subdir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(bepInEx, "core", "BepInEx.dll"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	canonical, err := filepath.EvalSymlinks(bepInEx)
	if err != nil {
		t.Fatal(err)
	}
	post := scanSetupLocations(locations)
	if len(post) != 1 || post[0] != (setupCandidate{Path: canonical, Manager: "r2modman", BepInEx: true}) {
		t.Fatalf("discovered unexpected installed candidates: %+v", post)
	}
}

func TestSetupInspectionSeparatesDiskAndStartupEvidence(t *testing.T) {
	root := temporaryRoot(t)
	if scan := inspectSetup(root.Name(), "manual", ""); scan.BepInEx || scan.Problem != "" {
		t.Fatalf("an empty profile should need loader installation: %+v", scan)
	}
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	if scan := inspectSetup(root.Name(), "manual", ""); !scan.BepInEx || scan.ModConfMenu || !scan.F7FlagsVerified {
		t.Fatalf("setup should need ModConfMenu: %+v", scan)
	}
	fileInF7Fixture(t, root, "plugins/ModConfMenu/ModConfMenu.dll", "fixture")
	path := "plugins/Local-PlayerSync/" + bridgeDLL
	fileInF7Fixture(t, root, path, "bridge fixture")
	const first = "[Message: BepInEx] BepInEx 5.4.23.5 - Planet Crafter\n" +
		"[Info: BepInEx] Loading [PlanetCrafter Player Sync 0.3.2]\n" +
		"[Info: PlanetCrafter Player Sync] F7 report actions ready.\n"
	fileInF7Fixture(t, root, "LogOutput.log", first)
	scan := inspectSetup(root.Name(), "manual", "")
	if !scan.BepInEx || !scan.ModConfMenu || !scan.F7Loaded ||
		scan.F7Ownership != "unclaimed" || scan.F7Path != path ||
		scan.InstalledSHA256 == "" || scan.InstalledVersion != "" || scan.F7LogVersion != "0.3.2" {
		t.Fatalf("unexpected bridge and startup evidence: %+v", scan)
	}
	markerTime := time.Now().Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(root.Name(), "LogOutput.log"), markerTime, markerTime); err != nil {
		t.Fatal(err)
	}
	scan = inspectSetup(root.Name(), "manual", "")
	if scan.F7Loaded || scan.F7LogVersion != "0.3.2" || !strings.Contains(scan.F7Evidence, "predates") {
		t.Fatalf("the previous version should be shown as historical evidence: %+v", scan)
	}
	fileInF7Fixture(t, root, "LogOutput.log", first+"[Message: BepInEx] BepInEx 5.4.23.5 - Planet Crafter\n")
	scan = inspectSetup(root.Name(), "manual", "")
	if scan.F7Loaded || scan.F7LogVersion != "" {
		t.Fatalf("a later game startup should reset the previous load evidence: %+v", scan)
	}
}

func TestLaunchRepairDistinguishesMenuDeployments(t *testing.T) {
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	fileInF7Fixture(t, root, "plugins/ModConfMenu.dll.disabled", "fixture")
	v := inspectSetup(root.Name(), "vortex", "")
	if !strings.Contains(v.Problem, "disabled") || v.ModConfMenu {
		t.Fatalf("disabled deployment: %+v", v)
	}
	fileInF7Fixture(t, root, "plugins/Menu/ModConfMenu.dll", "fixture")
	v = inspectSetup(root.Name(), "vortex", "")
	if !v.ModConfMenu || v.Problem != "" {
		t.Fatalf("enabled deployment: %+v", v)
	}
	fileInF7Fixture(t, root, "plugins/ModConfMenu.dll", "fixture")
	v = inspectSetup(root.Name(), "vortex", "")
	if !strings.Contains(v.Problem, "Multiple") || v.ModConfMenu {
		t.Fatalf("duplicate deployment: %+v", v)
	}
}

func TestSetupInspectionBlocksHiddenBridgeCopies(t *testing.T) {
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	fileInF7Fixture(t, root, "plugins/ModConfMenu.dll", "fixture")
	for _, fixture := range []struct {
		name, contents string
	}{
		{"disabled/" + bridgeDLL + ".disabled", "fixture"},
		{"custom-name.dll", strings.Repeat("x", setupScanChunk-8) + bridgePluginAttribute},
		{"custom-name.dll.disabled", bridgePluginAttribute},
	} {
		t.Run(fixture.name, func(t *testing.T) {
			path := "plugins/" + fixture.name
			fileInF7Fixture(t, root, path, fixture.contents)
			t.Cleanup(func() {
				if err := root.Remove(path); err != nil {
					t.Error(err)
				}
			})
			scan := inspectSetup(root.Name(), "manual", "")
			if !strings.Contains(scan.Problem, "renamed or disabled") {
				t.Fatalf("setup missed a hidden Player Sync copy: %+v", scan)
			}
		})
	}
}
