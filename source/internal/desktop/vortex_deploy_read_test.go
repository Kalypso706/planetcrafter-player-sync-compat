package desktop

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

type vortexDeploymentFixture struct {
	root, config       string
	game               vortexGameProfiles
	rootManifest       map[string]any
	pluginManifest     map[string]any
	rootManifestFile   string
	pluginManifestFile string
}

func missingVortexProfileFixture(t *testing.T) vortexDeploymentFixture {
	t.Helper()
	base := t.TempDir()
	settings := filepath.Join(base, "config")
	t.Setenv("APPDATA", settings)
	t.Setenv("XDG_CONFIG_HOME", settings)
	game := vortexGameProfiles{
		Path: filepath.Join(base, "The Planet Crafter"), StagingPath: filepath.Join(base, "Vortex", "planetcrafter", "mods"),
		GameID: "planetcrafter", Instance: "vortex-test",
		Profiles: []vortexProfile{{ID: "profile-1", Name: "Test profile"}},
		ActiveID: "profile-1", DeployedID: "profile-1",
	}
	root := filepath.Join(game.Path, "BepInEx")
	pluginRoot := filepath.Join(root, "plugins")
	patcher := filepath.Join("patchers", "ModConfMenu.Patcher.dll")
	menu := filepath.Join("plugins", "ModConfMenu")
	deploy := func(folder, rel string) map[string]string {
		rel = filepath.FromSlash(rel)
		staged := filepath.Join(game.StagingPath, "package", rel)
		deployed := filepath.Join(folder, rel)
		for _, directory := range []string{filepath.Dir(staged), filepath.Dir(deployed)} {
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(staged, []byte(filepath.Base(rel)), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(staged, deployed); err != nil {
			t.Skipf("file symlinks unavailable: %v", err)
		}
		return map[string]string{"source": "package", "relPath": rel}
	}
	manifest := func(folder string, entries ...map[string]string) map[string]any {
		return map[string]any{
			"version": 1, "instance": game.Instance, "gameId": game.GameID,
			"deploymentMethod": "symlink_activator", "targetPath": folder,
			"stagingPath": game.StagingPath, "files": entries,
		}
	}
	f := vortexDeploymentFixture{
		root: root, config: filepath.Join(settings, "PlanetCrafterPlayerSync"), game: game,
		rootManifest: manifest(root,
			deploy(root, patcher),
			deploy(root, filepath.Join(menu, "ModConfMenu.dll")),
			deploy(root, filepath.Join(menu, "theme.json")),
			deploy(root, filepath.Join(menu, "fonts", "OFL.txt")),
			deploy(root, filepath.Join("core", "BepInEx.dll"))),
		pluginManifest: manifest(pluginRoot,
			deploy(pluginRoot, "PlayerSyncPlugin.dll"),
			deploy(pluginRoot, "wall_corridors"),
			deploy(pluginRoot, "ARCHITECT/Presets/CompartmentRecolor_DeepOchre.json"),
			deploy(pluginRoot, "Spawn Objects/SpawnObject/items.txt"),
			deploy(pluginRoot, "private.txt")),
		rootManifestFile:   filepath.Join(root, "vortex.deployment.bepinex-root.json"),
		pluginManifestFile: filepath.Join(pluginRoot, "vortex.deployment.bepinex-plugin.json"),
	}
	writeVortexTestJSON(t, f.rootManifestFile, f.rootManifest)
	writeVortexTestJSON(t, f.pluginManifestFile, f.pluginManifest)
	return f
}

func TestVortexTypedDeploymentsWithoutProfileExtension(t *testing.T) {
	f := missingVortexProfileFixture(t)
	inventory, err := scanModpack(f.root, nil)
	if err != nil || inventory.incomplete || len(inventory.warnings) != 0 ||
		len(inventory.files) != 2 || inventory.manifestLinks != 2 {
		t.Fatalf("deployment inventory was not recovered: %+v, %v", inventory, err)
	}
	root, err := os.OpenRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	links := currentVortexLinks(root)
	if links == nil {
		t.Fatal("missing deployment links")
	}
	defer links.close()
	for _, name := range []string{
		"plugins/ModConfMenu/theme.json", "plugins/wall_corridors",
		"plugins/ARCHITECT/Presets/CompartmentRecolor_DeepOchre.json",
		"plugins/ModConfMenu/fonts/OFL.txt", "plugins/Spawn Objects/SpawnObject/items.txt",
		"patchers/ModConfMenu.Patcher.dll",
	} {
		if _, _, err := linkedVortexDigest(links, name, 1024); err != nil {
			t.Fatalf("reviewed deployment path %s could not be verified: %v", name, err)
		}
	}
	for _, name := range []string{"plugins/private.txt", "core/BepInEx.dll"} {
		if _, _, err := linkedVortexDigest(links, name, 1024); err == nil {
			t.Fatalf("deployment recovery read an unapproved path %s", name)
		}
	}
	if _, err := readVerifiedVortexBootstrap(root, "core/BepInEx.dll", 1024); err == nil {
		t.Fatal("deployment recovery granted bootstrap authority")
	}
	if _, err := readVortexProfileGame(f.game.Path); err == nil {
		t.Fatal("deployment recovery granted profile authority")
	}
	strict, err := scanModpackWithLinks(f.root, nil, false)
	if err != nil || strict.manifestLinks != 0 || strict.files["modconfmenu"].digest != "" {
		t.Fatalf("strict inventory followed a staging link: %+v %v", strict, err)
	}
}

func TestVortexTypedDeploymentsRejectUnverifiedScope(t *testing.T) {
	for _, test := range []string{"stale snapshot", "invalid snapshot", "different instance", "bad target", "traversal", "missing manifest"} {
		t.Run(test, func(t *testing.T) {
			f := missingVortexProfileFixture(t)
			switch test {
			case "stale snapshot":
				writeVortexLinkSnapshot(t, f.config, f.game, time.Now().Add(-2*time.Minute))
			case "invalid snapshot":
				writeVortexTestJSON(t, filepath.Join(f.config, vortexProfilesFile), "invalid")
			case "different instance":
				f.pluginManifest["instance"] = "other-instance"
			case "bad target":
				f.pluginManifest["targetPath"] = f.game.Path
			case "traversal":
				f.pluginManifest["files"].([]map[string]string)[0]["relPath"] = "../other.dll"
			}
			if test == "missing manifest" {
				if err := os.Remove(f.pluginManifestFile); err != nil {
					t.Fatal(err)
				}
			} else {
				writeVortexTestJSON(t, f.pluginManifestFile, f.pluginManifest)
			}
			root, err := os.OpenRoot(f.root)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			if links := currentVortexLinks(root); links != nil {
				links.close()
				t.Fatal("inconsistent deployment was accepted")
			}
		})
	}
}

func TestVortexTypedDeploymentRejectsChangedManifestDuringRead(t *testing.T) {
	f := missingVortexProfileFixture(t)
	root, err := os.OpenRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	links := currentVortexLinks(root)
	if links == nil {
		t.Fatal("missing deployment links")
	}
	defer links.close()
	changed := false
	_, err = links.read("plugins/PlayerSyncPlugin.dll", 1024, func(r io.Reader, _ int64) error {
		if _, err := io.ReadAll(r); err != nil {
			return err
		}
		f.pluginManifest["instance"] = "changed-during-read"
		writeVortexTestJSON(t, f.pluginManifestFile, f.pluginManifest)
		changed = true
		return nil
	})
	if err == nil || !changed {
		t.Fatalf("redeployment during a linked read was not rejected: %v", err)
	}
}

func TestVortexTypedDeploymentRechecksStagingIdentity(t *testing.T) {
	f := missingVortexProfileFixture(t)
	root, err := os.OpenRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	links := currentVortexLinks(root)
	if links == nil {
		t.Fatal("missing deployment links")
	}
	defer links.close()
	stage := f.game.StagingPath
	if err := os.Rename(stage, filepath.Join(filepath.Dir(stage), "renamed-mods")); err != nil {
		t.Skipf("staging directory cannot be renamed while open: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(stage, "package"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "package", "PlayerSyncPlugin.dll"), []byte("different bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := linkedVortexDigest(links, "plugins/PlayerSyncPlugin.dll", 1024); err == nil {
		t.Fatal("read accepted the former staging directory after it was replaced")
	}
}
