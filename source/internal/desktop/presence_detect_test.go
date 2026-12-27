package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSteamConnectedAccountTransitions(t *testing.T) {
	now := time.Date(2026, 12, 24, 7, 11, 0, 0, time.UTC)
	start := now.Add(-time.Minute)
	line := func(at time.Time, event string) string {
		return "[" + at.Format("2006-01-02 15:04:05") + "] " + event + "\r\n"
	}
	const firstLogin = "[Logged On, 4, 7] [U:1:100] RecvMsgClientLogOnResponse() : processing complete"
	const secondLogin = "[Logged On, 4, 11] [U:1:200] RecvMsgClientLogOnResponse() : processing complete"
	first := line(start, firstLogin)
	later := start.Add(20 * time.Second)
	tests := []struct {
		name, log, want string
	}{
		{"connected", first, steamID64ForAccount(100)},
		{"old process", line(start.Add(-time.Second), firstLogin), ""},
		{"still connecting", line(later, "[Connecting, 4, 7] [U:1:100] Connect() starting connection"), ""},
		{"disconnect", first + line(later, "[Logged On, 4, 7] [U:1:100] RecvMsgClientLoggedOff('Service Unavailable')"), ""},
		{"logoff", first + line(later, "[Logged On, 4, 7] [U:1:100] LogOff()"), ""},
		{"reconnect", first + line(later, "[Connecting, 4, 9] [U:1:100] Connect() starting connection"), ""},
		{"account switch", first + line(later, "[Logging Off, 4, 7] [U:1:100] AsyncDisconnect") + line(later, secondLogin), steamID64ForAccount(200)},
		{"conflicting identity", first + line(later, secondLogin), ""},
		{"unrecognized state", first + line(later, "[Logging in Offline Mode, 4, 7] [U:1:100] Unknown transition"), ""},
		{"wrong universe", line(start, strings.Replace(firstLogin, "U:1:", "U:2:", 1)), ""},
		{"overflow", line(start, strings.Replace(firstLogin, "U:1:100", "U:1:9999999999", 1)), ""},
		{"future", first + line(now.Add(time.Minute), secondLogin), ""},
		{"clock moves backwards", first + line(later, secondLogin) + first, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseSteamConnectedAccount([]byte(tc.log), start, now); got != tc.want {
				t.Fatal("unexpected Steam connection result")
			}
		})
	}

	stale := now.Add(-steamConnectionLogAge - time.Second)
	if parseSteamConnectedAccount([]byte(line(stale, firstLogin)), stale, now) != "" {
		t.Fatal("stale connection evidence was accepted")
	}
}

func TestReadSteamConnectedAccountCorroboratesActiveUser(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "logs"), 0o700); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	raw := "[" + now.Format("2006-01-02 15:04:05") + "] [Logged On, 4, 7] [U:1:100] RecvMsgClientLogOnResponse() : processing complete\n"
	if err := os.WriteFile(filepath.Join(root, steamConnectionLogPath), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	process := steamPresenceProcess{root: root, started: now.Add(-time.Minute), account: 100}
	if readSteamConnectedAccount(process, now) != steamID64ForAccount(100) {
		t.Fatal("matching active account was not detected")
	}
	process.account = 200
	if readSteamConnectedAccount(process, now) != "" {
		t.Fatal("conflicting active account was accepted")
	}
}

func TestDetectSteamAccountHonorsCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	id, err := detectSteamAccount(ctx)
	if id != "" || !errors.Is(err, context.Canceled) {
		t.Fatal("canceled detection returned unexpected result")
	}
}

func TestDetectSteamAccountLive(t *testing.T) {
	if os.Getenv("PLAYER_SYNC_TEST_STEAM_ACCOUNT") != "1" {
		t.Skip("requires a locally signed-in Steam client")
	}
	id, err := detectSteamAccount(t.Context())
	if id == "" || err != nil {
		t.Fatal("no connected Steam account detected")
	}
	t.Log("connected Steam account detected")
}
