package desktop

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const runtimeModTestBinding = "0123456789abcdef0123456789abcdef"

func runtimeModStatusJSON(session string, at time.Time, sequence int, lastError bool) string {
	errorField := ""
	if lastError {
		errorField = `,"lastError":{"version":1,"sequence":1,"unknown":0,"dropped":0,"mods":[{"source":"Inventory Stacking","active":2,"enabled":2}],"changes":[]}`
	}
	return fmt.Sprintf(`{"session":%q,"generated":%d,"snapshot":{"version":1,"sequence":%d,"unknown":1,"dropped":0,"mods":[{"source":"Inventory Stacking","active":2,"enabled":1}],"changes":[{"source":"Inventory Stacking","kind":"disable","ageMs":50}]}%s}`,
		session, at.UnixMilli(), sequence, errorField)
}

func TestRuntimeModStatusEnvelope(t *testing.T) {
	now := time.Now()
	ok := runtimeModStatusJSON(runtimeModTestBinding, now, 2, true)
	valid, err := parseRuntimeModDocument([]byte(ok), now)
	if err != nil || valid.snapshot.Sequence != 2 || valid.lastError.Sequence != 1 ||
		valid.snapshot.Mods[0].Enabled != 1 || valid.lastError.Mods[0].Enabled != 2 {
		t.Fatal("current states and the last-error snapshot were not decoded independently")
	}
	for _, tt := range []struct {
		name, raw string
	}{
		{"extra identity field", strings.Replace(ok, "{", `{"path":"/unrecognized",`, 1)},
		{"duplicate session", strings.Replace(ok, "{", `{"session":"`+runtimeModTestBinding+`",`, 1)},
		{"invalid session", runtimeModStatusJSON("unknown", now, 2, true)},
		{"future generated time", runtimeModStatusJSON(runtimeModTestBinding, now.Add(time.Minute), 2, true)},
		{"unknown source", strings.Replace(ok, "Inventory Stacking", "Local project name", 1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := parseRuntimeModDocument([]byte(tt.raw), now); err == nil {
				t.Fatal("invalid runtime mod envelope was accepted")
			}
		})
	}
	badError := strings.Replace(ok, `"sequence":1`, `"sequence":3`, 1)
	doc, err := parseRuntimeModDocument([]byte(badError), now)
	if err != nil || doc.snapshot == nil || doc.lastError != nil || !doc.lastErrorBad {
		t.Fatal("bad last-error metadata invalidated the separately valid current state")
	}
}

func runtimeModStatusApp(t *testing.T, at time.Time) *App {
	t.Helper()
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", fmt.Sprintf(`{"schema":1,"generated":%d,"session":%q,"rows":[]}`,
		at.Unix(), runtimeModTestBinding))
	fileInF7Fixture(t, root, "PlayerSync/"+runtimeModStatusFile, runtimeModStatusJSON(runtimeModTestBinding, at, 2, true))
	app := newPackExchangeTestApp(t, root.Name())
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	app.scanSessionState(t.Context())
	return app
}

func TestRuntimeModStatusRequiresCurrentRuntime(t *testing.T) {
	now := time.Now()
	app := runtimeModStatusApp(t, now)
	if view := app.snapshot().RuntimeModStatus; view.Status != "current" ||
		view.FirstObserved == 0 || view.LastErrorSeen == 0 || view.LastError == nil {
		t.Fatalf("running scoped current/mod error state was not reported: %+v", view)
	}
	state, err := json.Marshal(app.snapshot().RuntimeModStatus)
	if err != nil || strings.Contains(string(state), runtimeModTestBinding) || strings.Contains(string(state), app.config.Root) {
		t.Fatal("the runtime status view exposed its binding or installation")
	}
	scope, root := app.liveRepairs.scope, app.config.Root
	mismatch, err := parseRuntimeModDocument([]byte(runtimeModStatusJSON("aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", now, 3, false)), now)
	if err != nil {
		t.Fatal(err)
	}
	app.mu.Lock()
	app.observeRuntimeModsLocked(root, scope, true, nil, mismatch, nil, snapshotReadObservation{}, now)
	view := app.runtimeModStatusLocked(now)
	if view.Status != "stale" || view.Snapshot.Sequence != 2 {
		t.Fatalf("different game launch replaced this session's status: %+v", view)
	}
	old, err := parseRuntimeModDocument([]byte(runtimeModStatusJSON(runtimeModTestBinding, now, 1, false)), now)
	if err != nil {
		t.Fatal(err)
	}
	app.observeRuntimeModsLocked(root, scope, true, nil, old, nil, snapshotReadObservation{}, now)
	if app.counters["Runtime mod status replay rejected"] != 1 {
		t.Fatal("replayed status was not recorded")
	}
	app.observeRuntimeModsLocked(root, scope, true, nil, app.runtimeMods.doc, nil, snapshotReadObservation{}, now)
	if view := app.runtimeModStatusLocked(now.Add(runtimeModStatusAge + time.Second)); view.Status != "stale" {
		t.Fatal("the last verified state appeared fresh without a heartbeat")
	}
	app.liveRepairs.scope++
	if view := app.runtimeModStatusLocked(now); view.Snapshot != nil {
		t.Fatal("the previous runtime generation remained visible")
	}
	app.mu.Unlock()

	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	app.scanSessionState(t.Context())
	if view := app.snapshot().RuntimeModStatus; view.Status != "unavailable" || view.Snapshot != nil || view.LastError != nil {
		t.Fatal("the closed game retained runtime mod status")
	}
}

func TestRuntimeModStatusGamePublisherFixture(t *testing.T) {
	root := os.Getenv("PLAYER_SYNC_RUNTIME_MOD_FIXTURE")
	if root == "" {
		t.Skip("requires the RuntimeStatusTests C# sidecar fixture")
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	doc, err, _ := readRuntimeModStatus(dir)
	if err != nil {
		t.Fatal(err)
	}
	if doc.snapshot.Sequence != 2 || doc.lastError == nil || doc.lastError.Sequence != 1 ||
		doc.snapshot.Changes[0].AgeMS != 50 || doc.lastError.Mods[0].Enabled != 2 || doc.snapshot.Mods[0].Enabled != 1 {
		t.Fatal("the game writer and desktop do not agree on the runtime snapshot")
	}
}

func TestRuntimeModStatusBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	app := runtimeModStatusApp(t, time.Now())
	server := httptest.NewUnstartedServer(app.Handler())
	app.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/runtime_mod_browser.py", server.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("runtime mod diagnostics browser trial failed: %v\n%s", err, out)
	}
}
