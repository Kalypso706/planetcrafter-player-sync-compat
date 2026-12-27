package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const playFixtureHost = "76561198000000001"
const playFixtureGuest = "76561198000000002"
const playFixtureOther = "76561198000000003"

func testPlayAttempt(t *testing.T, guest bool, items ...packItem) *playAttempt {
	t.Helper()
	p, err := preparePlay(modpackLaunchForm{Root: "/fixture/BepInEx", Guest: guest}, packEnvironment{}, "fixture", items)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func fixturePlayItem(id string) packItem {
	return packItem{ID: id, Version: "1.0.0", SHA256: strings.Repeat("a", 64), Role: "required",
		Label: "private label", SourceRef: "https://example.test/private"}
}

func playTick(t *testing.T, p *playAttempt, now time.Time, self string, friends []steamFriend, ack string, packet *friendPacket) playBridgeView {
	t.Helper()
	form := friendBridgeForm{Self: self, Session: strings.Repeat("c", 32), Friends: friends}
	if ack != "" {
		form.Ack = []string{ack}
	}
	if packet != nil {
		form.RX = []friendPacket{{Peer: packet.Peer, Data: packet.Data}}
	}
	result := playBridgeView{OK: true, Armed: true}
	p.bridge(now, form, &result)
	return result
}

func checkPlayPacket(t *testing.T, result playBridgeView, want string, now time.Time) friendPacket {
	t.Helper()
	if !result.Armed || len(result.TX) != 1 {
		t.Fatalf("want %s transmission, got %+v", want, result)
	}
	packet := result.TX[0]
	wire, err := decodePlayWire(packet.Data, now)
	if err != nil || wire.Kind != want {
		t.Fatalf("unexpected packet kind %q, %v", wire.Kind, err)
	}
	raw, err := base64.StdEncoding.DecodeString(packet.Data)
	if err != nil || strings.Contains(string(raw), "example.test") || strings.Contains(string(raw), "private label") ||
		strings.Contains(string(raw), "required") || strings.Contains(string(raw), "/fixture") {
		t.Fatal("Play packet includes private or unsupported metadata")
	}
	rosterPacket := strings.HasSuffix(want, "-roster")
	if rosterPacket != (len(wire.Mods) != 0) {
		t.Fatalf("wrong payload for %s", wire.Kind)
	}
	return packet
}

func TestPlayAutomaticRosterExchange(t *testing.T) {
	now := time.Now()
	host := testPlayAttempt(t, false, fixturePlayItem("example"))
	guest := testPlayAttempt(t, true, fixturePlayItem("different"))
	hosts := []steamFriend{{ID: playFixtureHost, Name: "Host", Playing: true}}
	guests := []steamFriend{{ID: playFixtureGuest, Name: "Guest", Playing: true}}
	hello := checkPlayPacket(t, playTick(t, guest, now, playFixtureGuest, hosts, "", nil), "hello", now)
	// Steam acknowledged the first attempt, but the other desktop started
	// later. The guest retries without exposing any inventory.
	if result := playTick(t, guest, now, playFixtureGuest, hosts, hello.ID, nil); len(result.TX) != 0 {
		t.Fatal("guest retried before the hello interval")
	}
	now = now.Add(playHelloInterval)
	hello = checkPlayPacket(t, playTick(t, guest, now, playFixtureGuest, hosts, "", nil), "hello", now)
	guestAck := hello.ID
	hello.Peer = playFixtureGuest
	offer := checkPlayPacket(t, playTick(t, host, now, playFixtureHost, guests, "", &hello), "offer", now)
	hostAck := offer.ID
	offer.Peer = playFixtureHost
	commit := checkPlayPacket(t, playTick(t, guest, now, playFixtureGuest, hosts, guestAck, &offer), "commit", now)
	guestAck = commit.ID
	commit.Peer = playFixtureGuest
	hostMods := checkPlayPacket(t, playTick(t, host, now, playFixtureHost, guests, hostAck, &commit), "host-roster", now)
	hostAck = hostMods.ID
	hostMods.Peer = playFixtureHost
	guestMods := checkPlayPacket(t, playTick(t, guest, now, playFixtureGuest, hosts, guestAck, &hostMods), "guest-roster", now)
	guestAck = guestMods.ID
	guestMods.Peer = playFixtureGuest
	complete := checkPlayPacket(t, playTick(t, host, now, playFixtureHost, guests, hostAck, &guestMods), "complete", now)
	if result := playTick(t, guest, now, playFixtureGuest, hosts, guestAck, nil); !result.Armed || guest.finished {
		t.Fatal("the native queue acknowledgement was treated as remote receipt")
	}
	hostAck = complete.ID
	complete.Peer = playFixtureHost
	if result := playTick(t, guest, now, playFixtureGuest, hosts, "", &complete); !result.Armed || !guest.finished {
		t.Fatal("the remote completion did not finish the guest comparison")
	}
	if result := playTick(t, host, now, playFixtureHost, guests, hostAck, nil); !result.Armed || !host.finished {
		t.Fatal("the host did not leave time for reliable delivery")
	}
	if result := playTick(t, host, now.Add(playDrainTime), playFixtureHost, guests, "", nil); result.Armed {
		t.Fatal("completed host comparison kept the transport active after draining")
	}
	for _, p := range []*playAttempt{host, guest} {
		v := p.view()
		if v.Status != "review" || v.Plan == nil || v.Plan.Ready || len(v.Plan.Entries) != 2 || p.roster != nil {
			t.Fatalf("expected only a visible comparison of different mods, got %+v", v)
		}
	}
}

func TestPlayRequiresReciprocalSelection(t *testing.T) {
	now := time.Now()
	host := testPlayAttempt(t, false, fixturePlayItem("example"))
	guest := testPlayAttempt(t, true, fixturePlayItem("example"))
	hosts := []steamFriend{{ID: playFixtureHost, Name: "Host", Playing: true}, {ID: playFixtureOther, Name: "Other", Playing: true}}
	guests := []steamFriend{{ID: playFixtureGuest, Name: "Guest", Playing: true}, {ID: playFixtureOther, Name: "Other", Playing: true}}
	if result := playTick(t, guest, now, playFixtureGuest, hosts, "", nil); len(result.TX) != 0 || guest.view().Status != "choose" {
		t.Fatal("an ambiguous friend list caused automatic contact")
	}
	guest.selected = playFixtureHost
	hello := checkPlayPacket(t, playTick(t, guest, now, playFixtureGuest, hosts, "", nil), "hello", now)
	hello.Peer = playFixtureGuest
	if result := playTick(t, host, now, playFixtureHost, guests, "", &hello); len(result.TX) != 0 || host.view().Status != "choose" {
		t.Fatal("host replied before selecting the intended friend")
	}
	host.selected = playFixtureGuest
	hello.Peer = playFixtureOther
	if result := playTick(t, host, now, playFixtureHost, guests, "", &hello); len(result.TX) != 0 {
		t.Fatal("host replied to an unselected peer")
	}
	hello.Peer = playFixtureGuest
	offer := checkPlayPacket(t, playTick(t, host, now, playFixtureHost, guests, "", &hello), "offer", now)
	other := testPlayAttempt(t, true, fixturePlayItem("example"))
	other.peer, other.stage = playFixtureHost, "hello"
	other.nextHello = now.Add(playHelloInterval)
	offer.Peer = playFixtureHost
	if result := playTick(t, other, now, playFixtureGuest, hosts[:1], "", &offer); len(result.TX) != 0 || other.remoteNonce != "" {
		t.Fatal("a stale offer from a different Play attempt advanced the handshake")
	}
	// A card claiming to be a guest roster cannot skip offer confirmation.
	forged := playWire{Version: playWireVersion, ID: strings.Repeat("a", 32), Kind: "guest-roster", At: now.Unix(),
		Guest: host.remoteNonce, Host: host.nonce, Mods: guest.roster}
	raw, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	if err := host.receive(now, friendPacket{Peer: playFixtureGuest, Data: base64.StdEncoding.EncodeToString(raw)}); err == nil || host.plan != nil {
		t.Fatal("unsolicited mod roster bypassed handshake")
	}
}

func TestPlayLaunchArmLifecycle(t *testing.T) {
	root := temporaryRoot(t)
	a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	a.config.Managers[a.config.Root] = "manual"
	if err := a.save(a.config); err != nil {
		t.Fatal(err)
	}
	items := []packItem{fixturePlayItem("example")}
	items[0].SourceRef, items[0].Label = "", ""
	library := emptyPackLibrary()
	library.Activations[a.config.Root] = packActivation{Active: &packProfile{ID: "fixture", Name: "Fixture", Items: items}}
	revision, err := savePackLibrary(a.dir, missingPackRevision, library)
	if err != nil {
		t.Fatal(err)
	}
	form := modpackLaunchForm{Root: a.config.Root, Revision: revision, Play: true, DryRun: true}
	env, _, _, err := a.readLaunchTarget(form)
	if err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	p, err := preparePlay(form, env, "fixture", items)
	if err != nil {
		t.Fatal(err)
	}
	a.startLaunch = func(modpackLaunchCommand, func(error)) error {
		t.Fatal("dry run reached Steam")
		return nil
	}
	if status, _ := a.finishModpackLaunch(context.Background(), form, env, modpackLaunchCommand{}, p); status != "ready" || a.play.attempt != nil {
		t.Fatal("dry run armed Play")
	}
	form.DryRun = false
	a.startLaunch = func(modpackLaunchCommand, func(error)) error { return errors.New("Steam unavailable") }
	if status, _ := a.finishModpackLaunch(context.Background(), form, env, modpackLaunchCommand{}, p); status != "manager" || a.play.attempt != nil {
		t.Fatal("a failed launch armed Play")
	}
	var exited func(error)
	a.startLaunch = func(_ modpackLaunchCommand, cb func(error)) error { exited = cb; return nil }
	previous, current := strings.Repeat("a", 32), strings.Repeat("b", 32)
	a.bindings.Session = previous
	if status, _ := a.finishModpackLaunch(context.Background(), form, env, modpackLaunchCommand{}, p); status != "requested" || a.play.attempt != p {
		t.Fatal("successful Play did not arm")
	}
	a.gameOpen = true
	a.bindings = bindingView{Session: previous, Status: "ready", Generated: time.Now().Unix()}
	post := func(session string, csrf bool, protocol int) *httptest.ResponseRecorder {
		t.Helper()
		body, err := json.Marshal(map[string]any{"session": session, "protocol": protocol})
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://"+a.address+"/api/play/bridge", bytes.NewReader(body))
		req.Header.Set("Origin", "http://"+a.address)
		req.Header.Set("Content-Type", "application/json")
		if csrf {
			req.Header.Set("X-CSRF-Token", a.csrf)
		}
		resp := httptest.NewRecorder()
		a.Handler().ServeHTTP(resp, req)
		return resp
	}
	if res := post(previous, false, DesktopProtocol); res.Code != http.StatusForbidden {
		t.Fatal("Play bridge route allowed a mutation without CSRF")
	}
	if res := post(previous, true, DesktopProtocol); res.Code != http.StatusOK || strings.Contains(res.Body.String(), `"armed":true`) {
		t.Fatal("previous game session armed the new Play transport")
	}
	a.bindings.Session = current
	for _, old := range []int{0, 1, DesktopProtocol - 1} {
		if res := post(current, true, old); res.Code != http.StatusConflict {
			t.Fatalf("previous Play bridge protocol %d accepted (%d)", old, res.Code)
		}
	}
	if res := post(current, true, DesktopProtocol); res.Code != http.StatusOK || !strings.Contains(res.Body.String(), `"armed":true`) {
		t.Fatal("fresh binding did not arm the Play transport")
	}
	exited(errors.New("Steam returned an error"))
	if res := post(current, true, DesktopProtocol); res.Code != http.StatusOK || strings.Contains(res.Body.String(), `"armed":true`) {
		t.Fatal("Play connection survived launch failure")
	}
}

func TestPlayRejectsPrivateAndIncompleteRoster(t *testing.T) {
	form := modpackLaunchForm{Root: filepath.Join("manager", "profiles", "private profile", "BepInEx")}
	item := fixturePlayItem("private profile plugin")
	if _, err := preparePlay(form, packEnvironment{}, "fixture", []packItem{item}); err == nil {
		t.Fatal("Play roster accepted a private profile identifier")
	}
	item = fixturePlayItem("example")
	item.SHA256 = ""
	if _, err := preparePlay(form, packEnvironment{}, "fixture", []packItem{item}); err == nil {
		t.Fatal("Play roster accepted a missing checksum")
	}
}

func TestPlayReleaseBridge(t *testing.T) {
	view := setupInspection{
		BepInEx: true, ModConfMenu: true,
		InstalledSHA256: sessionFixtureBridgeSHA(t),
		f7View:          f7View{F7FlagsVerified: true, F7Ownership: "external"},
	}
	if !compatibleLaunchBridge(view) || launchBridgeVersion(view) != DesktopVersion {
		t.Fatal("the current bundled bridge was refused for Play")
	}
	view.InstalledSHA256 = "3ea542bb83e6aadfac725b52796b34fba225fa577f44a7c66a8f5d0bc62146d4"
	if compatibleLaunchBridge(view) || launchBridgeVersion(view) != "" {
		t.Fatal("the previous 0.5.2 bridge was accepted for Play")
	}
}

func TestPlayRejectsEarlierWireProtocol(t *testing.T) {
	now := time.Now()
	hello := playWire{Version: 1, ID: strings.Repeat("a", 32), Kind: "hello",
		At: now.Unix(), Guest: strings.Repeat("b", 32)}
	raw, err := json.Marshal(hello)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decodePlayWire(base64.StdEncoding.EncodeToString(raw), now); err == nil {
		t.Fatal("an older Play peer passed the current handshake")
	}
}
