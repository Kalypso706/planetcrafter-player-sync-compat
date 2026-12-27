package desktop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func preparedGuestRuntimeFixture(t *testing.T) (*App, *guestSession, steamInviteBridgeForm, time.Time) {
	t.Helper()
	a, f, now := steamInviteFixture(t)
	ticket := f.Pending
	f.Pending = nil
	root := filepath.Join(a.dir, sessionRunsDir, "run-0123456789abcdef01234567", "BepInEx")
	ctx, cancel := context.WithCancel(t.Context())
	previous := &guestSession{
		ctx: ctx, cancel: cancel, root: a.config.Root,
		manager: selectedManager(a.config, a.config.Root), shareManifest: true,
		stage: sessionStage{Root: root, launched: true},
		preparation: &guestPreparationRuntime{
			manifest: strings.Repeat("a", 64), expected: map[string]bool{f.Loaded[0]: true},
		},
		view: guestSessionView{Phase: "launching", Role: "guest", Generation: steamTestID("c")},
	}
	a.guestSession, a.runtimeRoot = previous, root
	// The process cannot become ready until it reports the approved policy.
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if previous.preparation.game != "" {
		t.Fatal("prepared readiness accepted mismatched sharing")
	}
	f.Context.Share = true
	loaded := f.Loaded
	f.Loaded = []string{strings.Repeat("b", 64)}
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if previous.preparation.game != "" {
		t.Fatal("prepared readiness accepted unmatched plugins")
	}
	f.Loaded = loaded
	f.Context.Phase = "loading"
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if previous.preparation.game != "" {
		t.Fatal("prepared readiness accepted a process that had not reached the menu")
	}
	f.Context.Phase = "menu"
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if err := a.waitPreparedMenu(t.Context(), previous); err != nil {
		t.Fatal(err)
	}
	f.Pending = ticket
	return a, previous, f, now
}

func TestPreparedGuestAdoptsFreshSteamTicket(t *testing.T) {
	a, previous, f, now := preparedGuestRuntimeFixture(t)
	view, activity := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	next := a.guestSession
	if activity != "prepared guest runtime adopted" || view.Decision != nil || next == previous ||
		next.view.Phase != "waiting" || next.steam.native != *f.Pending || next.preparation == nil ||
		next.stage.Root != a.runtimeRoot || next.retainedStage.Root != "" ||
		next.view.ReadyUntil != 0 || next.steam.grantGame != "" || !next.shareManifest {
		t.Fatal("prepared launch did not adopt the fresh ticket, or inherited admission authority")
	}
	if previous.stage.Root != "" || previous.ctx.Err() == nil {
		t.Fatal("the previous owner retained the adopted stage or context")
	}
}

func TestPreparedDirectJoinStaysWithItsGame(t *testing.T) {
	a, s, f, now := preparedGuestRuntimeFixture(t)
	s.preparation.connect = steamTestConnect
	pending := f.Pending
	f.Pending = nil

	f.PreparedJoin = steamTestID("e")
	view, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if view.PreparedConnect != "" || view.PreparedJoin != "" || s.preparation.joinOffered {
		t.Fatal("a marker from another launch received the join code")
	}
	f.PreparedJoin = s.view.Generation
	f.Context.Phase = "loading"
	view, _ = a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if view.PreparedConnect != "" || view.PreparedJoin != "" || s.preparation.joinOffered {
		t.Fatal("a game still loading received the join code")
	}
	f.Context.Phase = "menu"
	for range 2 {
		view, _ = a.steamInviteBridge(packExchangeHTTP{}, f, now)
		if view.PreparedConnect != steamTestConnect || view.PreparedJoin != f.PreparedJoin {
			t.Fatal("the prepared menu did not receive its join code")
		}
	}
	f.Pending, f.PreparedJoin = pending, ""
	view, outcome := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if view.PreparedConnect != "" || outcome != "prepared guest runtime adopted" ||
		s.preparation.connect != "" || a.counters["Prepared guest direct join acknowledged"] != 1 {
		t.Fatal("staging the native ticket did not retire the direct join code")
	}
	f.Pending, f.PreparedJoin = nil, s.view.Generation
	view, _ = a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if view.PreparedConnect != "" {
		t.Fatal("the prepare marker could be replayed after the invitation was staged")
	}
}

func TestPreparedGuestRejectsMismatchedOffer(t *testing.T) {
	a, _, f, now := preparedGuestRuntimeFixture(t)
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	s := a.guestSession
	frame := steamInviteFrame{
		Version: steamInviteFrameVersion, Kind: "offer", ID: f.Pending.ID,
		Target: s.steam.target, Epoch: steamTestID("e"), Manifest: strings.Repeat("b", 64),
		Expires: now.Add(time.Minute).Unix(), Code: sessionCodePrefix + newPackInvite(), RequireShare: true,
	}
	f.RX = []friendPacket{*steamInvitePacket(f.Pending.Peer, frame)}
	view, activity := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if view.Decision != nil || activity != "prepared guest offer rejected" ||
		s.view.Phase != "ended" || s.ctx.Err() == nil || a.runtimeRoot != s.stage.Root {
		t.Fatal("different manifest was accepted or preparing files were released while the game was open")
	}
}

func TestPreparedGuestRechecksStagedFilesAndProcess(t *testing.T) {
	a, _, f, now := preparedGuestRuntimeFixture(t)
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	s := a.guestSession
	bytes := localArchiveTestDLL()
	file := sessionFileRecord(sessionHostDir+"Fixture.dll", bytes)
	for _, dir := range []string{"core", "plugins/HostSession"} {
		if err := os.MkdirAll(filepath.Join(s.stage.Root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	destination := filepath.Join(s.stage.Root, filepath.FromSlash(file.Path))
	if err := os.WriteFile(destination, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	s.stage.files = []sessionFile{file}
	s.stage.Digest = sessionFilesDigest(s.stage.files)
	s.preparation.expected = map[string]bool{file.SHA256: true}
	f.Loaded = []string{file.SHA256}
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if _, err := a.verifyPreparedGuestReuse(t.Context(), s, s.preparation.manifest, true); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(destination, []byte("modified"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := a.verifyPreparedGuestReuse(t.Context(), s, s.preparation.manifest, true); err == nil {
		t.Fatal("prepared file drift passed the fresh invitation check")
	}
	if err := os.WriteFile(destination, bytes, 0600); err != nil {
		t.Fatal(err)
	}
	f.Session = steamTestID("f")
	a.bindings.Session = f.Session
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if _, err := a.verifyPreparedGuestReuse(t.Context(), s, s.preparation.manifest, true); err == nil {
		t.Fatal("a different game process inherited preparation authority")
	}
}

func TestPreparationCancellationIsScopedToItsOwner(t *testing.T) {
	a, s, _, _ := preparedGuestRuntimeFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	s.preparation.ownerDone = ctx.Done()
	stale, stop := context.WithCancel(t.Context())
	stop()
	a.cancelPreparationGuest(s.root, s.preparation.manifest, stale.Done())
	if s.ctx.Err() != nil {
		t.Fatal("an older job canceled an identical current preparation")
	}
	cancel()
	a.cancelPreparationGuest(s.root, s.preparation.manifest, ctx.Done())
	if s.ctx.Err() == nil || a.runtimeRoot == "" || s.view.Phase != "ended" {
		t.Fatal("cancel did not end the correct preparation and preserve the running stage")
	}
}
