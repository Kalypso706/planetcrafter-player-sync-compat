package desktop

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"
)

// The browser uses the real desktop and stubs module API responses so the
// test can change a review's revision and game scope between requests.
func TestLiveModuleBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	a, _, _ := repairChannelFixture(t, "solo")
	server := httptest.NewUnstartedServer(a.Handler())
	a.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/live_modules_browser.py", server.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("repair module UI trial failed: %v\n%s", err, out)
	}
}
