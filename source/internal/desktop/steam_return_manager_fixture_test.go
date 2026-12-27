package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// This lab models a Vortex hardlink deployment. The connector snapshot and
// deployment manifest go through the same readers as a real manager launch.
// The only launch substitutes are Steam command resolution and process I/O.
type returnManagerFixture struct {
	app         *App
	root        string
	manager     string
	profileFile string
	game        vortexGameProfiles
	entries     []map[string]string
	processOpen atomic.Bool
	launches    atomic.Int32
}

func prepareReturnManagerFixture(t *testing.T) *returnManagerFixture {
	t.Helper()
	bridge := sessionFixtureBridge(t)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	configDirectory := filepath.Join(base, "Config")
	t.Setenv("XDG_CONFIG_HOME", configDirectory)
	t.Setenv("APPDATA", configDirectory)
	game := filepath.Join(base, "The Planet Crafter")
	root := filepath.Join(game, "BepInEx")
	for _, dir := range []string{filepath.Join(root, "plugins"), filepath.Join(configDirectory, "PlanetCrafterPlayerSync")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	loader, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer loader.Close()
	writeSessionLoaderFixture(t, loader)
	writeVortexInventoryFixtureFile(t, game, "Planet Crafter.exe", []byte("fixture installation marker"))
	app := newPackExchangeTestApp(t, root)
	fixture := &returnManagerFixture{
		app: app, root: root, manager: "vortex",
		profileFile: filepath.Join(configDirectory, "PlanetCrafterPlayerSync", vortexProfilesFile),
		game: vortexGameProfiles{
			Path: game, GameID: "planetcrafter", Instance: "return-fixture",
			StagingPath: filepath.Join(base, "Vortex", "planetcrafter", "mods"),
			ActiveID:    "selected", DeployedID: "selected", HostScope: steamTestID("e"),
			Profiles: []vortexProfile{{ID: "selected", Name: "Return fixture"}},
		},
	}
	fixture.deployDLL(t, "PlayerSync-Prerequisites", "plugins/"+bridgeDLL, bridge)
	fixture.deployDLL(t, "ModConfMenu", sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL())
	fixture.publishDeployment(t)
	app.config.Managers[root] = fixture.manager
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	app.sessionParent = t.Context()
	app.sessionLocalOnly = true
	app.gameOpen, app.gameState = false, "closed"
	app.checkGame = func(context.Context) (bool, error) { return fixture.processOpen.Load(), nil }
	app.launchCommand = func(string, string) (modpackLaunchCommand, error) { return modpackLaunchCommand{}, nil }
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		fixture.launches.Add(1)
		return nil
	}
	return fixture
}

func (f *returnManagerFixture) deployDLL(t *testing.T, source, file string, data []byte) {
	t.Helper()
	if !managedLocalDLL(data) || !strings.EqualFold(filepath.Ext(file), ".dll") {
		t.Fatal("invalid test deployment DLL")
	}
	f.deployMember(t, source, file, data)
}

func (f *returnManagerFixture) deployMember(t *testing.T, source, file string, data []byte) {
	t.Helper()
	if !vortexRelative(source) || filepath.Base(source) != source ||
		!vortexRelative(file) || !strings.HasPrefix(file, "plugins/") {
		t.Fatal("invalid test deployment package member")
	}
	relative := filepath.Join("BepInEx", filepath.FromSlash(file))
	for _, entry := range f.entries {
		if strings.EqualFold(entry["relPath"], relative) {
			t.Fatal("test deployment already contains that plugin")
		}
	}
	staged := filepath.Join(f.game.StagingPath, source)
	writeVortexInventoryFixtureFile(t, staged, relative, data)
	deployed := filepath.Join(f.game.Path, relative)
	if err := os.MkdirAll(filepath.Dir(deployed), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(filepath.Join(staged, relative), deployed); err != nil {
		t.Fatal("create test Vortex hardlink:", err)
	}
	observed, err := os.ReadFile(deployed)
	if err != nil || !bytes.Equal(observed, data) {
		t.Fatal("test Vortex deployment changed the verified member bytes")
	}
	f.entries = append(f.entries, map[string]string{"source": source, "relPath": relative})
}

func (f *returnManagerFixture) publishDeployment(t *testing.T) {
	t.Helper()
	writeVortexTestJSON(t, filepath.Join(f.game.Path, "vortex.deployment.game.json"), map[string]any{
		"version": 1, "instance": f.game.Instance, "gameId": f.game.GameID,
		"targetPath": f.game.Path, "stagingPath": f.game.StagingPath,
		"deploymentMethod": "hardlink_activator", "files": f.entries,
	})
	f.refreshConnector(t)
}

func (f *returnManagerFixture) refreshConnector(t *testing.T) {
	t.Helper()
	writeVortexTestJSON(t, f.profileFile, vortexProfilesSnapshot{
		Schema: 1, UpdatedMS: time.Now().UnixMilli(), Games: []vortexGameProfiles{f.game},
	})
}

// The caller supplies the exact bytes accepted from the test publisher ZIP.
// Write the manager's staging member before simulating Deploy Mods.
func (f *returnManagerFixture) addMod(t *testing.T, id, version string, data []byte, assets ...localArchiveTestMember) {
	t.Helper()
	pluginID := modpackID(id + ".dll")
	if f.processOpen.Load() || !validLocalInstallID(pluginID) || filepath.Base(id) != id ||
		!vortexRelative(id) || !vortexRelative(version) || filepath.Base(version) != version {
		t.Fatal("fixture can only deploy a named test mod while the game is closed")
	}
	digest := syncDigest(data)
	checked := make(map[string]sessionFile, len(assets))
	for _, asset := range assets {
		for _, policy := range sessionPluginAssets {
			if policy.pluginID == pluginID && policy.leaf == asset.name && policy.matchesOwner(digest) {
				checked[asset.name] = sessionFileRecord(policy.destination(), asset.data)
				break
			}
		}
	}
	if len(checked) != len(assets) || validateSessionPluginAssets(map[string]string{pluginID: digest}, checked) != nil {
		t.Fatal("the test publisher package is missing reviewed assets or their bytes changed")
	}
	source, folder := id+"-"+version, "plugins/"+id+"/"
	f.deployDLL(t, source, folder+id+".dll", data)
	for _, asset := range assets {
		f.deployMember(t, source, folder+asset.name, asset.data)
	}
	f.publishDeployment(t)
}

// The game writes these settings locally, outside of the manager's package
// manifests. Return the canonical bytes so the session test can count and
// verify the exact reviewed settings transferred to the guest.
func (f *returnManagerFixture) addModConfig(t *testing.T, relative string, data []byte) []byte {
	t.Helper()
	if f.processOpen.Load() || !vortexRelative(relative) || !strings.HasPrefix(relative, "config/") {
		t.Fatal("fixture can only save reviewed settings while the game is closed")
	}
	schema := sessionConfigForPath(relative)
	if schema == nil {
		t.Fatal("the test mod config has no reviewed session settings")
	}
	canonical, err := canonicalSessionConfig(schema, data)
	if err != nil {
		t.Fatal("could not verify test mod settings:", err)
	}
	writeVortexInventoryFixtureFile(t, f.root, relative, data)
	return canonical
}

// Obtain simulated loaded hashes from the read-back deployment, independently
// of the host launch job's review and the invitation's advertised manifest.
func (f *returnManagerFixture) loaded(t *testing.T) []string {
	t.Helper()
	plugins := filepath.Join(f.root, "plugins")
	var hashes []string
	err := filepath.WalkDir(plugins, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.EqualFold(filepath.Ext(path), ".dll") {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		hashes = append(hashes, syncDigest(data))
		return nil
	})
	dllCount := 0
	for _, entry := range f.entries {
		if strings.EqualFold(filepath.Ext(entry["relPath"]), ".dll") {
			dllCount++
		}
	}
	if err != nil || len(hashes) != dllCount {
		t.Fatalf("could not read the complete test Vortex plugin deployment: %v", err)
	}
	sort.Strings(hashes)
	return hashes
}

func (f *returnManagerFixture) launch(t *testing.T) {
	t.Helper()
	if f.processOpen.Load() {
		t.Fatal("the previous simulated game is still open")
	}
	f.refreshConnector(t)
	before := f.launches.Load()
	selection, err := readReadyManagerHostSelection(t.Context(), f.root, f.manager, "")
	if err != nil {
		t.Fatal("the deployed fixture manager profile could not be selected:", err)
	}
	body, err := json.Marshal(hostLaunchForm{
		Action: "start", Source: "manager", Root: f.root, Manager: f.manager, Selection: selection.Selection,
	})
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + f.app.address
	request := httptest.NewRequest(http.MethodPost, origin+"/api/host-launch", bytes.NewReader(body))
	request.Header.Set("Origin", origin)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", f.app.csrf)
	response := httptest.NewRecorder()
	f.app.Handler().ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("could not request the manager Host launch: %d %s", response.Code, response.Body.String())
	}
	deadline := time.Now().Add(8 * time.Second)
	for {
		f.app.mu.Lock()
		view := f.app.hostLaunchSnapshotLocked(time.Now())
		f.app.mu.Unlock()
		if view.Phase == "verifying" && f.launches.Load() == before+1 {
			f.processOpen.Store(true)
			return
		}
		if view.Phase == "failed" || time.Now().After(deadline) {
			t.Fatalf("manager Host did not dispatch once: %s (%s)", view.Phase, view.Message)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (f *returnManagerFixture) closeGame(t *testing.T) {
	t.Helper()
	f.processOpen.Store(false)
	f.app.scanSessionState(t.Context())
	if f.app.snapshot().GameOpen {
		t.Fatal("Player Sync did not observe the simulated game exit")
	}
	// Model a player returning after the normal Steam launch cooldown elapsed.
	f.app.launchMu.Lock()
	f.app.lastLaunch = time.Now().Add(-2 * modpackLaunchCooldown)
	f.app.launchMu.Unlock()
}

func TestReturnManagerFixtureDispatchesChangedManagerMods(t *testing.T) {
	fixture := prepareReturnManagerFixture(t)
	for index, name := range []string{"ReturnFixtureAlpha", "ReturnFixtureBeta"} {
		plugin := managerPluginFixture("com.test."+name, name, "1.0.0")
		fixture.addMod(t, name, "1.0.0", plugin)
		fixture.launch(t)
		loaded := fixture.loaded(t)
		if len(loaded) != 3+index {
			t.Fatal("the newly enabled DLL was absent from the running fixture")
		}
		now := time.Now()
		session := steamTestID([]string{"1", "2"}[index])
		fixture.app.mu.Lock()
		fixture.app.gameOpen, fixture.app.gameState = true, "running"
		fixture.app.bindings = bindingView{Status: "ready", Session: session, Generated: now.Unix()}
		fixture.app.mu.Unlock()
		fixture.app.steamInviteBridge(packExchangeHTTP{}, steamInviteBridgeForm{
			Protocol: steamInviteBridgeProtocol, Session: session, Self: steamTestHost, Loaded: loaded,
			Context: &steamInviteContext{World: "other", Phase: "menu"},
		}, now)
		if state := fixture.app.snapshot(); state.HostLaunch.Phase != "ready" || state.ManagerLoadedSelection == nil {
			t.Fatal("fresh menu proof did not confirm the actual manager deployment")
		}
		fixture.closeGame(t)
	}
	library, _, err := loadPackLibrary(fixture.app.dir)
	if err != nil || len(library.Profiles) != 0 || len(library.Activations) != 0 || fixture.launches.Load() != 2 {
		t.Fatal("the manager launches changed the saved lists or did not dispatch exactly one game each")
	}
}
