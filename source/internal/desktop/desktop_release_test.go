package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/desktopupdate"
)

func desktopRestartFixture(t *testing.T) (*App, *int) {
	t.Helper()
	app := newPackExchangeTestApp(t, "")
	root := filepath.Join(t.TempDir(), ".player-sync-public")
	if err := os.MkdirAll(filepath.Join(root, "inbox"), 0700); err != nil {
		t.Fatal(err)
	}
	commits := 0
	app.desktopUpdater = newDesktopUpdater(root, func() { commits++ })
	if app.desktopUpdater == nil {
		t.Fatal("valid supervised workspace did not enable the updater")
	}
	app.desktopUpdater.view.Status, app.desktopUpdater.view.Target = "ready", "99.1.1"
	app.desktopUpdater.fetchRelease = func(context.Context) (desktopupdate.Feed, error) {
		return desktopupdate.Feed{}, os.ErrNotExist
	}
	app.gameOpen, app.gameState = false, "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	return app, &commits
}

func TestDesktopRestartClaimAndCommit(t *testing.T) {
	a, commits := desktopRestartFixture(t)
	h := a.Handler()
	send := func(path, body string, authenticated bool, want int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://"+a.address+path, strings.NewReader(body))
		req.Header.Set("Origin", "http://"+a.address)
		req.Header.Set("Content-Type", "application/json")
		if authenticated {
			req.Header.Set("X-CSRF-Token", a.csrf)
		}
		resp := httptest.NewRecorder()
		h.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("%s got status %d, want %d. %s", path, resp.Code, want, resp.Body.String())
		}
		return resp
	}
	const route = "/api/desktop-update"
	const claim = `{"action":"claim-restart","version":"99.1.1"}`
	const commit = `{"action":"commit-restart","version":"99.1.1"}`
	send(route, claim, false, http.StatusForbidden)
	send(route, commit, true, http.StatusConflict)
	if *commits != 0 {
		t.Fatal("commit without a lease stopped the monitor")
	}
	resp := send(route, claim, true, http.StatusOK)
	var reply struct {
		Restart bool
		Version string
	}
	if err := json.Unmarshal(resp.Body.Bytes(), &reply); err != nil || !reply.Restart || reply.Version != "99.1.1" {
		t.Fatalf("launcher did not receive matching restart decision: %+v, %v", reply, err)
	}
	send(route, claim, true, http.StatusConflict)
	send("/api/settings", "{}", true, http.StatusConflict)
	send(route, `{"action":"commit-restart","version":"99.1.2"}`, true, http.StatusConflict)
	if *commits != 0 {
		t.Fatal("wrong version stopped the monitor")
	}
	send(route, commit, true, http.StatusOK)
	if *commits != 1 || a.counters["Desktop restarts committed"] != 1 {
		t.Fatal("the authorized handoff should stop the monitor once and leave an audit entry")
	}
	send(route, commit, true, http.StatusConflict)
	if *commits != 1 {
		t.Fatal("duplicate commit stopped the monitor again")
	}
}

func TestDesktopRestartDefersActiveWork(t *testing.T) {
	for _, tt := range []struct {
		name string
		set  func(*App)
	}{
		{"game", func(a *App) { a.gameOpen = true }},
		{"unknown process", func(a *App) {
			a.checkGame = func(context.Context) (bool, error) { return false, errors.New("process check failed") }
		}},
		{"host session", func(a *App) { a.guestSession = &guestSession{view: guestSessionView{Phase: "steamWaiting"}} }},
		{"guest syncing", func(a *App) { a.guestSession = &guestSession{view: guestSessionView{Phase: "syncing"}} }},
		{"pending game startup", func(a *App) { a.gameLaunch = &gameLaunchReservation{} }},
		{"active deployment", func(a *App) { a.operations.Lock(); t.Cleanup(a.operations.Unlock) }},
		{"active setup", func(a *App) { a.initialization = &initializationJob{running: true} }},
		{"profile scan", func(a *App) { a.profileInventory.view.Busy = true }},
		{"report queue", func(a *App) { a.workflow.queue = []workflowTimeline{{}} }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			a, commits := desktopRestartFixture(t)
			tt.set(a)
			if err := a.desktopRestart(t.Context(), "99.1.1", false); err == nil || *commits != 0 {
				t.Fatal("restart was approved while an operation was active")
			}
		})
	}
}

func TestDesktopApplyRequestsOnlyCurrentStagedUpdate(t *testing.T) {
	a, commits := desktopRestartFixture(t)
	handler := a.Handler()
	apply := func(version string, authenticated bool, want int) desktopUpdateView {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://"+a.address+"/api/desktop-update",
			strings.NewReader(`{"action":"apply","version":"`+version+`"}`))
		req.Header.Set("Origin", "http://"+a.address)
		req.Header.Set("Content-Type", "application/json")
		if authenticated {
			req.Header.Set("X-CSRF-Token", a.csrf)
		}
		resp := httptest.NewRecorder()
		handler.ServeHTTP(resp, req)
		if resp.Code != want {
			t.Fatalf("apply status = %d, want %d, %s", resp.Code, want, resp.Body.String())
		}
		var view desktopUpdateView
		if want == http.StatusOK {
			if err := json.Unmarshal(resp.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
		}
		return view
	}
	apply("99.1.1", false, http.StatusForbidden)
	apply("99.1.2", true, http.StatusConflict)
	a.gameOpen = true
	apply("99.1.1", true, http.StatusConflict)
	a.gameOpen = false
	view := apply("99.1.1", true, http.StatusOK)
	apply("99.1.1", true, http.StatusOK)
	if !view.ApplyRequested || *commits != 0 || a.counters["Desktop update apply requests"] != 1 {
		t.Fatal("apply should request one normal handoff without stopping the monitor")
	}
	a.desktopUpdater.view.Target = "99.1.2"
	a.mu.Lock()
	changed := a.desktopUpdateSnapshot()
	a.mu.Unlock()
	if changed.ApplyRequested {
		t.Fatal("apply request carried over to another version")
	}
	a.desktopUpdater.view.Target = "99.1.1"
	a.desktopUpdater.applyUntil = time.Now().Add(-time.Second)
	a.mu.Lock()
	expired := a.desktopUpdateSnapshot()
	a.mu.Unlock()
	if expired.ApplyRequested {
		t.Fatal("expired apply request carried over to a later restart")
	}
}

func TestDesktopRestartRechecksProcessAndLease(t *testing.T) {
	a, commits := desktopRestartFixture(t)
	if err := a.desktopRestart(t.Context(), "99.1.1", false); err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return true, nil }
	if err := a.desktopRestart(t.Context(), "99.1.1", true); err == nil || *commits != 0 {
		t.Fatal("desktop restart interrupted a game started after the initial claim")
	}
	a.desktopUpdater.restartUntil = time.Now().Add(-time.Second)
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	if err := a.desktopRestart(t.Context(), "99.1.1", true); err == nil || *commits != 0 {
		t.Fatal("expired launcher claim was accepted")
	}
	done, ok := a.beginDesktopOperation()
	if !ok {
		t.Fatal("desktop did not recover from an expired restart lease")
	}
	defer done()
	if err := a.desktopRestart(t.Context(), "99.1.1", false); err == nil {
		t.Fatal("claim raced a setting or profile request")
	}
}

func TestDesktopUpdatePauseAndBadSignature(t *testing.T) {
	a, _ := desktopRestartFixture(t)
	u := a.desktopUpdater
	a.checkDesktopUpdate(t.Context(), u, true)
	if !u.view.Enabled || u.view.Status != "waiting" || u.view.Target != "" {
		t.Fatalf("empty inbox looked like an actionable update: %+v", u.view)
	}
	if err := u.setEnabled(false); err != nil {
		t.Fatal(err)
	}
	if on, err := u.enabled(); on || err != nil {
		t.Fatal("automatic update setting did not persist")
	}
	if err := os.WriteFile(filepath.Join(u.inbox, desktopupdate.SessionFeedFilename), []byte(`{"version":"99.1.1"}`), 0600); err != nil {
		t.Fatal(err)
	}
	a.checkDesktopUpdate(t.Context(), u, true)
	if u.view.Status != "paused" {
		t.Fatalf("a paused desktop tried to verify the kit: %+v", u.view)
	}
	if err := u.setEnabled(true); err != nil {
		t.Fatal(err)
	}
	a.checkDesktopUpdate(t.Context(), u, true)
	if u.view.Status != "blocked" || u.view.Target != "" || a.counters["Desktop update blocked"] != 1 {
		t.Fatalf("an unsigned feed escaped the audit: %+v", u.view)
	}
	if _, err := os.Stat(filepath.Join(u.root, "stage")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("an unsigned feed reached staging")
	}
}

func TestDesktopUpdateChecksPublicFeedOnSchedule(t *testing.T) {
	a, _ := desktopRestartFixture(t)
	u := a.desktopUpdater
	calls := 0
	u.fetchRelease = func(ctx context.Context) (desktopupdate.Feed, error) {
		calls++
		if deadline, ok := ctx.Deadline(); !ok || time.Until(deadline) > desktopFeedTimeout {
			t.Fatal("online update check has no bounded deadline")
		}
		if calls == 1 {
			return desktopupdate.Feed{}, errors.New("release lookup unavailable")
		}
		return desktopupdate.Feed{Channel: desktopupdate.SessionChannel, Version: DesktopVersion}, nil
	}
	a.checkDesktopUpdate(t.Context(), u, false)
	if calls != 1 || u.view.Status != "offline" {
		t.Fatalf("the first check did not report the unavailable release lookup: %d %+v", calls, u.view)
	}
	a.checkDesktopUpdate(t.Context(), u, false)
	if calls != 1 {
		t.Fatal("the folder watcher repeated the network request before the retry time")
	}
	a.checkDesktopUpdate(t.Context(), u, true)
	if calls != 2 || u.view.Status != "current" {
		t.Fatalf("an explicit check did not refresh release status: %d %+v", calls, u.view)
	}
	if err := u.setEnabled(false); err != nil {
		t.Fatal(err)
	}
	a.checkDesktopUpdate(t.Context(), u, true)
	if calls != 2 || u.view.Status != "paused" {
		t.Fatal("the paused updater made an online request")
	}
}

func TestDesktopUpdateOffersPreferNewerReleaseAndOfflineTie(t *testing.T) {
	for _, tt := range []struct {
		name, offline, online string
		wantOffline           bool
	}{
		{"equal", "1.1.4", "1.1.4", true},
		{"newer offline", "1.2.1", "1.1.4", true},
		{"newer online", "1.1.4", "1.2.1", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			offers := desktopUpdateOffers(
				desktopupdate.Feed{Version: tt.offline},
				desktopupdate.Feed{Version: tt.online},
			)
			if offers[0].local != tt.wantOffline || offers[0].local == offers[1].local {
				t.Fatal("source order did not preserve the newest version and both candidates")
			}
		})
	}
}
