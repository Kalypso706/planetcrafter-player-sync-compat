package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

type friendDropFlowDesktop struct {
	app     *App
	handler http.Handler
	running atomic.Bool
}

// The account and game-process observations are fixtures. The two local
// desktops, HTTPS signaling, DTLS transfer, ZIP review and profile edit are real.
func TestFriendDropDesktopFlow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	relay, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(relay.PublicHandler())
	t.Cleanup(server.Close)
	exchange := packExchangeHTTP{base: server.URL, client: server.Client()}
	transport := friendDropTransport{exchange: exchange, localOnly: true}

	sender := newFriendDropFlowDesktop(t, ctx, exchange, steamTestHost, steamTestGuest)
	receiver := newFriendDropFlowDesktop(t, ctx, exchange, steamTestGuest, steamTestHost)
	payload := friendDropFlowArchive(t)
	archive, err := inspectManagerZIP(ctx, payload)
	if err != nil {
		t.Fatalf("the test mod must be a valid package: %v", err)
	}
	before := receiver.managerView(t)
	canInstall := bundledSetupAvailable()
	if canInstall {
		response := receiver.json(t, "/api/mod-manager", managerRequest{Action: "prepare", Revision: before.Revision}, true)
		before = readModManagerTestView(t, response)
		if !before.Prepared {
			t.Fatal("the recipient needs a prepared profile")
		}
	}
	scope := receiver.app.modManagerScope()
	oldProfile, oldPointer, err := receiver.app.readModManagerPointer(ctx, scope)
	if err != nil {
		t.Fatal(err)
	}
	senderBefore := sender.managerView(t)

	sender.setGameRunning(true)
	receiver.setGameRunning(true)
	if response := sender.dispatch(t, steamTestGuest, payload, true); response.Code != http.StatusConflict {
		t.Fatalf("advisory Steam presence authorized a transfer (HTTP %d)", response.Code)
	}
	prepareFriendDropVerifiedFlow(t, ctx, transport, sender.app, receiver.app)
	if response := sender.dispatch(t, steamTestGuest, payload, false); response.Code != http.StatusForbidden {
		t.Fatalf("the sender accepted a request without CSRF (HTTP %d)", response.Code)
	}
	if response := sender.dispatch(t, steamTestGuest, payload, true); response.Code != http.StatusAccepted {
		t.Fatalf("could not send the fixture mod (HTTP %d, %s)", response.Code, redact(response.Body.String()))
	}

	receiver.wait(t, "received")
	sender.wait(t, "sent")
	var received friendDropView
	reviewResponse := receiver.request(http.MethodGet, "/api/friend-drop", "", nil, false)
	if reviewResponse.Code != http.StatusOK || json.Unmarshal(reviewResponse.Body.Bytes(), &received) != nil {
		t.Fatalf("the local suggestions view did not expose the received mod (HTTP %d)", reviewResponse.Code)
	}
	if received.Review == nil || received.Review.Digest != archive.review.Digest ||
		received.Review.Name != archive.review.Name || received.Review.Version != archive.review.Version {
		t.Fatal("the inbox did not present the exact delivered package for review")
	}
	checkOriginalSelection := func() {
		t.Helper()
		_, current, err := receiver.app.readModManagerPointer(ctx, scope)
		if err != nil || current != oldPointer {
			t.Fatalf("receiving files changed the selected profile: %v", err)
		}
	}
	checkOriginalSelection()
	if sender.managerView(t).Revision != senderBefore.Revision {
		t.Fatal("sending changed the sender's profile")
	}

	t.Run("install after player review", func(t *testing.T) {
		if !canInstall {
			t.Skip("install requires the matching embedded Player Sync bridge")
		}
		request := map[string]string{
			"action": "install", "digest": received.Review.Digest, "revision": receiver.managerView(t).Revision,
		}
		if response := receiver.json(t, "/api/friend-drop", request, true); response.Code != http.StatusConflict {
			t.Fatalf("installation was allowed while the game was running (HTTP %d)", response.Code)
		}
		checkOriginalSelection()

		receiver.setGameRunning(false)
		receiver.app.mu.Lock()
		receiver.app.guestSession = nil
		receiver.app.clearSteamInvitePresenceLocked()
		receiver.app.mu.Unlock()
		request["revision"] = receiver.managerView(t).Revision
		if response := receiver.json(t, "/api/friend-drop", request, true); response.Code != http.StatusAccepted {
			t.Fatalf("explicit install was rejected (HTTP %d, %s)", response.Code, redact(response.Body.String()))
		}
		receiver.wait(t, "installed")
		record, pointer, err := receiver.app.readModManagerPointer(ctx, scope)
		if err != nil || pointer == oldPointer || record.Profile == oldProfile.Profile {
			t.Fatalf("approval did not publish a new profile revision: %v", err)
		}
		selected := 0
		for _, item := range record.Packages {
			if item.Key == archive.pkg.Key && item.Enabled {
				selected++
			}
		}
		if selected != 1 || len(record.Packages) != len(oldProfile.Packages)+1 {
			t.Fatal("the installed profile did not retain the original mods and select exactly one new mod")
		}
		profile, err := receiver.app.openModManagerProfile(ctx, record)
		if err != nil {
			t.Fatal(err)
		}
		for name, digest := range archive.pkg.Files {
			contents, err := os.ReadFile(filepath.Join(profile.Root, filepath.FromSlash(name)))
			if err != nil || syncDigest(contents) != digest {
				t.Fatalf("the installed file %q differs from its review: %v", name, err)
			}
		}
	})
}

func newFriendDropFlowDesktop(t *testing.T, ctx context.Context, exchange packExchangeHTTP, own, friend string) *friendDropFlowDesktop {
	t.Helper()
	source := temporaryRoot(t)
	writeSessionLoaderFixture(t, source)
	fileInF7Fixture(t, source, "plugins/ModConfMenu/ModConfMenu.dll",
		string(managerPluginFixture("modconfmenu", "ModConfMenu fixture", "1.0.0")))
	app := newPackExchangeTestApp(t, source.Name())
	desktop := &friendDropFlowDesktop{app: app}
	app.sessionParent = ctx
	app.sessionLocalOnly = true
	app.gameState = "closed"
	app.checkGame = func(context.Context) (bool, error) { return desktop.running.Load(), nil }
	now := time.Now()
	app.presence = &presenceBinding{
		ctx: ctx, cancel: func() {}, id: own, observed: now, lastPulse: now, lease: "test lease",
		friends: map[string]string{friend: "Fixture Friend"},
		peers:   []presencePeerView{{SteamID: friend, State: "idle"}},
	}
	desktop.handler = app.handler(exchange)
	ticker := time.NewTicker(time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer ticker.Stop()
		for {
			select {
			case now := <-ticker.C:
				// Advance the synthetic local observations without a Steam process.
				app.mu.Lock()
				app.presence.observed = now
				app.presence.lastPulse = now
				if !app.steamInvitePresence.polled.IsZero() {
					app.steamInvitePresence.polled = now
					app.bindings.Generated = now.Unix()
				}
				app.mu.Unlock()
			case <-ctx.Done():
				return
			}
		}
	}()
	// Cancel in the test before its cleanup closes the temporary directory.
	t.Cleanup(func() { <-done })
	return desktop
}

// Build the bound state produced by a completed authenticated Steam invite.
// The game and Steam identities stay synthetic while both desktops exercise
// their normal mod review and profile paths.
func friendDropFlowInvite(t *testing.T, ctx context.Context, host, guest *App) (*guestSession, *guestSession) {
	t.Helper()
	id := func() string {
		t.Helper()
		value, err := newFriendID()
		if err != nil {
			t.Fatal(err)
		}
		return value
	}
	now := time.Now()
	expires := now.Add(time.Minute)
	hostGame, guestGame, worldEpoch, admission, invitation := id(), id(), id(), id(), id()
	target := syncDigest([]byte("friend delivery test world"))
	manifest := syncDigest([]byte("friend delivery test manifest"))
	host.mu.Lock()
	defer host.mu.Unlock()
	guest.mu.Lock()
	defer guest.mu.Unlock()
	hostRoot, guestRoot := host.runtimeRootLocked(), guest.runtimeRootLocked()

	host.bindings = bindingView{Status: "ready", Session: hostGame, Generated: now.Unix()}
	host.steamInvitePresence = steamInvitePresence{
		root: hostRoot, session: hostGame, self: steamTestHost, polled: now, hasInventory: true,
		context: steamInviteContext{World: "hosting", Phase: "hosting", Epoch: worldEpoch, Target: target, Share: true, policyKnown: true},
	}
	parent := &guestSession{
		ctx: ctx, root: hostRoot, manager: selectedManager(host.config, hostRoot),
		view: guestSessionView{Role: "host", Phase: "running", ReadyUntil: expires.Unix(), SteamInvite: true},
		steam: &steamInviteState{
			self: steamTestHost, game: hostGame, heartbeat: now,
			host: &steamInviteHost{epoch: worldEpoch, target: target},
		},
	}
	child := &guestSession{
		ctx: ctx, root: hostRoot, manager: parent.manager,
		view: guestSessionView{Role: "host", Phase: "running", ReadyUntil: expires.Unix(), SteamInvite: true},
		steam: &steamInviteState{
			parent: parent, self: steamTestHost, game: hostGame, heartbeat: now,
			hostEpoch: worldEpoch, target: target, manifest: manifest, deadline: expires,
			native: steamInviteNative{ID: invitation, Peer: steamTestGuest}, lastProofUntil: expires.Unix(),
			hostAnswerClaimed: true,
		},
	}
	parent.steam.host.peers = []*guestSession{child}
	host.guestSession = parent

	guest.bindings = bindingView{Status: "ready", Session: guestGame, Generated: now.Unix()}
	guest.steamInvitePresence = steamInvitePresence{
		root: guestRoot, session: guestGame, self: steamTestGuest, polled: now, hasInventory: true,
		context: steamInviteContext{World: "other", Phase: "connected", Epoch: admission, Admitted: invitation, Share: true, policyKnown: true},
	}
	admitted := &guestSession{
		ctx: ctx, root: guestRoot, manager: selectedManager(guest.config, guestRoot), shareManifest: true,
		view: guestSessionView{Role: "guest", Phase: "running", Admission: "connected", ReadyUntil: expires.Unix(), SteamInvite: true},
		steam: &steamInviteState{
			self: steamTestGuest, game: guestGame, heartbeat: now,
			hostEpoch: worldEpoch, target: target, manifest: manifest, deadline: expires,
			native:   steamInviteNative{ID: invitation, Peer: steamTestHost},
			admitted: admission, resumed: true, grantGame: guestGame,
		},
	}
	guest.guestSession = admitted
	return child, admitted
}

func prepareFriendDropVerifiedFlow(t *testing.T, ctx context.Context, transport friendDropTransport, host, guest *App) {
	t.Helper()
	child, admitted := friendDropFlowInvite(t, ctx, host, guest)
	invite := sessionCodePrefix + newPackInvite()
	host.mu.Lock()
	hostLink := newFriendDropLink(host, child, transport, invite, child.steam.manifest)
	child.steam.drop = hostLink
	host.mu.Unlock()
	guest.mu.Lock()
	guestLink := newFriendDropLink(guest, admitted, transport, invite, admitted.steam.manifest)
	admitted.steam.drop = guestLink
	guest.mu.Unlock()
	if hostLink == nil || guestLink == nil {
		t.Fatal("could not construct the verified Steam delivery links")
	}
	if !hostLink.current(time.Now()) || !guestLink.current(time.Now()) {
		t.Fatal("the admitted Steam friends should qualify for sharing")
	}
	guest.mu.Lock()
	guest.steamInvitePresence.context.Share = false
	guest.mu.Unlock()
	if guestLink.current(time.Now()) {
		t.Fatal("a verified session still allowed delivery after sharing was turned off")
	}
	guest.mu.Lock()
	guest.steamInvitePresence.context.Share = true
	guest.mu.Unlock()
	startFriendDropFlowControl(t, ctx, hostLink, guestLink)
	probe, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	for _, link := range []*friendDropLink{hostLink, guestLink} {
		select {
		case <-link.ready:
		case <-probe.Done():
			t.Fatal("the peers could not establish support for mod delivery")
		}
	}
}

// Begin at the acknowledged invite stage. The control channel carries
// production session heartbeats and transfer notices over the loopback link.
func startFriendDropFlowControl(t *testing.T, ctx context.Context, hostLink, guestLink *friendDropLink) {
	t.Helper()
	hostPC, hostChannel, err := directPeer(true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = hostPC.Close() })
	guestPC, guestChannel, err := directPeer(true)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = guestPC.Close() })
	host, guest := bindDirect(hostChannel), bindDirect(guestChannel)
	offer, err := directSDP(ctx, hostPC, nil)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := directSDP(ctx, guestPC, &offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := hostPC.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}
	if err := host.wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := guest.wait(ctx); err != nil {
		t.Fatal(err)
	}
	control, stop := context.WithCancel(ctx)
	hostDone, guestDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(hostDone)
		_ = maintainSession(control, host, nil, nil, nil, nil, sessionMaintenanceHooks{delivery: hostLink})
	}()
	go func() {
		defer close(guestDone)
		_ = maintainSession(control, guest, nil, nil, nil, nil, sessionMaintenanceHooks{delivery: guestLink})
	}()
	t.Cleanup(func() {
		stop()
		<-hostDone
		<-guestDone
	})
}

func friendDropFlowArchive(t *testing.T) []byte {
	t.Helper()
	filename := os.Getenv("PLAYER_SYNC_DROP_TEST_ZIP")
	if filename == "" {
		return makeLocalArchiveTestZIP(t, localArchiveTestMember{
			name: "plugins/FriendDropSample.dll", mode: 0600,
			data: managerPluginFixture("com.test.frienddropsample", "Friend Drop Sample", "1.0.0"),
		})
	}
	file, err := os.Open(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxLocalZIPBytes+1))
	if err != nil || len(raw) > maxLocalZIPBytes {
		t.Fatalf("could not read the bounded mod fixture: %v", err)
	}
	return raw
}

func (d *friendDropFlowDesktop) setGameRunning(running bool) {
	d.running.Store(running)
	d.app.mu.Lock()
	defer d.app.mu.Unlock()
	d.app.gameOpen = running
	if running {
		d.app.gameState = "running"
	} else {
		d.app.gameState = "closed"
	}
}

func (d *friendDropFlowDesktop) request(method, route, mediaType string, body io.Reader, csrf bool) *httptest.ResponseRecorder {
	origin := "http://" + d.app.address
	request := httptest.NewRequest(method, origin+route, body)
	request.RemoteAddr = "127.0.0.1:48121"
	request.Header.Set("Origin", origin)
	request.Header.Set("Content-Type", mediaType)
	if csrf {
		request.Header.Set("X-CSRF-Token", d.app.csrf)
	}
	response := httptest.NewRecorder()
	d.handler.ServeHTTP(response, request)
	return response
}

func (d *friendDropFlowDesktop) json(t *testing.T, route string, value any, csrf bool) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return d.request(http.MethodPost, route, "application/json", bytes.NewReader(raw), csrf)
}

func (d *friendDropFlowDesktop) dispatch(t *testing.T, friend string, payload []byte, csrf bool) *httptest.ResponseRecorder {
	t.Helper()
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("peer", friend); err != nil {
		t.Fatal(err)
	}
	file, err := form.CreateFormFile("file", "reviewed.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(payload); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	return d.request(http.MethodPost, "/api/friend-drop/dispatch", form.FormDataContentType(), &body, csrf)
}

func (d *friendDropFlowDesktop) managerView(t *testing.T) managerView {
	t.Helper()
	return readModManagerTestView(t, d.request(http.MethodGet, "/api/mod-manager", "", nil, false))
}

func (d *friendDropFlowDesktop) wait(t *testing.T, phase string) friendDropView {
	t.Helper()
	var view friendDropView
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		d.app.mu.Lock()
		view = d.app.friendDropViewLocked(time.Now())
		d.app.mu.Unlock()
		if view.Phase == phase {
			return view
		}
		if view.Phase == "failed" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("waiting for %s ended in %s. %s", phase, view.Phase, redact(view.Message))
	return view
}
