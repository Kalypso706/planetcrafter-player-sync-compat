package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReportProfilePrivacy(t *testing.T) {
	a := &App{counters: make(map[string]uint64)}
	a.config.Root = filepath.Join(t.TempDir(), "profiles", "Test Crew.2", "BepInEx")
	for _, kind := range []string{"bug", "repair"} {
		fields := a.reportFields(kind, "Example", "Failed on TEST crew.2", "C:\\profiles\\Other User\\BepInEx\n/profiles/Test Crew.2/BepInEx", "opaque")
		if fields["summary"] != "Failed on <profile>" || fields["log"] != "C:\\profiles\\<profile>\\BepInEx\n/profiles/<profile>/BepInEx" ||
			fields["kind"] != kind || fields["mod"] != "Example" || fields["screenshot"] != "opaque" {
			t.Fatalf("unexpected sanitized fields: %v", fields)
		}
	}
	if a.counters["Reports redacted"] != 2 {
		t.Fatal("expected one redaction event per report")
	}
}

func TestInGameReportSessionConsentAndOperationID(t *testing.T) {
	const addr = "127.0.0.1:48120"
	const operation = "0036128739a7473fa42333442f39af09"
	type receivedReport struct {
		id string
		b  map[string]string
	}
	received := make(chan receivedReport, 8)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make(map[string]string)
		if r.URL.Path != "/api/reports" || json.NewDecoder(r.Body).Decode(&b) != nil {
			http.Error(w, "unexpected report", 400)
			return
		}
		received <- receivedReport{id: r.Header.Get("Idempotency-Key"), b: b}
		w.WriteHeader(201)
		_, _ = w.Write([]byte(`{"id":"mock-receipt"}`))
	}))
	defer service.Close()
	root := temporaryRoot(t)
	now := time.Now()
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now, 1)))
	a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Server: service.URL, Address: addr})
	if err != nil {
		t.Fatal(err)
	}
	running := true
	a.checkGame = func(context.Context) (bool, error) { return running, nil }
	handler := a.Handler()
	call := func(method, route string, body []byte, csrf, origin string, status int) []byte {
		t.Helper()
		req := httptest.NewRequest(method, "http://"+addr+route, bytes.NewReader(body))
		req.Header.Set("Origin", origin)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s status %d, want %d: %s", method, route, w.Code, status, w.Body)
		}
		return w.Body.Bytes()
	}
	call("GET", "/api/game-session", nil, "", "", 409) // A configured loopback endpoint is not official.
	a.allowGameSend = func(server string) bool { return server == service.URL }
	reply := call("GET", "/api/game-session", nil, "", "", 200)
	var v gameSessionView
	if err := json.Unmarshal(reply, &v); err != nil || v.CSRF != a.csrf || v.Session != bindingTestSession || v.Server != service.URL {
		t.Fatalf("unexpected game-session response: %s, %v", reply, err)
	}
	form := gameErrorForm{ID: strings.ToUpper(operation), Session: v.Session, Server: v.Server,
		Mod: "Rover Gears", Summary: "Contact player@example.test", Consent: true}
	body := func(f gameErrorForm) []byte {
		t.Helper()
		b, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	const origin = "http://" + addr
	call("POST", "/api/game-error", body(form), "", origin, 403)
	call("POST", "/api/game-error", body(form), v.CSRF, "https://other.example", 403)
	wrong := form
	wrong.Consent = false
	call("POST", "/api/game-error", body(wrong), v.CSRF, origin, 400)
	wrong = form
	wrong.Session = operation
	call("POST", "/api/game-error", body(wrong), v.CSRF, origin, 409)
	wrong = form
	wrong.Server = "https://other.example"
	call("POST", "/api/game-error", body(wrong), v.CSRF, origin, 409)
	extra := bytes.Replace(body(form), []byte(`"consent":true`), []byte(`"consent":true,"log":"unexpected"`), 1)
	call("POST", "/api/game-error", extra, v.CSRF, origin, 400)
	running = false
	call("POST", "/api/game-error", body(form), v.CSRF, origin, 409)
	running = true
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now.Add(-time.Minute), 1)))
	call("POST", "/api/game-error", body(form), v.CSRF, origin, 409)
	if len(received) != 0 {
		t.Fatal("an invalid, stale or unconfirmed popup attempted to submit")
	}
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now, 1)))
	call("POST", "/api/game-error", body(form), v.CSRF, origin, 409)
	const restartedSession = "fedcba9876543210fedcba9876543210"
	fileInF7Fixture(t, root, "PlayerSync/bindings.json",
		strings.ReplaceAll(string(bindingFixture(t, now, 1)), bindingTestSession, restartedSession))
	form.Session = restartedSession
	for i := 0; i < 2; i++ {
		reply := call("POST", "/api/game-error", body(form), v.CSRF, origin, 200)
		if !bytes.Contains(reply, []byte("mock-receipt")) {
			t.Fatalf("missing service receipt: %s", reply)
		}
		r := <-received
		if r.id != operation || r.b["kind"] != "bug" || r.b["summary"] != "Contact <email>" || r.b["mod"] != "Rover Gears" ||
			r.b["log"] != "" || r.b["screenshot"] != "" || len(r.b) != 5 {
			t.Fatalf("unexpected delivery: %+v", r)
		}
	}
}
