package desktop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

// Exercise the C# wire shape and Go handlers together. Both sides use the
// normal service URL, with the transport replaced by an in-process handler.
// Only the synthetic binding for this disposable test crosses the pipe.
func TestModDiagnosticsBridgeRoundTrip(t *testing.T) {
	dll := os.Getenv("PLAYER_SYNC_TEST_DELIVERY_DLL")
	if dll == "" {
		t.Skip("set PLAYER_SYNC_TEST_DELIVERY_DLL to a built DeliveryTests.dll")
	}
	s, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, time.Now(), 1)))
	fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
	const addr = "127.0.0.1:48120"
	a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Server: defaultService, Address: addr})
	if err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return true, nil }
	var delivered []service.ReportInput
	backend := s.PublicHandler()
	a.client.Transport = dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != defaultService+"/api/reports" || r.Method != http.MethodPost {
			return nil, fmt.Errorf("unexpected test service route")
		}
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		var form service.ReportInput
		if err != nil || bytes.Contains(data, []byte("fixture-private-")) || json.Unmarshal(data, &form) != nil {
			return nil, fmt.Errorf("invalid or sensitive diagnostic payload")
		}
		delivered = append(delivered, form)
		r.Body = io.NopCloser(bytes.NewReader(data))
		w := httptest.NewRecorder()
		backend.ServeHTTP(w, r)
		return w.Result(), nil
	})
	handler := a.Handler()
	call := func(method, route string, body []byte) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+addr+route, bytes.NewReader(body))
		req.Header.Set("Origin", "http://"+addr)
		req.Header.Set("X-CSRF-Token", a.csrf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("desktop returned %d for %s", w.Code, route)
		}
		return bytes.TrimSpace(w.Body.Bytes())
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "dotnet", dll, "--test-diagnostic-round-trip")
	writer, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	reader, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = writer.Close()
		cancel()
		if cmd.ProcessState == nil {
			_ = cmd.Wait()
		}
	}()
	lines := bufio.NewScanner(reader)
	for i, mod := range []string{"PlanetCrafter Player Sync", "AutoMine", "Unity Log", "Other"} {
		_, err = fmt.Fprintln(writer, string(call(http.MethodGet, "/api/game-session", nil)))
		if err != nil || !lines.Scan() {
			t.Fatalf("no bridge request for %s", mod)
		}
		receipt := call(http.MethodPost, "/api/game-error", lines.Bytes())
		if _, err = fmt.Fprintln(writer, string(receipt)); err != nil {
			t.Fatal(err)
		}
		if len(delivered) != i+1 || delivered[i].Mod != mod || delivered[i].Kind != "bug" || delivered[i].Screenshot != "" {
			t.Fatalf("unexpected report identity for %s", mod)
		}
		var d modFailureLog
		if json.Unmarshal([]byte(delivered[i].Log), &d) != nil || len(d.Sources) == 0 || d.GameplayContext != nil {
			t.Fatalf("missing diagnostic evidence for %s", mod)
		}
		var debug, failures int
		for _, row := range d.Sources {
			debug += row.Debug
			failures += row.Error + row.Fatal
		}
		if debug != 1 || failures != i+1 || (i == 3 && (d.Unknown != 1 || d.QueueEmpty != 1)) {
			t.Fatalf("wrong per-source counters for %s", mod)
		}
	}
	var first modFailureLog
	for i, category := range []string{"inventory", "steamInvite", "inventory"} {
		_, err = fmt.Fprintln(writer, string(call(http.MethodGet, "/api/game-session", nil)))
		if err != nil || !lines.Scan() {
			t.Fatalf("no bridge incident for %s", category)
		}
		receipt := call(http.MethodPost, "/api/game-error", lines.Bytes())
		if _, err = fmt.Fprintln(writer, string(receipt)); err != nil {
			t.Fatal(err)
		}
		if len(delivered) != 5+i || delivered[4+i].Mod != modFailureName || delivered[4+i].Summary != modFailureSummary ||
			delivered[4+i].Kind != "bug" || delivered[4+i].Screenshot != "" {
			t.Fatalf("wrong report envelope for %s", category)
		}
		var d modFailureLog
		if json.Unmarshal([]byte(delivered[4+i].Log), &d) != nil || d.Incident == nil ||
			d.GameplayContext != nil || d.Context == nil || d.Context.DesktopVersion == "" || d.Incident.Category != category ||
			!d.Incident.valid(time.Now()) || len(d.Sources) != 0 {
			t.Fatalf("missing typed incident or verified context for %s", category)
		}
		e := d.Incident
		switch i {
		case 0:
			if e.Source != "AutoMine" || e.Version != "0.8.6" || e.Reason != "IOException" || e.Stage != "settings" || e.Count != 1 {
				t.Fatal("lost the first inventory failure")
			}
			first = d
		case 1:
			if e.Source != "PlanetCrafter Player Sync" || e.Reason != "Unconfirmed" || e.Stage != "nativeJoin" || e.Count != 1 {
				t.Fatal("lost the Steam handoff failure")
			}
		case 2:
			expected := *first.Incident
			expected.Count = 5
			if *e != expected || *d.Context != *first.Context {
				t.Fatal("an aggregate must retain the original incident and context")
			}
		}
	}
	expected := gameplayContext{Version: 1, Frames: 8, Exception: 2, Coverage: 8, Recent: 8, Immediate: 8}
	for i, sample := range []struct{ mod, summary string }{
		{"Other", "The stack includes an add or remove inventory reply."},
		{"Unity Log", "InvalidOperationException: Reviewed local symptom."},
	} {
		session := call(http.MethodGet, "/api/game-session", nil)
		var view gameSessionView
		if json.Unmarshal(session, &view) != nil || view.GameplayContextVersion != gameplayContextVersion ||
			view.ModDiagnosticsVersion != modDiagnosticsVersion {
			t.Fatal("the opted-in session did not advertise gameplay context")
		}
		_, err = fmt.Fprintln(writer, string(session))
		if err != nil || !lines.Scan() {
			t.Fatalf("no bridge gameplay report for %s", sample.mod)
		}
		body := lines.Bytes()
		var fields map[string]json.RawMessage
		if json.Unmarshal(body, &fields) != nil || len(fields) != 8 {
			t.Fatal("the bridge sent an unexpected gameplay report shape")
		}
		wire := decodeGameplayContext(fields["gameplayContext"])
		if wire == nil || *wire != expected {
			t.Fatal("the bridge did not send exactly the reviewed gameplay fields")
		}
		receipt := call(http.MethodPost, "/api/game-error", body)
		if _, err = fmt.Fprintln(writer, string(receipt)); err != nil {
			t.Fatal(err)
		}
		if len(delivered) != 8+i {
			t.Fatal("the desktop did not forward one gameplay report")
		}
		out := delivered[7+i]
		validSummary := out.Summary == sample.summary || (i == 1 && strings.Contains(out.Summary, sample.summary))
		if out.Kind != "bug" || out.Mod != sample.mod || !validSummary || out.Screenshot != "" {
			t.Fatalf("unexpected gameplay report envelope for %s", sample.mod)
		}
		var log modFailureLog
		if json.Unmarshal([]byte(out.Log), &log) != nil || log.GameplayContext == nil || *log.GameplayContext != expected ||
			log.Incident != nil || log.Context != nil || len(log.Sources) == 0 {
			t.Fatal("the service did not receive typed gameplay context alongside mod diagnostics")
		}
	}
	session := call(http.MethodGet, "/api/game-session", nil)
	var view gameSessionView
	if json.Unmarshal(session, &view) != nil || view.DroneCargoVersion != droneCargoVersion ||
		view.ModDiagnosticsVersion != modDiagnosticsVersion {
		t.Fatal("the opted-in session did not advertise standalone drone cargo diagnostics")
	}
	// One receipt comes from the ordered task replay and one from the
	// separate two-count fixture.
	for i, count := range []string{"1", "2"} {
		_, err = fmt.Fprintln(writer, string(session))
		if err != nil || !lines.Scan() {
			t.Fatalf("the bridge did not submit drone cargo report %d", i+1)
		}
		droneWire := lines.Bytes()
		var request gameErrorForm
		if json.Unmarshal(droneWire, &request) != nil || request.ModDiagnostics == nil ||
			string(request.ModDiagnostics.DroneCargoDestroyed) != count ||
			request.Mod != droneCargoName || request.Summary != droneCargoSummary {
			t.Fatalf("the bridge did not send the expected cargo count %s", count)
		}
		calculated, err := droneCargoAttachment(droneWire, request)
		if err != nil {
			t.Fatal("the standalone bridge envelope failed the wire check")
		}
		receipt := call(http.MethodPost, "/api/game-error", droneWire)
		if _, err = fmt.Fprintln(writer, string(receipt)); err != nil {
			t.Fatal(err)
		}
		if len(delivered) != 10+i {
			t.Fatalf("expected exactly one service submission for cargo report %d", i+1)
		}
		cargo := delivered[9+i]
		if cargo.Kind != "bug" || cargo.Mod != droneCargoName || cargo.Summary != droneCargoSummary ||
			cargo.Screenshot != "" || cargo.Log != calculated {
			t.Fatal("the service did not receive the fixed standalone cargo evidence")
		}
	}
	session = call(http.MethodGet, "/api/game-session", nil)
	if json.Unmarshal(session, &view) != nil || view.RuntimeChangesVersion != runtimeChangesVersion {
		t.Fatal("the opted-in session did not advertise runtime change diagnostics")
	}
	if _, err = fmt.Fprintln(writer, string(session)); err != nil || !lines.Scan() {
		t.Fatal("the bridge did not submit runtime mod changes")
	}
	var request gameErrorForm
	if json.Unmarshal(lines.Bytes(), &request) != nil || request.ModDiagnostics == nil {
		t.Fatal("the bridge did not attach runtime evidence to an ordinary diagnostic error")
	}
	checkRuntimeSnapshot := func(s *runtimeModSnapshot) {
		t.Helper()
		if !s.valid() || s.Sequence != 7 || s.Unknown != 1 || s.Dropped != 0 ||
			!slices.Equal(s.Mods, []runtimeModStatus{{Source: "AutoMine", Active: 2, Enabled: 1}}) ||
			!slices.Equal(s.Changes, []runtimeModChange{{Source: "AutoMine", Kind: "disable", AgeMS: 125}}) {
			t.Fatal("runtime evidence differed from the fixture")
		}
	}
	checkRuntimeSnapshot(request.ModDiagnostics.RuntimeChanges.value)
	receipt := call(http.MethodPost, "/api/game-error", lines.Bytes())
	if _, err = fmt.Fprintln(writer, string(receipt)); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 12 || delivered[11].Mod != "AutoMine" || delivered[11].Summary != "Runtime change fixture." ||
		delivered[11].Kind != "bug" || delivered[11].Screenshot != "" {
		t.Fatal("the service did not receive the ordinary error with runtime changes")
	}
	var runtimeLog modFailureLog
	if err := json.Unmarshal([]byte(delivered[11].Log), &runtimeLog); err != nil || runtimeLog.Incident != nil {
		t.Fatal("runtime evidence used a malformed or standalone diagnostic envelope")
	}
	checkRuntimeSnapshot(runtimeLog.RuntimeChanges.value)
	_ = writer.Close()
	if lines.Scan() {
		t.Fatal("the bridge emitted an extra report after the runtime fixture")
	}
	if err := lines.Err(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if len(delivered) != 12 || a.counters["Mod diagnostics acknowledged"] != 12 ||
		a.counters["In-game reports acknowledged"] != 12 || a.counters["Gameplay context acknowledged"] != 2 ||
		a.counters["Drone cargo reports acknowledged"] != 2 || a.counters["Runtime change evidence acknowledged"] != 1 {
		t.Fatal("the twelve reports must acknowledge both gameplay contexts, two cargo reports and one runtime attachment")
	}
}
