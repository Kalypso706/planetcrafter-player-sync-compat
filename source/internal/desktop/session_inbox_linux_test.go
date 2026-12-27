package desktop

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSessionInboxAdmissionGuard(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*App, *guestSession)
		queued bool
	}{
		{"current admitted host", func(*App, *guestSession) {}, true},
		{"other host", func(a *App, _ *guestSession) {
			a.sessionInbox.config.PeerDigest = sessionInboxPeerDigest(steamTestGuest)
		}, false},
		{"other profile", func(a *App, _ *guestSession) { a.sessionInbox.config.Root += "-other" }, false},
		{"stale bridge", func(a *App, _ *guestSession) { a.steamInvitePresence.polled = time.Time{} }, false},
		{"wrong world", func(a *App, _ *guestSession) { a.steamInvitePresence.context.Epoch = steamTestID("e") }, false},
		{"already deployed", func(a *App, _ *guestSession) { a.runtimeRoot = "" }, false},
		{"retained admitted stage", func(_ *App, s *guestSession) {
			s.retainedStage, s.stage = s.stage, sessionStage{}
		}, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, _, s, now := steamAdmittedFixture(t)
			s.manager = "r2modman"
			a.config.Managers = map[string]string{s.root: s.manager}
			a.runtimeRoot = s.root + "/temporary"
			a.steamInvitePresence.root = a.runtimeRoot
			s.stage = sessionStage{Root: a.runtimeRoot, launched: true, hostManifest: syncDigest([]byte("verified files"))}
			a.sessionInbox = &sessionInboxRuntime{
				config: sessionInboxConfig{Root: s.root, PeerDigest: sessionInboxPeerDigest(steamTestHost)},
				queue:  make(chan sessionInboxCapture, 1),
			}
			test.change(a, s)
			if a.runtimeRoot == "" {
				a.steamInvitePresence.root = s.root
			}
			a.queueSessionInboxLocked(s, now)
			a.queueSessionInboxLocked(s, now)
			queue := a.sessionInbox.queue
			if (len(queue) == 1) != test.queued || s.inboxCapturing != test.queued {
				t.Fatalf("queued %d and held stage %v", len(queue), s.inboxCapturing)
			}
			if test.queued && (<-queue).stage.Root != a.runtimeRoot {
				t.Fatal("queued a stage outside the admitted runtime")
			}
		})
	}
}

func TestSessionInboxMaterializesAndPublishes(t *testing.T) {
	helper := os.Getenv("PLAYER_SYNC_INBOX_TEST_HELPER")
	if helper == "" {
		t.Skip("set PLAYER_SYNC_INBOX_TEST_HELPER to exercise the local r2modman materializer")
	}
	ctx := t.Context()
	temp := t.TempDir()
	profile := filepath.Join(temp, "ThePlanetCrafter", "profiles", "Inbox")
	root := filepath.Join(profile, "BepInEx")
	for name, data := range map[string]string{
		"mods.yml":                             "- manifestVersion: 1\n  name: BepInEx-BepInExPack\n  enabled: true\n  installMode: managed\n  onlineSource: true\n  versionNumber: {major: 5, minor: 4, patch: 23}\n",
		"_state/installation_state.yml":        "currentState: []\n",
		"doorstop_config.ini":                  "[General]\nenabled = true\n",
		"winhttp.dll":                          "fixture bootstrap",
		"BepInEx/config/a.cfg":                 "[General]\nMyHotkey = Home\n",
		"BepInEx/PlayerSync/outbox/draft.json": "{\"local\":true}\n",
	} {
		hostR2TestWrite(t, filepath.Join(profile, name), []byte(data))
	}
	if err := os.MkdirAll(filepath.Join(root, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(temp, "archive")
	receipt := "#!/bin/sh\nprintf '%s\\n' '{\"ids\":[\"lb-fixture\"],\"sha256\":\"" + syncDigest([]byte("archive")) + "\"}'\n"
	if err := os.WriteFile(archive, []byte(receipt), 0700); err != nil {
		t.Fatal(err)
	}
	a := newPackExchangeTestApp(t, root)
	a.config.Managers = map[string]string{root: "r2modman"}
	if err := a.save(a.config); err != nil {
		t.Fatal(err)
	}
	inboxModPack := packProfile{ID: "inbox", Name: filepath.Base(profile), Items: []packItem{}}
	personalModPack := packProfile{ID: "personal", Name: "Personal", Items: []packItem{}}
	otherRoot := filepath.Join(filepath.Dir(profile), "Personal", "BepInEx")
	library := emptyPackLibrary()
	library.Profiles = []packProfile{inboxModPack, personalModPack}
	library.Activations[root] = packActivation{Active: &inboxModPack}
	library.Activations[otherRoot] = packActivation{Active: &inboxModPack}
	revision, err := savePackLibrary(a.dir, missingPackRevision, library)
	if err != nil {
		t.Fatal(err)
	}
	a.gameOpen = false
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	managerOpen := true
	a.checkHostManager = func(context.Context, string) (bool, error) { return managerOpen, nil }
	config := sessionInboxConfig{Version: 1, Root: root, PeerDigest: sessionInboxPeerDigest(steamTestHost),
		Materializer: helper, Archive: archive}
	run := filepath.Join(a.dir, sessionRunsDir, "run-000000000000000000000001", "BepInEx")
	dll := localArchiveTestDLL()
	stage := sessionStage{Root: run, launched: true}
	for name, data := range map[string][]byte{
		"core/BepInEx.dll":                dll,
		"plugins/HostSession/Example.dll": dll,
	} {
		hostR2TestWrite(t, filepath.Join(run, name), data)
		stage.files = append(stage.files, sessionFileRecord(name, data))
	}
	stage.Digest = sessionFilesDigest(stage.files)
	if err := a.captureSessionInbox(ctx, config, stage); err != nil {
		t.Fatal(err)
	}
	if applied, err := a.publishSessionInbox(ctx, config); applied || err != nil {
		t.Fatalf("publish while manager open applied=%v err=%v", applied, err)
	}
	managerOpen = false
	localConfig := filepath.Join(root, "config", "a.cfg")
	hostR2TestWrite(t, localConfig, []byte("drift\n"))
	if applied, err := a.publishSessionInbox(ctx, config); applied || err == nil {
		t.Fatalf("profile drift was not held applied=%v err=%v", applied, err)
	}
	hostR2TestWrite(t, localConfig, []byte("[General]\nMyHotkey = Home\n"))
	if applied, err := a.publishSessionInbox(ctx, config); applied || err == nil {
		t.Fatalf("shared activation was not held applied=%v err=%v", applied, err)
	}
	library.Activations[otherRoot] = packActivation{Active: &personalModPack}
	revision, err = savePackLibrary(a.dir, revision, library)
	if err != nil {
		t.Fatal(err)
	}
	libraryFile := filepath.Join(a.dir, packLibraryFile)
	t.Setenv("PLAYER_SYNC_INBOX_TEST_LIBRARY", libraryFile)
	if err := os.WriteFile(archive, []byte("#!/bin/sh\nprintf '\\n' >> \"$PLAYER_SYNC_INBOX_TEST_LIBRARY\"\n"+receipt), 0700); err != nil {
		t.Fatal(err)
	}
	if applied, err := a.publishSessionInbox(ctx, config); applied || err == nil {
		t.Fatalf("stale ModPack library revision was not held applied=%v err=%v", applied, err)
	}
	if _, err := os.Stat(filepath.Join(root, "plugins", "PlayerSync-Example")); !os.IsNotExist(err) {
		t.Fatalf("stale ModPack revision changed deployed plugins: %v", err)
	}
	if err := os.WriteFile(archive, []byte(receipt), 0700); err != nil {
		t.Fatal(err)
	}
	if applied, err := a.publishSessionInbox(ctx, config); !applied || err != nil {
		t.Fatalf("publication failed applied=%v err=%v", applied, err)
	}
	updated, updatedRevision, err := loadPackLibrary(a.dir)
	if err != nil || updatedRevision == revision {
		t.Fatalf("ModPack snapshot was not updated: %v", err)
	}
	active := updated.Activations[root]
	if active.Active == nil || len(active.Active.Items) != 1 ||
		active.Active.Items[0].ID != "example" || active.Active.Items[0].SHA256 != syncDigest(dll) ||
		!samePackTarget(*active.Active, updated.Profiles[0]) ||
		active.Previous == nil || !samePackTarget(*active.Previous, inboxModPack) {
		t.Fatal("the active and saved snapshots do not describe the verified inbox")
	}
	if act := updated.Activations[otherRoot].Active; act == nil || !samePackTarget(*act, personalModPack) ||
		!samePackTarget(updated.Profiles[1], personalModPack) {
		t.Fatal("the other ModPack profile or activation changed")
	}
	for name, expected := range map[string][]byte{
		"plugins/PlayerSync-Example/Example.dll": dll,
		"config/a.cfg":                           []byte("[General]\nMyHotkey = Home\n"),
		"PlayerSync/outbox/draft.json":           []byte("{\"local\":true}\n"),
	} {
		got, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || syncDigest(got) != syncDigest(expected) {
			t.Fatalf("published %s payload changed: %v", name, err)
		}
	}
	if applied, err := a.publishSessionInbox(ctx, config); applied || err != nil {
		t.Fatalf("second poll republished applied=%v err=%v", applied, err)
	}
}
