package desktop

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSteamHostPreparationFailureRepliesUntilAcknowledged(t *testing.T) {
	host, hostForm, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	host.steamHostOfferWorker = func(packExchangeHTTP, *guestSession) {}
	guest, guestForm, _ := steamInviteFixture(t)
	hostForm.Pending = nil
	hostForm.Self = steamTestHost
	target := syncDigest([]byte(guestForm.Pending.Connect))
	hostForm.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("c"), Target: target}
	hello, _ := guest.steamInviteBridge(h, guestForm, now)
	if len(hello.TX) != 1 {
		t.Fatal("guest did not request the Steam invitation")
	}
	packet := hello.TX[0]
	packet.ID, packet.Peer = "", steamTestGuest
	hostForm.RX = []friendPacket{packet}
	host.steamInviteBridge(h, hostForm, now)
	child := host.guestSession.steam.host.peers[0]
	host.completeGuestSession(child, errors.New("host diagnostic containing local file details"))
	if child.view.Phase != "failed" || !child.workerDone {
		t.Fatal("host did not retain its local preparation failure")
	}
	hostForm.RX = nil
	reply, _ := host.steamInviteBridge(h, hostForm, now)
	withoutAck, _ := host.steamInviteBridge(h, hostForm, now)
	if len(reply.TX) != 1 || len(withoutAck.TX) != 1 || withoutAck.TX[0] != reply.TX[0] {
		t.Fatal("unacknowledged failure did not stay queued")
	}
	payload, ok := decodeSteamInviteFrame(reply.TX[0], now)
	want := steamInviteFrame{Version: steamInviteFrameVersion, Kind: "unavailable", ID: guestForm.Pending.ID,
		Expires: child.steam.deadline.Unix(), Target: target}
	if !ok || reply.TX[0].Peer != steamTestGuest || payload != want {
		t.Fatalf("failure response was incomplete or carried private details: %+v", payload)
	}
	hostForm.Ack = []string{reply.TX[0].ID}
	if acked, _ := host.steamInviteBridge(h, hostForm, now); len(acked.TX) != 0 {
		t.Fatal("acknowledged failure stayed queued")
	}
	hostForm.Ack, hostForm.RX = nil, []friendPacket{packet}
	again, _ := host.steamInviteBridge(h, hostForm, now)
	if len(again.TX) != 1 || again.TX[0].ID == reply.TX[0].ID ||
		host.counters["Steam host peers automatically authorized"] != 1 {
		t.Fatal("duplicate hello omitted the failed response or reopened its worker")
	}
	guestForm.RX = append([]friendPacket(nil), again.TX[0])
	guestForm.RX[0].ID, guestForm.RX[0].Peer = "", steamTestHost
	got, event := guest.steamInviteBridge(h, guestForm, now)
	if event != "host preparation failed" || got.Decision == nil || got.Decision.Action != "cancel" ||
		got.Decision.ID != guestForm.Pending.ID || guest.guestSession.view.Phase != "failed" ||
		guest.guestSession.view.Message != steamInviteHostFailed || guest.guestSession.ctx.Err() == nil {
		t.Fatalf("guest did not leave the wait and cancel its failed invitation: event=%s, phase=%s", event, guest.guestSession.view.Phase)
	}
	guestForm.RX = nil
	guestForm.Pending.ID = steamTestID("d")
	fresh, _ := guest.steamInviteBridge(h, guestForm, now)
	if len(fresh.TX) != 1 || guest.guestSession.view.Phase != "waiting" {
		t.Fatal("guest could not accept a fresh invitation")
	}
	freshPacket := fresh.TX[0]
	freshPacket.ID, freshPacket.Peer = "", steamTestGuest
	hostForm.RX = []friendPacket{freshPacket}
	if _, event := host.steamInviteBridge(h, hostForm, now); event != "peer authorized" ||
		host.counters["Steam host peers automatically authorized"] != 2 {
		t.Fatal("host could not authorize a fresh invitation")
	}
}

func TestSteamGuestIgnoresUnavailableOutsideItsWaitingRequest(t *testing.T) {
	now := time.Now()
	valid := steamInviteFrame{Version: steamInviteFrameVersion, Kind: "unavailable", ID: steamTestID("b"),
		Expires: now.Add(time.Minute).Unix(), Target: syncDigest([]byte(steamTestConnect))}
	for _, test := range []struct {
		name, peer, phase string
		edit              func(*steamInviteFrame)
	}{
		{name: "wrong peer", peer: steamTestOther},
		{name: "wrong ticket", edit: func(f *steamInviteFrame) { f.ID = steamTestID("c") }},
		{name: "wrong target", edit: func(f *steamInviteFrame) { f.Target = strings.Repeat("f", 64) }},
		{name: "expired", edit: func(f *steamInviteFrame) { f.Expires = now.Unix() }},
		{name: "after guest accepted the offer", phase: "preparing"},
		{name: "extra transfer code", edit: func(f *steamInviteFrame) { f.Code = "unexpected" }},
		{name: "extra manifest", edit: func(f *steamInviteFrame) { f.Manifest = strings.Repeat("f", 64) }},
		{name: "extra epoch", edit: func(f *steamInviteFrame) { f.Epoch = steamTestID("d") }},
		{name: "extra nonce", edit: func(f *steamInviteFrame) { f.Nonce = steamTestID("d") }},
		{name: "unexpected sharing flag", edit: func(f *steamInviteFrame) { f.RequireShare = true }},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, f, _ := steamInviteFixture(t)
			h := packExchangeHTTP{}
			a.steamInviteBridge(h, f, now)
			if test.phase != "" {
				a.guestSession.view.Phase = test.phase
			}
			phase := a.guestSession.view.Phase
			frame := valid
			if test.edit != nil {
				test.edit(&frame)
			}
			peer := test.peer
			if peer == "" {
				peer = steamTestHost
			}
			packet := steamInvitePacket(peer, frame)
			packet.ID = ""
			f.RX = []friendPacket{*packet}
			view, _ := a.steamInviteBridge(h, f, now)
			if view.Decision != nil || a.guestSession.view.Phase != phase ||
				a.guestSession.ctx.Err() != nil || a.counters["Steam host preparation failures received"] != 0 {
				t.Fatal("invalid or late response interrupted the current invitation")
			}
		})
	}
}
