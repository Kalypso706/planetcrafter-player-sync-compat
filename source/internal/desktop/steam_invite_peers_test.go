package desktop

import (
	"strings"
	"testing"
	"time"
)

func TestSteamHostAutomaticPeerLifecycle(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	started := make(chan *guestSession, 3)
	a.steamHostOfferWorker = func(_ packExchangeHTTP, child *guestSession) { started <- child }
	f.Pending = nil
	f.Context = &steamInviteContext{World: "other", Phase: "solo", Epoch: steamTestID("c")}
	if !validSteamInviteBridge(f) {
		t.Fatal("solo world observation rejected")
	}
	if view, _ := a.steamInviteBridge(h, f, now); view.HostActive || a.guestSession != nil {
		t.Fatal("solo world armed a listener")
	}
	target := syncDigest([]byte(steamTestConnect))
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("d"), Target: target}
	f.Loaded = nil
	if view, _ := a.steamInviteBridge(h, f, now); view.HostActive {
		t.Fatal("a host without a loaded inventory armed a listener")
	}
	f.Loaded = []string{strings.Repeat("d", 64)}
	if view, _ := a.steamInviteBridge(h, f, now); !view.HostActive || len(view.TX) != 0 {
		t.Fatal("verified host world did not arm an invitation listener")
	}
	parent := a.guestSession
	first := hostTestHello(steamTestHost, "1", target, now.Add(time.Minute))
	second := hostTestHello(steamTestOther, "2", target, now.Add(time.Minute))
	for _, packet := range []friendPacket{first, first, second} {
		f.RX = []friendPacket{packet}
		if view, _ := a.steamInviteBridge(h, f, now); !view.HostActive || len(view.TX) != 0 {
			t.Fatal("a request exposed an offer before host profile verification")
		}
	}
	view := a.guestSessionViewLocked(false)
	if a.guestSession != parent || len(view.Peers) != 2 || view.Phase != "preparing" ||
		view.ParentGeneration != parent.view.Generation || view.Generation == view.ParentGeneration {
		t.Fatalf("incorrect host view: %+v", view)
	}
	one, two := parent.steam.host.peers[0], parent.steam.host.peers[1]
	if view.Peers[0].Generation == view.Peers[1].Generation {
		t.Fatal("distinct peers share an approval")
	}
	seen := make(map[*guestSession]bool)
	for range 2 {
		select {
		case child := <-started:
			seen[child] = true
		case <-time.After(time.Second):
			t.Fatal("an authorized peer did not start verification")
		}
	}
	if !seen[one] || !seen[two] || a.counters["Steam host peers automatically authorized"] != 2 {
		t.Fatal("a repeated hello started another offer")
	}
	if _, err := a.changeGuestSessionWithExchange(h, guestSessionForm{
		Action: "end", Generation: one.view.Generation,
	}); err != nil {
		t.Fatal(err)
	}
	f.RX = []friendPacket{first}
	a.steamInviteBridge(h, f, now)
	if one.ctx.Err() == nil || two.ctx.Err() != nil || len(parent.steam.host.peers) != 2 ||
		a.guestSessionViewLocked(false).Generation != two.view.Generation {
		t.Fatal("declining one request changed another or reopened a declined request")
	}
	if _, err := a.changeGuestSessionWithExchange(h, guestSessionForm{
		Action: "approve", Generation: one.view.Generation,
	}); err == nil {
		t.Fatal("stale approval acted on another peer")
	}
	f.RX = nil
	f.Context = &steamInviteContext{World: "other", Phase: "loading", Epoch: steamTestID("d")}
	if v, _ := a.steamInviteBridge(h, f, now); v.HostActive || two.ctx.Err() != nil {
		t.Fatal("same-world loading cancelled the guest or left the listener active")
	}
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("e"), Target: strings.Repeat("a", 64)}
	a.steamInviteBridge(h, f, now)
	if a.guestSession == parent || two.ctx.Err() == nil || len(a.guestSessionViewLocked(false).Peers) != 0 {
		t.Fatal("world change kept the previous invitation")
	}
	f.RX = []friendPacket{first}
	changed, _ := a.steamInviteBridge(h, f, now)
	if len(changed.TX) != 1 {
		t.Fatal("stale request received no response")
	}
	if frame, ok := decodeSteamInviteFrame(changed.TX[0], now); !ok || frame.Kind != "stale" ||
		len(a.guestSessionViewLocked(false).Peers) != 0 {
		t.Fatal("stale request created a peer on the new world")
	}
	f.RX = nil
	if _, err := a.changeGuestSessionWithExchange(h, guestSessionForm{
		Action: "end", Generation: a.guestSession.view.Generation,
	}); err != nil {
		t.Fatal(err)
	}
	if v, _ := a.steamInviteBridge(h, f, now); v.HostActive {
		t.Fatal("listener ignored the player’s request to pause it")
	}
	f.Context.Epoch = steamTestID("f")
	if v, _ := a.steamInviteBridge(h, f, now); !v.HostActive {
		t.Fatal("listener stayed paused in a new world")
	}
	a.expireSteamHostPresenceLocked(now.Add(steamInvitePollMaxAge))
	if a.guestSession.view.Phase != "ended" {
		t.Fatal("old bridge observation kept the listener active")
	}
}

func TestSteamHostRoutesOffersAndAcksIndependently(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	a.steamHostOfferWorker = func(packExchangeHTTP, *guestSession) {}
	f.Pending = nil
	target := syncDigest([]byte(steamTestConnect))
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("b"), Target: target}
	for i, peer := range []string{steamTestHost, steamTestOther} {
		f.RX = []friendPacket{hostTestHello(peer, string(rune('1'+i)), target, now.Add(time.Minute))}
		a.steamInviteBridge(h, f, now)
	}
	children := a.guestSession.steam.host.peers
	for i, child := range children {
		child.view.Phase = "waiting"
		child.steam.tx = &friendPacket{ID: steamTestID(string(rune('a' + i))), Peer: child.steam.native.Peer}
	}
	f.RX = nil
	first, _ := a.steamInviteBridge(h, f, now)
	second, _ := a.steamInviteBridge(h, f, now)
	if len(first.TX) != 1 || len(second.TX) != 1 || first.TX[0].Peer == second.TX[0].Peer {
		t.Fatal("pending transmissions starved another peer")
	}
	f.Ack = []string{children[0].steam.tx.ID}
	v, _ := a.steamInviteBridge(h, f, now)
	if children[0].steam.tx != nil || children[1].steam.tx == nil ||
		len(v.TX) != 1 || v.TX[0].Peer != children[1].steam.native.Peer {
		t.Fatal("acknowledgment removed the wrong offer")
	}
}

func TestSteamHostRejectsInvalidHelloBeforeOffer(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	a.steamHostOfferWorker = func(packExchangeHTTP, *guestSession) {}
	f.Pending = nil
	target := syncDigest([]byte(steamTestConnect))
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("b"), Target: target}

	for _, packet := range []friendPacket{
		hostTestHello(f.Self, "1", target, now.Add(time.Minute)),
		hostTestHello(steamTestHost, "2", target, now.Add(-time.Second)),
		hostTestHello(steamTestHost, "3", strings.Repeat("b", 64), now.Add(time.Minute)),
	} {
		f.RX = []friendPacket{packet}
		a.steamInviteBridge(packExchangeHTTP{}, f, now)
		if len(a.guestSession.steam.host.peers) != 0 {
			t.Fatal("invalid hello opened a host request")
		}
	}
	if a.counters["Steam host peers automatically authorized"] != 0 {
		t.Fatal("invalid hello started an offer worker")
	}
}

func TestSteamHostRetryWaitsForPriorProofAndReauthorizesFreshHello(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	a.steamHostOfferWorker = func(packExchangeHTTP, *guestSession) {}
	f.Pending = nil
	target := syncDigest([]byte(steamTestConnect))
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("d"), Target: target}
	prior := hostTestHello(steamTestHost, "b", target, now.Add(time.Minute))
	f.RX = []friendPacket{prior}
	a.steamInviteBridge(h, f, now)
	parent := a.guestSession
	old := parent.steam.host.peers[0]
	old.view.Phase, old.workerDone = "running", false
	old.steam.lastProofUntil = now.Add(3 * time.Second).Unix()
	f.RX = []friendPacket{hostTestHello(steamTestOther, "c", target, now.Add(time.Minute))}
	a.steamInviteBridge(h, f, now)
	other := parent.steam.host.peers[1]
	next := hostTestHello(steamTestHost, "e", target, now.Add(time.Minute))
	f.RX = []friendPacket{next}
	if _, event := a.steamInviteBridge(h, f, now); event != "peer already pending" {
		t.Fatal("fresh hello displaced an active request")
	}
	a.completeGuestSession(old, nil)
	if _, event := a.steamInviteBridge(h, f, now); event != "peer already pending" {
		t.Fatal("a prior resume grant was still within its validity window")
	}
	now = now.Add(4 * time.Second)
	if view, event := a.steamInviteBridge(h, f, now); event != "peer authorized" || len(view.TX) != 0 {
		t.Fatal("a fresh invite did not begin verification after proof expiry")
	}
	if len(parent.steam.host.peers) != 2 || parent.steam.host.peers[0] != other || other.ctx.Err() != nil {
		t.Fatal("retry retired an unrelated peer")
	}
	replacement := parent.steam.host.peers[1]
	if replacement.view.Generation == old.view.Generation || replacement.view.Phase != "preparing" {
		t.Fatal("retry reused an approved generation")
	}
	f.RX = []friendPacket{prior}
	if _, event := a.steamInviteBridge(h, f, now); event != "retired host request rejected" {
		t.Fatal("previous request replay was accepted after the retry")
	}
}

func TestSteamGuestAdmissionRequiresGrantedInvitation(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	id := f.Pending.ID
	f.Context = &steamInviteContext{World: "other", Phase: "menu"}
	got, _ := a.steamInviteBridge(h, f, now)
	if len(got.TX) != 1 {
		t.Fatal("guest did not request the host’s world")
	}
	if frame, ok := decodeSteamInviteFrame(got.TX[0], now); !ok || frame.Kind != "hello" ||
		frame.Target != syncDigest([]byte(steamTestConnect)) {
		t.Fatal("guest request did not bind the invitation target")
	}
	s := a.guestSession
	steamTestMarkReady(s, f, "joining", now)
	steamTestGrantProof(t, a, &f, now)
	f.Pending, f.Applied = nil, []string{id}
	f.Context = &steamInviteContext{World: "other", Phase: "connected", Epoch: steamTestID("c"),
		Admitted: steamTestID("e")}
	a.steamInviteBridge(h, f, now)
	if s.view.Admission != "" {
		t.Fatal("an unrelated connected world counted as admission")
	}
	f.Applied, f.Context.Admitted = nil, id
	a.steamInviteBridge(h, f, now)
	if a.guestSessionViewLocked(false).Admission != "connected" {
		t.Fatal("the invited world was not confirmed")
	}
	f.Context.Epoch = steamTestID("f")
	a.steamInviteBridge(h, f, now)
	if a.guestSessionViewLocked(false).Admission != "disconnected" {
		t.Fatal("an earlier proof survived a world change")
	}
}

func TestSteamInviteRetiredPeerRequiresUpgrade(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	a.steamInviteBridge(h, f, now)
	invitation := f.Pending.ID
	offer := steamInviteFrame{Version: 1, Kind: "offer", ID: invitation, Expires: now.Add(time.Minute).Unix(),
		Code: "S-" + newPackInvite(), Manifest: strings.Repeat("d", 64)}
	f.RX = []friendPacket{*steamInvitePacket(steamTestOther, offer)}
	f.RX[0].ID = ""
	if _, event := a.steamInviteBridge(h, f, now); event != "frame rejected" ||
		a.guestSession.view.Phase != "waiting" {
		t.Fatal("an unrelated retired peer ended the guest’s invitation")
	}
	f.RX[0].Peer = steamTestHost
	if _, event := a.steamInviteBridge(h, f, now); event != "peer upgrade required" ||
		a.guestSession.view.Phase != "ended" || a.guestSession.view.Message != steamInviteUpgrade {
		t.Fatal("a retired host did not require an upgrade")
	}
	f.Pending = nil
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("c"),
		Target: syncDigest([]byte(steamTestConnect))}
	legacy := steamInviteFrame{Version: 1, Kind: "hello", ID: steamTestID("4"), Expires: now.Add(time.Minute).Unix()}
	f.RX = []friendPacket{*steamInvitePacket(steamTestHost, legacy)}
	f.RX[0].ID = ""
	view, event := a.steamInviteBridge(h, f, now)
	session := a.guestSessionViewLocked(false)
	if event != "peer upgrade required" || !view.HostActive || len(view.TX) != 0 ||
		len(session.Peers) != 0 || session.Message != steamInviteUpgrade {
		t.Fatal("a retired guest could request a session or did not receive upgrade guidance")
	}
}

func hostTestHello(peer, id, target string, expires time.Time) friendPacket {
	packet := steamInvitePacket(peer, steamInviteFrame{Version: steamInviteFrameVersion, Kind: "hello",
		ID: steamTestID(id), Target: target, Expires: expires.Unix()})
	packet.ID = ""
	return *packet
}
