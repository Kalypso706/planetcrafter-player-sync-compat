package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

const (
	steamTestGuest   = "76561198000000001"
	steamTestHost    = "76561198000000002"
	steamTestOther   = "76561198000000003"
	steamTestConnect = "APtStY4azry1234"
)

func steamTestID(ch string) string { return strings.Repeat(ch, 32) }

func TestSteamInviteFrames(t *testing.T) {
	now := time.Now()
	f := steamInviteFrame{Version: steamInviteFrameVersion, Kind: "offer", ID: steamTestID("a"), Expires: now.Add(time.Minute).Unix(),
		Manifest: strings.Repeat("d", 64), Code: sessionCodePrefix + newPackInvite(),
		Target: syncDigest([]byte(steamTestConnect)), Epoch: steamTestID("c")}
	p := steamInvitePacket(steamTestHost, f)
	if got, ok := decodeSteamInviteFrame(*p, now); !ok || got != f {
		t.Fatalf("valid Steam offer rejected, accepted=%v", ok)
	}
	if _, ok := decodeSteamInviteFrame(*p, now.Add(time.Minute)); ok {
		t.Fatal("expired Steam offer accepted")
	}
	f.Kind = "hello"
	if _, ok := decodeSteamInviteFrame(*steamInvitePacket(steamTestHost, f), now); ok {
		t.Fatal("unexpected code and manifest accepted in hello")
	}
	f.Manifest, f.Code, f.Target, f.Epoch = "", "", "", ""
	if _, ok := decodeSteamInviteFrame(*steamInvitePacket(steamTestHost, f), now); ok {
		t.Fatal("targetless hello accepted")
	}
	f.Version = 1
	f.Target = syncDigest([]byte(steamTestConnect))
	if _, ok := decodeSteamInviteFrame(*steamInvitePacket(steamTestHost, f), now); ok {
		t.Fatal("retired wire version accepted")
	}
	f.Version = steamInviteFrameVersion
	f.Kind, f.Manifest, f.Code, f.Epoch = "offer", strings.Repeat("d", 64), "S-"+newPackInvite(), steamTestID("c")
	if _, ok := decodeSteamInviteFrame(*steamInvitePacket(steamTestHost, f), now); ok {
		t.Fatal("retired offer code accepted")
	}
}

func TestSteamInviteInventoryMatchesPluginHashes(t *testing.T) {
	first, second, extra := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64)
	needed := steamInviteHashes([]sessionFile{
		{Path: "plugins/A.dll", SHA256: first},
		{Path: "plugins/B.dll", SHA256: second},
		{Path: "plugins/ModConfMenu/theme.json", SHA256: extra},
		{Path: "core/BepInEx.dll", SHA256: extra},
	})
	if !steamInviteMatches([]string{second, first}, needed) ||
		steamInviteMatches([]string{first}, needed) ||
		steamInviteMatches([]string{first, second, extra}, needed) {
		t.Fatal("loaded inventory comparison includes non-plugins or does not reject unmatched DLLs")
	}
}

func steamInviteFixture(t *testing.T) (*App, steamInviteBridgeForm, time.Time) {
	t.Helper()
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	a.sessionParent = t.Context()
	now := time.Now()
	game := steamTestID("a")
	a.gameOpen = true
	a.bindings = bindingView{Session: game, Status: "ready", Generated: now.Unix()}
	f := steamInviteBridgeForm{Protocol: steamInviteBridgeProtocol, Session: game, Self: steamTestGuest,
		Context: &steamInviteContext{World: "other", Phase: "menu"}, Loaded: []string{strings.Repeat("d", 64)},
		Pending: &steamInviteNative{ID: steamTestID("b"), Peer: steamTestHost, Connect: steamTestConnect}}
	return a, f, now
}

func TestSteamInviteBridgeRequiresCurrentProtocol(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	send := func(form steamInviteBridgeForm) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(form)
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest(http.MethodPost, "/api/invite/bridge", bytes.NewReader(raw))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.handleSteamInviteBridge(h).ServeHTTP(w, r)
		return w
	}
	legacy, missingContext, missingPhase := f, f, f
	legacy.Protocol = 0
	missingContext.Context = nil
	missingPhase.Context = &steamInviteContext{World: "other"}
	for _, form := range []steamInviteBridgeForm{legacy, missingContext, missingPhase} {
		if w := send(form); w.Code != http.StatusUpgradeRequired || !strings.Contains(w.Body.String(), "Install the current Player Sync") {
			t.Fatalf("old bridge returned %d: %s", w.Code, w.Body.String())
		}
	}
	if a.guestSession != nil || !a.steamInvitePresence.polled.IsZero() {
		t.Fatal("an outdated bridge changed session state")
	}
	w := send(f)
	var current steamInviteBridgeView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &current) != nil ||
		current.Protocol != steamInviteBridgeProtocol || !current.Armed {
		t.Fatalf("current bridge returned %d: %s", w.Code, w.Body.String())
	}
	if a.steamInvitePresence.polled.Before(now) {
		t.Fatal("current bridge did not establish fresh presence")
	}
}

func TestSteamInviteBridgePresenceScopedToCurrentGame(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	f.Pending = nil
	if got := a.snapshot().SteamInviteBridge; got != "unverified" {
		t.Fatalf("a running game without a poll showed %q", got)
	}
	if a.guestSession != nil {
		t.Fatal("host activated without a current bridge")
	}
	wrong := f
	wrong.Session = steamTestID("c")
	if view, _ := a.steamInviteBridge(h, wrong, now); view.Armed {
		t.Fatal("different binding session accepted")
	}
	empty := f
	empty.Loaded = nil
	a.steamInviteBridge(h, empty, now)
	if got := a.snapshot().SteamInviteBridge; got != "inventory" {
		t.Fatalf("empty loaded inventory showed %q", got)
	}
	a.steamInviteBridge(h, f, now)
	if got := a.snapshot(); got.SteamInviteBridge != "ready" || got.SteamInviteWorld != "other" {
		t.Fatal("current bridge did not report menu presence")
	}
	if a.guestSession != nil {
		t.Fatal("host activated without a confirmed world")
	}
	if got := a.steamInviteBridgeStatusLocked(now.Add(steamInvitePollMaxAge)); got != "unverified" {
		t.Fatalf("expired poll showed %q", got)
	}
	previousRoot := a.config.Root
	a.config.Root = "/different/profile"
	if got := a.snapshot().SteamInviteBridge; got != "unverified" {
		t.Fatalf("changed root showed %q", got)
	}
	a.config.Root = previousRoot
	a.bindings.Session = wrong.Session
	if got := a.snapshot().SteamInviteBridge; got != "unverified" {
		t.Fatalf("changed binding session showed %q", got)
	}
	a.gameOpen = false
	a.clearSteamInvitePresenceLocked()
	if got := a.snapshot().SteamInviteBridge; got != "closed" {
		t.Fatalf("closed game showed %q", got)
	}
	a.gameOpen = true
	a.bindings.Session = f.Session
	if got := a.snapshot().SteamInviteBridge; got != "unverified" {
		t.Fatalf("new process reused an old poll: %q", got)
	}
}

func TestSteamInviteHostWorldAndRefusal(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	f.Pending = nil
	f.Context = &steamInviteContext{World: "other", Phase: "menu"}
	a.steamInviteBridge(h, f, now)
	if a.guestSession != nil {
		t.Fatal("the game menu armed a host listener")
	}
	host := steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("b"),
		Target: syncDigest([]byte(steamTestConnect)), Refusal: "native", Refusals: 3}
	f.Context = &host
	a.steamInviteBridge(h, f, now)
	a.steamInviteBridge(h, f, now)
	if got := a.snapshot(); got.SteamInviteWorld != "hosting" || got.SteamInviteRefusal != "native" {
		t.Fatal("native refusal did not reach the host view")
	}
	if a.counters["Steam invitation guest refusals observed"] != 3 ||
		a.counters["Steam invitation latest refusal reports native"] != 1 {
		t.Fatal("repeated poll counted the refusal again")
	}
	if a.guestSession == nil || a.guestSession.view.Phase != "steamWaiting" {
		t.Fatal("verified host world did not arm the listener")
	}
	f.Context = &steamInviteContext{World: "other", Phase: "loading", Epoch: host.Epoch}
	if view, _ := a.steamInviteBridge(h, f, now); view.HostActive || a.guestSession.view.Phase != "steamWaiting" {
		t.Fatal("uncertain world allowed new requests or ended the session")
	}
	f.Context = &host
	host.Refusal = ""
	a.steamInviteBridge(h, f, now)
	if a.counters["Steam invitation guest refusals observed"] != 3 || a.snapshot().SteamInviteRefusal != "" {
		t.Fatal("cleared reason or transient uncertainty counted the refusal again")
	}
	f.Context = &steamInviteContext{World: "other", Phase: "menu"}
	if view, _ := a.steamInviteBridge(h, f, now); view.HostActive || a.guestSession.view.Phase != "ended" {
		t.Fatal("closed host world did not end the pending invitation")
	}
	if got := a.snapshot().SteamInviteRefusal; got != "" {
		t.Fatal("refusal persisted after the host world closed")
	}
	host.Epoch = steamTestID("c")
	f.Context = &host
	a.steamInviteBridge(h, f, now)
	if a.guestSession.view.Phase != "steamWaiting" {
		t.Fatal("the next world did not rearm the listener")
	}
	a.gameOpen = false
	a.reconcileGuestSession(t.Context())
	if a.guestSession.view.Phase != "ended" {
		t.Fatal("closed host game did not end the pending invitation")
	}
}

func TestSteamInviteExpiryAndScopeChange(t *testing.T) {
	for _, reason := range []string{"invitation wait expired", "invitation scope ended"} {
		t.Run(reason, func(t *testing.T) {
			a, f, now := steamInviteFixture(t)
			a.steamInviteBridge(packExchangeHTTP{}, f, now)
			s := a.guestSession
			if reason == "invitation scope ended" {
				a.config.Root = "/different/profile"
			} else {
				now = now.Add(steamInviteLifetime)
			}
			a.expireSteamInviteLocked(s, now)
			a.expireSteamInviteLocked(s, now)
			if s.view.Phase != "ended" || a.counters["Temporary session "+reason] != 1 {
				t.Fatalf("expected a single %s event", reason)
			}
		})
	}
}

func TestSteamInviteGuestRejectsWrongPeerAndResumesOnce(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	if !validSteamInviteBridge(f) {
		t.Fatal("fixture is not a valid game bridge request")
	}
	view, _ := a.steamInviteBridge(h, f, now)
	if !view.Armed || len(view.TX) != 1 || view.TX[0].Peer != steamTestHost {
		t.Fatal("guest did not queue hello for the native Steam peer")
	}
	s := a.guestSession
	offer := steamInviteFrame{Version: steamInviteFrameVersion, Kind: "offer", ID: f.Pending.ID, Expires: now.Add(time.Minute).Unix(),
		Manifest: strings.Repeat("e", 64), Code: sessionCodePrefix + newPackInvite(),
		Target: syncDigest([]byte(steamTestConnect)), Epoch: steamTestID("c")}
	f.RX = []friendPacket{*steamInvitePacket(steamTestOther, offer)}
	f.RX[0].ID = ""
	if _, event := a.steamInviteBridge(h, f, now); event != "peer rejected" || s.view.Phase != "waiting" {
		t.Fatal("unrelated Steam peer attached a session")
	}
	f.RX = nil
	steamTestMarkReady(s, f, "joining", now)
	f.Applied = []string{f.Pending.ID}
	steamTestGrantProof(t, a, &f, now)
	if s.steam.resumed {
		t.Fatal("bridge accepted an apply before it granted the invitation")
	}
	f.Pending = nil
	f.Loaded = nil
	if view, _ := a.steamInviteBridge(h, f, now); view.Decision != nil || !s.steam.resumed || s.view.Phase != "running" {
		t.Fatal("bridge did not consume the confirmed join")
	}
	if view, _ := a.steamInviteBridge(h, f, now); view.Decision != nil {
		t.Fatal("bridge issued a second grant after the native join")
	}
}

func TestPreflightHostConnectRequiresCurrentHostWorld(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	f.Pending = nil
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("e"),
		Target: syncDigest([]byte(steamTestConnect)), Connect: steamTestConnect}
	if !validSteamInviteBridge(f) {
		t.Fatal("current host rejected its own target")
	}
	view, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if !view.HostActive || view.PreparedJoin != "" || view.PreparedConnect != "" {
		t.Fatal("host bridge echoed private join details")
	}
	code, epoch, err := a.preflightHostConnectLocked(a.config.Root, now)
	if err != nil || code != steamTestConnect || epoch != f.Context.Epoch {
		t.Fatal("current host world did not provide an encrypted-link target")
	}
	if _, _, err := a.preflightHostConnectLocked(a.config.Root, now.Add(steamInvitePollMaxAge)); err == nil {
		t.Fatal("expired bridge report provided a join code")
	}
	f.Context.Target = strings.Repeat("a", 64)
	if validSteamInviteBridge(f) {
		t.Fatal("host accepted a code unrelated to its current world")
	}
	f.Context.Target, f.Context.Phase, f.Context.World = "", "menu", "other"
	if validSteamInviteBridge(f) {
		t.Fatal("the main menu claimed a host join code")
	}
}

func TestSteamInviteExpiryCancelsPendingJoin(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	a.steamInviteBridge(h, f, now)
	s := a.guestSession
	s.steam.deadline = now
	if view, _ := a.steamInviteBridge(h, f, now); a.counters["Temporary session invitation wait expired"] != 1 ||
		view.Decision == nil || view.Decision.Action != "cancel" || s.ctx.Err() == nil {
		t.Fatal("expired invite was not cancelled")
	}
}

func TestSteamInvitePairedDesktop(t *testing.T) {
	for _, name := range []string{"matching", "missing-host-mod", "sharing-missing-host-mod", "optional-sharing-missing-host-mod", "sharing-enabled", "sharing-disabled"} {
		t.Run(name, func(t *testing.T) {
			enforce := strings.HasPrefix(name, "sharing-")
			differentFiles := strings.HasSuffix(name, "missing-host-mod")
			host, hostRoot := newGuestSessionFixture(t, "host")
			guest, guestRoot := newGuestSessionFixture(t, "guest")
			hostOnly := append(localArchiveTestDLL(), byte(43))
			fileInF7Fixture(t, hostRoot, "plugins/HostDiagnostics.dll", string(hostOnly))
			library, revision, err := loadPackLibrary(host.dir)
			if err != nil {
				t.Fatal(err)
			}
			library.Profiles[0].Items = append(library.Profiles[0].Items, packItem{
				ID: "hostdiagnostics", Role: "host-only", SHA256: syncDigest(hostOnly),
			})
			library.Activations[hostRoot.Name()] = packActivation{Active: &library.Profiles[0]}
			if _, err := savePackLibrary(host.dir, revision, library); err != nil {
				t.Fatal(err)
			}
			hub, err := service.New(service.Options{StateDir: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			server := httptest.NewTLSServer(hub.PublicHandler())
			defer server.Close()
			h := packExchangeHTTP{base: server.URL, client: server.Client()}
			profile := library.Profiles[0].Items
			manifest, _, err := host.snapshotHostSession(t.Context(), hostRoot.Name(), "manual", profile)
			if err != nil {
				t.Fatal(err)
			}
			required := steamInviteHashes(manifest.Files)
			if required[syncDigest(hostOnly)] {
				t.Fatal("host-only DLL reached the guest transfer list")
			}
			localFiles := []string{"plugins/" + bridgeDLL, "plugins/ModConfMenu/ModConfMenu.dll"}
			if !differentFiles {
				localFiles = append(localFiles, "plugins/Example.dll")
			}
			for _, file := range localFiles {
				contents, err := hostRoot.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				fileInF7Fixture(t, guestRoot, file, string(contents))
			}
			hasExtra := differentFiles
			if differentFiles {
				fileInF7Fixture(t, guestRoot, "plugins/Example.dll", string(append(localArchiveTestDLL(), byte(18))))
			}
			if hasExtra {
				fileInF7Fixture(t, guestRoot, "plugins/Extra.dll", string(append(localArchiveTestDLL(), byte(19))))
			} else {
				if err := guestRoot.Remove("plugins/Extra.dll"); err != nil {
					t.Fatal(err)
				}
			}
			var processOpen atomic.Bool
			processOpen.Store(true)
			guest.checkGame = func(context.Context) (bool, error) { return processOpen.Load(), nil }
			host.checkGame = func(context.Context) (bool, error) { return true, nil }
			var launches atomic.Int32
			guest.startLaunch = func(modpackLaunchCommand, func(error)) error {
				launches.Add(1)
				return nil
			}
			hostInstalled := []string{syncDigest(hostOnly)}
			for digest := range required {
				hostInstalled = append(hostInstalled, digest)
			}
			hf := steamInviteBridgeForm{Protocol: steamInviteBridgeProtocol, Session: steamTestID("1"), Self: steamTestHost, Loaded: hostInstalled,
				Context: &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("a"), Target: syncDigest([]byte(steamTestConnect))}}
			guestFiles := []string{"plugins/" + bridgeDLL, "plugins/ModConfMenu/ModConfMenu.dll", "plugins/Example.dll"}
			if hasExtra {
				guestFiles = append(guestFiles, "plugins/Extra.dll")
			}
			var guestLoaded []string
			for _, file := range guestFiles {
				data, err := guestRoot.ReadFile(file)
				if err != nil {
					t.Fatal(err)
				}
				guestLoaded = append(guestLoaded, syncDigest(data))
			}
			gf := steamInviteBridgeForm{Protocol: steamInviteBridgeProtocol, Session: steamTestID("2"), Self: steamTestGuest, Loaded: guestLoaded,
				Context: &steamInviteContext{World: "other", Phase: "menu"},
				Pending: &steamInviteNative{ID: steamTestID("3"), Peer: steamTestHost, Connect: steamTestConnect}}
			hf.Context.Enforce = enforce
			share := enforce && name != "sharing-disabled"
			gf.Context.Share = share
			setProcess := func(a *App, session string, open bool) {
				a.mu.Lock()
				a.gameOpen = open
				a.bindings = bindingView{Status: "ready", Session: session, Generated: time.Now().Unix()}
				a.mu.Unlock()
			}
			setProcess(host, hf.Session, true)
			observeGuestPlayGame(t, guest)
			if !guest.deferForSteamLaunch() || guest.guestSession != nil {
				t.Fatal("Steam launch must wait for an actual bridge ticket")
			}
			setProcess(guest, gf.Session, true)
			request := func(a *App, route string, form, into any, authorize bool, want int) {
				t.Helper()
				raw, err := json.Marshal(form)
				if err != nil {
					t.Fatal(err)
				}
				r := httptest.NewRequest(http.MethodPost, "http://"+a.address+route, bytes.NewReader(raw))
				r.Header.Set("Origin", "http://"+a.address)
				r.Header.Set("Content-Type", "application/json")
				if authorize {
					r.Header.Set("X-CSRF-Token", a.csrf)
				}
				w := httptest.NewRecorder()
				a.handler(h).ServeHTTP(w, r)
				if w.Code != want {
					t.Fatalf("%s returned %d, expected %d", route, w.Code, want)
				}
				if into != nil && json.Unmarshal(w.Body.Bytes(), into) != nil {
					t.Fatalf("%s returned an invalid JSON reply", route)
				}
			}
			var hv, gv steamInviteBridgeView
			request(host, "/api/invite/bridge", hf, nil, false, http.StatusForbidden)
			request(host, "/api/invite/bridge", hf, nil, true, http.StatusOK)
			relay := func(out steamInviteBridgeView, from, to *steamInviteBridgeForm) {
				from.Ack, from.RX = nil, nil
				if len(out.TX) == 1 {
					p := out.TX[0]
					from.Ack = []string{p.ID}
					p.ID, p.Peer = "", from.Self
					to.RX = []friendPacket{p}
				}
			}
			step := func() {
				setProcess(host, hf.Session, true)
				hv = steamInviteBridgeView{}
				request(host, "/api/invite/bridge", hf, &hv, true, http.StatusOK)
				relay(hv, &hf, &gf)
				if !processOpen.Load() {
					return
				}
				setProcess(guest, gf.Session, true)
				gv = steamInviteBridgeView{}
				request(guest, "/api/invite/bridge", gf, &gv, true, http.StatusOK)
				relay(gv, &gf, &hf)
			}
			view := func(a *App) guestSessionView {
				a.mu.Lock()
				defer a.mu.Unlock()
				return a.guestSessionViewLocked(true)
			}
			wait := func(description string, done func() bool) {
				t.Helper()
				deadline := time.Now().Add(15 * time.Second)
				for time.Now().Before(deadline) {
					step()
					if done() {
						return
					}
					for _, a := range []*App{host, guest} {
						if state := view(a); state.Phase == "failed" {
							t.Fatalf("%s failed waiting for %s: %s", state.Role, description, state.Message)
						}
					}
					time.Sleep(40 * time.Millisecond)
				}
				t.Fatalf("waiting for %s timed out, host phase %q, guest phase %q", description, view(host).Phase, view(guest).Phase)
			}
			if name == "sharing-disabled" {
				wait("guest opt-out rejection", func() bool { return view(guest).Phase == "failed" })
				if !strings.Contains(view(guest).Message, "requires inventory sharing") || launches.Load() != 0 ||
					(gv.Decision != nil && gv.Decision.Action != "cancel") || view(guest).DownloadBytes != 0 {
					t.Fatal("a host requirement overrode the running guest's opt-out")
				}
				return
			}
			if differentFiles {
				gf.RestartCapable = true // Older bridges may still send this field.
				wait("host profile required before launch", func() bool { return view(guest).Phase == "failed" })
				step()
				if !strings.Contains(view(guest).Message, errSteamGuestNeedsHostProfile.Error()) ||
					gv.Decision == nil || gv.Decision.Action != "cancel" ||
					launches.Load() != 0 || view(guest).DownloadBytes != 0 {
					t.Fatal("an incompatible open game did not stop before transfer or issue a cancel")
				}
				return
			}
			wait("authorized native join", func() bool {
				return view(host).Phase == "running" && gv.Decision != nil && gv.Decision.Action == "resume"
			})
			if gv.Decision.RequireShare != enforce {
				t.Fatal("native decision lost the host's sharing requirement")
			}
			gf.Applied, gf.Pending = []string{gv.Decision.ID}, nil
			wait("confirmed native join", func() bool { return view(guest).Phase == "running" && gv.Decision == nil })
			ticket := gf.Applied[0]
			gf.Applied = nil
			gf.Context = &steamInviteContext{World: "other", Phase: "connected", Epoch: steamTestID("8"), Admitted: steamTestID("9"), Share: enforce}
			step()
			if view(guest).Admission == "connected" {
				t.Fatal("an unrelated game connection was counted as world entry")
			}
			gf.Context.Admitted = ticket
			wait("invited world admission", func() bool { return view(guest).Admission == "connected" })
			if hint := guest.snapshot().SteamLaunchHint; hint == nil || hint.Phase != "connected" || hint.PendingLaunch ||
				launches.Load() != 0 {
				t.Fatal("Play Game did not finish with the correct invitation and launch count")
			}
			// End the invitation listener exactly as the desktop does. The peer
			// selected for display may retire as soon as the guest disconnects.
			listener := view(host).ParentGeneration
			if listener == "" {
				t.Fatal("accepted Steam invitation lost its host listener")
			}
			request(guest, "/api/guest-session", guestSessionForm{Action: "end", Generation: view(guest).Generation}, nil, true, http.StatusOK)
			request(host, "/api/guest-session", guestSessionForm{Action: "end", Generation: listener}, nil, true, http.StatusOK)
		})
	}
}
