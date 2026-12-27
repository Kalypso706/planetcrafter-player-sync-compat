package desktop

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestIsolatedPlayTracksBindingAndOnlyReleasesItsRuntime(t *testing.T) {
	now := time.Now()
	cfg := config{settings: settings{Root: "/vortex/BepInEx"}, Managers: map[string]string{"/vortex/BepInEx": "vortex"}}
	app := &App{config: cfg, counters: make(map[string]uint64)}
	candidate := &isolatedPlayCandidate{
		id: "source", revision: "revision", phase: "launching",
		profile: nativeProfile{Root: "/managed/BepInEx", Name: "Recovered copy"},
	}
	expected := strings.Repeat("a", 64)
	run := &isolatedPlayRuntime{
		candidate: candidate, priorBinding: bindingTestSession,
		expected: map[string]bool{expected: true}, dispatched: now, deadline: now.Add(isolatedPlayStartupWait),
	}
	app.isolatedPlay = run
	app.setSessionRuntimeRootLocked(candidate.profile.Root)
	if app.observeIsolatedPlayProcessLocked(candidate.profile.Root, false, nil, now.Add(time.Second)) == false ||
		app.runtimeRoot != candidate.profile.Root {
		t.Fatal("startup gap released the isolated runtime")
	}
	app.observeIsolatedPlayProcessLocked(candidate.profile.Root, true, nil, now.Add(2*time.Second))
	if !run.sawGame || candidate.phase != "running" || candidate.verified {
		t.Fatalf("process sighting incorrectly resolved the inventory: %+v", candidate)
	}
	app.bindings.Generated = now.Add(2 * time.Second).Unix()
	app.observeIsolatedPlayBridgeLocked(candidate.profile.Root,
		steamInviteBridgeForm{Session: bindingTestSession, Loaded: []string{expected}}, now.Add(3*time.Second))
	if candidate.verified {
		t.Fatal("a prior bridge session verified the new launch")
	}
	app.observeIsolatedPlayBridgeLocked(candidate.profile.Root,
		steamInviteBridgeForm{Session: steamTestID("d"), Loaded: []string{strings.Repeat("b", 64)}}, now.Add(3*time.Second))
	if candidate.verified {
		t.Fatal("a different plugin hash verified the isolated inventory")
	}
	app.observeIsolatedPlayBridgeLocked(candidate.profile.Root,
		steamInviteBridgeForm{Session: steamTestID("d"), Loaded: []string{expected}}, now.Add(4*time.Second))
	if !candidate.verified || run.binding != steamTestID("d") {
		t.Fatal("fresh expected inventory did not verify")
	}
	app.observeIsolatedPlayProcessLocked(candidate.profile.Root, false, errors.New("unavailable"), now.Add(5*time.Second))
	app.observeIsolatedPlayProcessLocked(candidate.profile.Root, false, nil, now.Add(6*time.Second))
	if app.runtimeRoot != candidate.profile.Root {
		t.Fatal("an uncertain or transient process check released the candidate")
	}
	app.observeIsolatedPlayProcessLocked(candidate.profile.Root, false, nil, now.Add(8*time.Second))
	if app.isolatedPlay != nil || app.runtimeRoot != "" || candidate.phase != "closed" ||
		app.runtimeRootLocked() != cfg.Root || selectedManager(app.config, cfg.Root) != "vortex" {
		t.Fatal("confirmed closure did not restore observation of the original installation")
	}
}

func TestIsolatedPlayMissingGameClosesAfterLaunchWindow(t *testing.T) {
	now := time.Now()
	app := &App{counters: make(map[string]uint64)}
	candidate := &isolatedPlayCandidate{phase: "launching", profile: nativeProfile{Root: "/copy/BepInEx"}}
	run := &isolatedPlayRuntime{candidate: candidate, deadline: now.Add(isolatedPlayStartupWait)}
	app.isolatedPlay = run
	app.setSessionRuntimeRootLocked(candidate.profile.Root)
	app.observeIsolatedPlayProcessLocked(candidate.profile.Root, false, nil, run.deadline.Add(time.Second))
	app.observeIsolatedPlayProcessLocked(candidate.profile.Root, false, nil, run.deadline.Add(3*time.Second))
	if app.isolatedPlay != nil || app.runtimeRoot != "" || candidate.phase != "failed" {
		t.Fatal("a missing game left an isolated runtime reservation behind")
	}
}

func TestIsolatedPlayRejectsAlteredSnapshotAndRequiresUnclassifiedDLL(t *testing.T) {
	app := &App{dir: t.TempDir(), counters: make(map[string]uint64)}
	home := filepath.Join(app.dir, "Managed")
	bridgeName, libraryName := "plugins/PlayerSyncPlugin.dll", "plugins/BackingLibrary.dll"
	files := map[string][]byte{
		bridgeName:  []byte("bridge fixture bytes"),
		libraryName: []byte("supporting library fixture bytes"),
	}
	pkg := managedInventoryFixturePackage(t, home, "Verified package", files, nativePlugin{
		File: "PlayerSyncPlugin.dll", ID: "fixture.bridge", Version: DesktopVersion,
	})
	root := managedInventoryFixtureProfile(t, home, "isolated-fixture", "Isolated", files, pkg.Key)
	profile := nativeProfile{Root: root, Name: "Isolated", Keys: []string{pkg.Key}}
	want, _, err := app.verifyIsolatedProfileFiles(t.Context(), profile)
	if err != nil || len(want) != 2 || !want[pkg.Files[bridgeName]] || !want[pkg.Files[libraryName]] {
		t.Fatalf("wrong runtime set from verified files: %v %v", want, err)
	}
	writeManagedInventoryFixture(t, root, libraryName, []byte("changed supporting library"))
	if _, _, err := app.verifyIsolatedProfileFiles(t.Context(), profile); err == nil {
		t.Fatal("launch accepted a changed supporting DLL")
	}
}

func TestProfileInventoryPlayRequiresAnExactPreparedProfile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	root := temporaryRoot(t)
	app, err := New(Options{Address: "127.0.0.1:48120", Root: root.Name(), Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	app.sessionParent = t.Context()
	profile := profileInventoryEntry{
		profileInventoryProfile: profileInventoryProfile{
			Source: "vortex", Manager: "vortex", Evidence: "staged", Status: "ready", Active: true, Name: "Active Vortex",
		},
		root: root.Name(), nativeID: "instance/active",
	}
	app.config.Managers[root.Name()] = "vortex"
	app.gameOpen, app.gameState = false, "closed"
	profiles, _ := normalizeInventoryProfiles([]profileInventoryEntry{profile})
	app.profileInventory.scope = app.profileInventoryScopeLocked()
	app.profileInventory.entries = profiles
	form := profileInventoryForm{Action: "play", ID: profiles[0].ID, Revision: profiles[0].Revision}
	inventoryHTTP(t, app, http.MethodPost, form, app.csrf, http.StatusConflict)
	app.profileInventory.prepared = &isolatedPlayCandidate{id: form.ID, revision: strings.Repeat("e", 64), phase: "ready"}
	inventoryHTTP(t, app, http.MethodPost, form, app.csrf, http.StatusConflict)
	if app.runtimeRoot != "" || app.isolatedPlay != nil {
		t.Fatal("an unprepared play request reserved a runtime")
	}
}

func TestIsolatedPlayValidateChecksActiveVortexWithoutDeploymentFlag(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("APPDATA", config)
	fixture := makeVortexInventoryFixture(t)
	fixture.dir = filepath.Join(config, "PlanetCrafterPlayerSync")
	fixture.legacy.Games[0].DeployedID = ""
	fixture.scan(t, true)
	writeVortexProfilesFixture(t, fixture.dir, fixture.legacy)
	reconcile := vortexReconcileFixture{game: fixture.legacy.Games[0]}
	reconcile.deploy(t, fixture.game, "vortex.deployment.game.json",
		vortexReconcileFixtureFile{"First", "", "BepInEx/plugins/Example.dll", localArchiveTestDLL()},
		vortexReconcileFixtureFile{"First", "", "BepInEx/config/Example.cfg", []byte("settings")})
	root := filepath.Join(fixture.game, "BepInEx")
	app, err := New(Options{Address: "127.0.0.1:48120", Root: root, Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	app.sessionParent = t.Context()
	app.config.Managers[root] = "vortex"
	app.gameOpen, app.gameState = false, "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	inventory := runInventoryHTTP(t, app, profileInventoryForm{Action: "refresh"})
	var profile profileInventoryProfile
	for _, e := range inventory.Profiles {
		if e.Source == "vortex" && e.Active {
			profile = e
		}
	}
	if profile.ID == "" || profile.Deployed || profile.Status != "ready" {
		t.Fatalf("wrong active Vortex fixture state: %+v", profile)
	}
	view := runInventoryHTTP(t, app, profileInventoryForm{Action: "validate", ID: profile.ID, Revision: profile.Revision})
	if view.Error != "" || view.Plan == nil || !view.Plan.Ready {
		t.Fatalf("verified deployed fixture should match the staged plan: %+v", view)
	}
	app.mu.Lock()
	started := app.counters["Isolated profile preparations started"]
	app.mu.Unlock()
	if started != 1 || view.Prepared != nil {
		t.Fatalf("Validate should check for recoverable DLLs without creating an unnecessary copy: started=%d view=%+v", started, view.Prepared)
	}
	if _, err := os.Stat(filepath.Join(app.dir, "Managed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("ordinary validation wrote a Managed copy")
	}
}
