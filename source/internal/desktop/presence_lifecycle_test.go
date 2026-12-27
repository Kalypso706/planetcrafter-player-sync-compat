package desktop

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/presence"
)

func TestDesktopPresenceSwitchCancelsPreviousBinding(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	now := time.Now()
	host := "76561197960265729"
	guest := "76561197960265730"
	app.mu.Lock()
	defer app.mu.Unlock()
	client := unavailablePresenceTransport{}
	app.observePresenceLocked(t.Context(), client, host, nil, now)
	first := app.presence
	if first == nil || first.id != host {
		t.Fatal("first account was not observed")
	}
	app.observePresenceLocked(t.Context(), client, guest, nil, now.Add(time.Second))
	second := app.presence
	if second == nil || second.id != guest || first.ctx.Err() == nil || app.presenceCurrentLocked(first, now) {
		t.Fatal("account switch retained the previous binding")
	}
	app.observePresenceLocked(t.Context(), client, "", nil, now.Add(2*time.Second))
	if second.ctx.Err() == nil || app.presence != nil || app.presenceViewLocked(now).Phase != "waitingSteam" {
		t.Fatal("Steam sign out did not remove the second binding")
	}
}

type unavailablePresenceTransport struct{}

func (unavailablePresenceTransport) Pulse(context.Context, string, string, []string) (presence.PulseResponse, error) {
	return presence.PulseResponse{}, presence.ErrUnavailable
}

func (unavailablePresenceTransport) Logout(context.Context, string) error { return nil }

func TestDesktopPresenceViewOmitsLeaseAndUnlistedPeers(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	now := time.Now()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	app.presence = &presenceBinding{
		ctx: ctx, cancel: cancel, id: "76561197960265729", lease: "fixture-lease",
		observed: now, lastPulse: now,
		friends: map[string]string{"76561197960265730": "Friend"},
		peers: []presencePeerView{
			{SteamID: "76561197960265730", State: "ready"},
			{SteamID: "76561197960265731", State: "idle"},
		},
	}
	view := app.presenceViewLocked(now)
	if view.Phase != "online" || len(view.Peers) != 1 || view.Peers[0].Name != "Friend" {
		t.Fatal("online friend view did not match the local roster")
	}
	body, err := json.Marshal(view)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"fixture-lease", "76561197960265731"} {
		if strings.Contains(string(body), private) {
			t.Fatal("presence view exposed the lease or a removed friend")
		}
	}
	stale := now.Add(presenceAccountMaxAge)
	if view := app.presenceViewLocked(stale); view.Phase != "waitingSteam" || len(view.Peers) != 0 {
		t.Fatal("stale account evidence must suppress peer data")
	}
}
