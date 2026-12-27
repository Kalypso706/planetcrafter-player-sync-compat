package desktop

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"
)

func TestProfileVaultBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	app := newPackExchangeTestApp(t, "")
	server := httptest.NewUnstartedServer(app.Handler())
	app.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/profile_vault_browser.py", server.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("saved profiles UI trial failed: %v\n%s", err, out)
	}
}
