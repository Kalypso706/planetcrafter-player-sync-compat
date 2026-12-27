package main

import (
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/desktop"
	"planetcrafter-player-sync/internal/desktopupdate"
)

func TestShellControlAcceptsOnlyAuthenticatedFrames(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	const ready = "PLAYER_SYNC_WINDOW_READY\n"
	token := strings.Repeat("a", 64)
	wrong, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer wrong.Close()
	if _, err := io.WriteString(wrong, strings.Repeat("b", 64)+"\n"+ready); err != nil {
		t.Fatal(err)
	}
	right, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer right.Close()
	if _, err := io.WriteString(right, token+"\n"+ready); err != nil {
		t.Fatal(err)
	}
	conn, err := acceptShellConnection(listener, token, time.Now().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if conn.RemoteAddr().String() != right.LocalAddr().String() {
		t.Fatal("desktop launcher accepted a connection with an incorrect credential")
	}
	_ = conn.SetReadDeadline(time.Now().Add(time.Second))
	line, err := conn.input.ReadString('\n')
	if err != nil || line != ready {
		t.Fatalf("did not preserve the buffered readiness frame: %q, %v", line, err)
	}
}

func TestShellOutputRecognizesBoundedCompleteSignals(t *testing.T) {
	output := &shellOutput{ready: make(chan struct{})}
	for _, chunk := range []string{
		"ordinary output\nPLAYER_SYNC_WINDOW_",
		"READY\r\nPLAYER_SYNC_WINDOW_READY\n",
		strings.Repeat("x", 4096) + "PLAYER_SYNC_UPDATE_RESTART 9.9.9\n",
		"PLAYER_SYNC_UPDATE_RESTART 1.1.",
	} {
		if n, err := io.WriteString(output, chunk); n != len(chunk) || err != nil {
			t.Fatalf("write = %d, %v", n, err)
		}
	}
	select {
	case <-output.ready:
	default:
		t.Fatal("complete readiness signal was not recognized")
	}
	if output.restart != "" {
		t.Fatalf("accepted incomplete or overlong line: %s", output.restart)
	}
	_, _ = io.WriteString(output, "2\nPLAYER_SYNC_UPDATE_RESTART ../../untrusted\n")
	if output.restart != "1.1.2" {
		t.Fatalf("wrong update target: %s", output.restart)
	}
	_, _ = io.WriteString(output, "PLAYER_SYNC_UPDATE_RESTART 1.1.3\nPLAYER_SYNC_UPDATE_RESTART 1.1.2\n")
	if output.restart != "invalid" {
		t.Fatalf("contradictory handoff did not remain rejected: %s", output.restart)
	}
}

func TestLauncherOnlyAcceptsRequestedPublicSessionRelease(t *testing.T) {
	for _, tc := range []struct {
		channel string
		version string
		match   bool
	}{
		{desktopupdate.SessionChannel, "1.1.5", true},
		{desktopupdate.SessionChannel, "1.1.4", false},
		{"private-session", "1.1.5", false},
		{"stable", "1.1.5", false},
	} {
		feed := desktopupdate.Feed{Channel: tc.channel, Version: tc.version}
		if match := sessionReleaseMatches(feed, "1.1.5"); match != tc.match {
			t.Errorf("channel %q version %q: accepted=%t", tc.channel, tc.version, match)
		}
	}
}

func TestCommitRestartRequiresOwnedMonitorAndMatchingDecision(t *testing.T) {
	const target = "1.1.5"
	token := strings.Repeat("a", 64)
	for _, tc := range []struct {
		name       string
		monitorPID int
		decision   string
		status     int
		posted     int32
		allowed    bool
	}{
		{"matching owner and update", 90, target, 200, 1, true},
		{"other monitor", 91, target, 200, 0, false},
		{"game or session became active", 90, target, 409, 1, false},
		{"other version", 90, "1.1.6", 200, 1, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var posted atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/api/desktop-info" && r.Method == http.MethodGet {
					_ = json.NewEncoder(w).Encode(map[string]any{
						"product": desktopupdate.Product, "version": desktop.DesktopVersion,
						"edition": desktop.DesktopEdition, "protocol": desktop.DesktopProtocol,
						"pid": tc.monitorPID, "csrf": token, "fullAuto": true,
					})
					return
				}
				var body struct {
					Action  string
					Version string
				}
				if r.URL.Path != "/api/desktop-update" || r.Method != http.MethodPost ||
					r.Header.Get("Origin") != "http://"+r.Host || r.Header.Get("X-CSRF-Token") != token ||
					json.NewDecoder(r.Body).Decode(&body) != nil ||
					body.Action != "commit-restart" || body.Version != target {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				posted.Add(1)
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "restart": true, "version": tc.decision})
			}))
			defer server.Close()
			if ok := commitMonitorRestart(server.Client(), server.URL, 90, desktop.DesktopVersion, target); ok != tc.allowed || posted.Load() != tc.posted {
				t.Fatalf("restart commit = %t, posted = %d", ok, posted.Load())
			}
		})
	}
}

func TestTrialRequiresLiveShellAtReadiness(t *testing.T) {
	for _, tc := range []struct {
		name  string
		ready bool
		exit  bool
		want  error
	}{
		{"ready", true, false, nil},
		{"exited", false, true, errTrialExit},
		{"exit and ready", true, true, errTrialExit},
		{"timed out", false, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ready := make(chan struct{})
			finished := make(chan error, 1)
			if tc.ready {
				close(ready)
			}
			if tc.exit {
				finished <- nil
			}
			var committed bool
			err := waitForTrial(ready, finished, 5*time.Millisecond, func() error {
				committed = true
				return nil
			})
			if tc.ready && !tc.exit {
				if err != nil || !committed {
					t.Fatalf("trial did not commit: %v", err)
				}
			} else if err == nil || committed || tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("unexpected trial result committed=%t error=%v", committed, err)
			}
		})
	}
}
