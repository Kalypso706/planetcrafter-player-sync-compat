package desktop

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestVortexManagerSelectionBindsActiveDeployment(t *testing.T) {
	root := temporaryRoot(t).Name()
	a := vortexProfile{ID: "ps-7f1a1500", Name: "Player Sync"}
	b := vortexProfile{ID: "ps-8f1a1500", Name: "Player Sync"}
	game := vortexGameProfiles{
		Path: filepath.Dir(root), StagingPath: t.TempDir(), GameID: "theplanetcrafter", Instance: "instance",
		ActiveID: a.ID, DeployedID: a.ID, HostScope: "12345678123456781234567812345678",
		Profiles: []vortexProfile{a, b, {ID: "default", Name: "Default"}},
	}
	view := vortexProfilesView{Fresh: true}
	first, err := vortexManagerSelection(root, game, view)
	if err != nil || first.Status != managerSelectionReady || first.Name != "Player Sync · 7f1a15" ||
		!modpackSHA256Pattern.MatchString(first.Selection) {
		t.Fatalf("first Vortex selection = %+v, %v", first, err)
	}
	view.UpdatedMS = time.Now().UnixMilli()
	heartbeat, err := vortexManagerSelection(root, game, view)
	if err != nil || heartbeat != first {
		t.Fatal("heartbeat changed the reviewed Vortex selection")
	}
	game.ActiveID, game.DeployedID = b.ID, ""
	pending, err := vortexManagerSelection(root, game, view)
	if err != nil || pending.Status != managerSelectionDeploying || pending.Name != "Player Sync · 8f1a15" ||
		pending.Selection != "" {
		t.Fatalf("pending Vortex selection = %+v, %v", pending, err)
	}
	game.DeployedID = b.ID
	game.HostBusy = true
	busy, err := vortexManagerSelection(root, game, view)
	if err != nil || busy.Selection != "" {
		t.Fatal("busy Vortex deployment was authorized")
	}
	game.HostBusy = false
	second, err := vortexManagerSelection(root, game, view)
	if err != nil || second.Status != managerSelectionReady || second.Selection == first.Selection {
		t.Fatal("a different Vortex deployment reused the previous token")
	}
	view.Fresh = false
	if _, err := vortexManagerSelection(root, game, view); err == nil || errors.Is(err, errManagerSelectionEmpty) {
		t.Fatal("stale Vortex state was treated as ready or empty")
	}
	view.Fresh = true
	if _, err := vortexManagerSelection(root, vortexGameProfiles{}, view); !errors.Is(err, errManagerSelectionEmpty) {
		t.Fatal("an empty verified Vortex profile list did not report empty")
	}
}

func TestManagerSelectionFollowsIdleRootWithoutChangingSavedLists(t *testing.T) {
	first, second := temporaryRoot(t).Name(), temporaryRoot(t).Name()
	app := managerSelectionTestApp(t, first, "r2modman")
	library := emptyPackLibrary()
	profile := packProfile{ID: "pack-old", Name: "Old list", Items: []packItem{{
		ID: "example", Role: "required", SHA256: setupDigest([]byte("mod")),
	}}}
	library.Profiles = []packProfile{profile}
	library.Activations[first] = packActivation{Active: &profile}
	_, revision, err := loadPackLibrary(app.dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := savePackLibrary(app.dir, revision, library); err != nil {
		t.Fatal(err)
	}
	libraryPath := filepath.Join(app.dir, "modpack-profiles.json")
	before, err := os.ReadFile(libraryPath)
	if err != nil {
		t.Fatal(err)
	}
	selection := managerSelection{
		Root: second, Manager: "r2modman", Name: "Next profile",
		Selection: setupDigest([]byte(second)), Status: managerSelectionReady,
	}
	reader := func(context.Context, string, string) (managerSelection, error) { return selection, nil }
	app.gameState, app.gameOpen = "running", true
	app.scanManagerSelection(t.Context(), reader)
	if app.config.Root != first || app.managerSelectionLocked().Root != second {
		t.Fatal("the next profile was not observed separately from the running installation")
	}
	app.gameState, app.gameOpen = "unknown", true
	app.scanManagerSelection(t.Context(), reader)
	if app.config.Root != first {
		t.Fatal("an uncertain game state permitted a switch")
	}
	app.gameState, app.gameOpen = "closed", false
	app.scanManagerSelection(t.Context(), reader)
	if app.config.Root != second || selectedManager(app.config, second) != "r2modman" {
		t.Fatal("the idle monitor did not follow the manager's selected profile")
	}
	if app.verifySavedManager(second, "r2modman") != nil || selectedManager(app.config, first) != "r2modman" {
		t.Fatal("the new owner was not saved or the old owner was lost")
	}
	after, err := os.ReadFile(libraryPath)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("following a manager profile changed the saved list library")
	}
	app.scanManagerSelection(t.Context(), reader)
	if app.counters["Manager profile selections followed"] != 1 {
		t.Fatal("unchanged evidence was applied twice")
	}
}

func TestManagerSelectionRejectsChangedProofAndExternalSettings(t *testing.T) {
	first, second := temporaryRoot(t).Name(), temporaryRoot(t).Name()
	app := managerSelectionTestApp(t, first, "thunderstore")
	selection := managerSelection{
		Root: second, Manager: "thunderstore", Name: "Next profile",
		Selection: setupDigest([]byte(second)), Status: managerSelectionReady,
	}
	calls := 0
	app.scanManagerSelection(t.Context(), func(context.Context, string, string) (managerSelection, error) {
		calls++
		observed := selection
		if calls == 2 {
			observed.Selection = setupDigest([]byte("different selection"))
		}
		return observed, nil
	})
	if calls != 2 || app.config.Root != first || app.managerFollow.notice == "" {
		t.Fatal("the monitor did not require a second matching observation before a switch")
	}
	settingsPath := filepath.Join(app.dir, "settings.json")
	before, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	external := append(before, '\n')
	if err := os.WriteFile(settingsPath, external, 0600); err != nil {
		t.Fatal(err)
	}
	app.scanManagerSelection(t.Context(), func(context.Context, string, string) (managerSelection, error) {
		return selection, nil
	})
	after, err := os.ReadFile(settingsPath)
	if err != nil || !bytes.Equal(external, after) || app.config.Root != first {
		t.Fatal("following the manager overwrote settings changed by another writer")
	}
}

func TestManagerSelectionSameRootRetiresStaleReports(t *testing.T) {
	root := temporaryRoot(t).Name()
	app := managerSelectionTestApp(t, root, "vortex")
	old := managerSelection{Root: root, Manager: "vortex", Name: "Old",
		Selection: setupDigest([]byte("old")), Status: managerSelectionReady}
	next := managerSelection{Root: root, Manager: "vortex", Name: "New",
		Selection: setupDigest([]byte("new")), Status: managerSelectionReady}
	app.managerFollow.applied = old.Selection
	app.suggestions.refresh = make(chan struct{}, 1)
	app.suggestions.checked = true
	app.profileInventory.scope = app.profileInventoryScopeLocked()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	app.profileInventory.job = &profileInventoryJob{ctx: ctx, cancel: cancel}
	app.mods = []mod{{}}
	revision := app.diskRevision
	app.scanManagerSelection(t.Context(), func(context.Context, string, string) (managerSelection, error) {
		return next, nil
	})
	if app.managerFollow.applied != next.Selection || app.diskRevision != revision || app.config.Root != root {
		t.Fatal("the same-root Vortex switch modified settings or failed to update scope")
	}
	if ctx.Err() == nil || app.profileInventory.job != nil || app.suggestions.checked || len(app.mods) != 0 ||
		app.counters["Profile inventory jobs canceled"] != 1 {
		t.Fatal("the same-root Vortex switch left reports from the previous deployment")
	}
}

func TestManagerSelectionShowsLiveProofSeparatelyFromNextSelection(t *testing.T) {
	root := temporaryRoot(t).Name()
	app := managerSelectionTestApp(t, root, "vortex")
	now := time.Now()
	old := managerSelection{Root: root, Manager: "vortex", Name: "Loaded",
		Selection: setupDigest([]byte("loaded")), Status: managerSelectionReady}
	next := managerSelection{Root: root, Manager: "vortex", Name: "Selected for next launch",
		Selection: setupDigest([]byte("next")), Status: managerSelectionReady}
	app.gameState, app.gameOpen = "running", true
	app.bindings = bindingView{Status: "ready", Generated: now.Unix(), Session: "game"}
	app.steamInvitePresence = steamInvitePresence{root: root, polled: now, session: "game", hasInventory: true}
	app.recordLoadedManagerSelectionLocked(old, "game")
	app.scanManagerSelection(t.Context(), func(context.Context, string, string) (managerSelection, error) {
		return next, nil
	})
	var view stateView
	app.populateManagerSelectionLocked(&view, now)
	if view.ManagerLoadedSelection == nil || view.ManagerLoadedSelection.Selection != old.Selection ||
		view.ManagerSelection == nil || view.ManagerSelection.Selection != next.Selection {
		t.Fatal("a change in the manager was presented as a change in the running game")
	}
	app.bindings.Session = "replacement"
	view = stateView{}
	app.populateManagerSelectionLocked(&view, now)
	if view.ManagerLoadedSelection != nil {
		t.Fatal("proof from another game was presented as the running profile")
	}
}

func TestManagerSelectionFollowsWhileOldSteamRouteRemainsRestorable(t *testing.T) {
	app, steam, game := steamRouteFixture(t, "r2modman", "windows")
	app.gameState, app.gameOpen = "closed", false
	first := app.config.Root
	other, _, _ := steamRouteFixture(t, "r2modman", "windows")
	second := other.config.Root
	ini := filepath.Join(game, steamDoorstopName)
	receipt := filepath.Join(app.dir, steamRouteReceiptName(game))
	writeSteamFixture(t, ini, steamRouteFixtureINI)
	starts := []string{steam}
	plan := app.planSteamRoute(t.Context(), starts, "windows")
	if _, err := app.changeSteamRouteFor(t.Context(), "enable", plan.Revision, starts, "windows"); err != nil {
		t.Fatal("could not establish the original Steam route", err)
	}
	fileBytes := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	before, originalReceipt := fileBytes(ini), fileBytes(receipt)
	selection := managerSelection{Root: second, Manager: "r2modman", Name: filepath.Base(filepath.Dir(second)),
		Selection: setupDigest([]byte(second)), Status: managerSelectionReady}
	reader := func(context.Context, string, string) (managerSelection, error) { return selection, nil }
	scope := app.selectedManagerScopeLocked()
	app.managerFollow.scope, app.managerFollow.observed, app.managerFollow.observedAt = scope, selection, time.Now()

	// A changed, unrestorable route must first be reviewed. A verified
	// receipt can remain through a manager profile switch.
	writeSteamFixture(t, ini, string(before)+"\n; external edit")
	app.followManagerSelectionWithSteamRoots(t.Context(), scope, selection, reader, starts, "windows")
	if app.config.Root != first || app.managerFollow.notice == "" {
		t.Fatal("manager follow orphaned a route it could not restore")
	}
	writeSteamFixture(t, ini, string(before))
	app.followManagerSelectionWithSteamRoots(t.Context(), scope, selection, reader, starts, "windows")
	if app.config.Root != second || app.managerFollow.routeNote == "" {
		t.Fatal("a safely reversible route blocked following the selected manager profile")
	}
	if !bytes.Equal(before, fileBytes(ini)) || !bytes.Equal(originalReceipt, fileBytes(receipt)) {
		t.Fatal("following the manager wrote Steam's launch options")
	}
	plan = app.planSteamRouteWithSelection(t.Context(), starts, "windows", reader)
	if plan.State != "switch" || !plan.CanSwitch || !plan.CanRestore || plan.CanEnable {
		t.Fatal("old Steam route was not restorable or appeared current after the switch")
	}
	if _, err := app.changeSteamRouteWithSelection(t.Context(), "restore", plan.Revision, starts, "windows", reader); err != nil {
		t.Fatal("the old route could not be restored after following the manager", err)
	}
	if string(fileBytes(ini)) != steamRouteFixtureINI {
		t.Fatal("route restoration did not recover the exact original options")
	}
}

func managerSelectionTestApp(t *testing.T, root, manager string) *App {
	t.Helper()
	app := newPackExchangeTestApp(t, root)
	app.config.Managers[root] = manager
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	app.gameState, app.gameOpen = "closed", false
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	return app
}
