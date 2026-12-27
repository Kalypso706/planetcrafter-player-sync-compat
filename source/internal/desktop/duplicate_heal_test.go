package desktop

import (
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestHealProfileSnapshot(t *testing.T) {
	root := os.Getenv("PLAYERSYNC_TEST_SNAPSHOT")
	if root == "" {
		t.Skip("set PLAYERSYNC_TEST_SNAPSHOT to a disposable BepInEx snapshot containing pins.json")
	}
	data, err := os.ReadFile(filepath.Join(root, "pins.json"))
	if err != nil {
		t.Fatal(err)
	}
	var old []packItem
	if err = json.Unmarshal(data, &old); err != nil {
		t.Fatal(err)
	}
	inv, err := scanModpackWithLinks(root, nil, true)
	if err != nil || inv.incomplete || len(inv.warnings) != 0 {
		t.Fatalf("refresh blocked: %v %v", err, inv.warnings)
	}
	next, changed, err := nextInitializedPins(old, inv)
	if err != nil || !changed || len(old) != 6 || len(next) != 16 {
		t.Fatalf("pins %d -> %d, changed=%v err=%v", len(old), len(next), changed, err)
	}
	for _, pin := range old {
		if !slices.Contains(next, pin) {
			t.Fatalf("lost pin %s", pin.ID)
		}
	}
	if _, changed, err = nextInitializedPins(next, inv); changed || err != nil {
		t.Fatal("second refresh not stable", err)
	}
	t.Logf("profile pins %d -> %d; all six original pins preserved; second refresh stable", len(old), len(next))
}

func TestHealDuplicateDLL(t *testing.T) {
	root := temporaryRoot(t)
	for _, p := range []string{"plugins/RoverGears.dll", "plugins/RoverGears/RoverGears.dll"} {
		fileInF7Fixture(t, root, p, "same")
	}
	inv, err := scanModpack(root.Name(), nil)
	if err != nil || len(inv.warnings) > 0 || inv.files["rovergears"].digest != syncDigest([]byte("same")) {
		t.Fatalf("heal: %v %+v", err, inv)
	}
	for _, p := range []string{"plugins/RoverGears.dll", "plugins/RoverGears/RoverGears.dll"} {
		if initializedPluginMissing(steamPathKey(filepath.FromSlash(p)), inv) {
			t.Fatal("lost Vortex path", p)
		}
	}
	if err := root.WriteFile("plugins/RoverGears.dll", []byte("diff"), 0600); err != nil {
		t.Fatal(err)
	}
	inv, err = scanModpack(root.Name(), nil)
	if err != nil || inv.files["rovergears"].digest != "" || !strings.Contains(strings.Join(inv.warnings, " "), "rovergears") {
		t.Fatalf("conflict: %v %+v", err, inv)
	}
}

func TestHealSavedVortexProfile(t *testing.T) {
	snapshot := os.Getenv("PLAYERSYNC_TEST_SNAPSHOT")
	if snapshot == "" {
		t.Skip("requires snapshot")
	}
	sessionFixtureBridge(t)
	root := temporaryRoot(t).Name()
	game := vortexGameProfiles{Path: filepath.Dir(root), StagingPath: t.TempDir(), GameID: "planetcrafter", Instance: "test", Profiles: []vortexProfile{{ID: "active", Name: "Test"}}, ActiveID: "active", DeployedID: "active"}
	conf := t.TempDir()
	t.Setenv("APPDATA", conf)
	t.Setenv("XDG_CONFIG_HOME", conf)
	var files []map[string]string
	err := filepath.WalkDir(snapshot, func(file string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(file, ".dll") {
			return nil
		}
		rel, err := filepath.Rel(snapshot, file)
		if err != nil {
			return err
		}
		staged := filepath.Join(game.StagingPath, "pkg", rel)
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		writeSteamFixture(t, staged, string(b))
		target := filepath.Join(root, rel)
		if err = os.MkdirAll(filepath.Dir(target), 0700); err != nil {
			return err
		}
		files = append(files, map[string]string{"source": "pkg", "relPath": rel})
		return os.Link(staged, target)
	})
	if err != nil {
		t.Fatal(err)
	}
	writeVortexTestJSON(t, filepath.Join(root, "vortex.deployment.bepinex-root.json"), map[string]any{"version": 1, "instance": game.Instance, "gameId": game.GameID, "targetPath": root, "stagingPath": game.StagingPath, "deploymentMethod": "hardlink_activator", "files": files})
	writeVortexLinkSnapshot(t, filepath.Join(conf, "PlanetCrafterPlayerSync"), game, time.Now())
	a := newPackExchangeTestApp(t, root)
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	lib, rev, err := loadPackLibrary(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	var pins []packItem
	b, err := os.ReadFile(filepath.Join(snapshot, "pins.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(b, &pins); err != nil {
		t.Fatal(err)
	}
	if err = addInitialPackProfile(&lib, root, pins); err != nil {
		t.Fatal(err)
	}
	rev, err = savePackLibrary(a.dir, rev, lib)
	if err != nil {
		t.Fatal(err)
	}
	p := lib.Activations[root].Active
	a.config.Managers[root] = "vortex"
	a.config.StartupProfiles = map[string]initializedManagerProfile{root: {Manager: "vortex", Profile: p.ID, ManagerProfile: "active", Digest: initializedProfileDigest(p)}}
	if err = a.save(a.config); err != nil {
		t.Fatal(err)
	}
	revised, err := a.refreshInitializedManagerProfile(t.Context(), modpackLaunchForm{Root: root, Revision: rev}, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	lib, saved, err := loadPackLibrary(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	active := lib.Activations[root]
	if revised == rev || saved != revised || len(active.Active.Items) != 16 || active.Previous == nil || len(active.Previous.Items) != 6 {
		t.Fatal("incorrect saved profile or recovery copy")
	}
	t.Log("verified saved 16-entry active profile with six-entry rollback copy")
}
