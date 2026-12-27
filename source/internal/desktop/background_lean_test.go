package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"
)

func TestLeanScanTracksRuntimeWithoutTailingLogs(t *testing.T) {
	configured := temporaryRoot(t)
	runtime := temporaryRoot(t)
	app := newPackExchangeTestApp(t, configured.Name())
	if view := app.snapshot(); view.Edition != DesktopEdition || view.GameState != "checking" {
		t.Fatalf("initial state: edition %q, game %q", view.Edition, view.GameState)
	}
	app.setSessionRuntimeRootLocked(runtime.Name())
	generated := time.Now()
	fileInF7Fixture(t, runtime, "PlayerSync/bindings.json", string(bindingFixture(t, generated, 1)))
	check, err := json.Marshal(sessionCheckDocument{
		Version: 1, Session: bindingTestSession, Updated: generated.Unix(),
		Issues: []sessionIssue{{ID: "test.mod", Kind: "missing", Expected: "1.0.0"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	fileInF7Fixture(t, runtime, "PlayerSync/"+sessionCheckFile, string(check))
	fileInF7Fixture(t, runtime, "LogOutput.log", "[Warning : OtherMod] private fixture log line\n")
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	app.scanSessionState(t.Context())
	view := app.snapshot()
	if !view.GameOpen || view.GameState != "running" || view.Root != configured.Name() {
		t.Fatalf("unexpected running state: %v %q %q", view.GameOpen, view.GameState, view.Root)
	}
	if view.Bindings.Session != bindingTestSession || view.Bindings.Stale || len(view.Bindings.Rows) != 0 ||
		view.SessionCompatibility.Status != "mismatch" {
		t.Fatal("expected live session evidence and no binding editor rows")
	}
	if app.counters["Game process checks"] != 1 || app.counters["Temporary session runtime scans"] != 1 ||
		app.counters["Log lines read"] != 0 || len(view.Drafts) != 0 || len(view.Repairs) != 0 {
		t.Fatal("unexpected background work")
	}
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	app.scanSessionState(t.Context())
	view = app.snapshot()
	if view.GameOpen || view.GameState != "closed" || view.Bindings.Session != "" ||
		view.SessionCompatibility.Status == "mismatch" {
		t.Fatal("closed game retained active session evidence")
	}
}

func TestLeanScanBlocksChangesWhenGameProcessUncertain(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	app.checkGame = func(context.Context) (bool, error) {
		return false, errors.New("process inspection unavailable")
	}
	app.scanSessionState(t.Context())
	app.scanSessionState(t.Context())
	view := app.snapshot()
	if !view.GameOpen || view.GameState != "unknown" {
		t.Fatalf("uncertain game state permitted changes: %v %q", view.GameOpen, view.GameState)
	}
	if app.counters["Game process checks"] != 2 || app.counters["Game process check"] != 1 {
		t.Fatal("expected process checks to log one warning until state changes")
	}
}
