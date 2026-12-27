package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

type desktopLabEvent struct {
	Scenario string `json:"scenario"`
	From     string `json:"from"`
	To       string `json:"to"`
	Event    string `json:"event"`
	Outcome  string `json:"outcome"`
	Bytes    int64  `json:"bytes"`
	Detail   string `json:"detail"`
}

type desktopLabPeer struct {
	role     string
	app      *App
	root     *os.Root
	server   *httptest.Server
	gameOpen atomic.Bool
	starts   atomic.Int32
}

func newDesktopLabPeer(t *testing.T, ctx context.Context, role string, exchange packExchangeHTTP) *desktopLabPeer {
	t.Helper()
	app, root := newGuestSessionFixture(t, role)
	peer := &desktopLabPeer{role: role, app: app, root: root}
	app.sessionParent = ctx
	app.checkGame = func(context.Context) (bool, error) { return peer.gameOpen.Load(), nil }
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		peer.starts.Add(1)
		peer.gameOpen.Store(true)
		return nil
	}
	peer.server = httptest.NewUnstartedServer(app.handler(exchange))
	app.address = peer.server.Listener.Addr().String()
	peer.server.Start()
	t.Cleanup(peer.server.Close)
	return peer
}

func (p *desktopLabPeer) request(t *testing.T, path string, form any, expected int, out any, alternate ...int) {
	t.Helper()
	method := http.MethodGet
	var data []byte
	if form != nil {
		method = http.MethodPost
		var err error
		data, err = json.Marshal(form)
		if err != nil {
			t.Fatal("could not encode the lab request")
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, p.server.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal("could not build the lab request")
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", p.server.URL)
		req.Header.Set("X-CSRF-Token", p.app.csrf)
	}
	resp, err := p.server.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s request failed", p.role, path)
	}
	defer resp.Body.Close()
	if resp.StatusCode != expected && !slices.Contains(alternate, resp.StatusCode) {
		t.Fatalf("%s %s returned HTTP %d, want %d", p.role, path, resp.StatusCode, expected)
	}
	if out != nil && json.NewDecoder(resp.Body).Decode(out) != nil {
		t.Fatalf("%s %s returned an unreadable response", p.role, path)
	}
}

func (p *desktopLabPeer) status(t *testing.T) guestSessionView {
	t.Helper()
	var view guestSessionView
	p.request(t, "/api/guest-session", nil, http.StatusOK, &view)
	return view
}

func (p *desktopLabPeer) waitPhase(t *testing.T, want string) guestSessionView {
	t.Helper()
	for deadline := time.Now().Add(22 * time.Second); time.Now().Before(deadline); {
		view := p.status(t)
		if view.Phase == want {
			return view
		}
		if view.Phase == "failed" || view.Phase == "ended" {
			t.Fatalf("%s session entered %s while waiting for %s", p.role, view.Phase, want)
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s session timed out waiting for %s", p.role, want)
	return guestSessionView{}
}

func (p *desktopLabPeer) session(t *testing.T, form guestSessionForm, expected int) {
	t.Helper()
	p.request(t, "/api/guest-session", form, expected, nil)
}

func (p *desktopLabPeer) play(t *testing.T, generation, want string) {
	t.Helper()
	var out modpackLaunchView
	form := modpackLaunchForm{Root: p.root.Name(), Generation: generation, Play: true, Guest: p.role == "guest"}
	p.request(t, "/api/launch", form, http.StatusOK, &out)
	if out.Status != want {
		t.Fatalf("%s Play returned %s, want %s", p.role, out.Status, want)
	}
}

func (p *desktopLabPeer) waitClean(t *testing.T, ctx context.Context) {
	t.Helper()
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		p.app.reconcileGuestSession(ctx)
		p.app.mu.Lock()
		s := p.app.guestSession
		cleaned := s.workerDone && s.stage.Root == "" && p.app.runtimeRoot == ""
		p.app.mu.Unlock()
		if cleaned {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("%s session did not clean up after ending", p.role)
}

func verifyDesktopLabStage(t *testing.T, host, guest *desktopLabPeer) string {
	t.Helper()
	guest.app.mu.Lock()
	stage := guest.app.guestSession.stage
	guest.app.mu.Unlock()
	if stage.Root == "" || stage.Root == guest.root.Name() || stage.Root == host.root.Name() {
		t.Fatal("guest synchronization did not use a private deployment")
	}
	staged, err := os.OpenRoot(stage.Root)
	if err != nil {
		t.Fatal("could not open the isolated guest runtime")
	}
	defer staged.Close()
	for destination, source := range map[string]string{
		sessionHostDir + "Example.dll":     "plugins/Example.dll",
		sessionHostDir + bridgeDLL:         "plugins/" + bridgeDLL,
		sessionMenuDir + "ModConfMenu.dll": "plugins/ModConfMenu/ModConfMenu.dll",
	} {
		want, err := host.root.ReadFile(source)
		if err != nil {
			t.Fatal("could not read an expected host fixture")
		}
		got, err := staged.ReadFile(destination)
		if err != nil || !bytes.Equal(got, want) {
			t.Fatal("an approved guest file differs from the host deployment")
		}
	}
	mods, warnings, err := inventoryPackItems(stage.Root)
	if err != nil || len(warnings) != 0 || len(mods) != 3 {
		t.Fatal("the guest runtime contains an unexpected plugin inventory")
	}
	return stage.Root
}

// TestPlayerSyncLab uses the desktop's real HTTP endpoints, relay and data
// channel. Only game detection, prelaunch inspection and Steam are simulated.
func TestPlayerSyncLab(t *testing.T) {
	if os.Getenv("PLAYER_SYNC_SESSION_BRIDGE") == "" {
		t.Skip("requires PLAYER_SYNC_SESSION_BRIDGE with a released Player Sync mod ZIP")
	}
	emit := func(from, to, event, outcome string, size int64, detail string) {
		data, err := json.Marshal(desktopLabEvent{
			Scenario: "desktop", From: from, To: to, Event: event,
			Outcome: outcome, Bytes: size, Detail: detail,
		})
		if err != nil {
			t.Fatal("could not record the lab event")
		}
		t.Logf("LAB %s", data)
	}
	lastStep := "prepare"
	t.Cleanup(func() {
		if t.Failed() {
			emit("guest", "host", "failure", "error", 0, "Desktop scenario stopped at "+lastStep+".")
		}
	})
	relay, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal("could not initialize the loopback relay")
	}
	server := httptest.NewTLSServer(relay.PublicHandler())
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(t.Context(), 80*time.Second)
	defer cancel()
	exchange := packExchangeHTTP{base: server.URL, client: server.Client()}
	host := newDesktopLabPeer(t, ctx, "host", exchange)
	guest := newDesktopLabPeer(t, ctx, "guest", exchange)
	_, hostRevision, err := loadPackLibrary(host.app.dir)
	if err != nil {
		t.Fatal("could not read the host fixture profile")
	}
	startPair := func() guestSessionView {
		t.Helper()
		host.session(t, guestSessionForm{Action: "create"}, http.StatusOK)
		offer := host.waitPhase(t, "waiting")
		if offer.Code == "" || host.app.snapshot().GuestSession.Code != "" {
			t.Fatal("the offer was unavailable or its code leaked into the status snapshot")
		}
		emit("host", "relay", "offer", "ok", 0, "Host registered an offer with the loopback relay.")
		guest.session(t, guestSessionForm{Action: "join", Code: offer.Code}, http.StatusOK)
		review := guest.waitPhase(t, "reviewing")
		if len(review.Required) != 3 || host.status(t).Phase == "ready" {
			t.Fatal("the guest did not get the expected offer before readiness")
		}
		emit("host", "guest", "manifest", "ok", 0, "Guest reviewed three required host files.")
		return review
	}
	approve := func(review guestSessionView) guestSessionView {
		t.Helper()
		guest.session(t, guestSessionForm{Action: "approve", Generation: review.Generation}, http.StatusOK)
		emit("guest", "host", "approve", "ok", 0, "Guest approved the offered manifest.")
		ready := guest.waitPhase(t, "ready")
		hostReady := host.waitPhase(t, "ready")
		if ready.ReadyUntil <= time.Now().Unix() || ready.ReadyUntil != hostReady.ReadyUntil {
			t.Fatal("the peer readiness deadlines did not match")
		}
		return ready
	}
	end := func(guestView guestSessionView, runtime string) {
		t.Helper()
		guest.session(t, guestSessionForm{Action: "end", Generation: guestView.Generation}, http.StatusOK)
		// End both local monitors explicitly so this check does not depend on
		// the host's asynchronous transport shutdown arriving at a specific tick.
		if s := host.status(t); s.Phase == "ready" {
			host.request(t, "/api/guest-session", guestSessionForm{Action: "end", Generation: s.Generation},
				http.StatusOK, nil, http.StatusConflict)
		}
		guest.waitClean(t, ctx)
		host.waitClean(t, ctx)
		if _, err := os.Stat(runtime); !os.IsNotExist(err) {
			t.Fatal("the session runtime still exists after cleanup")
		}
		emit("guest", "guest", "cleanup", "ok", 0, "Guest removed the private runtime after the session ended.")
	}

	lastStep = "initial offer"
	review := startPair()
	if review.CacheHits != 0 {
		t.Fatal("the first session should start with an empty cache")
	}
	lastStep = "consent"
	guest.session(t, guestSessionForm{Action: "approve", Generation: "outdated"}, http.StatusConflict)
	emit("guest", "guest", "stale-approval", "blocked", 0, "The desktop rejected a previous review generation.")
	guest.session(t, guestSessionForm{Action: "approve", Generation: review.Generation, UIIDs: []string{"extra"}}, http.StatusConflict)
	emit("guest", "guest", "extra-mod", "blocked", 0, "The desktop rejected an undeclared personal mod.")
	guest.play(t, review.Generation, "blocked")
	emit("guest", "guest", "play-before-readiness", "blocked", 0, "Play stayed blocked until the session received approval and readiness.")
	lastStep = "transfer and receipt"
	ready := approve(review)
	runtime := verifyDesktopLabStage(t, host, guest)
	var expectedBytes int64
	for _, file := range review.Required {
		expectedBytes += file.Size
	}
	if expectedBytes <= 0 || ready.DownloadBytes != expectedBytes || ready.CacheHits != 0 {
		t.Fatal("the transfer byte count did not match the approved host files")
	}
	emit("host", "guest", "verified-files", "ok", ready.DownloadBytes, "Guest runtime matched all three host files byte for byte.")
	emit("guest", "host", "receipt", "ok", 0, "Both desktops reached ready after the signed guest receipt.")
	lastStep = "simulated play and restart"
	peers := []*desktopLabPeer{host, guest}
	generations := make([]string, len(peers))
	for i, peer := range peers {
		generations[i] = peer.status(t).Generation
		peer.play(t, generations[i], "requested")
	}
	for _, peer := range peers {
		peer.app.mu.Lock()
		observed := time.Now()
		peer.app.observeGameLaunchLocked(true, nil, observed)
		peer.app.observeGameLaunchLocked(true, nil, observed.Add(gameLaunchConfirmWindow))
		peer.app.mu.Unlock()
		peer.app.reconcileGuestSession(ctx)
		peer.waitPhase(t, "running")
		if peer.starts.Load() != 1 {
			t.Fatalf("%s Play did not dispatch exactly one simulated launch", peer.role)
		}
		emit(peer.role, peer.role, "play", "ok", 0, "The desktop dispatched one simulated launch.")
	}
	var restarted guestSessionView
	for i, peer := range peers {
		peer.gameOpen.Store(false)
		peer.app.reconcileGuestSession(ctx)
		after := peer.waitPhase(t, "ready")
		if generations[i] == after.Generation {
			t.Fatalf("%s restart did not rotate the Play generation", peer.role)
		}
		if peer == guest {
			restarted = after
		}
		peer.play(t, generations[i], "blocked")
		emit(peer.role, peer.role, "stale-play", "blocked", 0, "Restart accepted the staged files and blocked the previous Play generation.")
	}
	end(restarted, runtime)

	lastStep = "cached transfer"
	review = startPair()
	if review.CacheHits != len(review.Required) || review.CacheBytes != expectedBytes {
		t.Fatal("the second session did not find every previously verified file in cache")
	}
	ready = approve(review)
	if ready.CacheHits != 3 || ready.DownloadBytes != 0 {
		t.Fatal("the second session downloaded files already available in cache")
	}
	runtime = verifyDesktopLabStage(t, host, guest)
	emit("guest", "guest", "cache-reuse", "ok", 0, "The next session reused all three verified files with zero bytes redownloaded.")
	end(ready, runtime)

	lastStep = "deployment isolation"
	if contents, err := guest.root.ReadFile("plugins/Example.dll"); err != nil || string(contents) != "guest deployment" {
		t.Fatal("the guest's personal deployment changed")
	}
	if contents, err := guest.root.ReadFile("plugins/Extra.dll"); err != nil || !bytes.Equal(contents, localArchiveTestDLL()) {
		t.Fatal("the guest's excluded mod changed on disk")
	}
	lib, _, err := loadPackLibrary(guest.app.dir)
	if err != nil || len(lib.Activations) != 0 || len(lib.Profiles) != 0 {
		t.Fatal("the guest profile library changed")
	}
	_, revision, err := loadPackLibrary(host.app.dir)
	if err != nil || revision != hostRevision {
		t.Fatal("the host profile library changed")
	}
	emit("host", "guest", "complete", "ok", 0, fmt.Sprintf("Verified isolation and cleanup across %d simulated launches.", host.starts.Load()+guest.starts.Load()))
}
