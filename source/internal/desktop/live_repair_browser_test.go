package desktop

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestLeanRepairBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	app := newPackExchangeTestApp(t, root.Name())
	app.roots = []string{root.Name()}
	app.gameOpen, app.gameState = false, "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	server := httptest.NewUnstartedServer(app.Handler())
	app.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/lean_repair_browser.py", server.URL)
	cmd.Stdin = strings.NewReader(app.csrf)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("live repair browser trial failed %v\n%s", err, out)
	}
}
