package service

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/repair"
)

const testToken = "sample-fake-administrator-token"

func request(t *testing.T, h http.Handler, method, path, body, token, origin string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, "http://127.0.0.1:48121"+path, strings.NewReader(body))
	if body != "" {
		r.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if origin != "" {
		r.Header.Set("Origin", origin)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func statusCode(t *testing.T, w *httptest.ResponseRecorder, code int) {
	t.Helper()
	if w.Code != code {
		t.Fatalf("HTTP %d want %d, %s", w.Code, code, w.Body.String())
	}
}

func TestReportsPrivateRedactedPersistentAndExpired(t *testing.T) {
	sum := sha256.Sum256([]byte(testToken))
	opts := Options{StateDir: t.TempDir(), AdminSHA256: sum[:], ReportTTL: time.Hour}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	body := `{"kind":"bug","mod":"TestMod","summary":"Stop in C:\\Users\\Alice\\game","log":"user@example.invalid\napi-key = test-redact-me"}`
	statusCode(t, request(t, s.PublicHandler(), "POST", "/api/reports", body, "", "https://other.invalid"), 403)
	w := request(t, s.PublicHandler(), "POST", "/api/reports", body, "", "")
	statusCode(t, w, 201)
	var received map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &received); err != nil || received["id"] == "" {
		t.Fatalf("missing report ID: %v %v", received, err)
	}
	statusCode(t, request(t, s.PublicHandler(), "GET", "/api/triage", "", testToken, ""), 404)
	statusCode(t, request(t, s.Handler(), "GET", "/api/triage", "", "", ""), 401)
	w = request(t, s.Handler(), "GET", "/api/triage", "", testToken, "")
	statusCode(t, w, 200)
	data := w.Body.String()
	for _, private := range []string{"Alice", "user@example.invalid", "test-redact-me"} {
		if strings.Contains(data, private) {
			t.Errorf("failed to redact %q", private)
		}
	}
	path := "/api/triage/" + received["id"]
	statusCode(t, request(t, s.Handler(), "PATCH", path, `{"status":"triaged"}`, testToken, ""), 204)
	restarted, err := New(opts)
	if err != nil || len(restarted.state.Reports) != 1 || restarted.state.Reports[0].Status != "triaged" {
		t.Fatalf("state restore failed: %v", err)
	}
	restarted.expireReports(time.Now().Add(2 * time.Hour))
	if len(restarted.state.Reports) != 0 {
		t.Fatal("report past retention period survived")
	}
}

type transport func(r *http.Request) (*http.Response, error)

func (f transport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPublishAndMerge(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	p, err := repair.Sign(repair.Patch{ID: "npc-menu", Mod: "NPC.dll", Version: "1.0.0", Notes: "Repair menu",
		PR: "https://github.com/Author/NPC/pull/9"}, []byte("MZ original bytes"), []byte("MZ repaired bytes"), priv)
	if err != nil {
		t.Fatal(err)
	}
	mergedAt := "null"
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.github.com/repos/Author/NPC/pulls/9" {
			t.Fatalf("unexpected GitHub request %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
			`{"state":"closed","merged_at":` + mergedAt + `,"base":{"repo":{"full_name":"Author/NPC"}}}`))}, nil
	})}
	s, err := New(Options{StateDir: t.TempDir(), AdminToken: testToken, PublicKey: pub, HTTPClient: client})
	if err != nil {
		t.Fatal(err)
	}
	bad, _ := json.Marshal(publication{Patch: p, Upstream: "Stranger/NPC"})
	good, _ := json.Marshal(publication{Patch: p, Upstream: "Author/NPC"})
	statusCode(t, request(t, s.PublicHandler(), "POST", "/api/patches", string(good), testToken, ""), 405)
	statusCode(t, request(t, s.Handler(), "POST", "/api/patches", string(good), "", ""), 401)
	statusCode(t, request(t, s.Handler(), "POST", "/api/patches", string(bad), testToken, ""), 400)
	statusCode(t, request(t, s.Handler(), "POST", "/api/patches", string(good), testToken, ""), 201)
	s.poll(context.Background())
	if len(s.state.Patches) != 1 || s.state.Patches[0].Status != "active" {
		t.Fatal("a closed pull request caused withdrawal")
	}
	mergedAt = `"2026-12-01T00:00:00Z"`
	s.poll(context.Background())
	w := request(t, s.PublicHandler(), "GET", "/api/patches", "", "", "")
	statusCode(t, w, 200)
	var catalogue []Listing
	if err := json.Unmarshal(w.Body.Bytes(), &catalogue); err != nil || len(catalogue) != 1 ||
		catalogue[0].Status != "revoked" || catalogue[0].MergedAt == nil {
		t.Fatal(w.Body.String())
	}
}

func TestIntakeRateLimit(t *testing.T) {
	s, err := New(Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		statusCode(t, request(t, s.Handler(), "POST", "/api/reports", `{"kind":"empty"}`, "", ""), 400)
	}
	statusCode(t, request(t, s.Handler(), "POST", "/api/reports", `{"kind":"empty"}`, "", ""), 429)
}

func TestPublicOriginWithRewrittenHost(t *testing.T) {
	s, err := New(Options{StateDir: t.TempDir(), BehindProxy: true, PublicHost: "playersync.example.invalid", AdminToken: testToken})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"kind":"bug","summary":"Example"}`
	statusCode(t, request(t, s.PublicHandler(), "POST", "/api/reports", body, "", "https://playersync.example.invalid"), 201)
	statusCode(t, request(t, s.PublicHandler(), "POST", "/api/reports", body, "", "https://127.0.0.1:48121"), 403)
	statusCode(t, request(t, s.Handler(), "GET", "/api/triage", "", testToken, "https://playersync.example.invalid"), 403)
	statusCode(t, request(t, s.Handler(), "GET", "/api/triage", "", testToken, "http://127.0.0.1:48121"), 200)
}

func TestCatalogueNotifiesSubscribers(t *testing.T) {
	s, err := New(Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(s.PublicHandler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/events", nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != 200 || res.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("unexpected response %s %v", res.Status, res.Header)
	}
	stream := bufio.NewReader(res.Body)
	readEvent := func() {
		t.Helper()
		for _, want := range []string{"event: catalogue\n", "data: changed\n", "\n"} {
			line, err := stream.ReadString('\n')
			if err != nil || line != want {
				t.Fatalf("got %q, want %q, %v", line, want, err)
			}
		}
	}
	readEvent()
	s.mu.Lock()
	err = s.saveLocked(s.state, true)
	s.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	readEvent()
}
