package desktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSteamGuestDepartureRequiresMatchingAdmittedMenu(t *testing.T) {
	for _, tc := range []struct {
		name, phase, viewPhase                         string
		wrongGame, wrongAccount, unconfirmed, returned bool
	}{
		{name: "matching menu after admission", phase: "menu", viewPhase: "ended", returned: true},
		{name: "another process", phase: "menu", viewPhase: "running", wrongGame: true},
		{name: "another account", phase: "menu", viewPhase: "running", wrongAccount: true},
		{name: "loading", phase: "loading", viewPhase: "running"},
		{name: "menu before admission", phase: "menu", viewPhase: "failed", unconfirmed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, form, guest, now := steamAdmittedFixture(t)
			form.Context = &steamInviteContext{World: "other", Phase: tc.phase}
			if tc.wrongGame {
				form.Session = steamTestID("e")
			}
			if tc.wrongAccount {
				form.Self = steamTestOther
			}
			a.mu.Lock()
			if tc.unconfirmed {
				guest.steam.admitted, guest.view.Admission = "", ""
				guest.steam.joinObserved = true
			}
			a.finishSteamGuestAtMenuLocked(guest, form, now)
			view := guest.view
			a.mu.Unlock()
			if view.Phase != tc.viewPhase || view.ReturnedToMenu != tc.returned ||
				(guest.ctx.Err() != nil) != (tc.viewPhase != "running") {
				t.Fatalf("menu poll produced phase %q, returned=%v, error=%v", view.Phase, view.ReturnedToMenu, guest.ctx.Err())
			}
		})
	}
}

func TestSteamHostDepartureEndsOnlyVerifiedChildAndAllowsReinvite(t *testing.T) {
	a, form, now, child, sibling := steamHostRetryFixture(t)
	parent := a.guestSession
	a.mu.Lock()
	if err := a.claimSteamHostAnswerLocked(t.Context(), child, now); err != nil {
		a.mu.Unlock()
		t.Fatal(err)
	}
	child.view.Phase, child.view.ReadyUntil = "running", now.Add(time.Minute).Unix()
	// The short admission proof may already have expired when the guest leaves.
	child.steam.lastProofUntil = now.Add(-time.Second).Unix()
	a.mu.Unlock()
	for _, tc := range []struct {
		name  string
		alter func()
		undo  func()
	}{
		{"unclaimed answer", func() { child.steam.hostAnswerClaimed = false }, func() { child.steam.hostAnswerClaimed = true }},
		{"unverified receipt", func() { child.view.ReadyUntil = 0 }, func() { child.view.ReadyUntil = now.Add(time.Minute).Unix() }},
		{"proof never issued", func() { child.steam.lastProofUntil = 0 }, func() { child.steam.lastProofUntil = now.Add(-time.Second).Unix() }},
		{"another host epoch", func() { a.steamInvitePresence.context.Epoch = steamTestID("f") }, func() { a.steamInvitePresence.context.Epoch = form.Context.Epoch }},
		{"another host account", func() { a.steamInvitePresence.self = steamTestOther }, func() { a.steamInvitePresence.self = form.Self }},
		{"paused parent", func() { parent.steam.host.paused = true }, func() { parent.steam.host.paused = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a.mu.Lock()
			defer a.mu.Unlock()
			tc.alter()
			defer tc.undo()
			if a.acceptSteamGuestDepartureLocked(child, now) || child.view.Phase != "running" {
				t.Fatal("unqualified leave ended the child")
			}
		})
	}

	a.mu.Lock()
	accepted := a.acceptSteamGuestDepartureLocked(child, now)
	replayed := a.acceptSteamGuestDepartureLocked(child, now)
	projected := a.guestSessionViewLocked(false)
	a.mu.Unlock()
	if !accepted || replayed || child.view.Phase != "ended" || child.workerDone || child.ctx.Err() != nil ||
		parent.view.Phase != "steamWaiting" || parent.ctx.Err() != nil || sibling.ctx.Err() != nil ||
		projected.Generation != sibling.view.Generation || len(projected.Peers) != 1 {
		t.Fatalf("departure changed another session or left the ended child projected: %+v", projected)
	}
	form.RX = []friendPacket{hostTestHello(steamTestHost, "3", form.Context.Target, now.Add(2*time.Minute))}
	if _, event := a.steamInviteBridge(packExchangeHTTP{}, form, now); event != "peer already pending" {
		t.Fatalf("new invite bypassed departure cleanup: %q", event)
	}
	a.completeGuestSession(child, nil)
	if reply, event := a.steamInviteBridge(packExchangeHTTP{}, form, now); event != "peer authorized" || !reply.HostActive {
		t.Fatalf("fresh same-host ticket failed after cleanup: %q", event)
	}
	peers := parent.steam.host.peers
	if a.guestSession != parent || len(peers) != 2 || peers[0] != sibling || peers[1].view.Generation == child.view.Generation {
		t.Fatal("new ticket changed the listener or a different guest")
	}
}

func TestSteamGuestDepartureAfterTicketExpiryAndGameDisconnect(t *testing.T) {
	const playTime = 25 * time.Minute
	h := packExchangeHTTP{}
	guestApp, guestForm, guest, admitted := steamAdmittedFixture(t)
	guest.view.ReadyUntil = admitted.Add(sessionLifetime).Unix()
	lateGuestPoll := admitted.Add(playTime)
	guestApp.bindings.Generated = lateGuestPoll.Unix()
	guestForm.Context = &steamInviteContext{World: "other", Phase: "unknown"}
	if reply, event := guestApp.steamInviteBridge(h, guestForm, lateGuestPoll); !reply.Armed || event != "guest disconnected" ||
		guest.view.Phase != "running" || guest.view.Admission != "disconnected" || guest.view.ReturnedToMenu || guest.steam.admitted == "" {
		t.Fatalf("the first disconnected game poll did not preserve the admission evidence: %q", event)
	}
	guestForm.Context.Phase = "menu"
	guestApp.steamInviteBridge(h, guestForm, lateGuestPoll.Add(time.Second))
	if guest.view.Phase != "ended" || guest.view.Admission != "disconnected" || !guest.view.ReturnedToMenu ||
		guest.ctx.Err() == nil || guestApp.counters["Steam guests returned to menu after disconnect"] != 1 {
		t.Fatal("the admitted guest did not confirm the return to menu after disconnect")
	}

	hostApp, hostForm, invitation, child, _ := steamHostRetryFixture(t)
	parent := hostApp.guestSession
	hostApp.mu.Lock()
	err := hostApp.claimSteamHostAnswerLocked(t.Context(), child, invitation)
	child.view.Phase, child.view.ReadyUntil = "running", invitation.Add(sessionLifetime).Unix()
	child.steam.expected = map[string]bool{hostForm.Loaded[0]: true}
	hostApp.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	steamTestDeliver(&hostForm, child.steam.native.Peer, steamInviteFrame{
		Version: steamInviteFrameVersion, Kind: "challenge", ID: child.steam.native.ID,
		Target: hostForm.Context.Target, Epoch: hostForm.Context.Epoch, Manifest: child.steam.manifest,
		Nonce: steamTestID("e"), Expires: invitation.Add(steamProofLifetime).Unix(),
	})
	if reply, _ := hostApp.steamInviteBridge(h, hostForm, invitation); len(reply.TX) != 1 || child.steam.lastProofUntil == 0 {
		t.Fatal("host did not issue the admission proof")
	}
	hostForm.RX = nil
	lateHostPoll := invitation.Add(playTime)
	hostApp.bindings.Generated = lateHostPoll.Unix()
	if reply, _ := hostApp.steamInviteBridge(h, hostForm, lateHostPoll); !reply.HostActive || child.view.Phase != "running" {
		t.Fatal("host retired a running child when its original ticket expired")
	}
	hostApp.mu.Lock()
	accepted := hostApp.acceptSteamGuestDepartureLocked(child, lateHostPoll)
	hostApp.mu.Unlock()
	if !accepted || child.view.Phase != "ended" || parent.view.Phase != "steamWaiting" || parent.ctx.Err() != nil {
		t.Fatal("host did not accept a departure on the current receipt after the ticket and proof expired")
	}
}

func TestSteamGuestDeparturePairedSessions(t *testing.T) {
	manifest := sessionManifest{Files: []sessionFile{
		sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t)),
		sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL()),
	}}
	exchange := steamReturnExchange(t)
	for _, tc := range []struct {
		name                                          string
		hostSupports, guestSupports, returns, accepts bool
		wantHostErr                                   error
		wantGuestAudit, wantHostAudit                 string
	}{
		{"negotiated", true, true, true, true, nil, "guest departure acknowledged", "guest departure accepted"},
		{"no issued proof", true, true, true, false, errSessionLink, "guest departure acknowledgment timed out", "guest departure state rejected"},
		{"legacy host", false, true, true, true, errSessionLink, "guest departure omitted for legacy peer", ""},
		{"legacy guest", true, false, true, true, errSessionLink, "", "guest departure capability unavailable"},
		{"abrupt link", true, true, false, true, errSessionLink, "", "guest departure capability negotiated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
			defer cancel()
			guestCtx, stopGuest := context.WithCancel(ctx)
			defer stopGuest()
			invite := sessionCodePrefix + newPackInvite()
			hostDone, guestDone := make(chan error, 1), make(chan error, 1)
			offered, hostReady, guestReady := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var hostAudit, guestAudit []string
			hostHooks := sessionHostHooks{
				LocalOnly: true,
				Offered:   func(time.Time) { close(offered) },
				Ready:     func(sessionReceipt) { close(hostReady) },
				Audit:     func(code string) { hostAudit = append(hostAudit, code) },
			}
			if tc.hostSupports {
				hostHooks.AcceptDeparture = func(time.Time) bool { return tc.accepts }
			}
			go func() {
				hostDone <- sessionOffer(ctx, exchange, invite, manifest, nil, hostHooks)
			}()
			select {
			case <-offered:
			case err := <-hostDone:
				t.Fatalf("host failed before publishing an offer: %v", err)
			case <-ctx.Done():
				t.Fatal("host did not publish an offer")
			}
			guestHooks := sessionGuestHooks{
				LocalOnly: true,
				Review:    func(context.Context, sessionManifest) ([]string, error) { return nil, nil },
				Prepare: func(context.Context, sessionManifest, map[string][]byte) (sessionPrepared, error) {
					return sessionPrepared{RuntimeDigest: strings.Repeat("b", 64)}, nil
				},
				Ready: func(sessionReceipt) { close(guestReady) },
				Audit: func(code string) { guestAudit = append(guestAudit, code) },
			}
			if tc.guestSupports {
				guestHooks.ReturnedToMenu = func() bool { return tc.returns }
			}
			go func() { guestDone <- sessionJoin(guestCtx, exchange, invite, guestHooks) }()
			for _, ready := range []chan struct{}{hostReady, guestReady} {
				select {
				case <-ready:
				case err := <-hostDone:
					t.Fatalf("host failed before readiness: %v", err)
				case err := <-guestDone:
					t.Fatalf("guest failed before readiness: %v", err)
				case <-ctx.Done():
					t.Fatal("peers did not finish readiness verification")
				}
			}
			stopGuest()
			if err := waitSteamDepartureTestResult(t, ctx, guestDone); !errors.Is(err, context.Canceled) {
				t.Fatalf("guest left with %v", err)
			}
			if err := waitSteamDepartureTestResult(t, ctx, hostDone); !errors.Is(err, tc.wantHostErr) {
				t.Fatalf("host left with %v, want %v", err, tc.wantHostErr)
			}
			if tc.wantGuestAudit != "" && !slices.Contains(guestAudit, tc.wantGuestAudit) ||
				tc.wantHostAudit != "" && !slices.Contains(hostAudit, tc.wantHostAudit) ||
				(!tc.guestSupports || !tc.hostSupports || !tc.returns) && slices.Contains(guestAudit, "guest departure sent") {
				t.Fatalf("departure audit guest %v, host %v", guestAudit, hostAudit)
			}
		})
	}
}

func TestSteamGuestDepartureWireOmitsForeignReceiptsAndReplays(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	hostPC, hostChannel, err := directPeer(true)
	if err != nil {
		t.Fatal(err)
	}
	defer hostPC.Close()
	guestPC, guestChannel, err := directPeer(true)
	if err != nil {
		t.Fatal(err)
	}
	defer guestPC.Close()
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
	if err := guest.wait(ctx); err != nil {
		t.Fatal(err)
	}
	if err := host.wait(ctx); err != nil {
		t.Fatal(err)
	}

	current := sessionReceiptAcceptance([]byte("accepted receipt for the current session"))
	foreign := sessionReceiptAcceptance([]byte("accepted receipt for a previous session"))
	audit := make(chan string, 8)
	hostDone := make(chan error, 1)
	accepts := 0
	go func() {
		hostDone <- maintainSession(ctx, host, nil, func(code string) { audit <- code }, nil, current, sessionMaintenanceHooks{
			acceptDeparture: func(time.Time) bool { accepts++; return true },
		})
	}()
	waitAudit := func(want string) {
		t.Helper()
		select {
		case got := <-audit:
			if got != want {
				t.Fatalf("audit %q, want %q", got, want)
			}
		case <-ctx.Done():
			t.Fatalf("timed out waiting for audit %q", want)
		}
	}
	send := func(ack []byte) {
		t.Helper()
		if err := guest.send(ctx, append([]byte{steamDepartureFrame}, ack[1:]...)); err != nil {
			t.Fatal(err)
		}
	}
	send(foreign)
	waitAudit("guest departure receipt rejected")
	send(current)
	waitAudit("guest departure accepted")
	waitAudit("guest departure acknowledgment sent")
	if reply, err := guest.receive(ctx); err != nil || !matchesSteamDeparture(reply, current, steamDepartureAck) {
		t.Fatalf("valid departure did not get its receipt acknowledgment: %v", err)
	}
	send(current)
	waitAudit("guest departure replay omitted")
	if err := guestPC.Close(); err != nil {
		t.Fatal(err)
	}
	if err := waitSteamDepartureTestResult(t, ctx, hostDone); err != nil || accepts != 1 {
		t.Fatalf("host accepted %d departures, final error %v", accepts, err)
	}
}

func waitSteamDepartureTestResult(t *testing.T, ctx context.Context, result <-chan error) error {
	t.Helper()
	select {
	case err := <-result:
		return err
	case <-ctx.Done():
		t.Fatal("departure did not finish within its test deadline")
		return nil
	}
}
