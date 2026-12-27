package desktop

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the shipped assets and CSRF bootstrap with fixture-only manager
// responses. Package and Steam behavior are covered by backend tests.
func TestModManagerBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	app := newPackExchangeTestApp(t, root.Name())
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

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/mod_manager_browser.py", server.URL)
	cmd.Stdin = strings.NewReader(app.csrf)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mod manager browser trial failed %v\n%s", err, out)
	}
	if launched.Load() {
		t.Fatal("browser fixture must not launch the game")
	}
}
