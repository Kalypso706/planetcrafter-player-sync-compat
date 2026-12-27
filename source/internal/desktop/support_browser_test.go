package desktop

import (
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

func TestLaunchRepairBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	bridge := sessionFixtureBridge(t)
	bridgeSHA := setupDigest(bridge)
	plugin := localArchiveTestDLL()
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	fileInF7Fixture(t, root, "plugins/Example.dll", string(plugin))
	// This installation has directly installed files. The manager-first
	// browser fixture exercises the separate Vortex ownership contract.
	a := newPackExchangeTestApp(t, root.Name())
	target := packProfile{ID: "example", Name: "Example", Items: []packItem{
		{ID: "example", Role: "required", SHA256: setupDigest(plugin)},
	}}
	lib := emptyPackLibrary()
	lib.Profiles = []packProfile{target}
	lib.Activations[a.config.Root] = packActivation{Active: &target}
	if _, err := savePackLibrary(a.dir, missingPackRevision, lib); err != nil {
		t.Fatal(err)
	}
	var scans, launches atomic.Int32
	a.gameOpen = false
	a.gameState = "closed"
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	a.launchInspect = func(path, manager, owner string) setupInspection {
		if scans.Add(1) == 1 {
			return inspectSetup(path, manager, owner)
		}
		// Simulate the repaired deployment before Check launch reads the
		// invitation manifest. The first Play still sees no ModConfMenu.
		fileInF7Fixture(t, root, "plugins/ModConfMenu.dll", string(plugin))
		fileInF7Fixture(t, root, "plugins/"+bridgeDLL, string(bridge))
		return setupInspection{BepInEx: true, ModConfMenu: true, f7View: f7View{F7FlagsVerified: true},
			InstalledSHA256: bridgeSHA}
	}
	a.launchCommand = func(string, string) (modpackLaunchCommand, error) { return modpackLaunchCommand{}, nil }
	a.startLaunch = func(modpackLaunchCommand, func(error)) error {
		launches.Add(1)
		return errors.New("unexpected launch")
	}
	server := httptest.NewUnstartedServer(a.Handler())
	a.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/launch_browser.py", server.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("launch trial failed %v\n%s", err, out)
	}
	if scans.Load() != 2 || launches.Load() != 0 {
		t.Fatalf("scans %d launches %d", scans.Load(), launches.Load())
	}
}
