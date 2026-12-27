package desktop

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise a fresh monitor against disposable storage. Never launch Steam.
func TestLeanFirstProfileBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	fileInF7Fixture(t, root, "plugins/Example.dll", string(localArchiveTestDLL()))
	app := newPackExchangeTestApp(t, "")
	app.roots = []string{root.Name()}
	app.gameOpen = false
	app.gameState = "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	var launched atomic.Bool
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		launched.Store(true)
		return nil
	}
	server := httptest.NewUnstartedServer(app.Handler())
	app.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/lean_browser.py", server.URL, root.Name())
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("lean profile trial failed %v\n%s", err, out)
	}
	lib, _, err := loadPackLibrary(app.dir)
	if err != nil || len(lib.Profiles) != 1 {
		t.Fatal("first run must save one private profile")
	}
	active := lib.Activations[root.Name()].Active
	if active == nil || active.Name != "Trial" || len(active.Items) != 1 || active.Items[0].ID != "example" {
		t.Fatal("saved trial does not match the isolated deployment")
	}
	if launched.Load() {
		t.Fatal("profile setup requested an unsolicited game launch")
	}
}
