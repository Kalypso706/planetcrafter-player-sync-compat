package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLifecycleWorldEvidence(t *testing.T) {
	now := time.Now()
	app := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	app.gameOpen, app.gameState = true, "running"
	app.runtimeRoot = "temporary"
	app.bindings = bindingView{Status: "ready", Session: "current", Generated: now.Unix()}
	app.steamInvitePresence = steamInvitePresence{root: app.runtimeRoot, session: "current", polled: now}
	for _, tc := range []struct{ phase, role, admission string }{
		{"menu", "unassigned", "unconfirmed"},
		{"loading", "unassigned", "unconfirmed"},
		{"solo", "solo", "unconfirmed"},
		{"hosting", "host", "unconfirmed"},
		{"joining", "guest", "pending"},
		{"connected", "guest", "connected"},
	} {
		world := "other"
		if tc.phase == "hosting" {
			world = "hosting"
		}
		app.steamInvitePresence.context = steamInviteContext{World: world, Phase: tc.phase}
		v := app.lifecycleLocked(now)
		if v.Role != tc.role || v.Admission != tc.admission || v.Phase != tc.phase {
			t.Errorf("%s unexpected state %+v", tc.phase, v)
		}
	}
	app.observeLifecycleLocked(now)
	app.observeLifecycleLocked(now)
	if app.counters["Session phase connected"] != 1 {
		t.Fatal("duplicate transition")
	}
	app.guestSession = &guestSession{root: app.config.Root, steam: &steamInviteState{},
		view: guestSessionView{Role: "guest", Phase: "running"}}
	if app.lifecycleLocked(now).Admission == "connected" {
		t.Fatal("an unrelated world satisfied the invitation")
	}
	app.guestSession.steam.native.ID = "invitation"
	app.guestSession.steam.admitted = "world"
	app.guestSession.steam.resumed = true
	app.guestSession.steam.grantGame = app.bindings.Session
	app.guestSession.view.Admission = "connected"
	app.steamInvitePresence.context.Epoch = "world"
	app.steamInvitePresence.context.Admitted = "invitation"
	if app.lifecycleLocked(now).Admission != "connected" {
		t.Fatal("matched invitation proof was ignored")
	}
	app.guestSession = nil
	for _, invalidate := range []func(){
		func() { app.steamInvitePresence.polled = now.Add(-steamInvitePollMaxAge) },
		func() { app.steamInvitePresence.root = app.config.Root },
		func() { app.bindings.Session = "previous" },
		func() { app.gameOpen = false },
	} {
		p, b := app.steamInvitePresence, app.bindings
		invalidate()
		if v := app.lifecycleLocked(now); v.Role != "unassigned" || v.Admission == "connected" {
			t.Errorf("stale evidence used %+v", v)
		}
		app.steamInvitePresence, app.bindings, app.gameOpen = p, b, true
	}
}

func TestLifecycleSessionIntent(t *testing.T) {
	app := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	now := time.Now()
	for _, role := range []string{"host", "guest"} {
		app.guestSession = &guestSession{root: app.config.Root, view: guestSessionView{Role: role, Phase: "running"}}
		if v := app.lifecycleLocked(now); v.Role != role || v.Source != "session" || v.Admission == "connected" {
			t.Fatalf("process launch implied admission or lost role %+v", v)
		}
		app.guestSession.view.Phase = "failed"
		if app.lifecycleLocked(now).Role != "unassigned" {
			t.Fatal("failed session retained assigned role")
		}
	}
}

func TestSessionPrivateSharing(t *testing.T) {
	app := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	for _, share := range []bool{false, true} {
		run, err := newSessionRunName()
		if err != nil {
			t.Fatal(err)
		}
		stage := sessionStage{Root: filepath.Join(app.dir, sessionRunsDir, run, "BepInEx")}
		if err := os.MkdirAll(stage.Root, 0700); err != nil {
			t.Fatal(err)
		}
		if err := app.applyGuestSharing(stage, share); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(filepath.Join(stage.Root, guestPolicyName)); err != nil {
			t.Fatal("the private policy must record both enabled and disabled settings", err)
		}
		if actual, err := readSessionSharingPolicy(t.Context(), stage.Root); err != nil || actual.share != share {
			t.Fatalf("prepared share setting = %v, want %v: %v", actual.share, share, err)
		}
		if app.applyGuestSharing(stage, !share) == nil ||
			app.applyGuestSharing(sessionStage{Root: app.config.Root}, share) == nil {
			t.Fatal("allowed changing existing or non-session configuration")
		}
	}
}

func TestInitialManagedProfile(t *testing.T) {
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	fileInF7Fixture(t, root, "plugins/ModConfMenu/ModConfMenu.dll", string(localArchiveTestDLL()))
	fileInF7Fixture(t, root, "plugins/PlayerSync/"+bridgeDLL, string(append(localArchiveTestDLL(), 1)))
	if err := app.ensureProvisionProfile(root.Name()); err != nil {
		t.Fatal(err)
	}
	lib, rev, err := loadPackLibrary(app.dir)
	if err != nil || len(lib.Profiles) != 1 || lib.Activations[root.Name()].Active == nil {
		t.Fatal("first launch requires an active profile", err)
	}
	if err := app.ensureProvisionProfile(root.Name()); err != nil {
		t.Fatal(err)
	}
	if _, reread, err := loadPackLibrary(app.dir); err != nil || rev != reread {
		t.Fatal("repeated discovery changed the original profile")
	}
}

func TestManagedLaunchVerifiesOwnedFiles(t *testing.T) {
	if !bundledSetupAvailable() {
		t.Skip("managed desktop bundle required")
	}
	game := temporaryRoot(t)
	app := newPackExchangeTestApp(t, "")
	app.autoProvision = true
	root := filepath.Join(game.Name(), "BepInEx")
	receipt, files := provisionTestFiles()
	for name, data := range files {
		fileInF7Fixture(t, game, name, string(data))
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	fileInF7Fixture(t, game, provisionReceiptName, string(raw))
	app.publishProvision("applying", "Testing setup", nil)
	if app.checkProvisionLaunch(root, "manual") == nil {
		t.Fatal("launch allowed during update")
	}
	app.publishProvision("blocked", "Offline", nil)
	if err := app.checkProvisionLaunch(root, "manual"); err != nil {
		t.Fatal("verified offline launch failed", err)
	}
	fileInF7Fixture(t, game, "winhttp.dll", "changed")
	if app.checkProvisionLaunch(root, "manual") == nil {
		t.Fatal("changed bootstrap was accepted")
	}
	if app.checkProvisionLaunch(root, "r2modman") != nil {
		t.Fatal("unrelated profile inherited game folder ownership")
	}
}
