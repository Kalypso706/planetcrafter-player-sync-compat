package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

const testModDiagnosticsConsent = "[Reporting]\nEnableErrorPopup = true\nAutoReportErrors = true\nShareModDiagnostics = true\n"

const droneCargoTestID = "0036128739a7473fa42333442f39af09"

func droneCargoTestForm() gameErrorForm {
	return gameErrorForm{
		ID: droneCargoTestID, Session: bindingTestSession, Server: defaultService, Consent: true,
		Mod: droneCargoName, Summary: droneCargoSummary,
		ModDiagnostics: &modDiagnosticsReport{
			Version: modDiagnosticsVersion, Sources: []modDiagnosticsSource{}, DroneCargoDestroyed: json.RawMessage("4"),
		},
	}
}

func TestDroneCargoWireContract(t *testing.T) {
	form := droneCargoTestForm()
	raw, err := json.Marshal(form)
	if err != nil {
		t.Fatal(err)
	}
	const expected = `{"version":1,"loaded":0,"unknown":0,"dropped":0,"queueWatchdog":0,"queueEmpty":0,"miningTimeout":0,"sources":[],"droneCargoDestroyed":4}`
	if log, err := droneCargoAttachment(raw, form); err != nil || log != expected {
		t.Fatal("did not rebuild the standalone drone cargo count")
	}
	if log, err := droneCargoAttachment(bytes.Replace(raw, []byte(`"loaded":0,`), nil, 1), form); err != nil || log != expected {
		t.Fatal("omitting a zero count should preserve the same attachment")
	}
	if _, err := form.ModDiagnostics.attachment(false); err == nil {
		t.Fatal("generic diagnostics must not attach a standalone drone cargo count")
	}
	for _, test := range []struct{ name, before, after string }{
		{"missing count", `,"droneCargoDestroyed":4`, ""},
		{"zero count", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":0`},
		{"negative count", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":-1`},
		{"oversized count", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":1000001`},
		{"string count", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":"4"`},
		{"null count", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":null`},
		{"fractional count", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":4.0`},
		{"exponent count", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":4e0`},
		{"duplicate count", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":3,"droneCargoDestroyed":4`},
		{"case-variant count", `"droneCargoDestroyed":4`, `"DroneCargoDestroyed":4`},
		{"unknown evidence", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":4,"private":"fixture"`},
		{"unknown mod count", `"unknown":0`, `"unknown":1`},
		{"plugin inventory", `"loaded":0`, `"loaded":1`},
		{"other incident count", `"queueEmpty":0`, `"queueEmpty":1`},
		{"null alternative count", `"dropped":0`, `"dropped":null`},
		{"sources absent", `"sources":[],`, ""},
		{"sources null", `"sources":[]`, `"sources":null`},
		{"sources not empty", `"sources":[]`, `"sources":[{"source":"Other"}]`},
		{"unsupported version", `"version":1`, `"version":2`},
		{"version missing", `"version":1,`, ""},
		{"incident even null", `"droneCargoDestroyed":4`, `"droneCargoDestroyed":4,"incident":null`},
		{"gameplay even null", `"consent":true`, `"consent":true,"gameplayContext":null`},
		{"duplicate outer consent", `"consent":true`, `"consent":false,"consent":true`},
		{"duplicate outer diagnostics", `"modDiagnostics":`, `"modDiagnostics":null,"modDiagnostics":`},
		{"private outer field", `"consent":true`, `"consent":true,"path":"fixture"`},
		{"wrong mod label", droneCargoName, "AutoMine"},
		{"wrong summary label", droneCargoSummary, "Fixture summary"},
		{"oversized request", `"consent":true`, `"consent":` + strings.Repeat(" ", maxModDiagnosticsReportBytes) + "true"},
	} {
		t.Run(test.name, func(t *testing.T) {
			mutated := bytes.Replace(raw, []byte(test.before), []byte(test.after), 1)
			if bytes.Equal(raw, mutated) {
				t.Fatal("invalid-case fixture did not change the wire evidence")
			}
			var request gameErrorForm
			if err := json.Unmarshal(mutated, &request); err == nil {
				if log, err := droneCargoAttachment(mutated, request); err == nil || log != "" {
					t.Fatal("approved out-of-contract drone cargo evidence")
				}
			}
		})
	}
}

func TestDroneCargoReportScopeAndRetry(t *testing.T) {
	const addr = "127.0.0.1:48120"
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
			r.Header.Get("Idempotency-Key") != droneCargoTestID || r.GetBody != nil {
			t.Fatal("drone cargo bypassed the approved submission route")
		}
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		sent = append(sent, data)
		status, response := http.StatusCreated, `{"id":"fixture-drone-receipt"}`
		if len(sent) == 1 {
			status, response = http.StatusServiceUnavailable, ""
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	handler := a.Handler()
	call := func(method, route string, raw []byte, status int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, "http://"+addr+route, bytes.NewReader(raw))
		r.Header.Set("X-CSRF-Token", a.csrf)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://"+addr)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status || bytes.Contains(w.Body.Bytes(), []byte("fixture-private")) {
			t.Fatalf("unexpected status %d for %s", w.Code, route)
		}
		return w.Body.Bytes()
	}
	capability := func(want int) {
		t.Helper()
		reply := call(http.MethodGet, "/api/game-session", nil, http.StatusOK)
		var v gameSessionView
		if json.Unmarshal(reply, &v) != nil || v.DroneCargoVersion != want || v.ModDiagnosticsVersion != want ||
			(want == 0 && bytes.Contains(reply, []byte(`"droneCargoVersion"`))) {
			t.Fatal("drone cargo capability did not follow diagnostics consent")
		}
	}
	post := func(raw []byte, status int) []byte {
		t.Helper()
		return call(http.MethodPost, "/api/game-error", raw, status)
	}
	body := func(f gameErrorForm) []byte {
		t.Helper()
		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	form := droneCargoTestForm()
	approved := body(form)
	capability(0)
	post(approved, http.StatusConflict)
	fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
	capability(droneCargoVersion)
	wrong := form
	wrong.Consent = false
	post(body(wrong), http.StatusBadRequest)
	wrong = form
	wrong.Session = droneCargoTestID
	post(body(wrong), http.StatusConflict)
	wrong = form
	wrong.Mod, wrong.Summary = "AutoMine", "A normal report"
	post(body(wrong), http.StatusBadRequest)
	wrong.ModDiagnostics = &modDiagnosticsReport{Version: 1, Sources: []modDiagnosticsSource{}, DroneCargoDestroyed: json.RawMessage("null")}
	post(body(wrong), http.StatusBadRequest)
	post(bytes.Replace(approved, []byte(`"loaded":0`), []byte(`"loaded":0,"fixture-private":true`), 1), http.StatusBadRequest)
	post(bytes.Replace(approved, []byte(`"consent":true`), []byte(`"consent":true,"gameplayContext":`+gameplayContextFixture), 1), http.StatusBadRequest)
	if len(sent) != 0 || a.counters["Drone cargo reports accepted"] != 0 {
		t.Fatal("an unapproved diagnostic reached delivery")
	}
	first := post(approved, http.StatusBadGateway)
	if !bytes.Contains(first, []byte(`"retryable":true`)) || len(sent) != 1 {
		t.Fatal("unconfirmed drone cargo delivery did not request a retry")
	}
	fileInF7Fixture(t, root, localReportingConfig, strings.Replace(testModDiagnosticsConsent, "ShareModDiagnostics = true", "ShareModDiagnostics = false", 1))
	post(approved, http.StatusConflict)
	fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
	post(bytes.Replace(approved, []byte(`"droneCargoDestroyed":4`), []byte(`"droneCargoDestroyed":5`), 1), http.StatusConflict)
	reply := post(bytes.Replace(approved, []byte(`"loaded":0,`), nil, 1), http.StatusOK)
	if len(sent) != 2 || !bytes.Equal(sent[0], sent[1]) || !bytes.Contains(reply, []byte("fixture-drone-receipt")) {
		t.Fatal("retry did not reuse the canonical attachment and idempotency key")
	}
	var delivered map[string]string
	var diagnostics modFailureLog
	if json.Unmarshal(sent[1], &delivered) != nil || len(delivered) != 5 ||
		delivered["mod"] != droneCargoName || delivered["summary"] != droneCargoSummary || delivered["kind"] != "bug" ||
		delivered["screenshot"] != "" || json.Unmarshal([]byte(delivered["log"]), &diagnostics) != nil ||
		string(diagnostics.DroneCargoDestroyed) != "4" || diagnostics.Sources == nil || len(diagnostics.Sources) != 0 ||
		diagnostics.Incident != nil || diagnostics.Context != nil || diagnostics.GameplayContext != nil {
		t.Fatal("delivery did not contain just the fixed report and standalone count")
	}
	post(approved, http.StatusOK)
	if a.counters["Drone cargo reporting capability advertised"] != 1 ||
		a.counters["Drone cargo reports accepted"] != 1 || a.counters["Drone cargo reports acknowledged"] != 1 ||
		a.counters["Drone cargo report attempts"] != 3 || a.counters["Drone cargo report attempts unconfirmed"] != 1 ||
		a.counters["Drone cargo reports rejected"] < 8 {
		t.Fatal("diagnostic counters did not distinguish invalid, attempted, unresolved and acknowledged reports")
	}
}

func TestModDiagnosticsAttachmentBounds(t *testing.T) {
	valid := modDiagnosticsReport{
		Version: 1, Loaded: 34, Unknown: 2, Dropped: 1, QueueWatchdog: 3, QueueEmpty: 1, MiningTimeout: 4,
		Sources: []modDiagnosticsSource{
			{Source: "Other", Info: 2},
			{Source: "Guest Inventory Guard", Warning: 4},
			{Source: "Inventory Stacking", Debug: 19, Warning: 3},
		},
	}
	for _, tc := range []struct {
		label   string
		invalid func(d *modDiagnosticsReport)
	}{
		{"future version", func(d *modDiagnosticsReport) { d.Version++ }},
		{"too many loaded mods", func(d *modDiagnosticsReport) { d.Loaded = maxModDiagnosticsLoaded + 1 }},
		{"negative loaded mods", func(d *modDiagnosticsReport) { d.Loaded = -1 }},
		{"negative event count", func(d *modDiagnosticsReport) { d.QueueWatchdog = -1 }},
		{"large aggregate count", func(d *modDiagnosticsReport) { d.Unknown = maxModDiagnosticsCounter + 1 }},
		{"missing sources", func(d *modDiagnosticsReport) { d.Sources = nil }},
		{"too many sources", func(d *modDiagnosticsReport) {
			d.Sources = make([]modDiagnosticsSource, len(modDiagnosticsSources)+1)
		}},
		{"duplicate sources", func(d *modDiagnosticsReport) { d.Sources[1] = d.Sources[0] }},
		{"unreviewed source", func(d *modDiagnosticsReport) { d.Sources[0].Source = "developer@example.test" }},
		{"negative source count", func(d *modDiagnosticsReport) { d.Sources[0].Debug = -1 }},
		{"large source count", func(d *modDiagnosticsReport) { d.Sources[0].Error = maxModDiagnosticsCounter + 1 }},
		{"incident absent", func(d *modDiagnosticsReport) {
			d.QueueWatchdog, d.QueueEmpty, d.MiningTimeout = 0, 0, 0
		}},
	} {
		t.Run(tc.label, func(t *testing.T) {
			changed := valid
			changed.Sources = append([]modDiagnosticsSource(nil), valid.Sources...)
			tc.invalid(&changed)
			if text, err := changed.attachment(true); err == nil || text != "" {
				t.Fatalf("invalid diagnostics produced an attachment, error %v", err)
			}
		})
	}
	attachment, err := valid.attachment(true)
	var decoded modDiagnosticsReport
	if err != nil || json.Unmarshal([]byte(attachment), &decoded) != nil ||
		len(decoded.Sources) != 3 || decoded.Sources[0].Source != "Guest Inventory Guard" ||
		decoded.Sources[1].Source != "Inventory Stacking" || decoded.Sources[2].Source != "Other" ||
		valid.Sources[0].Source != "Other" || decoded.QueueWatchdog != 3 || decoded.MiningTimeout != 4 {
		t.Fatalf("invalid canonical diagnostics attachment, error %v", err)
	}
	full := modDiagnosticsReport{Version: 1, Loaded: maxModDiagnosticsLoaded, Dropped: maxModDiagnosticsCounter}
	for source := range modDiagnosticsSources {
		full.Sources = append(full.Sources, modDiagnosticsSource{
			Source: source, Debug: maxModDiagnosticsCounter, Info: maxModDiagnosticsCounter,
			Message: maxModDiagnosticsCounter, Warning: maxModDiagnosticsCounter,
			Error: maxModDiagnosticsCounter, Fatal: maxModDiagnosticsCounter,
		})
	}
	if text, err := full.attachment(false); err != nil || len(text) == 0 || len(text) > maxModDiagnosticsReportBytes {
		t.Fatalf("maximum supported snapshot must fit within the attachment limit, error %v", err)
	}
}

func TestModDiagnosticsReportConsentCapabilityAndReceipt(t *testing.T) {
	const addr = "127.0.0.1:48120"
	const origin = "http://" + addr
	const operation = "0036128739a7473fa42333442f39af09"
	const summary = "Contact developer@example.test"
	const noReceipt = "No service receipt"
	type receivedReport struct {
		id     string
		fields map[string]string
	}
	received := make(chan receivedReport, 8)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fields := make(map[string]string)
		if r.Method != http.MethodPost || r.URL.Path != "/api/reports" || json.NewDecoder(r.Body).Decode(&fields) != nil {
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		received <- receivedReport{id: r.Header.Get("Idempotency-Key"), fields: fields}
		if fields["summary"] == noReceipt {
			writeJSON(w, http.StatusCreated, result{OK: true})
			return
		}
		writeJSON(w, http.StatusCreated, result{ID: "verified-diagnostic-receipt"})
	}))
	defer service.Close()
	now := time.Now()
	root := temporaryRoot(t)
	runtime := temporaryRoot(t)
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now, 1)))
	fileInF7Fixture(t, runtime, "PlayerSync/bindings.json", string(bindingFixture(t, now, 1)))
	a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Server: service.URL, Address: addr})
	if err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return true, nil }
	handler := a.Handler()
	call := func(method, route string, body []byte, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, origin+route, bytes.NewReader(body))
		req.Header.Set("Origin", origin)
		req.Header.Set("X-CSRF-Token", a.csrf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s status %d, want %d: %s", method, route, w.Code, status, w.Body)
		}
		return w.Body.Bytes()
	}
	session := func(want int) {
		t.Helper()
		reply := call(http.MethodGet, "/api/game-session", nil, http.StatusOK)
		var v gameSessionView
		if err := json.Unmarshal(reply, &v); err != nil || v.ModDiagnosticsVersion != want || v.ModFailureVersion != want {
			t.Fatalf("unexpected diagnostics capability in response, error %v", err)
		}
		if want == 0 && (bytes.Contains(reply, []byte("modDiagnosticsVersion")) || bytes.Contains(reply, []byte("modFailureVersion"))) {
			t.Fatal("disabled capability must be omitted for old bridge versions")
		}
	}
	form := gameErrorForm{
		ID: operation, Session: bindingTestSession, Server: service.URL,
		Mod: "Rover Gears", Summary: summary, Consent: true,
		ModDiagnostics: &modDiagnosticsReport{Version: 1, Loaded: 34, Sources: []modDiagnosticsSource{
			{Source: "Other", Info: 1},
			{Source: "Inventory Stacking", Debug: 9},
		}, QueueWatchdog: 1},
	}
	body := func(f gameErrorForm) []byte {
		t.Helper()
		payload, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		return payload
	}
	post := func(f gameErrorForm, status int) []byte {
		t.Helper()
		return call(http.MethodPost, "/api/game-error", body(f), status)
	}

	fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
	call(http.MethodGet, "/api/game-session", nil, http.StatusConflict)
	post(form, http.StatusConflict)
	a.allowGameSend = func(s string) bool { return s == service.URL }
	session(1)

	// The profile's opt-in cannot leak into a running temporary copy that
	// has missing, disabled or malformed consent settings of its own.
	a.mu.Lock()
	a.runtimeRoot = runtime.Name()
	a.mu.Unlock()
	session(0)
	post(form, http.StatusConflict)
	fileInF7Fixture(t, runtime, localReportingConfig, testModDiagnosticsConsent+"ShareModDiagnostics = true\n")
	session(0)
	post(form, http.StatusConflict)
	for _, key := range []string{"AutoReportErrors", "ShareModDiagnostics"} {
		fileInF7Fixture(t, runtime, localReportingConfig,
			strings.Replace(testModDiagnosticsConsent, key+" = true", key+" = false", 1))
		post(form, http.StatusConflict)
	}

	// A player can opt in to automatic delivery without using popups.
	fileInF7Fixture(t, runtime, localReportingConfig,
		strings.Replace(testModDiagnosticsConsent, "EnableErrorPopup = true", "EnableErrorPopup = false", 1))
	session(1)
	nested := bytes.Replace(body(form), []byte(`"loaded":34`), []byte(`"loaded":34,"rawLog":"secret"`), 1)
	call(http.MethodPost, "/api/game-error", nested, http.StatusBadRequest)
	wrong := form
	wrong.Consent = false
	post(wrong, http.StatusBadRequest)
	wrong = form
	wrong.Server = "https://wrong.example"
	post(wrong, http.StatusConflict)
	wrong = form
	wrong.Session = operation
	post(wrong, http.StatusConflict)
	wrong = form
	wrong.ModDiagnostics = &modDiagnosticsReport{Version: 1, Sources: []modDiagnosticsSource{{Source: "/home/private"}}}
	message := post(wrong, http.StatusBadRequest)
	if bytes.Contains(message, []byte("/home/private")) {
		t.Fatal("the rejected source name appeared in the response")
	}
	if len(received) != 0 {
		t.Fatal("blocked diagnostics attempted online delivery")
	}

	warning := form
	const warningOperation = "dc144c144c6549699a0b4afa6daccacd"
	warning.ID = warningOperation
	warning.Mod, warning.Summary = modDiagnosticsIncidentName, modDiagnosticsIncidentSummary
	warning.ModDiagnostics = nil
	post(warning, http.StatusBadRequest)
	warning.ModDiagnostics = form.ModDiagnostics
	reply := post(warning, http.StatusOK)
	if !bytes.Contains(reply, []byte("verified-diagnostic-receipt")) {
		t.Fatal("standalone incident returned no service receipt")
	}
	result := <-received
	if result.id != warningOperation || result.fields["summary"] != modDiagnosticsIncidentSummary {
		t.Fatal("the service did not receive the standalone incident")
	}

	reply = post(form, http.StatusOK)
	if !bytes.Contains(reply, []byte("verified-diagnostic-receipt")) {
		t.Fatal("the desktop did not return the verified service receipt")
	}
	result = <-received
	var diagnostics modDiagnosticsReport
	fields := result.fields
	if result.id != operation || fields["summary"] != "Contact <email>" || fields["kind"] != "bug" ||
		fields["mod"] != form.Mod || fields["screenshot"] != "" || len(fields) != 5 ||
		json.Unmarshal([]byte(fields["log"]), &diagnostics) != nil || len(diagnostics.Sources) != 2 ||
		diagnostics.Sources[0].Source != "Inventory Stacking" || diagnostics.Sources[0].Debug != 9 ||
		diagnostics.QueueWatchdog != 1 {
		t.Fatal("the service did not receive a rendered report with validated diagnostic counts")
	}

	unacknowledged := form
	unacknowledged.ID = "834857a789ca456a8233a2f990652bb1"
	unacknowledged.Summary = noReceipt
	post(unacknowledged, http.StatusBadGateway)
	<-received
	if a.counters["Mod diagnostics acknowledged"] != 2 || a.counters["Mod diagnostics sends failed"] != 1 {
		t.Fatal("counts must distinguish acknowledged reports from unconfirmed deliveries")
	}
}

func TestModDiagnosticsFirstFailureBounds(t *testing.T) {
	now := time.Now()
	valid := modFailureIncident{Category: "inventory", Source: "AutoMine", Version: "0.8.6",
		Reason: "InvalidDataException", Stage: "read", Count: 2, At: now.Unix()}
	if !valid.valid(now) {
		t.Fatal("the reviewed inventory failure was rejected")
	}
	for _, tc := range []struct {
		name   string
		change func(*modFailureIncident)
	}{
		{"old first evidence", func(i *modFailureIncident) { i.At = now.Add(-16 * time.Minute).Unix() }},
		{"future first evidence", func(i *modFailureIncident) { i.At = now.Add(time.Minute).Unix() }},
		{"unverified category", func(i *modFailureIncident) { i.Category = "other" }},
		{"unrelated stage", func(i *modFailureIncident) { i.Stage = "nativeJoin" }},
		{"Steam result on inventory", func(i *modFailureIncident) { i.Reason = "UnsupportedDesktop" }},
		{"exception details", func(i *modFailureIncident) { i.Reason = "IOException /home/example/private" }},
		{"unreviewed source", func(i *modFailureIncident) { i.Source = "custom-mod" }},
		{"unreviewed mod version", func(i *modFailureIncident) { i.Source = "Other" }},
		{"unbounded version", func(i *modFailureIncident) { i.Version = "123456.1" }},
		{"version suffix", func(i *modFailureIncident) { i.Version = "1.0-test" }},
		{"empty count", func(i *modFailureIncident) { i.Count = 0 }},
		{"oversized count", func(i *modFailureIncident) { i.Count = maxModDiagnosticsCounter + 1 }},
		{"unrelated Steam source", func(i *modFailureIncident) {
			i.Category, i.Stage = "steamInvite", "nativeJoin"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			i := valid
			tc.change(&i)
			if i.valid(now) {
				t.Fatal("the receiver accepted unverified incident metadata")
			}
		})
	}
	valid.Category, valid.Source, valid.Version, valid.Reason, valid.Stage =
		"steamInvite", "PlanetCrafter Player Sync", "", "Unconfirmed", "nativeJoin"
	if !valid.valid(now) {
		t.Fatal("a reviewed Steam failure without an available mod version was rejected")
	}
}

func TestModDiagnosticsFirstFailureScopeAndReceiptReuse(t *testing.T) {
	now := time.Now()
	const addr = "127.0.0.1:48120"
	const operation = "0036128739a7473fa42333442f39af09"
	const secondOperation = "30f87b85f0b14512bc121e8a996af490"
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now, 1)))
	a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: addr})
	if err != nil {
		t.Fatal(err)
	}
	s, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return true, nil }
	a.config.Managers[a.config.Root] = "r2modman"
	a.bindings = bindingView{Status: "ready", Session: bindingTestSession, Generated: now.Unix()}
	a.steamInvitePresence = steamInvitePresence{
		root: root.Name(), session: bindingTestSession, polled: now,
		context: steamInviteContext{Phase: "joining"},
	}
	a.guestSession = &guestSession{
		root: root.Name(), ctx: t.Context(), view: guestSessionView{Role: "guest", Phase: "joining"},
		steam: &steamInviteState{
			game: bindingTestSession, heartbeat: now,
			native: steamInviteNative{ID: "private-invite"},
		},
	}
	var requests [][]byte
	target := s.PublicHandler()
	a.client.Transport = dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != defaultService+"/api/reports" {
			t.Fatalf("incident used an unexpected report destination")
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		_ = r.Body.Close()
		requests = append(requests, body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		w := httptest.NewRecorder()
		target.ServeHTTP(w, r)
		return w.Result(), nil
	})
	handler := a.Handler()
	call := func(body []byte, want int) string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "http://"+addr+"/api/game-error", bytes.NewReader(body))
		req.Header.Set("Origin", "http://"+addr)
		req.Header.Set("X-CSRF-Token", a.csrf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("incident status %d, want %d: %s", w.Code, want, w.Body)
		}
		var receipt result
		if err := json.NewDecoder(w.Body).Decode(&receipt); err != nil {
			t.Fatal(err)
		}
		return receipt.ID
	}
	form := gameErrorForm{ID: operation, Session: bindingTestSession, Server: defaultService,
		Mod: modFailureName, Summary: modFailureSummary, Consent: true,
		ModDiagnostics: &modDiagnosticsReport{Version: 1, Sources: []modDiagnosticsSource{}, Incident: &modFailureIncident{
			Category: "steamInvite", Source: "PlanetCrafter Player Sync", Version: DesktopVersion,
			Reason: "Unconfirmed", Stage: "nativeJoin", Count: 1, At: now.Add(-time.Second).Unix(),
		}},
	}
	body := func(f gameErrorForm) []byte {
		t.Helper()
		data, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	fakeContext := bytes.Replace(body(form), []byte(`"incident":`), []byte(`"context":{"role":"host"},"incident":`), 1)
	call(fakeContext, http.StatusBadRequest)
	unrelated := form
	unrelated.Mod, unrelated.Summary = "AutoMine", "Repeated callback"
	call(body(unrelated), http.StatusBadRequest)
	if len(requests) != 0 {
		t.Fatal("unapproved first-failure evidence reached the service")
	}
	first := call(body(form), http.StatusOK)
	if first == "" {
		t.Fatal("the first report did not receive a service receipt")
	}
	a.config.Managers[a.config.Root] = "vortex"
	a.guestSession.view.Phase = "joining"
	form.ModDiagnostics.Unknown = 2
	if receipt := call(body(form), http.StatusOK); receipt != first || len(requests) != 2 ||
		!bytes.Equal(requests[1], requests[0]) {
		t.Fatal("the operation did not retry with its original body and receipt")
	}
	form.ID = secondOperation
	call(body(form), http.StatusConflict)
	form.ModDiagnostics.Incident.Count = 3
	if receipt := call(body(form), http.StatusOK); receipt == "" || receipt == first || len(requests) != 3 {
		t.Fatal("the repeat count was not sent as updated evidence")
	}
	var posted service.ReportInput
	var log modFailureLog
	if err := json.Unmarshal(requests[2], &posted); err != nil {
		t.Fatal(err)
	}
	wantContext := modFailureContext{Role: "guest", Manager: "r2modman", DesktopVersion: DesktopVersion, InviteStage: "joining"}
	if err := json.Unmarshal([]byte(posted.Log), &log); err != nil || log.Context == nil ||
		*log.Context != wantContext || log.Incident == nil || *log.Incident != *form.ModDiagnostics.Incident ||
		strings.Contains(posted.Log, "private-invite") || strings.Contains(posted.Log, root.Name()) {
		t.Fatal("the repeat report did not retain the scoped first-failure context")
	}
	form.ID = operation
	form.ModDiagnostics.Incident.Count = 1
	call(body(form), http.StatusConflict)
	const nextSession = "feedbeeffeedbeeffeedbeeffeedbeef"
	fileInF7Fixture(t, root, "PlayerSync/bindings.json",
		strings.ReplaceAll(string(bindingFixture(t, now, 1)), bindingTestSession, nextSession))
	form.Session = nextSession
	call(body(form), http.StatusConflict)
	fileInF7Fixture(t, root, localReportingConfig, "[Reporting]\nAutoReportErrors = true\nShareModDiagnostics = false\n")
	form.ModDiagnostics.Incident.At = now.Unix()
	call(body(form), http.StatusConflict)
	if len(requests) != 3 {
		t.Fatal("outdated or unconsented reports must stay local")
	}
}
