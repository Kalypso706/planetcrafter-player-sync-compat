package desktop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func steamAdmittedFixture(t *testing.T) (*App, steamInviteBridgeForm, *guestSession, time.Time) {
	t.Helper()
	a, f, now := steamInviteFixture(t)
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	s := a.guestSession
	steamTestMarkReady(s, f, "joining", now)
	steamTestGrantProof(t, a, &f, now)
	f.Applied, f.Pending = []string{s.steam.native.ID}, nil
	f.Context = &steamInviteContext{World: "other", Phase: "connected", Epoch: steamTestID("d"), Admitted: s.steam.native.ID}
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	f.Applied = nil
	if a.guestSessionViewLocked(false).Admission != "connected" {
		t.Fatal("fixture did not establish a confirmed admission")
	}
	return a, f, s, now
}

func TestSteamGuestExitRejectsOldBindingAndTakesFreshTicket(t *testing.T) {
	a, f, s, now := steamAdmittedFixture(t)
	open := false
	a.checkGame = func(context.Context) (bool, error) { return open, nil }
	a.reconcileGuestSession(t.Context())
	ended := a.guestSessionViewLocked(false)
	if ended.Phase != "ended" || ended.Admission != "" || !strings.Contains(ended.Message, "closed") ||
		a.counters["Temporary session guest disconnected"] != 1 {
		t.Fatalf("confirmed exit retained a stale guest admission: %+v", ended)
	}
	old := f
	a.scanSessionState(t.Context())
	root, err := os.OpenRoot(a.config.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	fileInF7Fixture(t, root, "PlayerSync/bindings.json",
		strings.ReplaceAll(string(bindingFixture(t, now, 1)), bindingTestSession, old.Session))
	open = true
	a.scanSessionState(t.Context())
	if result, _ := a.steamInviteBridge(packExchangeHTTP{}, old, now); result.Armed {
		t.Fatal("the previous binding regained bridge authority after exit")
	}
	if _, err := a.activeGameSession(t.Context()); err == nil {
		t.Fatal("the previous binding regained report authority after exit")
	}
	f.Session = steamTestID("f")
	f.Context = &steamInviteContext{World: "other", Phase: "menu"}
	fileInF7Fixture(t, root, "PlayerSync/bindings.json",
		strings.ReplaceAll(string(bindingFixture(t, now, 1)), bindingTestSession, f.Session))
	a.scanSessionState(t.Context())
	if report, err := a.activeGameSession(t.Context()); err != nil || report.Session != f.Session {
		t.Fatalf("fresh binding did not establish a game report session: %v", err)
	}
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if got := a.guestSessionViewLocked(false); got.Admission != "" || got.Message != ended.Message {
		t.Fatal("fresh menu evidence changed the old terminal view")
	}
	f.Pending = &steamInviteNative{ID: steamTestID("e"), Peer: steamTestHost, Connect: steamTestConnect}
	reply, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if next := a.guestSession; next == s || !reply.Armed || next.view.Phase != "waiting" ||
		next.steam.grantGame != "" || next.view.Admission != "" || a.counters["Temporary session guest disconnected"] != 1 {
		t.Fatal("the new ticket inherited or repeated prior admission")
	}
}

func TestSteamGuestFastReplacementRetainsPrivateStage(t *testing.T) {
	a, f, s, now := steamAdmittedFixture(t)
	old := f
	stage := filepath.Join(t.TempDir(), "BepInEx")
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	a.runtimeRoot, s.stage = stage, sessionStage{Root: stage, launched: true}
	s.workerDone = true
	f.Session, a.bindings.Session = steamTestID("f"), steamTestID("f")
	f.Context = &steamInviteContext{World: "other", Phase: "menu"}
	f.Pending = &steamInviteNative{ID: steamTestID("e"), Peer: steamTestHost, Connect: steamTestConnect}
	f.Self = steamTestOther
	reply, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if reply.Decision == nil || reply.Decision.Action != "cancel" || a.guestSession != s ||
		s.steam.grantGame != "" || s.view.Admission != "" || s.view.Phase != "ended" {
		t.Fatal("replacement gave another account access to the prior runtime")
	}
	a.bindings.Session = old.Session
	if v, _ := a.steamInviteBridge(packExchangeHTTP{}, old, now); v.Armed {
		t.Fatal("game replacement permitted the retired bridge poll")
	}
	a.bindings.Session, f.Self = f.Session, steamTestGuest
	reply, _ = a.steamInviteBridge(packExchangeHTTP{}, f, now)
	next := a.guestSession
	if next == s || reply.Decision != nil || next.retainedStage.Root != stage ||
		s.stage.Root != "" || a.runtimeRoot != stage || next.steam.grantGame != "" ||
		a.counters["Steam guest runtime replacements"] != 1 || a.counters["Temporary session guest disconnected"] != 1 {
		t.Fatal("fresh ticket failed to take ownership of the running files without the old grant")
	}
	if _, err := os.Stat(stage); err != nil {
		t.Fatal("fast restart removed the running private stage")
	}
}

func TestSteamGuestSameProcessFreshTicket(t *testing.T) {
	a, f, s, now := steamAdmittedFixture(t)
	s.workerDone = true
	f.Context = &steamInviteContext{World: "other", Phase: "menu"}
	f.Pending = &steamInviteNative{ID: steamTestID("e"), Peer: steamTestHost, Connect: steamTestConnect}
	reply, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if next := a.guestSession; next == s || !reply.Armed || next.steam.originalGame != f.Session ||
		next.steam.grantGame != "" || a.counters["Temporary session guest disconnected"] != 1 {
		t.Fatal("same-process return to menu did not retire the old admission")
	}
}

func TestSteamHostRearmsOnlyForFreshEpoch(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	f.Pending = nil
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("d"),
		Target: syncDigest([]byte(steamTestConnect))}
	if v, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now); !v.HostActive {
		t.Fatal("initial world did not arm")
	}
	old := a.guestSession
	if v, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now); !v.HostActive || a.guestSession != old {
		t.Fatal("same host epoch rearmed the listener")
	}
	f.Context.Epoch = steamTestID("e")
	if v, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now); !v.HostActive || a.guestSession == old ||
		old.ctx.Err() == nil || a.guestSession.steam.host.epoch != f.Context.Epoch ||
		a.counters["Steam host listeners armed"] != 2 {
		t.Fatal("new host epoch inherited the old listener")
	}
}

func TestGameReportClosedProbeCannotRetireNewerBinding(t *testing.T) {
	a, f, s, now := steamAdmittedFixture(t)
	a.checkGame = func(context.Context) (bool, error) {
		a.mu.Lock()
		a.bindings = bindingView{Session: steamTestID("f"), Status: "ready", Generated: now.Unix()}
		a.lastLiveBinding = a.bindings.Session
		a.mu.Unlock()
		return false, nil
	}
	if _, err := a.activeGameSession(t.Context()); err == nil {
		t.Fatal("closed probe returned an active report session")
	}
	if a.bindingRetiredLocked(steamTestID("f")) || a.bindingRetiredLocked(f.Session) ||
		s.ctx.Err() != nil || s.view.Admission != "connected" {
		t.Fatal("superseded closed probe retired current state")
	}
}
