package desktop

import (
	"crypto/rand"
	"encoding/hex"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"planetcrafter-player-sync/internal/repair"
)

func temporaryRoot(t *testing.T) *os.Root {
	t.Helper()
	p := filepath.Join(t.TempDir(), "BepInEx")
	if err := os.MkdirAll(filepath.Join(p, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	// Use the same path spelling as desktop discovery. Windows TEMP may
	// contain an 8.3 alias even when the selected root has a long name.
	p, err := filepath.EvalSymlinks(p)
	if err != nil {
		t.Fatal(err)
	}
	r, err := os.OpenRoot(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close() })
	return r
}

func TestTailRotationTruncationAndPartialLines(t *testing.T) {
	r := temporaryRoot(t)
	put := func(content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(r.Name(), "LogOutput.log"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var tail tail
	next := func(want string) {
		t.Helper()
		lines, dropped, err := tail.lines(r)
		if err != nil || dropped || strings.Join(lines, "\n") != want {
			t.Fatalf("lines=%q dropped=%v err=%v", lines, dropped, err)
		}
	}
	put("first event\nsecond")
	next("first event")
	put("first event\nsecond event\n")
	next("second event")
	next("")
	put("new log after truncation\n")
	next("new log after truncation")
	if err := os.Rename(filepath.Join(r.Name(), "LogOutput.log"), filepath.Join(r.Name(), "old.log")); err != nil {
		t.Fatal(err)
	}
	put("event in replacement log\n")
	next("event in replacement log")
}

func TestLoopbackHostOriginAndCSRF(t *testing.T) {
	app, err := New(Options{Dir: t.TempDir(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	h := app.Handler()
	check := func(method, host, origin, key, path string, want int) {
		t.Helper()
		r := httptest.NewRequest(method, "http://"+host+path, strings.NewReader(`{"root":"","server":"http://127.0.0.1:48121","public_key":""}`))
		r.Header.Set("Origin", origin)
		r.Header.Set("X-CSRF-Token", key)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("unexpected status %d (%s)", w.Code, w.Body)
		}
	}
	const local = "127.0.0.1:48120"
	check("GET", "example.com", "", "", "/api/state", 403)
	check("GET", local, "https://example.com", "", "/api/state", 403)
	check("GET", local, "", "", "/api/state", 200)
	check("POST", local, "http://"+local, "", "/api/settings", 403)
	check("POST", local, "http://"+local, app.csrf, "/api/settings", 200)
}

func TestDraftPathBoundsAndRedaction(t *testing.T) {
	r := temporaryRoot(t)
	if err := os.MkdirAll(filepath.Join(r.Name(), outbox), 0700); err != nil {
		t.Fatal(err)
	}
	key := make([]byte, 16)
	if _, err := rand.Read(key); err != nil {
		t.Fatal(err)
	}
	id := hex.EncodeToString(key)
	data := `{"id":"` + id + `","kind":"bug","summary":"failed","log":"user@example.com token=example /home/private/","screenshot":""}`
	if err := os.WriteFile(filepath.Join(r.Name(), outbox, id+".json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	d, err := readDraft(r, id)
	if err != nil || strings.Contains(d.Log, "user@example.com") || strings.Contains(d.Log, "token=example") || strings.Contains(d.Log, "/home/private") {
		t.Fatalf("log=%q err=%v", d.Log, err)
	}
	if _, err := readDraft(r, "../../LogOutput"); err == nil {
		t.Fatal("accepted an invalid draft ID")
	}
}

func TestRepairRepositoryMapping(t *testing.T) {
	m := mod{mapping: mapping{Path: "plugins/Some.dll", Upstream: "owner/repo"}}
	p := repair.Patch{Mod: "Some.dll", PR: "https://github.com/Owner/Repo/pull/110"}
	if !patchMatchesMapping(p, m) {
		t.Fatal("expected matching upstream")
	}
	for _, bad := range []string{"", "https://github.com/Owner/Other/pull/110", "https://github.com.invalid/Owner/Repo/pull/110", "https://github.com/Owner/Repo/issues/110"} {
		p.PR = bad
		if patchMatchesMapping(p, m) {
			t.Fatalf("unexpected match for %q", bad)
		}
	}
}
