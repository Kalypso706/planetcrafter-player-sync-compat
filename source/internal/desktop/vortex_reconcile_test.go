package desktop

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type vortexReconcileFixture struct {
	game   vortexGameProfiles
	root   string
	source templateSource
}

func vortexReconcileTestFixture(t *testing.T) vortexReconcileFixture {
	t.Helper()
	game, staging := t.TempDir(), t.TempDir()
	root := filepath.Join(game, "BepInEx")
	if err := os.MkdirAll(filepath.Join(root, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	writeVortexInventoryFixtureFile(t, game, "Planet Crafter.exe", []byte("installation marker"))
	return vortexReconcileFixture{
		game: vortexGameProfiles{Path: game, GameID: "planetcrafter", Instance: "instance", StagingPath: staging, ActiveID: "active"},
		root: root, source: templateSource{Instance: "instance", Profile: "active"},
	}
}

type vortexReconcileFixtureFile struct {
	source, target, relative string
	data                     []byte
}

func (f vortexReconcileFixture) deploy(t *testing.T, base, name string, files ...vortexReconcileFixtureFile) {
	t.Helper()
	var entries []map[string]string
	for _, file := range files {
		staged := filepath.Join(f.game.StagingPath, file.source)
		writeVortexInventoryFixtureFile(t, staged, file.relative, file.data)
		destination := filepath.Join(base, file.target, filepath.FromSlash(file.relative))
		if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(filepath.Join(staged, filepath.FromSlash(file.relative)), destination); err != nil {
			t.Fatal("the test filesystem must support hardlinks", err)
		}
		entries = append(entries, map[string]string{"source": file.source, "target": file.target, "relPath": file.relative})
	}
	writeVortexTestJSON(t, filepath.Join(base, name), map[string]any{
		"version": 1, "instance": f.game.Instance, "gameId": f.game.GameID,
		"targetPath": base, "stagingPath": f.game.StagingPath, "deploymentMethod": "hardlink_activator", "files": entries,
	})
}

func TestVortexReconcileVerifiedOverlapWithoutDeploymentFlag(t *testing.T) {
	f := vortexReconcileTestFixture(t)
	f.source.Mods = []templateMod{{ID: "loader", Folder: "Loader"}, {ID: "prereq", Folder: "Prerequisites"}}
	loader := localArchiveTestDLL()
	gamePath := f.game.Path
	f.deploy(t, gamePath, "vortex.deployment.game.json",
		vortexReconcileFixtureFile{"Loader", "", "BepInEx/core/BepInEx.dll", loader},
		vortexReconcileFixtureFile{"Prerequisites", "", "BepInEx/plugins/Example.dll", loader})
	writeVortexInventoryFixtureFile(t, filepath.Join(f.game.StagingPath, "Prerequisites"), "BepInEx/core/BepInEx.dll", loader)
	cache := vortexArchiveTestCache(t, "prereq", makeLocalArchiveTestZIP(t,
		localArchiveTestMember{"BepInEx/plugins/Example.dll", loader, 0600},
		localArchiveTestMember{"BepInEx/core/BepInEx.dll", loader, 0600}))
	archives := map[string]vortexReconcileArchive{
		"loader":        {packageID: "loader"},
		"prerequisites": {packageID: "prereq", archiveID: "missing-download-record"},
	}
	out, err := reconcileVortexFiles(t.Context(), f.root, f.source, f.game, archives, cache)
	if err != nil || out.overlaps != 1 || out.archiveMatches != 1 || out.archiveUnchecked != 1 ||
		len(out.groups) != 2 || len(out.groups["prerequisites"]) != 1 ||
		!bytes.Equal(out.groups["loader"]["core/BepInEx.dll"], loader) {
		t.Fatalf("identical loader overlap was not reconciled: overlap=%d groups=%d error=%v", out.overlaps, len(out.groups), err)
	}
	example := filepath.Join(f.game.StagingPath, "Prerequisites", "BepInEx", "plugins", "Example.dll")
	if err := os.WriteFile(example, append(loader, 1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := reconcileVortexFiles(t.Context(), f.root, f.source, f.game, archives, cache); !errors.Is(err, errVortexArchiveMismatch) {
		t.Fatalf("local ZIP did not detect a change to both staging and hardlinked deployment: %v", err)
	}
	writeVortexInventoryFixtureFile(t, filepath.Join(f.game.StagingPath, "Prerequisites"), "BepInEx/core/BepInEx.dll", append(loader, 1))
	if _, err := reconcileVortexFiles(t.Context(), f.root, f.source, f.game, nil, nil); err == nil || !strings.Contains(err.Error(), "different staged DLL") {
		t.Fatalf("altered overlapping DLL accepted: %v", err)
	}
}

func TestVortexReconcileRejectsUnownedOrReplacedDLLs(t *testing.T) {
	for _, installed := range []bool{false, true} {
		name := "unrecorded DLL"
		if installed {
			name = "replaced hardlink"
		}
		t.Run(name, func(t *testing.T) {
			f := vortexReconcileTestFixture(t)
			f.source.Mods = []templateMod{{ID: "source", Folder: "Package"}}
			addon := localArchiveTestDLL()
			f.deploy(t, filepath.Join(f.root, "plugins"), "vortex.deployment.bepinex-plugin.json",
				vortexReconcileFixtureFile{"Package", "", "Example.dll", addon})
			if installed {
				if err := os.Remove(filepath.Join(f.root, "plugins", "Example.dll")); err != nil {
					t.Fatal(err)
				}
				writeVortexInventoryFixtureFile(t, f.root, "plugins/Example.dll", addon)
			} else {
				writeVortexInventoryFixtureFile(t, filepath.Join(f.game.StagingPath, "Package"), "Unexpected.dll", addon)
			}
			if _, err := reconcileVortexFiles(t.Context(), f.root, f.source, f.game, nil, nil); err == nil {
				t.Fatal("an unowned DLL supplied recovery evidence")
			}
		})
	}
}

func TestVortexReconcileStagedOwnershipRejectsConflictingPluginLeaves(t *testing.T) {
	f := vortexReconcileTestFixture(t)
	f.source.Mods = []templateMod{{ID: "first", Folder: "First"}, {ID: "second", Folder: "Second"}}
	dll := localArchiveTestDLL()
	f.deploy(t, filepath.Join(f.root, "plugins"), "vortex.deployment.bepinex-plugin.json",
		vortexReconcileFixtureFile{"First", "First", "Example.dll", dll},
		vortexReconcileFixtureFile{"Second", "Second", "Example.dll", dll})
	if _, err := reconcileVortexFiles(t.Context(), f.root, f.source, f.game, nil, nil); err == nil || !strings.Contains(err.Error(), "conflicting plugin filenames") {
		t.Fatalf("ambiguous plugin ownership was accepted: %v", err)
	}
}

func TestVortexReconcilePluginAnchorKeepsOnlyOwnedCompanions(t *testing.T) {
	dll := sessionFixtureBridge(t)
	f := vortexReconcileTestFixture(t)
	f.source.Mods = []templateMod{{ID: "enabled", Folder: "Enabled"}}
	f.deploy(t, f.game.Path, "vortex.deployment.game.json",
		vortexReconcileFixtureFile{"Enabled", "Enabled", "Misplaced.dll", dll},
		vortexReconcileFixtureFile{"Enabled", "Enabled", "resources/settings.json", []byte("{}")},
		vortexReconcileFixtureFile{"Enabled", "Enabled", "resources/launcher.exe", []byte("tool")},
		vortexReconcileFixtureFile{"Enabled", "", "unrelated.json", []byte("{}")},
		vortexReconcileFixtureFile{"Other", "Other", "Other.dll", dll})
	out, err := reconcileVortexFiles(t.Context(), f.root, f.source, f.game, nil, nil)
	if err != nil || len(out.recovered) != 1 || out.recovered[0] != "Misplaced.dll" || len(out.groups) != 1 ||
		len(out.groups["enabled"]) != 2 || !bytes.Equal(out.groups["enabled"]["plugins/Enabled/Misplaced.dll"], dll) ||
		string(out.groups["enabled"]["plugins/Enabled/resources/settings.json"]) != "{}" {
		t.Fatalf("unexpected recovery anchors=%v copied=%d error=%v", out.recovered, len(out.groups["enabled"]), err)
	}
}

func TestVortexReconcileConnectorScopeAndFreshness(t *testing.T) {
	f := makeVortexInventoryFixture(t)
	f.legacy.Games[0].DeployedID = ""
	f.scan(t, true)
	writeVortexProfilesFixture(t, f.dir, f.legacy)
	root := filepath.Join(f.game, "BepInEx")
	s, err := readVortexReconcileSource(t.Context(), f.dir, root, "instance", "active", f.now)
	if err != nil || len(s.template.Mods) != 1 || s.template.Mods[0].ID != "first-8-1" || s.game.DeployedID != "" {
		t.Fatalf("could not establish active staged selection without asserting deployment: %v", err)
	}
	if _, err := readVortexReconcileSource(t.Context(), f.dir, root, "instance", "active", f.now.Add(vortexProfilesAge+time.Second)); err == nil {
		t.Fatal("an old connector selection was accepted")
	}
	if _, err := readVortexReconcileSource(t.Context(), f.dir, root, "other", "active", f.now); err == nil {
		t.Fatal("a different Vortex instance was accepted")
	}
	if _, err := readVortexReconcileSource(t.Context(), f.dir, root, "instance", "inactive", f.now); err == nil {
		t.Fatal("an inactive selection was treated as the manager's active source")
	}
}
