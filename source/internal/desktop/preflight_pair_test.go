package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/preflight"
	"planetcrafter-player-sync/internal/service"
)

// Both desktops use real HTTP coordination, stage verification and Steam
// invitation workers. The fixture supplies observations normally made by
// the running game and replaces the call that would start Steam.
func TestPreflightPairedDesktopsJoinWithOneGuestLaunch(t *testing.T) {
	t.Run("saved profile", func(t *testing.T) { exercisePreflightPairedDesktops(t, false) })
	t.Run("live manager host", func(t *testing.T) { exercisePreflightPairedDesktops(t, true) })
}

func exercisePreflightPairedDesktops(t *testing.T, fromManager bool) {
	t.Helper()
	guest, guestRoot := newGuestSessionFixture(t, "guest")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	// Use a synthetic managed plugin larger than the legacy signaling slot.
	// The test verifies its entire payload through the separate bulk route.
	privateDLL := append(managerPluginFixture("com.test.example", "Example", "1.0.0"), bytes.Repeat([]byte{0x57}, 72<<10)...)
	var host *App
	var installed []string
	var begin preflightForm
	var independentFiles map[string][]byte
	if fromManager {
		fixture := prepareReturnManagerFixture(t)
		fixture.addMod(t, "Example", "1.0.0", privateDLL)
		host = fixture.app
		selected, err := readReadyManagerHostSelection(ctx, fixture.root, fixture.manager, "")
		if err != nil {
			t.Fatal(err)
		}
		begin = preflightForm{Action: "host", Root: fixture.root, Source: "manager",
			Manager: fixture.manager, Selection: selected.Selection, AutoJoin: true}
		installed = fixture.loaded(t)
	} else {
		app, root := newGuestSessionFixture(t, "host")
		host = app
		profile, revision, err := loadPackLibrary(host.dir)
		if err != nil {
			t.Fatal(err)
		}
		fileInF7Fixture(t, root, "plugins/Example.dll", string(privateDLL))
		profile.Profiles[0].Items[0].SHA256 = syncDigest(privateDLL)
		independentFiles = map[string][]byte{
			"Nested/Separate.dll": append(localArchiveTestDLL(), byte(12)),
			"Nested/data.json":    []byte(`{"fixture":true}`),
		}
		independent := &localArchive{ID: "separate", SHA256: syncDigest(independentFiles["Nested/Separate.dll"]), Files: independentFiles}
		for _, installation := range []struct {
			app  *App
			root *os.Root
		}{{host, root}, {guest, guestRoot}} {
			if err := installLocalArchive(installation.app.dir, installation.root.Name(), localInstallTestSource, independent); err != nil {
				t.Fatal(err)
			}
		}
		profile.Profiles[0].Items = append(profile.Profiles[0].Items,
			packItem{ID: "separate", SHA256: independent.SHA256, Role: "required", SourceRef: localInstallTestSource})
		profile.Activations[root.Name()] = packActivation{Active: &profile.Profiles[0]}
		revision, err = savePackLibrary(host.dir, revision, profile)
		if err != nil {
			t.Fatal(err)
		}
		begin = preflightForm{Action: "host", Root: root.Name(), Revision: revision, Profile: profile.Profiles[0].ID}
		installed = []string{syncDigest(sessionFixtureBridge(t)), syncDigest(localArchiveTestDLL()), syncDigest(privateDLL), independent.SHA256}
		sort.Strings(installed)
	}
	host.sessionParent, guest.sessionParent = ctx, ctx
	menuDLL := localArchiveTestDLL()
	if err := guest.saveSessionCache(ctx, map[string][]byte{syncDigest(menuDLL): menuDLL}); err != nil {
		t.Fatal(err)
	}

	bulk, err := service.NewPreflightHandler(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	hub, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var blobReads atomic.Int32
	downloadStarted, downloadReady := make(chan struct{}), make(chan struct{})
	releaseDownload := sync.OnceFunc(func() { close(downloadReady) })
	public := hub.PublicHandler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == packExchangePath {
			public.ServeHTTP(w, r)
			return
		}
		if r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/blob/") {
			if blobReads.Add(1) == 1 {
				close(downloadStarted)
			}
			select {
			case <-downloadReady:
			case <-r.Context().Done():
				return
			}
		}
		bulk.ServeHTTP(w, r)
	}))
	defer server.Close()
	defer releaseDownload()
	exchange := packExchangeHTTP{base: server.URL, client: server.Client()}
	host.preparationClient = preflight.NewClient(server.URL)
	guest.preparationClient = preflight.NewClient(server.URL)
	hostHTTP, guestHTTP := host.handler(exchange), guest.handler(exchange)

	var hostOpen, guestOpen atomic.Bool
	var launches atomic.Int32
	var preparedID atomic.Value
	hostManager := selectedManager(host.config, begin.Root)
	host.checkGame = func(context.Context) (bool, error) { return hostOpen.Load(), nil }
	guest.checkGame = func(context.Context) (bool, error) { return guestOpen.Load(), nil }
	host.launchCommand = func(root, manager string) (modpackLaunchCommand, error) {
		if root != begin.Root || manager != hostManager {
			return modpackLaunchCommand{}, errors.New("unexpected host launch profile")
		}
		return modpackLaunchCommand{}, nil
	}
	host.startLaunch = func(modpackLaunchCommand, func(error)) error {
		hostOpen.Store(true)
		return nil
	}
	guest.startLaunch = func(command modpackLaunchCommand, _ func(error)) error {
		launches.Add(1)
		guest.mu.Lock()
		root := guest.runtimeRoot
		guest.mu.Unlock()
		deployed, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(sessionHostDir+"Example.dll")))
		if err != nil || root == "" || root == guestRoot.Name() || !bytes.Equal(deployed, privateDLL) {
			return errors.New("guest dispatch happened before the host-only file was staged")
		}
		for name, want := range independentFiles {
			staged, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(sessionPackageDir+"separate/"+name)))
			if err != nil || !bytes.Equal(staged, want) {
				return errors.New("guest dispatch happened before the independently installed package was staged")
			}
		}
		if begin.AutoJoin {
			if len(command.args) < 2 || command.args[len(command.args)-2] != "+connect" {
				return errors.New("guest launch did not include the prepared join argument")
			}
			marker, ok := strings.CutPrefix(command.args[len(command.args)-1], "playersync-")
			if !ok || !bindingSessionID.MatchString(marker) {
				return errors.New("guest launch did not include a private join marker")
			}
			preparedID.Store(marker)
		}
		guestOpen.Store(true)
		return nil
	}
	go host.watchPreflight(ctx)

	request := func(a *App, handler http.Handler, route string, form, into any, authorize bool, want int) []byte {
		t.Helper()
		method := http.MethodGet
		var raw []byte
		if form != nil {
			method = http.MethodPost
			var err error
			raw, err = json.Marshal(form)
			if err != nil {
				t.Fatal(err)
			}
		}
		r := httptest.NewRequest(method, "http://"+a.address+route, bytes.NewReader(raw))
		if method == http.MethodPost {
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", "http://"+a.address)
			if authorize {
				r.Header.Set("X-CSRF-Token", a.csrf)
			}
		}
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s returned HTTP %d, want %d", method, route, w.Code, want)
		}
		response := w.Body.Bytes()
		if into != nil && json.Unmarshal(response, into) != nil {
			t.Fatalf("%s %s did not return the expected JSON", method, route)
		}
		return response
	}
	view := func(a *App, handler http.Handler) preflightView {
		var v preflightView
		request(a, handler, "/api/preflight", nil, &v, false, http.StatusOK)
		return v
	}
	wait := func(description string, tick func(), done func() bool) {
		t.Helper()
		deadline := time.Now().Add(18 * time.Second)
		for time.Now().Before(deadline) {
			if tick != nil {
				tick()
			}
			if done() {
				return
			}
			for _, v := range []preflightView{view(host, hostHTTP), view(guest, guestHTTP)} {
				if v.Phase == "failed" || v.Phase == "expired" {
					t.Fatalf("%s preparation %s while waiting for %s: %s", v.Role, v.Phase, description, v.Message)
				}
			}
			time.Sleep(35 * time.Millisecond)
		}
		t.Fatalf("waiting for %s timed out, host %q, guest %q", description, view(host, hostHTTP).Phase, view(guest, guestHTTP).Phase)
	}
	observe := func(a *App, session string) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.gameOpen = true
		a.gameState = "running"
		a.bindings = bindingView{Status: "ready", Session: session, Generated: time.Now().Unix()}
	}
	hostForm := steamInviteBridgeForm{Protocol: steamInviteBridgeProtocol, Session: steamTestID("1"),
		Self: steamTestHost, Loaded: installed, Context: &steamInviteContext{
			World: "hosting", Phase: "hosting", Epoch: steamTestID("a"), Enforce: true, Connect: steamTestConnect,
			Target: syncDigest([]byte(steamTestConnect)),
		}}
	var keepHostWorldLive func()
	if begin.AutoJoin {
		request(host, hostHTTP, "/api/preflight", begin, nil, true, http.StatusConflict)
		request(host, hostHTTP, "/api/host-launch", hostLaunchForm{Action: "start", Source: begin.Source,
			Root: begin.Root, Manager: begin.Manager, Selection: begin.Selection}, nil, true, http.StatusOK)
		keepHostWorldLive = func() {
			if hostOpen.Load() {
				observe(host, hostForm.Session)
				request(host, hostHTTP, "/api/invite/bridge", hostForm, nil, true, http.StatusOK)
			}
		}
		wait("online host world", keepHostWorldLive, func() bool { return view(host, hostHTTP).CanShareLive })
	}

	request(host, hostHTTP, "/api/preflight", begin, nil, false, http.StatusForbidden)
	request(host, hostHTTP, "/api/preflight", begin, nil, true, http.StatusOK)
	wait("host package review", keepHostWorldLive, func() bool { return view(host, hostHTTP).Phase == "hostReview" })
	hv := view(host, hostHTTP)
	var approvals []string
	seen := map[string]bool{}
	for _, file := range hv.Required {
		if file.Private && !seen[file.SHA256] {
			approvals = append(approvals, file.SHA256)
			seen[file.SHA256] = true
		}
	}
	for _, content := range independentFiles {
		if seen[syncDigest(content)] {
			t.Fatal("an independently installed package was offered for transfer")
		}
	}
	if !seen[syncDigest(privateDLL)] {
		t.Fatal("the unpublished plugin did not require explicit redistribution approval")
	}
	publish := preflightForm{Action: "publish", Generation: hv.Generation}
	request(host, hostHTTP, "/api/preflight", publish, nil, true, http.StatusConflict)
	publish.PrivateSHA256 = approvals
	request(host, hostHTTP, "/api/preflight", publish, nil, true, http.StatusOK)
	wait("published preparation", keepHostWorldLive, func() bool { return view(host, hostHTTP).Phase == "hostReady" })
	if ordinary := view(host, hostHTTP); ordinary.Link != "" || ordinary.ReadyCount != 0 {
		t.Fatal("ordinary polling disclosed the preparation link or counted a guest early")
	}
	revealed := request(host, hostHTTP, "/api/preflight", preflightForm{Action: "reveal", Generation: hv.Generation}, &hv, true, http.StatusOK)
	if bytes.Contains(revealed, []byte(steamTestConnect)) {
		t.Fatal("revealing the encrypted invitation exposed the native connection code")
	}
	if !strings.HasPrefix(hv.Link, server.URL+preflight.LandingPath+"#") {
		t.Fatal("the revealed preparation link did not use the isolated service")
	}
	hostLaunch := preflightForm{Action: "host-launch", Generation: hv.Generation}
	request(host, hostHTTP, "/api/preflight", hostLaunch, nil, true, http.StatusConflict)
	request(guest, guestHTTP, "/api/preflight", preflightForm{Action: "review", Link: hv.Link}, nil, true, http.StatusOK)
	wait("guest file review", keepHostWorldLive, func() bool { return view(guest, guestHTTP).Phase == "guestReview" })
	gv := view(guest, guestHTTP)
	if launches.Load() != 0 || blobReads.Load() != 0 || !gv.RequiresShare || !gv.SharingDefault || gv.AutoJoin != begin.AutoJoin {
		t.Fatal("fresh guest review did not expose the enabled default while gating transfer and launch")
	}
	unapproved := preflightForm{Action: "approve", Generation: gv.Generation}
	request(guest, guestHTTP, "/api/preflight", unapproved, nil, true, http.StatusConflict)
	request(guest, guestHTTP, "/api/preflight", preflightForm{Action: "approve", Generation: gv.Generation, ShareManifest: true}, nil, true, http.StatusOK)
	select {
	case <-downloadStarted:
	case <-time.After(18 * time.Second):
		t.Fatal("guest did not request the host-only file")
	}
	if launches.Load() != 0 || view(guest, guestHTTP).Phase != "preparing" {
		t.Fatal("guest tried to launch before the host-only download finished")
	}
	releaseDownload()

	guestForm := steamInviteBridgeForm{Protocol: steamInviteBridgeProtocol, Session: steamTestID("2"),
		Self: steamTestGuest, Loaded: installed, Context: &steamInviteContext{World: "other", Phase: "menu", Share: true}}
	pollGuest := func() {
		if guestOpen.Load() {
			observe(guest, guestForm.Session)
			request(guest, guestHTTP, "/api/invite/bridge", guestForm, nil, true, http.StatusOK)
		}
	}
	if !begin.AutoJoin {
		wait("verified guest readiness", pollGuest, func() bool {
			return view(host, hostHTTP).ReadyCount == 1 && view(guest, guestHTTP).Phase == "guestReady"
		})
		request(host, hostHTTP, "/api/preflight", hostLaunch, nil, true, http.StatusOK)
		wait("host Steam launch dispatch", pollGuest, func() bool {
			var current hostLaunchView
			request(host, hostHTTP, "/api/host-launch", nil, &current, false, http.StatusOK)
			if current.Phase == "failed" {
				t.Fatalf("prepared Host launch failed: %s", current.Message)
			}
			return hostOpen.Load() && current.Phase == "verifying"
		})
		// A legacy preparation still needs a Steam invitation when ready.
		guestForm.Pending = &steamInviteNative{ID: steamTestID("3"), Peer: steamTestHost, Connect: steamTestConnect}
	}
	var native steamInviteBridgeView
	var preparedJoinReceived bool
	relay := func(out steamInviteBridgeView, from, to *steamInviteBridgeForm) {
		from.Ack, from.RX = nil, nil
		for _, packet := range out.TX {
			from.Ack = append(from.Ack, packet.ID)
			packet.ID, packet.Peer = "", from.Self
			to.RX = append(to.RX, packet)
		}
	}
	step := func() {
		observe(host, hostForm.Session)
		var out steamInviteBridgeView
		request(host, hostHTTP, "/api/invite/bridge", hostForm, &out, true, http.StatusOK)
		relay(out, &hostForm, &guestForm)
		if !guestOpen.Load() {
			return
		}
		observe(guest, guestForm.Session)
		if marker, ok := preparedID.Load().(string); ok {
			guestForm.PreparedJoin = marker
		}
		native = steamInviteBridgeView{}
		request(guest, guestHTTP, "/api/invite/bridge", guestForm, &native, true, http.StatusOK)
		if !preparedJoinReceived && native.PreparedConnect != "" {
			if !begin.AutoJoin || native.PreparedJoin != guestForm.PreparedJoin || native.PreparedConnect != steamTestConnect {
				t.Fatal("the staged guest did not receive the host's exact connection")
			}
			preparedJoinReceived = true
			guestForm.Pending = &steamInviteNative{ID: steamTestID("3"), Peer: steamTestHost, Connect: native.PreparedConnect}
		}
		relay(native, &guestForm, &hostForm)
	}
	session := func(a *App) guestSessionView {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.guestSessionViewLocked(false)
	}
	wait("verified native invitation resume", step, func() bool {
		current := session(guest)
		if current.Phase == "reviewing" || current.Phase == "awaitingExit" || current.Phase == "failed" {
			t.Fatalf("the exact prepared runtime was not reused: %s", current.Message)
		}
		return native.Decision != nil && native.Decision.Action == "resume"
	})
	ticket := native.Decision.ID
	guestForm.Pending, guestForm.Applied = nil, []string{ticket}
	wait("game acknowledgment of native resume", step, func() bool { return native.Decision == nil })
	guestForm.Applied = nil
	guestForm.Context = &steamInviteContext{
		World: "other", Phase: "connected", Epoch: steamTestID("8"), Admitted: ticket, Share: true,
	}
	wait("invited world admission", step, func() bool { return session(guest).Admission == "connected" })
	if begin.AutoJoin {
		if !preparedJoinReceived {
			t.Fatal("the live link did not connect without a Steam invitation")
		}
		wait("prepared guest connection confirmed", step, func() bool {
			return view(guest, guestHTTP).Phase == "guestReady"
		})
	}
	if launches.Load() != 1 || session(guest).DownloadBytes != 0 {
		t.Fatal("Steam invitation downloaded or relaunched after successful preparation")
	}
	if blobReads.Load() != 1 {
		t.Fatalf("guest preparation fetched %d files from the host, want one", blobReads.Load())
	}
	if untouched, err := guestRoot.ReadFile("plugins/Example.dll"); err != nil || string(untouched) != "guest deployment" {
		t.Fatal("guest personal profile changed")
	}
	for _, target := range []struct {
		app     *App
		handler http.Handler
	}{{guest, guestHTTP}, {host, hostHTTP}} {
		request(target.app, target.handler, "/api/guest-session", guestSessionForm{
			Action: "end", Generation: session(target.app).Generation,
		}, nil, true, http.StatusOK)
	}
}
