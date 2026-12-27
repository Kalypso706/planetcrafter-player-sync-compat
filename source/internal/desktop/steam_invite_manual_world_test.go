package desktop

import (
	"testing"
	"time"
)

func steamGuestManualWorld() *steamInviteContext {
	return &steamInviteContext{World: "other", Phase: "connected", Epoch: steamTestID("9")}
}

func TestSteamGuestManualWorldSupersedesDelayedOffer(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	hello, _ := a.steamInviteBridge(h, f, now)
	s := a.guestSession
	if !s.steam.observedMenu || len(hello.TX) != 1 {
		t.Fatal("fixture did not hold the invite at the game menu")
	}
	offer := steamInviteFrame{
		Version: steamInviteFrameVersion, Kind: "offer", ID: f.Pending.ID,
		Expires: now.Add(time.Minute).Unix(), Manifest: syncDigest([]byte("fixture")),
		Code: sessionCodePrefix + newPackInvite(), Target: s.steam.target, Epoch: steamTestID("e"),
	}
	steamTestDeliver(&f, steamTestHost, offer)
	f.Context = steamGuestManualWorld()
	reply, outcome := a.steamInviteBridge(h, f, now.Add(13*time.Second))
	if outcome != "guest invitation superseded by connected world" || reply.Decision == nil ||
		reply.Decision.Action != "cancel" || reply.Decision.steamInviteNative != *f.Pending ||
		len(reply.TX) != 0 {
		t.Fatal("a late host offer proceeded after the guest entered a world")
	}
	if s.view.Phase != "ended" || s.view.Admission != "" || s.steam.resumed ||
		s.steam.manifest != "" || s.steam.native.Connect != "" || s.ctx.Err() == nil || !s.workerDone {
		t.Fatal("the delayed offer started its worker or claimed world admission")
	}
	life := a.lifecycleLocked(now.Add(13 * time.Second))
	if life.Role != "guest" || life.Phase != "connected" || life.Source != "game" ||
		a.bindingRetiredLocked(f.Session) || a.runtimeRoot != "" || !a.gameOpen {
		t.Fatal("ending the old invitation disturbed the manually connected game")
	}
	// The bridge may continue reporting the original ticket across menu return.
	// Both polls must cancel that ticket without reopening the workflow.
	for _, context := range []*steamInviteContext{steamGuestManualWorld(), {World: "other", Phase: "menu"}} {
		f.Context = context
		again, _ := a.steamInviteBridge(h, f, now.Add(14*time.Second))
		if again.Decision == nil || again.Decision.Action != "cancel" || len(again.TX) != 0 || a.guestSession != s {
			t.Fatal("repeat poll reopened the superseded invitation")
		}
	}
	if a.counters["Steam guest invitations superseded by connected world"] != 1 {
		t.Fatal("duplicate polls counted as a second supersession")
	}
	f.Pending = &steamInviteNative{ID: steamTestID("c"), Peer: steamTestHost, Connect: steamTestConnect}
	f.RX = nil
	next, _ := a.steamInviteBridge(h, f, now.Add(15*time.Second))
	if next.Decision != nil || len(next.TX) != 1 || a.guestSession == s {
		t.Fatal("superseded invite blocked a fresh invitation after returning to the menu")
	}
}

func TestSteamGuestCancellationWinsWhileHostWorldBegins(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	a.steamInviteBridge(h, f, now)
	s := a.guestSession
	s.view.Phase = "syncing"
	f.Cancelled, f.Pending = []string{f.Pending.ID}, nil
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("e"),
		Target: syncDigest([]byte(steamTestConnect))}
	reply, step := a.steamInviteBridge(h, f, now)
	if step != "cancelled" || reply.Decision != nil || reply.HostActive || s.ctx.Err() == nil ||
		s.view.Phase != "ended" || a.bindings.Session != f.Session || a.bindingRetiredLocked(f.Session) {
		t.Fatal("manual host start did not retire the syncing invitation")
	}
}

func TestSteamGuestManualWorldRequiresBoundMenuAndNoInvitationProof(t *testing.T) {
	for _, test := range []struct {
		name string
		edit func(*App, *guestSession, *steamInviteBridgeForm)
	}{
		{"already in a world on receipt", func(_ *App, s *guestSession, _ *steamInviteBridgeForm) {
			s.steam.observedMenu = false
		}},
		{"loading", func(_ *App, _ *guestSession, f *steamInviteBridgeForm) { f.Context.Phase = "loading" }},
		{"joining", func(_ *App, _ *guestSession, f *steamInviteBridgeForm) { f.Context.Phase = "joining" }},
		{"unknown", func(_ *App, _ *guestSession, f *steamInviteBridgeForm) { f.Context.Phase = "unknown" }},
		{"no epoch", func(_ *App, _ *guestSession, f *steamInviteBridgeForm) { f.Context.Epoch = "" }},
		{"stale binding", func(a *App, _ *guestSession, _ *steamInviteBridgeForm) { a.bindings.Stale = true }},
		{"different process", func(a *App, _ *guestSession, f *steamInviteBridgeForm) {
			f.Session = steamTestID("f")
			a.bindings.Session = f.Session
		}},
		{"different Steam account", func(_ *App, _ *guestSession, f *steamInviteBridgeForm) { f.Self = steamTestOther }},
		{"different invitation", func(_ *App, _ *guestSession, f *steamInviteBridgeForm) { f.Pending.ID = steamTestID("c") }},
		{"grant issued", func(_ *App, s *guestSession, f *steamInviteBridgeForm) { s.steam.grantGame = f.Session }},
		{"challenge issued", func(_ *App, s *guestSession, f *steamInviteBridgeForm) { s.steam.proofGame = f.Session }},
		{"native application reported", func(_ *App, _ *guestSession, f *steamInviteBridgeForm) {
			f.Applied = []string{f.Pending.ID}
		}},
		{"admitted ticket reported", func(_ *App, _ *guestSession, f *steamInviteBridgeForm) { f.Context.Admitted = f.Pending.ID }},
		{"running temporary profile", func(a *App, s *guestSession, _ *steamInviteBridgeForm) {
			s.stage = sessionStage{Root: "active temporary profile", launched: true}
			a.runtimeRoot = s.stage.Root
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, f, now := steamInviteFixture(t)
			h := packExchangeHTTP{}
			a.steamInviteBridge(h, f, now)
			s := a.guestSession
			f.Context = steamGuestManualWorld()
			test.edit(a, s, &f)
			a.steamInviteBridge(h, f, now)
			if s.ctx.Err() != nil || s.view.Phase != "waiting" ||
				a.counters["Steam guest invitations superseded by connected world"] != 0 {
				t.Fatal("insufficient evidence retired the pending invitation")
			}
		})
	}
}

func TestSteamGuestDelayedReplyStatusPreservesHelloRetries(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	first, _ := a.steamInviteBridge(h, f, now)
	if len(first.TX) != 1 {
		t.Fatal("initial hello was not issued")
	}
	s := a.guestSession
	a.steamInviteBridge(h, f, now.Add(steamGuestReplyNoticeAfter-time.Second))
	if s.steam.waitingNotice {
		t.Fatal("waiting notice fired before the threshold")
	}
	late := now.Add(steamGuestReplyNoticeAfter)
	retry, _ := a.steamInviteBridge(h, f, late)
	if s.view.Phase != "waiting" || s.view.Message != steamGuestReplyNotice ||
		len(retry.TX) != 1 || retry.TX[0].ID != first.TX[0].ID || retry.Decision != nil {
		t.Fatal("the notice interrupted the held hello or implied admission")
	}
	f.Ack = []string{retry.TX[0].ID}
	retry, _ = a.steamInviteBridge(h, f, late.Add(time.Second))
	if len(retry.TX) != 1 || !s.steam.nextHello.After(late.Add(time.Second)) ||
		a.counters["Temporary session still waiting for host reply"] != 1 {
		t.Fatal("hello retry stopped or delay notice repeated after acknowledgment")
	}
}
