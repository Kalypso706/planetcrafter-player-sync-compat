package desktop

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

func steamHostRetryFixture(t *testing.T) (*App, steamInviteBridgeForm, time.Time, *guestSession, *guestSession) {
	t.Helper()
	a, form, now := steamInviteFixture(t)
	a.steamHostOfferWorker = func(packExchangeHTTP, *guestSession) {}
	target := syncDigest([]byte(steamTestConnect))
	form.Pending = nil
	form.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("d"), Target: target}
	exchange := packExchangeHTTP{}
	for i, peer := range []string{steamTestHost, steamTestOther} {
		form.RX = []friendPacket{hostTestHello(peer, string(rune('1'+i)), target, now.Add(time.Minute))}
		if _, event := a.steamInviteBridge(exchange, form, now); event != "peer authorized" {
			t.Fatalf("could not arm peer fixture: %s", event)
		}
	}
	child, sibling := a.guestSession.steam.host.peers[0], a.guestSession.steam.host.peers[1]
	child.view.Phase = "waiting"
	i := child.steam
	i.manifest = syncDigest([]byte("test offer"))
	i.offer = &steamInviteFrame{
		Version: steamInviteFrameVersion, Kind: "offer", ID: i.native.ID, Expires: i.deadline.Unix(),
		Target: i.target, Epoch: i.hostEpoch, Manifest: i.manifest, Code: sessionCodePrefix + newPackInvite(),
	}
	i.tx = steamInvitePacket(i.native.Peer, *i.offer)
	return a, form, now, child, sibling
}

func TestSteamHostRetryNewTicketOrdering(t *testing.T) {
	a, form, now, child, sibling := steamHostRetryFixture(t)
	h := packExchangeHTTP{}
	target := form.Context.Target
	poll := func(peer, id, world string, expires time.Time) string {
		t.Helper()
		form.RX = []friendPacket{hostTestHello(peer, id, world, expires)}
		_, event := a.steamInviteBridge(h, form, now)
		return event
	}
	originalExpiry := now.Add(time.Minute)
	for _, tc := range []struct {
		peer, id, target, want string
		expiry                 time.Time
	}{
		{steamTestHost, "1", target, "altered host ticket rejected", originalExpiry.Add(time.Second)},
		{steamTestHost, "3", target, "older host ticket rejected", originalExpiry.Add(-time.Second)},
		{steamTestHost, "3", target, "peer already pending", originalExpiry},
		{steamTestHost, "3", strings.Repeat("a", 64), "stale invitation rejected", originalExpiry.Add(time.Second)},
		{steamTestOther, "3", target, "peer already pending", originalExpiry.Add(time.Second)},
	} {
		if got := poll(tc.peer, tc.id, tc.target, tc.expiry); got != tc.want || child.ctx.Err() != nil {
			t.Fatalf("unqualified hello changed the offer: got %q, want %q", got, tc.want)
		}
	}
	freshExpiry := originalExpiry.Add(time.Second)
	if got := poll(steamTestHost, "3", target, freshExpiry); got != "unanswered host offer superseded" ||
		child.ctx.Err() == nil || child.steam.tx != nil || child.steam.offer != nil || sibling.ctx.Err() != nil {
		t.Fatal("fresh hello did not retire only its unanswered offer")
	}
	a.mu.Lock()
	claimErr := a.claimSteamHostAnswerLocked(t.Context(), child, now)
	a.mu.Unlock()
	if !errors.Is(claimErr, errGuestSessionChanged) || child.steam.hostAnswerClaimed {
		t.Fatal("an answer claimed after cancellation could begin transfer")
	}
	if got := poll(steamTestHost, "1", target, originalExpiry); got != "retired host request rejected" {
		t.Fatalf("superseded ticket could still be replayed: %s", got)
	}
	if got := poll(steamTestHost, "3", target, freshExpiry); got != "peer already pending" {
		t.Fatalf("retry skipped cleanup: %s", got)
	}
	newestExpiry := freshExpiry.Add(time.Second)
	if got := poll(steamTestHost, "4", target, newestExpiry); got != "peer already pending" {
		t.Fatalf("a later retry interfered with cleanup: %s", got)
	}
	if got := poll(steamTestHost, "3", target, freshExpiry); got != "retired host request rejected" {
		t.Fatalf("the first successor was still eligible: %s", got)
	}
	if got := poll(steamTestHost, "4", target, newestExpiry.Add(time.Second)); got != "older host replacement ticket rejected" {
		t.Fatalf("a duplicate ticket changed its expiry: %s", got)
	}
	if got := poll(steamTestHost, "5", target, newestExpiry); got != "older host replacement ticket rejected" {
		t.Fatalf("a reordered same-expiry ticket displaced the retry: %s", got)
	}
	a.completeGuestSession(child, nil)
	if got := poll(steamTestHost, "4", target, newestExpiry); got != "peer authorized" {
		t.Fatalf("retry did not authorize after cleanup: %s", got)
	}
	children := a.guestSession.steam.host.peers
	if len(children) != 2 || children[0] != sibling || children[1].view.Generation == child.view.Generation ||
		children[1].steam.native.ID != steamTestID("4") || children[1].steam.hostAnswerClaimed ||
		children[1].steam.offer != nil || children[1].view.ReadyUntil != 0 ||
		a.counters["Steam unanswered host offers superseded"] != 1 ||
		a.counters["Steam host peers automatically authorized"] != 3 {
		t.Fatal("retry reused the old generation or authorization, or touched another peer")
	}
}

func TestSteamHostRetryPreservesClaimedAnswer(t *testing.T) {
	a, form, now, child, sibling := steamHostRetryFixture(t)
	a.mu.Lock()
	err := a.claimSteamHostAnswerLocked(t.Context(), child, now)
	a.mu.Unlock()
	if err != nil || !child.steam.hostAnswerClaimed {
		t.Fatal("a valid answer did not reserve the transfer")
	}
	form.RX = []friendPacket{hostTestHello(steamTestHost, "3", form.Context.Target, now.Add(2*time.Minute))}
	if _, event := a.steamInviteBridge(packExchangeHTTP{}, form, now); event != "peer already pending" ||
		child.ctx.Err() != nil || sibling.ctx.Err() != nil ||
		a.counters["Steam unanswered host offers superseded"] != 0 {
		t.Fatal("fresh ticket interrupted a claimed transfer or changed another peer")
	}
}

func TestSteamHostRetryAfterLoopbackReviewFailure(t *testing.T) {
	host, root := newGuestSessionFixture(t, "host")
	library, _, err := loadPackLibrary(host.dir)
	if err != nil {
		t.Fatal(err)
	}
	proof, _, err := snapshotSteamHostInventory(t.Context(), root.Name(), "manual", library.Activations[root.Name()].Active.Items)
	if err != nil {
		t.Fatal(err)
	}
	var loaded []string
	for hash := range proof.expected {
		loaded = append(loaded, hash)
	}
	hub, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(hub.PublicHandler())
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
	defer cancel()
	host.sessionParent = ctx
	h := packExchangeHTTP{base: server.URL, client: server.Client()}
	target := syncDigest([]byte(steamTestConnect))
	form := steamInviteBridgeForm{
		Protocol: steamInviteBridgeProtocol, Session: steamTestID("a"), Self: steamTestHost, Loaded: loaded,
		Context: &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("b"), Target: target},
	}
	poll := func() steamInviteBridgeView {
		t.Helper()
		now := time.Now()
		host.mu.Lock()
		host.gameOpen = true
		host.bindings = bindingView{Status: "ready", Session: form.Session, Generated: now.Unix()}
		host.mu.Unlock()
		view, _ := host.steamInviteBridge(h, form, now)
		return view
	}
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	awaitOffer := func(ticket string, expiry time.Time) steamInviteFrame {
		t.Helper()
		form.RX = []friendPacket{hostTestHello(steamTestGuest, ticket, target, expiry)}
		for ctx.Err() == nil {
			view := poll()
			for _, packet := range view.TX {
				frame, ok := decodeSteamInviteFrame(packet, time.Now())
				if ok && frame.Kind == "offer" && frame.ID == steamTestID(ticket) && packet.Peer == steamTestGuest {
					form.Ack, form.RX = []string{packet.ID}, nil
					poll()
					form.Ack = nil
					return frame
				}
			}
			select {
			case <-ctx.Done():
			case <-tick.C:
			}
		}
		t.Fatalf("Steam ticket %s did not receive a new offer", ticket)
		return steamInviteFrame{}
	}
	firstExpiry := time.Now().Add(5 * time.Minute)
	first := awaitOffer("1", firstExpiry)
	refused := sessionJoin(ctx, h, first.Code, sessionGuestHooks{
		LocalOnly: true,
		Review: func(context.Context, sessionManifest) ([]string, error) {
			return nil, errSessionMenuLocalInvite
		},
		Prepare: func(context.Context, sessionManifest, map[string][]byte) (sessionPrepared, error) {
			t.Error("the refused offer reached file preparation")
			return sessionPrepared{}, errSessionData
		},
	})
	if !errors.Is(refused, errSessionMenuLocalInvite) {
		t.Fatalf("guest failed to reject the first offer at review: %v", refused)
	}
	host.mu.Lock()
	previous := host.guestSession.steam.host.peers[0]
	unclaimed := previous.view.Phase == "waiting" && !previous.steam.hostAnswerClaimed && !previous.workerDone
	host.mu.Unlock()
	if !unclaimed {
		t.Fatal("guest review rejection did not leave a published unanswered offer")
	}
	second := awaitOffer("2", firstExpiry.Add(10*time.Second))
	if first.Code == second.Code {
		t.Fatal("the Steam retry reused the first one-time offer")
	}
	joined := make(chan struct{}, 1)
	guestResult := make(chan error, 1)
	go func() {
		guestResult <- sessionJoin(ctx, h, second.Code, sessionGuestHooks{
			LocalOnly: true,
			Review:    func(context.Context, sessionManifest) ([]string, error) { return nil, nil },
			Prepare: func(context.Context, sessionManifest, map[string][]byte) (sessionPrepared, error) {
				return sessionPrepared{RuntimeDigest: strings.Repeat("d", 64)}, nil
			},
			Ready: func(sessionReceipt) { joined <- struct{}{} },
		})
	}()
	guestReady := false
	for ctx.Err() == nil {
		poll()
		host.mu.Lock()
		current := host.guestSession.steam.host.peers[0]
		ready := current != previous && current.view.Generation != previous.view.Generation &&
			current.steam.hostAnswerClaimed && current.view.Phase == "running" &&
			previous.workerDone && previous.ctx.Err() != nil &&
			host.counters["Steam unanswered host offers superseded"] == 1
		host.mu.Unlock()
		if ready && guestReady {
			cancel()
			return
		}
		select {
		case <-joined:
			guestReady = true
		case err := <-guestResult:
			t.Fatalf("the new Steam offer ended before readiness: %v", err)
		case <-ctx.Done():
		case <-tick.C:
		}
	}
	t.Fatal("the fresh Steam retry did not complete signed loopback readiness")
}
