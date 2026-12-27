package desktop

import (
	"bytes"
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"
)

// Exercise the embedded desktop with simulated Vortex and Steam setup results.
// The only real write is the explicitly selected disposable installation.
func TestSetupRecoveryBrowser(t *testing.T) {
	runSetupRecoveryBrowser(t, "import")
}

func TestVortexUpdateRecoveryBrowser(t *testing.T) {
	runSetupRecoveryBrowser(t, "vortex-update")
}

func TestVortexConfirmRecoveryBrowser(t *testing.T) {
	runSetupRecoveryBrowser(t, "vortex-confirm")
}

func TestManagerSelectionBrowser(t *testing.T) {
	runSetupRecoveryBrowser(t, "manager-selection")
}

func TestFirstManagedJoinBrowser(t *testing.T) {
	runSetupRecoveryBrowser(t, "managed-join")
}

func TestAutomaticRepairBrowser(t *testing.T) {
	runSetupRecoveryBrowser(t, "automatic-repair")
}

func TestManualBridgeRecheckBrowser(t *testing.T) {
	runSetupRecoveryBrowser(t, "manual-bridge-recheck")
}

func TestVortexDeploymentIntentBrowser(t *testing.T) {
	runSetupRecoveryBrowser(t, "vortex-deploy-intent")
}

func runSetupRecoveryBrowser(t *testing.T, scenario string) {
	t.Helper()
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}

	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	dll := localArchiveTestDLL()
	fileInF7Fixture(t, root, "plugins/Example.dll", string(dll))

	app := newPackExchangeTestApp(t, "")
	app.gameOpen = false
	app.gameState = "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }

	server := httptest.NewUnstartedServer(app.Handler())
	app.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/setup_recovery_browser.py", server.URL, root.Name(), scenario)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("setup recovery browser trial failed: %v\n%s", err, out)
	}

	app.mu.Lock()
	selected, manager := app.config.Root, selectedManager(app.config, app.config.Root)
	app.mu.Unlock()
	expectedManager := "vortex"
	if scenario == "manual-bridge-recheck" {
		expectedManager = "r2modman"
	}
	if selected != root.Name() || manager != expectedManager {
		t.Fatal("the explicit installation selection was not saved")
	}
	deployed, err := root.ReadFile("plugins/Example.dll")
	if err != nil || !bytes.Equal(deployed, dll) {
		t.Fatal("recovery changed the game deployment")
	}
}
