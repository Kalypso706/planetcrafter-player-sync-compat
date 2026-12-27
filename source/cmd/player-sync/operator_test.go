package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"planetcrafter-player-sync/internal/desktop"
)

const (
	operatorTestRoot  = "/private/operator-profile"
	operatorTestValue = "private-value-that-must-not-be-printed"
)

var (
	operatorTestToken    = strings.Repeat("a", 64)
	operatorTestRevision = strings.Repeat("b", 64)
)

func operatorTestHello(w http.ResponseWriter) {
	fmt.Fprintf(w, `{"product":"planetcrafter-player-sync","protocol":%d,"version":"1.1.6","csrf":%q}`,
		desktop.DesktopProtocol, operatorTestToken)
}

func operatorTestRun(t *testing.T, server *httptest.Server, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := runOperator(t.Context(), append([]string{"-listen", server.Listener.Addr().String()}, args...), &out)
	return out.String(), err
}

func TestOperatorProfilesProjectLocalInventory(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method != http.MethodGet || r.Header.Get("X-CSRF-Token") != "" {
			t.Error("a profile list should only use GET without a token")
		}
		switch calls.Add(1) {
		case 1:
			if r.URL.Path != "/api/desktop-info" {
				t.Error("did not identify monitor before reading profiles")
			}
			operatorTestHello(w)
		case 2:
			if r.URL.Path != "/api/modpack-profiles" {
				t.Error("sent unexpected operator request")
			}
			fmt.Fprintf(w, `{"ok":true,"revision":%q,"active":{"id":"pack-current"},
				"active_ids":["pack-other"],"path":%q,
				"profiles":[{"id":"pack-current","name":"Current","items":[{"local_path":%q}]},
				{"id":"pack-other","name":"Other installation","items":[]}],
				"backups":[{"id":"backup-copy","profile_id":"pack-old","name":"Old","created_at":"2026-12-27T00:00:00Z","item_count":2}]}`,
				operatorTestRevision, operatorTestRoot, operatorTestValue)
		default:
			t.Error("unexpected request")
		}
	}))
	defer server.Close()
	out, err := operatorTestRun(t, server, "profiles", "list")
	if err != nil || calls.Load() != 2 {
		t.Fatalf("profile list failed: %v", err)
	}
	if strings.Contains(out, operatorTestRoot) || strings.Contains(out, operatorTestValue) ||
		strings.Contains(out, operatorTestRevision) || strings.Contains(out, operatorTestToken) {
		t.Fatal("profile list printed private monitor data")
	}
	var got struct {
		ActiveID string                   `json:"active_id"`
		Profiles []operatorProfileSummary `json:"profiles"`
		Backups  []operatorBackup         `json:"backups"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil || got.ActiveID != "pack-current" ||
		len(got.Profiles) != 2 || got.Profiles[0].ItemCount != 1 || !got.Profiles[0].Protected ||
		!got.Profiles[1].Protected || len(got.Backups) != 1 || got.Backups[0].ID != "backup-copy" {
		t.Fatalf("profile summary missing expected fields: %v", err)
	}
}

func TestOperatorProfileMutationUsesReviewedScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		form   operatorAction
		reply  string
		expect string
	}{
		{"backup", []string{"backup", "pack-test"}, operatorAction{Action: "backup", ID: "pack-test"},
			`{"ok":true,"backup_id":"backup-result"}`, `"backup_id":"backup-result"`},
		{"remove", []string{"remove", "pack-test", "--confirm"}, operatorAction{Action: "remove", ID: "pack-test", Confirm: true},
			`{"ok":true,"backup_id":"backup-result"}`, `"backup_id":"backup-result"`},
		{"restore", []string{"restore", "backup-result", "--name", "Restored"}, operatorAction{Action: "restore_backup", ID: "backup-result", Name: "Restored"},
			`{"ok":true,"restored_profile_id":"pack-restored"}`, `"restored_profile_id":"pack-restored"`},
		{"discard backup", []string{"discard-backup", "backup-result", "--confirm"}, operatorAction{Action: "discard_backup", ID: "backup-result", Confirm: true},
			`{"ok":true}`, `"action":"discard_backup"`},
		{"activate", []string{"activate", "pack-test"}, operatorAction{Action: "activate", ID: "pack-test"},
			`{"ok":true,"active":{"id":"pack-test"},"plan":{"ready":false,"warnings":["comment"]}}`, `"ready":false,"warning_count":1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch calls.Add(1) {
				case 1:
					operatorTestHello(w)
				case 2, 4:
					if r.URL.Path != "/api/state" || r.Method != http.MethodGet {
						t.Error("installation scope was not checked before mutation")
					}
					fmt.Fprintf(w, `{"root":%q,"manager":"r2modman"}`, operatorTestRoot)
				case 3:
					if r.URL.Path != "/api/modpack-profiles" || r.Method != http.MethodGet {
						t.Error("library revision was not loaded")
					}
					fmt.Fprintf(w, `{"ok":true,"revision":%q}`, operatorTestRevision)
				case 5:
					if r.URL.Path != "/api/modpack-profiles" || r.Method != http.MethodPost ||
						r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("X-CSRF-Token") != operatorTestToken {
						t.Error("operator mutation used an unexpected request")
					}
					var request struct {
						operatorAction
						Root     string `json:"root"`
						Revision string `json:"revision"`
					}
					if err := json.NewDecoder(r.Body).Decode(&request); err != nil ||
						!reflect.DeepEqual(request.operatorAction, tc.form) ||
						request.Root != operatorTestRoot || request.Revision != operatorTestRevision {
						t.Error("operator mutation did not use the selected scope and revision")
					}
					fmt.Fprint(w, tc.reply)
				default:
					t.Error("unexpected extra request")
				}
			}))
			defer server.Close()
			out, err := operatorTestRun(t, server, append([]string{"profiles"}, tc.args...)...)
			if err != nil || calls.Load() != 5 || !strings.Contains(out, tc.expect) {
				t.Fatalf("profile action result failed: %v", err)
			}
		})
	}
}

func TestOperatorRejectsScopeDrift(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch calls.Add(1) {
		case 1:
			operatorTestHello(w)
		case 2:
			fmt.Fprintf(w, `{"root":%q,"manager":"r2modman"}`, operatorTestRoot)
		case 3:
			fmt.Fprintf(w, `{"ok":true,"revision":%q}`, operatorTestRevision)
		case 4:
			fmt.Fprintf(w, `{"root":%q,"manager":"r2modman"}`, operatorTestRoot+"-changed")
		default:
			t.Error("operator attempted a mutation after scope drift")
		}
	}))
	defer server.Close()
	out, err := operatorTestRun(t, server, "profiles", "remove", "pack-test", "--confirm")
	if err == nil || !strings.Contains(err.Error(), "installation changed") || out != "" || calls.Load() != 4 {
		t.Fatal("operator did not stop after detecting scope drift")
	}
}

func TestOperatorBlocksActivationDuringGameplayOrLaunch(t *testing.T) {
	for _, tc := range []struct {
		name, state, expect string
	}{
		{"game open", `"game_open":true`, "close Planet Crafter"},
		{"guest session", `"guest_session":{"phase":"awaitingExit"}`, "pending multiplayer session"},
		{"guest retry", `"guest_session":{"phase":"failed","retryPending":true}`, "pending multiplayer session"},
		{"host launch", `"host_launch":{"phase":"checking"}`, "pending multiplayer session"},
		{"steam launch", `"steam_launch_hint":{"pending_launch":true}`, "pending multiplayer session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method != http.MethodGet {
					t.Error("operator attempted a mutation while the game or launch was active")
				}
				switch calls.Add(1) {
				case 1:
					operatorTestHello(w)
				case 2, 4:
					fmt.Fprintf(w, `{"root":%q,"manager":"r2modman",%s}`, operatorTestRoot, tc.state)
				case 3:
					fmt.Fprintf(w, `{"ok":true,"revision":%q}`, operatorTestRevision)
				default:
					t.Error("unexpected request")
				}
			}))
			defer server.Close()
			out, err := operatorTestRun(t, server, "profiles", "activate", "pack-test")
			if err == nil || !strings.Contains(err.Error(), tc.expect) || out != "" || calls.Load() != 4 {
				t.Fatal("operator did not hold activation during an active game or launch")
			}
		})
	}
}

func TestOperatorDoesNotFollowRedirectsOrPrintErrors(t *testing.T) {
	for _, status := range []int{http.StatusTemporaryRedirect, http.StatusConflict, http.StatusBadRequest} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch calls.Add(1) {
				case 1:
					operatorTestHello(w)
				case 2:
					w.Header().Set("Location", "/unexpected")
					w.WriteHeader(status)
					fmt.Fprintf(w, `{"error":%q}`, operatorTestValue)
				default:
					t.Error("operator followed a redirect or retried a rejected request")
				}
			}))
			defer server.Close()
			out, err := operatorTestRun(t, server, "profiles", "list")
			if err == nil || strings.Contains(err.Error(), operatorTestValue) || out != "" || calls.Load() != 2 {
				t.Fatal("operator did not handle the rejection safely")
			}
		})
	}
}

func TestOperatorProjectsStatusAndSession(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/desktop-info":
			operatorTestHello(w)
		case "/api/setup":
			fmt.Fprintf(w, `{"root":%q,"manager":"vortex","bepinex":true,"modconfmenu":true,"installed_matches":true}`, operatorTestRoot)
		case "/api/state":
			fmt.Fprintf(w, `{"root":%q,"manager":"r2modman","game_open":true,"connected":true,"csrf":%q}`,
				operatorTestRoot, operatorTestToken)
		case "/api/guest-session":
			fmt.Fprintf(w, `{"role":"guest","phase":"running","steamInvite":true,"admission":"connected","code":%q}`, operatorTestValue)
		default:
			t.Error("unexpected operator endpoint")
		}
	}))
	defer server.Close()
	for _, tc := range []struct {
		args   []string
		expect string
	}{
		{[]string{"status"}, `"game_open":true`},
		{[]string{"setup", "status"}, `"installed_matches":true`},
		{[]string{"session", "status"}, `"admission":"connected"`},
	} {
		out, err := operatorTestRun(t, server, tc.args...)
		if err != nil || !strings.Contains(out, tc.expect) || strings.Contains(out, operatorTestRoot) ||
			strings.Contains(out, operatorTestToken) || strings.Contains(out, operatorTestValue) {
			t.Fatalf("profile status did not return the expected projection: %v", err)
		}
	}
}

func TestOperatorRejectsInvalidArguments(t *testing.T) {
	for _, args := range [][]string{
		{"profiles", "remove", "pack-test"},
		{"profiles", "discard-backup", "backup-test"},
		{"profiles", "backup", "../../profile"},
		{"profiles", "restore", "backup-test", "--name", "line\nbreak"},
		{"-listen", "localhost:48120", "status"},
		{"-listen", "127.0.0.2:48120", "status"},
		{"-listen", "127.0.0.1:0", "status"},
		{"request", "/api/desktop-info"},
	} {
		if err := runOperator(t.Context(), args, &bytes.Buffer{}); err == nil ||
			strings.Contains(err.Error(), "could not reach") {
			t.Errorf("expected argument rejection before communicating with the monitor")
		}
	}
}
