package desktop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// Exercise real envelope import and approval against a single compiled game
// channel. Test packages are supplied separately, never a signing credential.
func newRecipeRoundTrip(t *testing.T, a *App) func(string, string) string {
	t.Helper()
	dir := os.Getenv("PLAYER_SYNC_TEST_RECIPE_DIR")
	if dir == "" {
		t.Skip("provide signed revision-1.json and revision-2.json with PLAYER_SYNC_TEST_RECIPE_DIR")
	}
	h := a.Handler()
	call := func(method, route string, body []byte, want int, out any) {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+a.address+route, bytes.NewReader(body))
		req.Header.Set("Origin", "http://"+a.address)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", a.csrf)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want || out != nil && json.Unmarshal(w.Body.Bytes(), out) != nil {
			t.Fatalf("unexpected response from %s (HTTP %d, expected %d)", route, w.Code, want)
		}
	}
	revision := 0
	load := func() {
		t.Helper()
		revision++
		data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("revision-%d.json", revision)))
		if err != nil {
			t.Fatal(err)
		}
		call(http.MethodPost, "/api/live-recipes/import", data, http.StatusOK, nil)
	}
	load()
	queued := 0
	return func(payload, previous string) string {
		t.Helper()
		if queued == 2 {
			return previous
		}
		if queued == revision {
			status, ok := a.repairCommandStatus(previous)
			if !ok || status.State != "applied" {
				return previous
			}
			load()
		}
		var view struct {
			ControlID   string
			CanActivate bool
			Offer       struct {
				Revision int
				Digest   string
			}
		}
		call(http.MethodGet, "/api/live-recipes", nil, http.StatusOK, &view)
		if !view.CanActivate {
			return previous
		}
		if view.Offer.Revision != revision || view.Offer.Digest == "" {
			t.Fatal("wrong live repair offered")
		}
		data, err := json.Marshal(map[string]any{
			"operation": "activate", "revision": revision, "digest": view.Offer.Digest,
			"controlId": view.ControlID, "consent": true,
		})
		if err != nil {
			t.Fatal(err)
		}
		var op repairCommandStatus
		call(http.MethodPost, "/api/live-recipes/operation", data, http.StatusAccepted, &op)
		if op.ID == "" || op.ID == previous {
			t.Fatal("missing or reused recipe operation")
		}
		queued++
		return op.ID
	}
}
