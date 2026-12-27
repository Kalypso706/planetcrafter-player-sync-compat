package desktop

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

// Exercise both desktop UIs and the real pairing endpoints without starting Steam.
func TestGuestPairBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	broker, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	relay := httptest.NewTLSServer(broker.PublicHandler())
	t.Cleanup(relay.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	monitor := func(role string) (string, *atomic.Int32) {
		a, _ := newGuestSessionFixture(t, role)
		a.sessionParent, a.sessionLocalOnly, a.gameOpen = ctx, true, false
		a.gameState = "closed"
		a.checkGame = func(context.Context) (bool, error) { return false, nil }
		a.sessionPrepareLaunch = func(root, manager, runtime, owner string) (sessionLaunch, error) {
			if (role == "host") != (root == runtime) {
				t.Error("unexpected session launch root")
			}
			return sessionLaunch{configuredRoot: root, runtimeRoot: runtime}, nil
		}
		var launched atomic.Int32
		a.startLaunch = func(modpackLaunchCommand, func(error)) error {
			launched.Add(1)
			return nil
		}
		server := httptest.NewUnstartedServer(a.handler(packExchangeHTTP{base: relay.URL, client: relay.Client()}))
		a.address = server.Listener.Addr().String()
		server.Start()
		t.Cleanup(server.Close)
		return server.URL, &launched
	}
	host, hostStarts := monitor("host")
	guest, guestStarts := monitor("guest")
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/guest_pair_browser.py", host, guest)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("paired UI trial failed %v\n%s", err, out)
	}
	if hostStarts.Load() != 1 || guestStarts.Load() != 1 {
		t.Fatalf("expected one launch per desktop, got %d and %d", hostStarts.Load(), guestStarts.Load())
	}
}
