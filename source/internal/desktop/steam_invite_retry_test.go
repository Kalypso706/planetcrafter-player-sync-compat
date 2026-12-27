package desktop

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSteamGuestRetryRetainsRunningStage(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	previousTicket := *f.Pending
	a.steamInviteBridge(h, f, now)
	previous := a.guestSession
	root := filepath.Join(a.dir, sessionRunsDir, "run-0123456789abcdef01234567", "BepInEx")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	previous.stage = sessionStage{Root: root, launched: true}
	a.runtimeRoot = root
	previous.view.Phase, previous.view.Admission = "running", "connected"
	previous.view.ReadyUntil = now.Add(time.Minute).Unix()
	previous.steam.resumed, previous.steam.grantGame, previous.steam.admitted = true, f.Session, steamTestID("d")
	previous.shareManifest, previous.workerDone = true, false
	f.Context.Phase, f.Context.Epoch, f.Context.Admitted = "connected", previous.steam.admitted, previousTicket.ID
	f.Pending = &steamInviteNative{ID: steamTestID("c"), Peer: steamTestHost, Connect: steamTestConnect}
	a.steamInviteBridge(h, f, now)
	if a.guestSession != previous || previous.view.RetryPending || previous.view.Admission != "connected" {
		t.Fatal("fresh ticket displaced the connected guest")
	}
	f.Context.Phase, f.Context.Epoch, f.Context.Admitted = "menu", "", ""
	for range 2 {
		reply, _ := a.steamInviteBridge(h, f, now)
		if reply.Decision != nil || a.guestSession != previous || !previous.view.RetryPending ||
			previous.view.Admission != "disconnected" || previous.ctx.Err() == nil {
			t.Fatal("fresh ticket was not held through prior worker shutdown")
		}
	}
	if a.counters["Steam guest retries deferred"] != 1 {
		t.Fatal("duplicate bridge polls counted as distinct retries")
	}
	previous.workerDone = true
	reply, _ := a.steamInviteBridge(h, f, now)
	next := a.guestSession
	if reply.Decision != nil || next == previous || next.view.Generation == previous.view.Generation ||
		next.view.Phase != "waiting" || next.shareManifest || next.view.ReadyUntil != 0 || next.steam.grantGame != "" {
		t.Fatal("fresh guest ticket inherited previous authority or failed to start its own workflow")
	}
	if next.retainedStage.Root != root || a.runtimeRoot != root || previous.stage.Root != "" {
		t.Fatal("cleanup ownership of the still-running stage was lost")
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatal("retry removed the stage while its game was still open")
	}
	next.view.Phase = "failed"
	f.Pending = &previousTicket
	reply, _ = a.steamInviteBridge(h, f, now)
	if reply.Decision == nil || reply.Decision.Action != "cancel" || a.guestSession != next {
		t.Fatal("retired ticket reentered the guest workflow")
	}
	open := true
	a.checkGame = func(context.Context) (bool, error) { return open, nil }
	a.reconcileGuestSession(t.Context())
	if _, err := os.Stat(root); err != nil || next.retainedStage.Root != root {
		t.Fatal("terminal cleanup removed the currently launched stage")
	}
	open = false
	a.reconcileGuestSession(t.Context())
	if _, err := os.Stat(root); !os.IsNotExist(err) || next.retainedStage.Root != "" || a.runtimeRoot != "" {
		t.Fatal("terminal cleanup failed to retire the retained stage after the game closed")
	}
}

func TestSteamGuestLostGrantNeedsFreshProof(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	ticket := f.Pending.ID
	a.steamInviteBridge(h, f, now)
	s := a.guestSession
	steamTestMarkReady(s, f, "joining", now)
	first := steamTestChallenge(t, a, f, now)
	first.Kind = "proof"
	steamTestDeliver(&f, steamTestHost, first)
	grant, _ := a.steamInviteBridge(h, f, now)
	f.RX = nil
	if grant.Decision == nil {
		t.Fatal("first matching proof did not authorize a grant")
	}
	for offset := range 3 {
		intermediate, _ := a.steamInviteBridge(h, f, now.Add(time.Duration(offset+1)*time.Second))
		if intermediate.Decision != nil {
			t.Fatal("previous permission was reused before expiry")
		}
	}
	retryAt := time.Unix(grant.Decision.ProofExpires, 0)
	retry, _ := a.steamInviteBridge(h, f, retryAt)
	if retry.Decision != nil || len(retry.TX) != 1 || s.steam.grantRetries != 1 {
		t.Fatal("unconsumed permission did not require fresh proof")
	}
	challenge, ok := decodeSteamInviteFrame(retry.TX[0], retryAt)
	if !ok || challenge.Kind != "challenge" || challenge.ID != ticket || challenge.Nonce == first.Nonce ||
		challenge.Expires > s.steam.deadline.Unix() {
		t.Fatal("retry challenge reused the old nonce or escaped the original invitation")
	}
	challenge.Kind = "proof"
	steamTestDeliver(&f, steamTestHost, challenge)
	second, _ := a.steamInviteBridge(h, f, retryAt)
	if second.Decision == nil || second.Decision.ID != ticket || second.Decision.Action != "resume" {
		t.Fatal("fresh proof did not authorize the unconsumed ticket")
	}
	f.RX = nil
	after, _ := a.steamInviteBridge(h, f, time.Unix(second.Decision.ProofExpires, 0))
	if after.Decision != nil || len(after.TX) != 0 || s.view.Phase != "ended" {
		t.Fatal("a second lost grant restarted verification")
	}
}
