package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/presence"
	"planetcrafter-player-sync/internal/service"
)

// The desktop's other local processes can issue their own requests to a new
// loopback port. Admit only the connections acquired by these three clients.
// GotConn runs before sending each request, including on a reused connection.
type pairedPresenceClient struct {
	client *presence.Client
	peers  *sync.Map
}

func (c pairedPresenceClient) tracked(ctx context.Context) context.Context {
	return trackLoopbackClient(ctx, c.peers)
}

func trackLoopbackClient(ctx context.Context, peers *sync.Map) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(conn httptrace.GotConnInfo) {
		peers.Store(conn.Conn.LocalAddr().String(), true)
	}})
}

func (c pairedPresenceClient) Pulse(ctx context.Context, lease, state string, tags []string) (presence.PulseResponse, error) {
	return c.client.Pulse(c.tracked(ctx), lease, state, tags)
}

func (c pairedPresenceClient) Logout(ctx context.Context, lease string) error {
	return c.client.Logout(c.tracked(ctx), lease)
}

// The fixture supplies local Steam signals and friend lists. Desktop polling,
// remote matching, account retirement, and the local HTTP view are real.
func TestPresencePairedDesktopsMatchOnlyReciprocalLocalFriends(t *testing.T) {
	const (
		otherID    = "76561198000000003"
		switchedID = "76561198000000004"
		guestName  = "Local Guest"
		hostName   = "Local Host"
		otherName  = "One-sided Friend"
	)
	host := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	guest := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	other := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	delta := service.NewPresenceHandler(http.NotFoundHandler(), false)
	var leaked, unexpectedPost, unexpectedRead, unexpectedMethod atomic.Int32
	var logouts, unrelated atomic.Int32
	var peers sync.Map
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := peers.Load(r.RemoteAddr); !ok {
			unrelated.Add(1)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		switch {
		case r.Method == http.MethodPost && (r.URL.Path == presence.Path+"/pulse" || r.URL.Path == presence.Path+"/logout"):
		case r.Method == http.MethodPost:
			unexpectedPost.Add(1)
		case r.Method == http.MethodGet || r.Method == http.MethodHead:
			unexpectedRead.Add(1)
		default:
			unexpectedMethod.Add(1)
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 42<<10))
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		for _, value := range []string{steamTestHost, steamTestGuest, otherID, switchedID, guestName, hostName, otherName} {
			if bytes.Contains(raw, []byte(value)) || strings.Contains(r.URL.String(), value) {
				leaked.Add(1)
			}
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		delta.ServeHTTP(w, r)
		if r.URL.Path == presence.Path+"/logout" {
			logouts.Add(1)
		}
	}))
	defer server.Close()
	foreign, err := server.Client().Get(server.URL + presence.Path + "/pulse")
	if err != nil {
		t.Fatal("could not check presence fixture isolation")
	}
	foreign.Body.Close()
	if foreign.StatusCode != http.StatusForbidden || unrelated.Load() == 0 {
		t.Fatal("presence fixture accepted a request from outside its clients")
	}

	hostRoster := map[string]string{steamTestGuest: guestName, otherID: otherName}
	guestRoster := map[string]string{steamTestHost: hostName}
	host.presenceDetect = func(context.Context) (string, error) { return steamTestHost, nil }
	host.presenceFriends = func(context.Context, string) map[string]string { return maps.Clone(hostRoster) }
	var switched atomic.Bool
	guest.presenceDetect = func(context.Context) (string, error) {
		if switched.Load() {
			return switchedID, nil
		}
		return steamTestGuest, nil
	}
	guest.presenceFriends = func(_ context.Context, id string) map[string]string {
		if id != steamTestGuest {
			return nil
		}
		return maps.Clone(guestRoster)
	}
	other.presenceDetect = func(context.Context) (string, error) { return otherID, nil }
	other.presenceFriends = func(context.Context, string) map[string]string {
		return map[string]string{steamTestGuest: guestName}
	}

	ctx, cancel := context.WithCancel(t.Context())
	var watchers sync.WaitGroup
	defer func() {
		cancel()
		watchers.Wait()
	}()
	handlers := make(map[*App]http.Handler)
	for _, app := range []*App{host, guest, other} {
		app.sessionParent = ctx
		app.presenceClient = pairedPresenceClient{client: presence.NewClient(server.URL), peers: &peers}
		handlers[app] = app.handler(packExchangeHTTP{})
		watchers.Go(func() { app.watchPresence(ctx) })
	}

	read := func(a *App) presenceView {
		t.Helper()
		w := httptest.NewRecorder()
		r := httptest.NewRequest(http.MethodGet, "http://"+a.address+"/api/presence", nil)
		handlers[a].ServeHTTP(w, r)
		var view presenceView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
			t.Fatalf("could not read local presence (HTTP %d)", w.Code)
		}
		for _, field := range []string{`"tag"`, `"lease"`, `"token"`, `"invites"`, `"browserUrl"`} {
			if bytes.Contains(w.Body.Bytes(), []byte(field)) {
				t.Fatal("local presence exposed an internal relay value or a session action")
			}
		}
		return view
	}
	wait := func(description string, condition func() bool) {
		t.Helper()
		deadline := time.Now().Add(18 * time.Second)
		for time.Now().Before(deadline) {
			if condition() {
				return
			}
			time.Sleep(35 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s (host %s, guest %s, other %s)", description,
			read(host).Phase, read(guest).Phase, read(other).Phase)
	}
	pulse := func(a *App, id string, roster map[string]string) {
		t.Helper()
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.presence == nil {
			t.Fatal("local Steam account is missing")
		}
		a.presence.nextPulse = time.Time{}
		a.observePresenceLocked(ctx, a.presenceClient, id, maps.Clone(roster), time.Now())
	}

	wait("all three desktop leases", func() bool {
		return read(host).Phase == "online" && read(guest).Phase == "online" && read(other).Phase == "online"
	})
	pulse(host, steamTestHost, hostRoster)
	pulse(guest, steamTestGuest, guestRoster)
	wait("reciprocal friends with local names", func() bool {
		hv, gv := read(host), read(guest)
		return len(hv.Peers) == 1 && hv.Peers[0].SteamID == steamTestGuest && hv.Peers[0].Name == guestName &&
			len(gv.Peers) == 1 && gv.Peers[0].SteamID == steamTestHost && gv.Peers[0].Name == hostName
	})
	if len(read(other).Peers) != 0 {
		t.Fatal("one-sided Steam roster exposed another desktop")
	}

	r := httptest.NewRequest(http.MethodPost, "http://"+host.address+"/api/presence", strings.NewReader(`{"action":"invite"}`))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+host.address)
	r.Header.Set("X-CSRF-Token", host.csrf)
	w := httptest.NewRecorder()
	handlers[host].ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("local presence accepted a session action (HTTP %d)", w.Code)
	}

	switched.Store(true)
	wait("old guest lease released", func() bool {
		return read(guest).SteamID != steamTestGuest && logouts.Load() > 0
	})
	pulse(host, steamTestHost, hostRoster)
	wait("guest removed after switching Steam account", func() bool {
		return len(read(host).Peers) == 0 && len(read(guest).Peers) == 0
	})
	if n := leaked.Load(); n != 0 {
		t.Errorf("presence relay saw %d local identity or name matches", n)
	}
	if post, read, other := unexpectedPost.Load(), unexpectedRead.Load(), unexpectedMethod.Load(); post+read+other != 0 {
		t.Errorf("unexpected relay requests (other POST %d, GET or HEAD %d, other method %d)", post, read, other)
	}
	t.Logf("unrelated loopback requests rejected, including the isolation check: %d", unrelated.Load())
}
