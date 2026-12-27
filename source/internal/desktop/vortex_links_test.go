package desktop

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVortexAttestedLinkInventory(t *testing.T) {
	for _, activator := range []string{"symlink_activator", "symlink_activator_elevated"} {
		t.Run(activator, func(t *testing.T) {
			game, root, configDir := setupVortexLinkTest(t, activator)
			if !setupVortexMarkers(root) || checkManagerEvidence(root) == nil {
				t.Fatal("typed Vortex manifest did not protect the managed profile")
			}
			candidate, ok := scanSetupLocation(game.Path, "unknown")
			if !ok || candidate.Manager != "vortex" || !candidate.BepInEx {
				_, view := currentVortexProfileGame(game.Path)
				t.Logf("fresh=%v deployment=%q problem=%q", view.Fresh, view.DeployedID, view.Problem)
				d, e := os.OpenRoot(root)
				if e != nil {
					t.Fatal(e)
				}
				defer d.Close()
				links := currentVortexLinks(d)
				if links == nil {
					t.Fatal("deployment metadata unavailable")
				}
				defer links.close()
				const path = "core/BepInEx.dll"
				info, statErr := d.Lstat(path)
				target, readErr := d.Readlink(path)
				t.Logf("manifest=%v fileLink=%v statError=%v link=%q readError=%v", links.files, statErr == nil && vortexFileSymlink(info), statErr, target, readErr)
				parent, _, _, err := links.target(path)
				if err != nil {
					t.Fatal("loader staging target unavailable", err)
				}
				parent.Close()
				t.Fatalf("linked loader discovery failed: %+v", candidate)
			}
			inventory, err := scanModpack(root, nil)
			if err != nil || inventory.incomplete || len(inventory.warnings) != 0 || len(inventory.files) != 2 {
				t.Fatalf("inventory not ready: %+v %v", inventory, err)
			}
			for _, id := range []string{"modconfmenu", "playersyncplugin"} {
				if inventory.files[id].digest != setupDigest([]byte("plugin bytes "+id)) {
					t.Fatalf("wrong %s digest", id)
				}
			}
			view := inspectSetup(root, "vortex", "")
			if !view.BepInEx || !view.ModConfMenu || view.F7Ownership != "external" ||
				view.InstalledSHA256 != inventory.files["playersyncplugin"].digest || view.Problem != "" ||
				view.F7Claim || view.F7Export {
				t.Fatalf("setup did not verify linked DLLs as read-only: %+v", view)
			}
			strict, err := scanModpackWithLinks(root, nil, false)
			if err != nil || !strict.incomplete || strict.files["modconfmenu"].digest != "" {
				t.Fatalf("write inspection followed a staging link: %+v %v", strict, err)
			}
			writeVortexLinkSnapshot(t, configDir, game, time.Now().Add(-2*time.Minute))
			stale, err := scanModpack(root, nil)
			if err != nil || !stale.incomplete || stale.files["modconfmenu"].digest != "" {
				t.Fatalf("stale profile authorized linked read: %+v %v", stale, err)
			}
		})
	}
}

func TestVortexLinkRetargetAndLimits(t *testing.T) {
	game, root, _ := setupVortexLinkTest(t, "symlink_activator")
	dir, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	links := loadVortexLinks(dir, game)
	if links == nil {
		t.Fatal("manifest did not match")
	}
	defer links.close()
	const file = "plugins/ModConfMenu.dll"
	if _, _, err := linkedVortexDigest(links, file, 1); err == nil {
		t.Fatal("byte limit ignored")
	}
	outside := filepath.Join(t.TempDir(), "foreign.dll")
	if err := os.WriteFile(outside, []byte("unrelated content"), 0600); err != nil {
		t.Fatal(err)
	}
	retargeted := false
	if _, err := links.read(file, 1024, func(r io.Reader, _ int64) error {
		if _, err := io.ReadAll(r); err != nil {
			return err
		}
		destination := filepath.Join(root, file)
		if err := os.Remove(destination); err != nil {
			return err
		}
		if err := os.Symlink(outside, destination); err != nil {
			return err
		}
		retargeted = true
		return nil
	}); err == nil {
		t.Fatal("a retargeted link was accepted")
	}
	if !retargeted {
		t.Fatal("fixture link was never retargeted")
	}
	if _, _, err := linkedVortexDigest(links, file, 1024); err == nil {
		t.Fatal("unattested target was accepted")
	}
	game.GameID = "different-game"
	if other := loadVortexLinks(dir, game); other != nil {
		other.close()
		t.Fatal("another game accepted an unrelated manifest")
	}
}

func TestVerifiedVortexBootstrapScopeAndLimits(t *testing.T) {
	game, root, config := setupVortexLinkTest(t, "symlink_activator", map[string]string{
		"Unreviewed.dll":                                      "not a game bootstrap file",
		"BepInEx/core/Unreviewed.dll":                         "not a known loader file",
		"BepInEx/patchers/Unreviewed/ModConfMenu.Patcher.dll": "not a recognized deployment path",
	})
	gameRoot, err := os.OpenRoot(game.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer gameRoot.Close()
	bepinex, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer bepinex.Close()
	for _, test := range []struct {
		dir  *os.Root
		name string
		want string
	}{
		{gameRoot, "winhttp.dll", "native bootstrap"},
		{gameRoot, "doorstop_config.ini", "[General]"},
		{bepinex, "core/BepInEx.dll", "BepInEx loader"},
		{bepinex, "core/BepInEx.Preloader.dll", "BepInEx preloader"},
		{bepinex, "core/Mono.Cecil.dll", "BepInEx companion"},
	} {
		data, err := readVerifiedVortexBootstrap(test.dir, test.name, 1024)
		if err != nil || string(data) != test.want {
			t.Fatalf("failed to read verified %s: %q %v", test.name, data, err)
		}
	}
	for _, test := range []struct {
		dir   *os.Root
		name  string
		limit int64
	}{
		{gameRoot, "winhttp.dll", 1},
		{gameRoot, "BepInEx/core/BepInEx.dll", 1024},
		{bepinex, "../winhttp.dll", 1024},
		{bepinex, "core/../core/BepInEx.dll", 1024},
		{bepinex, "core/Unreviewed.dll", 1024},
		{bepinex, "plugins/ModConfMenu.dll", 1024},
		{gameRoot, "Unreviewed.dll", 1024},
	} {
		if _, err := readVerifiedVortexBootstrap(test.dir, test.name, test.limit); err == nil {
			t.Fatalf("unexpected bootstrap access to %s", test.name)
		}
	}
	links := currentVortexLinks(bepinex)
	defer links.close()
	if _, _, err := linkedVortexDigest(links, "patchers/Nexus-ModConfMenu/ModConfMenu.Patcher.dll", 1024); err != nil {
		t.Fatal("the attested menu patcher could not be read", err)
	}
	if _, _, err := linkedVortexDigest(links, "patchers/Unreviewed/ModConfMenu.Patcher.dll", 1024); err == nil {
		t.Fatal("patcher outside the exact allowlist was trusted")
	}
	game.ActiveID = "another-profile"
	writeVortexLinkSnapshot(t, config, game, time.Now())
	if _, err := readVerifiedVortexBootstrap(gameRoot, "winhttp.dll", 1024); err == nil {
		t.Fatal("a stale game deployment was trusted")
	}
}

func TestVerifiedVortexBootstrapRejectsRelativeRetarget(t *testing.T) {
	game, _, _ := setupVortexLinkTest(t, "symlink_activator_elevated")
	gameRoot, err := os.OpenRoot(game.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer gameRoot.Close()
	leaf := filepath.Join(game.Path, "winhttp.dll")
	relative, err := filepath.Rel(game.Path, filepath.Join(game.StagingPath, "Test-package", "winhttp.dll"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(leaf); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(relative, leaf); err != nil {
		t.Fatal(err)
	}
	if _, err := readVerifiedVortexBootstrap(gameRoot, "winhttp.dll", 1024); err == nil {
		t.Fatal("a traversing relative link was trusted")
	}
}

func setupVortexLinkTest(t *testing.T, activator string, extras ...map[string]string) (vortexGameProfiles, string, string) {
	t.Helper()
	base := t.TempDir()
	game := vortexGameProfiles{
		Path: filepath.Join(base, "game"), StagingPath: filepath.Join(base, "staging"),
		GameID: "planetcrafter", Instance: "vortex-test",
		Profiles: []vortexProfile{{ID: "profile-1", Name: "Test profile"}},
		ActiveID: "profile-1", DeployedID: "profile-1",
	}
	config := filepath.Join(base, "config")
	t.Setenv("APPDATA", config)
	t.Setenv("XDG_CONFIG_HOME", config)
	root := filepath.Join(game.Path, "BepInEx")
	var files []map[string]string
	contentsByName := map[string]string{
		"winhttp.dll":                                                "native bootstrap",
		"doorstop_config.ini":                                        "[General]",
		"BepInEx/plugins/ModConfMenu.dll":                            "plugin bytes modconfmenu",
		"BepInEx/plugins/PlayerSyncPlugin.dll":                       "plugin bytes playersyncplugin",
		"BepInEx/plugins/README.md":                                  "package readme",
		"BepInEx/core/BepInEx.dll":                                   "BepInEx loader",
		"BepInEx/core/BepInEx.Preloader.dll":                         "BepInEx preloader",
		"BepInEx/core/Mono.Cecil.dll":                                "BepInEx companion",
		"BepInEx/patchers/Nexus-ModConfMenu/ModConfMenu.Patcher.dll": "menu patcher",
	}
	for _, extra := range extras {
		for name, content := range extra {
			contentsByName[name] = content
		}
	}
	for _, leaf := range sessionLoaderFiles {
		name := "BepInEx/core/" + leaf
		if _, found := contentsByName[name]; !found {
			contentsByName[name] = "BepInEx companion " + leaf
		}
	}
	for name, contents := range contentsByName {
		deployed := filepath.Join(game.Path, filepath.FromSlash(name))
		staged := filepath.Join(game.StagingPath, "Test-package", filepath.FromSlash(name))
		for _, path := range []string{filepath.Dir(deployed), filepath.Dir(staged)} {
			if err := os.MkdirAll(path, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(staged, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(staged, deployed); err != nil {
			t.Skipf("file symlinks unavailable: %v", err)
		}
		files = append(files, map[string]string{"source": "Test-package", "relPath": filepath.FromSlash(name)})
	}
	manifest := map[string]any{
		"version": 1, "instance": game.Instance, "gameId": game.GameID,
		"targetPath": game.Path, "stagingPath": game.StagingPath,
		"deploymentMethod": activator, "files": files,
	}
	writeVortexTestJSON(t, filepath.Join(game.Path, "vortex.deployment.bepinex.json"), manifest)
	data, err := os.ReadFile(filepath.Join(game.Path, "vortex.deployment.bepinex.json"))
	if err != nil || !strings.Contains(string(data), "PlayerSyncPlugin.dll") {
		t.Fatal("bridge link missing in fixture")
	}
	dir := filepath.Join(config, "PlanetCrafterPlayerSync")
	writeVortexLinkSnapshot(t, dir, game, time.Now())
	return game, root, dir
}

func writeVortexLinkSnapshot(t *testing.T, dir string, game vortexGameProfiles, updated time.Time) {
	t.Helper()
	writeVortexTestJSON(t, filepath.Join(dir, vortexProfilesFile), vortexProfilesSnapshot{
		Schema: 1, UpdatedMS: updated.UnixMilli(), Games: []vortexGameProfiles{game},
	})
}

func writeVortexTestJSON(t *testing.T, path string, data any) {
	t.Helper()
	raw, err := json.Marshal(data)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
}
