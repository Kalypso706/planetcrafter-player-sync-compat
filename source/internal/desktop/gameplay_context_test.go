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
)

const gameplayContextFixture = `{"version":1,"frames":8,"signals":128,"exception":4,"coverage":320,"recent":256,"immediate":256,"loading":3}`

func TestGameplayContextExactSchema(t *testing.T) {
	want := gameplayContext{Version: 1, Frames: 8, Signals: 128, Exception: 4, Coverage: 320, Recent: 256, Immediate: 256, Loading: 3}
	if field := decodeGameplayContext([]byte(gameplayContextFixture)); field == nil || *field != want {
		t.Fatal("did not preserve distinct gameplay evidence masks")
	}
	valid := []string{
		`{"version":1,"frames":16383,"signals":16383,"exception":6,"coverage":16383,"recent":16383,"immediate":16383,"loading":3}`,
		`{"version":1,"frames":0,"signals":0,"exception":0,"coverage":0,"recent":0,"immediate":0,"loading":2}`,
		`{"version":1,"frames":0,"signals":8192,"exception":0,"coverage":0,"recent":0,"immediate":0,"loading":1}`,
		`{"loading":0,"immediate":0,"recent":512,"coverage":512,"exception":0,"signals":0,"frames":0,"version":1}`,
	}
	for _, raw := range valid {
		if decodeGameplayContext([]byte(raw)) == nil {
			t.Fatal("rejected bounded gameplay evidence")
		}
	}
	for _, tc := range []struct{ name, old, replacement string }{
		{"future version", `"version":1`, `"version":2`},
		{"negative mask", `"frames":8`, `"frames":-1`},
		{"frame overflow", `"frames":8`, `"frames":16384`},
		{"signal overflow", `"signals":128`, `"signals":65536`},
		{"coverage overflow", `"coverage":320`, `"coverage":16384`},
		{"recent outside coverage", `"recent":256`, `"recent":512`},
		{"immediate outside recent", `"immediate":256`, `"immediate":64`},
		{"exception outside enum", `"exception":4`, `"exception":7`},
		{"scene state outside enum", `"loading":3`, `"loading":4`},
		{"fraction", `"frames":8`, `"frames":8.0`},
		{"exponent", `"frames":8`, `"frames":8e0`},
		{"numeric string", `"frames":8`, `"frames":"8"`},
		{"null integer", `"frames":8`, `"frames":null`},
		{"boolean", `"frames":8`, `"frames":true`},
		{"object value", `"frames":8`, `"frames":{"private":1}`},
		{"array value", `"frames":8`, `"frames":[8]`},
		{"unknown key", `"frames":8`, `"frames":8,"private-name":"example"`},
		{"wrong key spelling", `"frames":8`, `"Frames":8`},
		{"duplicate field", `"frames":8`, `"frames":0,"frames":8`},
		{"escaped duplicate field", `"frames":8`, `"frames":0,"fram\u0065s":8`},
		{"oversized JSON", `"frames":8`, `"frames":` + strings.Repeat(" ", gameplayContextMaxJSON) + "8"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := strings.Replace(gameplayContextFixture, tc.old, tc.replacement, 1)
			if decodeGameplayContext([]byte(invalid)) != nil {
				t.Fatal("accepted invalid gameplay evidence")
			}
		})
	}
	for _, field := range strings.Split(strings.Trim(gameplayContextFixture, "{}"), ",") {
		t.Run("missing "+strings.SplitN(field, ":", 2)[0], func(t *testing.T) {
			missing := strings.Replace(gameplayContextFixture, field+",", "", 1)
			if missing == gameplayContextFixture {
				missing = strings.Replace(gameplayContextFixture, ","+field, "", 1)
			}
			if missing == gameplayContextFixture || decodeGameplayContext([]byte(missing)) != nil {
				t.Fatal("accepted absent gameplay field")
			}
		})
	}
	for _, raw := range []string{
		"null", "[]", "42", "{}", gameplayContextFixture + " null",
		`{"version":1,"frames":0,"signals":0,"exception":2,"coverage":8,"recent":0,"immediate":0,"loading":1}`,
	} {
		if decodeGameplayContext([]byte(raw)) != nil {
			t.Fatal("accepted a nonobject or uninformative gameplay attachment")
		}
	}
}

func TestGameplayContextReportScopeAndRetry(t *testing.T) {
	const addr = "127.0.0.1:48120"
	const origin = "http://" + addr
	const id = "0036128739a7473fa42333442f39af09"
	const legacy = "6bdb5e5e12dc4ae08f854fbac60d3264"
	const receipt = `{"id":"test-gameplay-receipt"}`
	root := temporaryRoot(t)
	now := time.Now()
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now, 1)))
	a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: addr, Server: defaultService})
	if err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return true, nil }
	type attempt struct {
		data []byte
		id   string
	}
	var attempts []attempt
	a.client.Transport = dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != defaultService+"/api/reports" || r.Method != http.MethodPost || r.GetBody != nil {
			t.Fatal("delivery used an unexpected route or retry mode")
		}
		data, err := io.ReadAll(r.Body)
		_ = r.Body.Close()
		if err != nil {
			return nil, err
		}
		attempts = append(attempts, attempt{data, r.Header.Get("Idempotency-Key")})
		status, response := http.StatusCreated, receipt
		if len(attempts) == 1 {
			status, response = http.StatusServiceUnavailable, ""
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	handler := a.Handler()
	call := func(method, path string, body []byte, expected int) []byte {
		t.Helper()
		r := httptest.NewRequest(method, origin+path, bytes.NewReader(body))
		r.Header.Set("Origin", origin)
		r.Header.Set("X-CSRF-Token", a.csrf)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != expected || bytes.Contains(w.Body.Bytes(), []byte("fixture-private-gameplay")) {
			t.Fatalf("unexpected HTTP status %d for %s", w.Code, path)
		}
		return w.Body.Bytes()
	}
	session := func(advertised bool) {
		t.Helper()
		raw := call(http.MethodGet, "/api/game-session", nil, http.StatusOK)
		var v gameSessionView
		if json.Unmarshal(raw, &v) != nil || v.Session != bindingTestSession ||
			(advertised && (v.GameplayContextVersion != gameplayContextVersion || v.ModDiagnosticsVersion != modDiagnosticsVersion)) ||
			(!advertised && bytes.Contains(raw, []byte("gameplayContextVersion"))) {
			t.Fatal("unexpected gameplay context capability")
		}
	}
	post := func(body []byte, status int) []byte {
		t.Helper()
		return call(http.MethodPost, "/api/game-error", body, status)
	}
	form := gameErrorForm{
		ID: strings.ToUpper(id), Session: bindingTestSession, Server: defaultService, Consent: true,
		Mod: "Other", Summary: "Contact fixture@example.test",
		ModDiagnostics: &modDiagnosticsReport{Version: 1, Loaded: 3, QueueEmpty: 1, Sources: []modDiagnosticsSource{{Source: "Other", Error: 1}}},
	}
	body := func(f gameErrorForm) []byte {
		t.Helper()
		data, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	contextBody := func(f gameErrorForm, raw string) []byte {
		t.Helper()
		data := body(f)
		field := `,"gameplayContext":` + raw + "}"
		return append(data[:len(data)-1], field...)
	}

	session(false)
	post(contextBody(form, gameplayContextFixture), http.StatusConflict)
	fileInF7Fixture(t, root, localReportingConfig, "[Reporting]\nAutoReportErrors = false\nShareModDiagnostics = true\n")
	session(false)
	post(contextBody(form, gameplayContextFixture), http.StatusConflict)
	fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
	session(true)
	for _, raw := range []string{
		"null", "{}", `{"private":"fixture-private-gameplay"}`,
		gameplayContextFixture + `,"gameplayContext":` + gameplayContextFixture,
		"null" + `,"gameplayContext":` + gameplayContextFixture,
		gameplayContextFixture + `,"gameplayContext":null`,
	} {
		post(contextBody(form, raw), http.StatusBadRequest)
	}
	other := form
	other.ModDiagnostics = nil
	post(contextBody(other, gameplayContextFixture), http.StatusBadRequest)
	other = form
	other.Mod, other.Summary = modDiagnosticsIncidentName, modDiagnosticsIncidentSummary
	post(contextBody(other, gameplayContextFixture), http.StatusBadRequest)
	other.Mod, other.Summary = modFailureName, modFailureSummary
	post(contextBody(other, gameplayContextFixture), http.StatusBadRequest)
	other = form
	bad := *form.ModDiagnostics
	bad.Incident = &modFailureIncident{Category: "inventory", Stage: "settings", Reason: "IOException", Source: "Other", Count: 1, At: now.Unix()}
	other.ModDiagnostics = &bad
	post(contextBody(other, gameplayContextFixture), http.StatusBadRequest)
	bad.Incident = nil
	bad.Sources = nil
	post(contextBody(other, gameplayContextFixture), http.StatusBadRequest)
	other = form
	other.Consent = false
	post(contextBody(other, gameplayContextFixture), http.StatusBadRequest)
	other = form
	other.Session = id
	post(contextBody(other, gameplayContextFixture), http.StatusConflict)
	if len(attempts) != 0 || a.counters["Gameplay context accepted"] != 0 {
		t.Fatal("an unapproved gameplay context attempted delivery")
	}

	approved := contextBody(form, gameplayContextFixture)
	first := post(approved, http.StatusBadGateway)
	if !bytes.Contains(first, []byte(`"retryable":true`)) || len(attempts) != 1 {
		t.Fatal("the unconfirmed receipt failed to return the existing retry signal")
	}
	changed := strings.Replace(gameplayContextFixture, `"frames":8`, `"frames":16`, 1)
	post(contextBody(form, changed), http.StatusConflict)
	retry := contextBody(form, "{ "+strings.TrimPrefix(gameplayContextFixture, "{"))
	reply := post(retry, http.StatusOK)
	if !bytes.Contains(reply, []byte("test-gameplay-receipt")) || len(attempts) != 2 ||
		attempts[0].id != id || attempts[1].id != id || !bytes.Equal(attempts[0].data, attempts[1].data) {
		t.Fatal("the retry changed the operation or its canonical body")
	}
	post(approved, http.StatusOK)
	if len(attempts) != 3 || a.counters["Gameplay context accepted"] != 1 ||
		a.counters["Gameplay context acknowledged"] != 1 || a.counters["Gameplay context sends unconfirmed"] != 1 ||
		a.counters["Gameplay context rejected"] < 10 {
		t.Fatal("the gameplay context ledger did not account for rejection, retry and acknowledgement")
	}
	var forwarded map[string]string
	var log modFailureLog
	want := decodeGameplayContext([]byte(gameplayContextFixture))
	if json.Unmarshal(attempts[1].data, &forwarded) != nil || len(forwarded) != 5 ||
		forwarded["kind"] != "bug" || forwarded["mod"] != "Other" || forwarded["summary"] != "Contact <email>" ||
		forwarded["screenshot"] != "" || json.Unmarshal([]byte(forwarded["log"]), &log) != nil ||
		log.GameplayContext == nil || *log.GameplayContext != *want || log.Incident != nil || log.Context != nil {
		t.Fatal("the approved report failed to carry the bounded context only in its attachment")
	}

	form.ID = legacy
	old := body(form)
	if bytes.Contains(old, []byte("gameplayContext")) {
		t.Fatal("a legacy bridge request included a context field")
	}
	post(old, http.StatusOK)
	const oldLog = `{"version":1,"loaded":3,"unknown":0,"dropped":0,"queueWatchdog":0,"queueEmpty":1,"miningTimeout":0,"sources":[{"source":"Other","debug":0,"info":0,"message":0,"warning":0,"error":1,"fatal":0}]}`
	forwarded = nil
	if len(attempts) != 4 || json.Unmarshal(attempts[3].data, &forwarded) != nil ||
		forwarded["log"] != oldLog || a.counters["Gameplay context acknowledged"] != 1 {
		t.Fatal("the legacy diagnostic attachment changed without a gameplay context")
	}
}
