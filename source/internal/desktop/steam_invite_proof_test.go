package desktop

import (
	"strings"
	"testing"
	"time"
)

func steamTestMarkReady(s *guestSession, f steamInviteBridgeForm, phase string, now time.Time) {
	s.view.Phase, s.view.ReadyUntil = phase, now.Add(time.Minute).Unix()
	s.steam.tx = nil
	s.steam.manifest, s.steam.hostEpoch = strings.Repeat("d", 64), steamTestID("c")
	s.steam.expected = map[string]bool{f.Loaded[0]: true}
}

func steamTestChallenge(t *testing.T, a *App, f steamInviteBridgeForm, now time.Time) steamInviteFrame {
	t.Helper()
	v, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if v.Decision != nil || len(v.TX) != 1 {
		t.Fatal("guest did not wait for a challenge response")
	}
	frame, ok := decodeSteamInviteFrame(v.TX[0], now)
	if !ok || frame.Kind != "challenge" || frame.Nonce == "" {
		t.Fatal("guest did not request fresh host evidence")
	}
	return frame
}

func steamTestDeliver(f *steamInviteBridgeForm, peer string, frame steamInviteFrame) {
	packet := *steamInvitePacket(peer, frame)
	packet.ID = ""
	f.RX = []friendPacket{packet}
}

func steamTestGrantProof(t *testing.T, a *App, f *steamInviteBridgeForm, now time.Time) steamInviteBridgeView {
	t.Helper()
	frame := steamTestChallenge(t, a, *f, now)
	frame.Kind = "proof"
	steamTestDeliver(f, steamTestHost, frame)
	v, _ := a.steamInviteBridge(packExchangeHTTP{}, *f, now)
	f.RX = nil
	if v.Decision == nil || v.Decision.Action != "resume" || v.Decision.ProofExpires <= now.Unix() {
		t.Fatal("fresh matching host proof did not authorize the guest")
	}
	return v
}

func TestSteamInviteProofRequiresSameProcessAndOneUse(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	a.steamInviteBridge(h, f, now)
	s := a.guestSession
	steamTestMarkReady(s, f, "joining", now)
	frame := steamTestChallenge(t, a, f, now)
	frame.Kind = "proof"
	for _, bad := range []struct {
		peer string
		edit func(*steamInviteFrame)
	}{
		{steamTestOther, func(*steamInviteFrame) {}},
		{steamTestHost, func(f *steamInviteFrame) { f.Target = strings.Repeat("e", 64) }},
		{steamTestHost, func(f *steamInviteFrame) { f.Epoch = steamTestID("d") }},
		{steamTestHost, func(f *steamInviteFrame) { f.Manifest = strings.Repeat("e", 64) }},
		{steamTestHost, func(f *steamInviteFrame) { f.Nonce = steamTestID("d") }},
		{steamTestHost, func(f *steamInviteFrame) { f.ID = steamTestID("d") }},
		{steamTestHost, func(f *steamInviteFrame) { f.Expires = now.Unix() }},
	} {
		wrong := frame
		bad.edit(&wrong)
		steamTestDeliver(&f, bad.peer, wrong)
		if v, _ := a.steamInviteBridge(h, f, now); v.Decision != nil {
			t.Fatal("a mismatched or expired proof authorized a guest")
		}
	}
	steamTestDeliver(&f, steamTestHost, frame)
	f.Context.Phase = "solo"
	if v, _ := a.steamInviteBridge(h, f, now); v.Decision != nil {
		t.Fatal("proof authorized a running world")
	}
	f.Context.Phase = "menu"
	if v, _ := a.steamInviteBridge(h, f, now); v.Decision != nil {
		t.Fatal("old proof authorized a guest after context changed")
	}
	f.RX = nil
	v := steamTestGrantProof(t, a, &f, now)
	if again, _ := a.steamInviteBridge(h, f, now); again.Decision != nil {
		t.Fatal("resume permission was repeated before acknowledgment")
	}
	f.Pending, f.Applied = nil, []string{v.Decision.ID}
	if expired, _ := a.steamInviteBridge(h, f, time.Unix(v.Decision.ProofExpires, 0)); expired.Decision != nil ||
		s.view.Phase != "ended" || s.steam.resumed {
		t.Fatal("an expired grant was accepted")
	}
}

func TestSteamInviteHostProofRequiresApprovedLivePeer(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	// This fixture supplies the worker's verification and receipt evidence
	// directly so each proof check runs at a deterministic phase.
	a.steamHostOfferWorker = func(packExchangeHTTP, *guestSession) {}
	f.Pending = nil
	target := syncDigest([]byte(steamTestConnect))
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("d"), Target: target}
	f.RX = []friendPacket{hostTestHello(steamTestHost, "b", target, now.Add(time.Minute))}
	a.steamInviteBridge(h, f, now)
	child := a.guestSession.steam.host.peers[0]
	child.steam.manifest = strings.Repeat("e", 64)
	child.steam.expected = map[string]bool{f.Loaded[0]: true}
	frame := steamInviteFrame{Version: steamInviteFrameVersion, Kind: "challenge", ID: child.steam.native.ID,
		Target: target, Epoch: f.Context.Epoch, Manifest: child.steam.manifest, Nonce: steamTestID("e"),
		Expires: now.Add(steamProofLifetime).Unix()}
	steamTestDeliver(&f, steamTestHost, frame)
	if v, _ := a.steamInviteBridge(h, f, now); len(v.TX) != 0 {
		t.Fatal("unapproved guest received host proof")
	}
	child.view.Phase, child.view.ReadyUntil = "running", now.Add(time.Minute).Unix()
	steamTestDeliver(&f, steamTestOther, frame)
	if v, _ := a.steamInviteBridge(h, f, now); len(v.TX) != 0 {
		t.Fatal("unrelated peer received host proof")
	}
	steamTestDeliver(&f, steamTestHost, frame)
	wrong := f
	wrong.Loaded = []string{strings.Repeat("c", 64)}
	if v, _ := a.steamInviteBridge(h, wrong, now); len(v.TX) != 0 {
		t.Fatal("changed loaded files received host proof")
	}
	v, _ := a.steamInviteBridge(h, f, now)
	if len(v.TX) != 1 {
		t.Fatal("approved live guest did not receive proof")
	}
	reply, ok := decodeSteamInviteFrame(v.TX[0], now)
	if !ok || reply.Kind != "proof" || reply.Nonce != frame.Nonce || reply.Epoch != frame.Epoch {
		t.Fatal("host proof was not bound to the request")
	}
	f.Context.Epoch = steamTestID("f")
	v, _ = a.steamInviteBridge(h, f, now)
	if len(v.TX) != 1 {
		t.Fatal("world change did not answer stale challenge")
	}
	reply, ok = decodeSteamInviteFrame(v.TX[0], now)
	if !ok || reply.Kind != "stale" {
		t.Fatal("the host proved availability after its world changed")
	}
}
