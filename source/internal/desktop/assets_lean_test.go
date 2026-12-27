package desktop

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestDesktopRoutes(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	handler := app.Handler()
	request := func(method, path, origin, csrf string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, "http://"+app.address+path, strings.NewReader("{"))
		req.RemoteAddr = "127.0.0.1:48121"
		req.Header.Set("Origin", origin)
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Content-Type", "application/json")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		return recorder
	}
	origin := "http://" + app.address
	for _, path := range []string{
		"/", "/app.js", "/style.css", "/preflight.js", "/presence.js", "/guest-session.js", "/guest-session.css",
		"/guest-history.js",
		"/mod-manager.js", "/mod-manager.css", "/suggestions.js",
		"/live-modules.js", "/live-modules.css", "/api/live-modules",
		"/profile-vault.js", "/profile-vault.css", "/api/profile-vault",
		"/api/state", "/api/desktop-info", "/api/setup", "/api/modpack-profiles",
		"/api/desktop-update", "/api/suggestions",
		"/api/vortex-profiles", "/api/guest-session", "/api/preflight", "/api/presence", "/api/play",
		"/api/guest-session/history", "/api/steam-launch-options",
	} {
		rec := request(http.MethodGet, path, "", "")
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Security-Policy") == "" {
			t.Errorf("expected a protected desktop GET %s, got HTTP %d", path, rec.Code)
		}
	}
	for _, path := range []string{"/api/settings", "/api/guest-session", "/api/steam-guest", "/api/steam-launch-options", "/api/launch", "/api/play/bridge", "/api/desktop-update", "/api/suggestions"} {
		if got := request(http.MethodPost, path, origin, app.csrf).Code; got != http.StatusBadRequest {
			t.Errorf("expected the desktop POST %s to validate JSON, got HTTP %d", path, got)
		}
	}
	if got := request(http.MethodPost, "/api/preflight", origin, app.csrf).Code; got != http.StatusGone {
		t.Errorf("expected manual preparation POST to be retired, got HTTP %d", got)
	}
	for _, path := range []string{
		"/api/guest-session", "/api/preflight", "/api/steam-guest", "/api/steam-launch-options", "/api/launch", "/api/play/bridge", "/api/friends/bridge",
		"/api/game-error", "/api/desktop-update", "/api/suggestions", "/api/suggestions/install",
		"/api/live-modules/import", "/api/live-modules/operation", "/api/profile-vault",
	} {
		if got := request(http.MethodPost, path, origin, "").Code; got != http.StatusForbidden {
			t.Errorf("expected the desktop POST %s to require CSRF, got HTTP %d", path, got)
		}
	}
	if got := request(http.MethodPost, "/api/guest-session", "https://foreign.invalid", app.csrf).Code; got != http.StatusForbidden {
		t.Errorf("expected the desktop POST to reject a foreign origin, got HTTP %d", got)
	}
	if got := request(http.MethodPost, "/api/presence", origin, app.csrf).Code; got != http.StatusMethodNotAllowed {
		t.Errorf("expected Steam presence to be read only, got HTTP %d", got)
	}
	const guestHistory = "/api/guest-session/history"
	if got := request(http.MethodGet, guestHistory, "https://foreign.invalid", "").Code; got != http.StatusForbidden {
		t.Errorf("expected guest session history to reject a foreign origin, got HTTP %d", got)
	}
	if got := request(http.MethodPost, guestHistory, origin, app.csrf).Code; got != http.StatusMethodNotAllowed {
		t.Errorf("expected guest session history to be read only, got HTTP %d", got)
	}
	for _, path := range []string{
		"/api/support", "/api/friends", "/api/screenshot",
		"/support.js", "/friends.js", "/lean/index.html",
	} {
		if got := request(http.MethodGet, path, "", "").Code; got != http.StatusNotFound {
			t.Errorf("expected retired GET %s to be absent, got HTTP %d", path, got)
		}
	}
	for _, path := range []string{
		"/api/report", "/api/apply", "/api/undo", "/api/support",
		"/api/direct-pair", "/api/pack-exchange", "/api/host-sync", "/api/friends/actions", "/api/friends/bridge",
		"/api/local-mod", "/api/export", "/api/f7-ownership",
		"/api/map", "/api/discard", "/api/modpack",
	} {
		if got := request(http.MethodPost, path, origin, app.csrf).Code; got != http.StatusNotFound {
			t.Errorf("expected retired POST %s to be absent, got HTTP %d", path, got)
		}
	}
}
