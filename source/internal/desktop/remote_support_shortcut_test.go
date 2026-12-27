package desktop

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const supportShortcutOn = "[Reporting]\nAutoReportErrors = true\n[Research]\nEnabled = true\n"

func TestRemoteSupportShortcutSettings(t *testing.T) {
	for _, tc := range []struct {
		name, data      string
		want, malformed bool
	}{
		{name: "absent"},
		{name: "neither", data: "[Reporting]\nAutoReportErrors = false\n[Research]\nEnabled = false\n"},
		{name: "reporting only", data: "[Reporting]\nAutoReportErrors = true\n[Research]\nEnabled = false\n"},
		{name: "recording only", data: "[Reporting]\nAutoReportErrors = false\n[Research]\nEnabled = true\n"},
		{name: "both", data: supportShortcutOn, want: true},
		{name: "ambiguous", data: supportShortcutOn + "Enabled = true\n", malformed: true},
		{name: "bad value", data: "[Research]\nEnabled = yes\n", malformed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := temporaryRoot(t)
			if tc.data != "" {
				fileInF7Fixture(t, root, localReportingConfig, tc.data)
			}
			got, err := readLocalSupportSetting(t.Context(), root.Name())
			if got != tc.want || (err != nil) != tc.malformed {
				t.Fatalf("configured = %t, err = %v", got, err)
			}
		})
	}
}

func TestRemoteSupportShortcutPreferenceAndConsent(t *testing.T) {
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, localReportingConfig, supportShortcutOn)
	app := newPackExchangeTestApp(t, root.Name())
	now := time.Now()
	app.refreshRemoteSupportShortcut(t.Context(), now)
	if got := app.snapshot().RemoteSupportShortcut; !got.Configured || got.Hidden {
		t.Fatalf("automatic shortcut = %+v", got)
	}

	handler := app.Handler()
	post := func(action, root, csrf string, wantCode int) {
		t.Helper()
		body, err := json.Marshal(map[string]string{"action": action, "root": root})
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "http://"+app.address+"/api/remote-support-shortcut", strings.NewReader(string(body)))
		r.RemoteAddr = "127.0.0.1:48121"
		r.Header.Set("Origin", "http://"+app.address)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != wantCode {
			t.Fatalf("%s = %d, want %d: %s", action, w.Code, wantCode, w.Body)
		}
	}
	post("open", root.Name(), "", http.StatusForbidden)
	post("open", root.Name(), app.csrf, http.StatusOK)
	post("hide", root.Name(), app.csrf, http.StatusOK)
	post("open", root.Name(), app.csrf, http.StatusConflict)
	if app.repairPeer.session != nil || app.counters["Remote support shortcuts opened"] != 1 {
		t.Fatal("opening Diagnostics created support authority or counted a denied attempt")
	}
	reopened, err := New(Options{Dir: app.dir, Address: app.address})
	if err != nil {
		t.Fatal(err)
	}
	reopened.refreshRemoteSupportShortcut(t.Context(), now)
	if got := reopened.snapshot().RemoteSupportShortcut; !got.Configured || !got.Hidden {
		t.Fatalf("persisted opt-out = %+v", got)
	}

	other := temporaryRoot(t)
	// A reading from one profile and its opt-out never apply to another.
	app.config.Root = other.Name()
	if got := app.snapshot().RemoteSupportShortcut; got.Configured || got.Hidden {
		t.Fatalf("prior profile option leaked = %+v", got)
	}
	post("auto", root.Name(), app.csrf, http.StatusConflict)
	app.config.Root = root.Name()
	post("auto", root.Name(), app.csrf, http.StatusOK)
	if got := app.snapshot().RemoteSupportShortcut; !got.Configured || got.Hidden {
		t.Fatalf("reset to automatic = %+v", got)
	}

	fileInF7Fixture(t, root, localReportingConfig, supportShortcutOn+"Enabled = false\n")
	app.refreshRemoteSupportShortcut(t.Context(), now.Add(6*time.Second))
	if got := app.snapshot().RemoteSupportShortcut; got.Configured || app.counters["Remote support settings checks failed"] != 1 {
		t.Fatalf("malformed config did not turn off shortcut and count failure = %+v", got)
	}
}

func TestLeanSupportShortcutBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	fileInF7Fixture(t, root, localReportingConfig, supportShortcutOn)
	app := newPackExchangeTestApp(t, root.Name())
	app.gameState = "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	app.refreshRemoteSupportShortcut(t.Context(), time.Now())
	server := httptest.NewUnstartedServer(app.Handler())
	app.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	if output, err := exec.CommandContext(ctx, python, "-B", "../../tests/lean_support_shortcut_browser.py", server.URL).CombinedOutput(); err != nil {
		t.Fatalf("support shortcut browser trial failed: %v\n%s", err, output)
	}
	if app.repairPeer.session != nil {
		t.Fatal("opening Diagnostics produced support authority")
	}
}
