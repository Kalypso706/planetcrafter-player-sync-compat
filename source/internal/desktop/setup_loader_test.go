package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSetupLoaderVortexModConfMenu(t *testing.T) {
	game, root, config := setupVortexLinkTest(t, "symlink_activator")
	for _, dll := range []string{"BepInEx.dll", "BepInEx.Preloader.dll"} {
		filename := filepath.Join(game.StagingPath, "Test-package", "BepInEx", "core", dll)
		if err := os.WriteFile(filename, steamManagedPEFixture(), 0600); err != nil {
			t.Fatal(err)
		}
	}
	a := newPackExchangeTestApp(t, root)
	for _, manager := range []string{"vortex", "modconfmenu"} {
		v := setupView{setupInspection: inspectSetup(root, manager, "")}
		a.reportSetupLoader(&v, "windows")
		if v.Manager != manager || !v.VortexDeployment || !v.BepInEx || v.LoaderProblem != "" || v.Problem != "" ||
			v.F7Ownership != "external" || v.F7Claim || v.F7Export {
			t.Fatalf("%s linked deployment was not read safely: %s %s", manager, v.Problem, v.LoaderProblem)
		}
	}
	writeVortexLinkSnapshot(t, config, game, time.Now().Add(-2*time.Minute))
	stale := inspectSetup(root, "modconfmenu", "")
	if stale.BepInEx || stale.VortexDeployment || !strings.Contains(stale.Problem, "Vortex") {
		t.Fatal("stale Vortex deployment needs an actionable diagnosis")
	}
}

// Resolve only. Do not start Steam or mutate the deployment.
func TestSetupLoaderInstalledSteam(t *testing.T) {
	root := os.Getenv("PLAYER_SYNC_TEST_STEAM_PROFILE")
	if root == "" {
		t.Skip("requires an installed r2modman Steam profile")
	}
	if _, err := resolveModpackLaunchCommand(root, "r2modman"); err != nil {
		t.Fatal(err)
	}
}

func TestSetupLoaderTarget(t *testing.T) {
	root := temporaryRoot(t)
	a := newPackExchangeTestApp(t, root.Name())
	v := setupView{setupInspection: setupInspection{Root: root.Name(), BepInEx: true}}
	for _, file := range []string{"core/BepInEx.dll", "core/BepInEx.Preloader.dll"} {
		fileInF7Fixture(t, root, file, string(steamManagedPEFixture()))
	}
	for platform, want := range map[string]string{"linux": "Windows x64 via Proton", "windows": "Windows x64"} {
		a.reportSetupLoader(&v, platform)
		if v.LoaderTarget != want || v.LoaderProblem != "" {
			t.Fatalf("%s target %q: %s", platform, v.LoaderTarget, v.LoaderProblem)
		}
	}
	a.reportSetupLoader(&v, "darwin")
	if v.LoaderTarget != "" || v.LoaderProblem == "" {
		t.Fatal("unsupported OS inherited a Windows target")
	}
	for _, file := range []string{"BepInEx.dll", "BepInEx.Preloader.dll"} {
		fileInF7Fixture(t, root, "core/"+file, string(steamNativePEFixture(true)))
		a.reportSetupLoader(&v, "linux")
		if !v.BepInEx || !strings.Contains(v.LoaderProblem, file) || !strings.Contains(v.LoaderProblem, "Proton") {
			t.Fatal("setup lost the damaged deployment or failed to identify the incompatible file")
		}
		fileInF7Fixture(t, root, "core/"+file, string(steamManagedPEFixture()))
	}
	if a.counters["Setup loader checks passed"] != 2 || a.counters["Setup loader checks failed"] != 3 {
		t.Fatal("incorrect loader compatibility counters")
	}
}
