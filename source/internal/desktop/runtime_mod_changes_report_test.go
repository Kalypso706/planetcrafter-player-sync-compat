package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

const runtimeModSnapshotFixture = `{"version":1,"sequence":7,"unknown":1,"dropped":0,"mods":[{"source":"AutoMine","active":2,"enabled":1},{"source":"Weather Impact","active":1,"enabled":0}],"changes":[{"source":"AutoMine","kind":"disable","ageMs":125},{"source":"Save Keeper","kind":"unload","ageMs":126}]}`

func TestRuntimeModSnapshotValidation(t *testing.T) {
	got, err := decodeRuntimeModSnapshot([]byte(runtimeModSnapshotFixture))
	if err != nil || got.Sequence != 7 || len(got.Mods) != 2 || len(got.Changes) != 2 {
		t.Fatalf("expected the supported runtime snapshot, got %v", err)
	}
	for _, tc := range []struct{ name, before, after string }{
		{"older version", `"version":1`, `"version":0`},
		{"missing field", `"sequence":7,`, ""},
		{"duplicate key", `"sequence":7`, `"sequence":8,"sequence":7`},
		{"wrong key case", `"kind":`, `"Kind":`},
		{"bad sequence", `"sequence":7`, `"sequence":2147483648`},
		{"bad dropped", `"dropped":0`, `"dropped":1000001`},
		{"sensitive label", "Weather Impact", "/home/player/example"},
		{"duplicate mod", "Weather Impact", "AutoMine"},
		{"unknown status", `"active":2`, `"active":3`},
		{"null status", `"enabled":1`, `"enabled":null`},
		{"unknown change", "disable", "custom"},
		{"age too old", `"ageMs":126`, `"ageMs":60001`},
		{"age out of order", `"ageMs":126`, `"ageMs":124`},
		{"negative age", `"ageMs":125`, `"ageMs":-1`},
		{"precision leak", `"ageMs":125`, `"ageMs":125.1`},
		{"unsolicited setting", `"active":2`, `"active":2,"setting":"fixture"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := strings.Replace(runtimeModSnapshotFixture, tc.before, tc.after, 1)
			if _, err := decodeRuntimeModSnapshot([]byte(raw)); err == nil {
				t.Fatal("accepted an unsupported runtime snapshot")
			}
		})
	}
	for _, raw := range []string{"null", runtimeModSnapshotFixture + "{}", strings.Repeat(" ", maxRuntimeSnapshot) + runtimeModSnapshotFixture} {
		if _, err := decodeRuntimeModSnapshot([]byte(raw)); err == nil {
			t.Fatal("accepted null, trailing or oversized evidence")
		}
	}
}

func TestRuntimeChangeAttachmentBudget(t *testing.T) {
	d := modDiagnosticsReport{Version: 1, Loaded: maxModDiagnosticsLoaded}
	s := runtimeModSnapshot{Version: 1, Sequence: 1, Dropped: maxModDiagnosticsCounter}
	for source := range modDiagnosticsSources {
		d.Sources = append(d.Sources, modDiagnosticsSource{
			Source: source, Debug: maxModDiagnosticsCounter, Info: maxModDiagnosticsCounter,
			Message: maxModDiagnosticsCounter, Warning: maxModDiagnosticsCounter,
			Error: maxModDiagnosticsCounter, Fatal: maxModDiagnosticsCounter,
		})
		if runtimeModSourceAllowed(source) {
			s.Mods = append(s.Mods, runtimeModStatus{Source: source, Active: 2, Enabled: 2})
		}
	}
	for _, source := range []string{"Functional Vending Machine", "Interplanetary Inventory Viewer",
		"Celestial Cycle", "Field Terminal", "Save Keeper", "Warning Sounds", "Weather Impact"} {
		s.Mods = append(s.Mods, runtimeModStatus{Source: source, Active: 2, Enabled: 2})
	}
	for i := 0; i < maxRuntimeModChanges; i++ {
		s.Changes = append(s.Changes, runtimeModChange{Source: "Interplanetary Inventory Viewer", Kind: "deactivate", AgeMS: 50 * i})
	}
	d.RuntimeChanges.value = &s
	before := slices.Clone(s.Mods)
	first, omitted, err := d.attachmentAt(false, time.Now(), nil, nil, "Weather Impact")
	if err != nil || omitted == 0 || len(first) > maxModDiagnosticsReportBytes || !slices.Equal(before, s.Mods) {
		t.Fatal("attachment did not respect its budget while preserving inputs")
	}
	second, repeated, err := d.attachmentAt(false, time.Now(), nil, nil, "Weather Impact")
	if err != nil || first != second || omitted != repeated {
		t.Fatal("trimmed report was unstable on retry")
	}
	var decoded modFailureLog
	if json.Unmarshal([]byte(first), &decoded) != nil || !decoded.RuntimeChanges.value.valid() {
		t.Fatal("trimmed report did not retain a valid runtime snapshot")
	}
	out := decoded.RuntimeChanges.value
	if !slices.Equal(out.Changes, s.Changes) || out.Dropped != maxModDiagnosticsCounter ||
		len(out.Mods) != len(s.Mods)-omitted || len(out.Mods) == 0 || out.Mods[0].Source != "Weather Impact" {
		t.Fatal("trimmed report lost the incident source, change history or omission count")
	}
}

func TestRuntimeChangeReportConsentAndRetry(t *testing.T) {
	const addr = "127.0.0.1:48120"
	const id = "dcadad2a6ed8949cf4a5e8d83cd52ca8"
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, time.Now(), 1)))
	a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Server: defaultService, Address: addr})
	if err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return true, nil }
	var sent [][]byte
	a.client.Transport = dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != defaultService+"/api/reports" || r.Method != http.MethodPost ||
			r.Header.Get("Idempotency-Key") != id {
			t.Fatal("runtime change evidence bypassed the report route")
		}
		body, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		sent = append(sent, body)
		status, reply := http.StatusCreated, `{"id":"fixture-runtime-receipt"}`
		if len(sent) == 1 {
			status, reply = http.StatusServiceUnavailable, ""
		}
		return &http.Response{
			StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(reply)),
		}, nil
	})
	handler := a.Handler()
	call := func(method, route, body string, status int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "http://"+addr+route, strings.NewReader(body))
		r.Header.Set("X-CSRF-Token", a.csrf)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://"+addr)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status || bytes.Contains(w.Body.Bytes(), []byte("fixture-private")) {
			t.Fatalf("unexpected status %d for %s, want %d", w.Code, route, status)
		}
		return w.Body.Bytes()
	}
	session := func(want int) gameSessionView {
		t.Helper()
		var v gameSessionView
		if err := json.Unmarshal(call(http.MethodGet, "/api/game-session", "", http.StatusOK), &v); err != nil || v.RuntimeChangesVersion != want {
			t.Fatal("runtime capability did not follow the active consent policy")
		}
		return v
	}
	v := session(0)
	snapshot, err := decodeRuntimeModSnapshot([]byte(runtimeModSnapshotFixture))
	if err != nil {
		t.Fatal(err)
	}
	form := gameErrorForm{
		ID: id, Session: v.Session, Server: v.Server, Mod: "AutoMine", Summary: "Fixture runtime error.", Consent: true,
		ModDiagnostics: &modDiagnosticsReport{
			Version: 1, Sources: []modDiagnosticsSource{},
			RuntimeChanges: runtimeModChangesField{value: snapshot},
		},
	}
	encode := func(form gameErrorForm) string {
		t.Helper()
		raw, err := json.Marshal(form)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	post := func(body string, status int) []byte {
		t.Helper()
		return call(http.MethodPost, "/api/game-error", body, status)
	}
	approved := encode(form)
	post(approved, http.StatusConflict)
	fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
	session(runtimeChangesVersion)
	post(strings.Replace(approved, `"consent":true`, `"consent":false,"consent":true`, 1), http.StatusBadRequest)
	post(strings.Replace(approved, `"ageMs":125`, `"ageMs":125,"path":"fixture-private"`, 1), http.StatusBadRequest)
	post(strings.Replace(approved, `"source":"AutoMine"`, `"source":"fixture-private"`, 1), http.StatusBadRequest)
	post(strings.Replace(approved, `"runtimeChanges":{`, `"runtimeChanges":null,"runtimeChanges":{`, 1), http.StatusBadRequest)
	post(strings.Replace(approved, `"session":"`+v.Session+`"`, `"session":"`+id+`"`, 1), http.StatusConflict)
	standalone := form
	standalone.Mod, standalone.Summary = modDiagnosticsIncidentName, modDiagnosticsIncidentSummary
	post(encode(standalone), http.StatusBadRequest)
	if len(sent) != 0 {
		t.Fatal("an unapproved runtime attachment reached the service")
	}
	if reply := post(approved, http.StatusBadGateway); !bytes.Contains(reply, []byte(`"retryable":true`)) {
		t.Fatal("failed delivery did not request a retry")
	}
	fileInF7Fixture(t, root, localReportingConfig, strings.Replace(testModDiagnosticsConsent, "ShareModDiagnostics = true", "ShareModDiagnostics = false", 1))
	post(approved, http.StatusConflict)
	fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
	post(strings.Replace(approved, `"ageMs":125`, `"ageMs":124`, 1), http.StatusConflict)
	post(approved, http.StatusOK)
	if len(sent) != 2 || !bytes.Equal(sent[0], sent[1]) {
		t.Fatal("runtime evidence retry did not preserve the exact delivery bytes")
	}
	var fields map[string]string
	var diagnostics modFailureLog
	if json.Unmarshal(sent[1], &fields) != nil || json.Unmarshal([]byte(fields["log"]), &diagnostics) != nil ||
		!diagnostics.RuntimeChanges.value.valid() || !slices.Equal(diagnostics.RuntimeChanges.value.Changes, snapshot.Changes) ||
		len(fields) != 5 || fields["kind"] != "bug" || fields["screenshot"] != "" {
		t.Fatal("the canonical report did not preserve its bounded typed attachment")
	}
	if a.counters["Runtime change evidence accepted"] != 1 ||
		a.counters["Runtime change evidence acknowledged"] != 1 ||
		a.counters["Runtime change evidence unconfirmed"] != 1 || a.counters["Runtime change evidence rejected"] != 9 {
		t.Fatal("runtime evidence counters did not distinguish rejection, retry and acknowledgment")
	}
}
