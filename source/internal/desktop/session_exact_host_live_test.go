package desktop

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestSessionExactHostLive reads the selected host and its application state
// in place. It exercises the two read-only checks used to prepare a Steam
// offer, with no application startup or Steam interaction.
func TestSessionExactHostLive(t *testing.T) {
	root := os.Getenv("PLAYER_SYNC_TEST_EXACT_HOST_ROOT")
	appDir := os.Getenv("PLAYER_SYNC_TEST_EXACT_HOST_APP_DIR")
	prospective := os.Getenv("PLAYER_SYNC_TEST_EXACT_HOST_PROSPECTIVE_ROOT")
	if root == "" && appDir == "" && prospective == "" {
		t.Skip("set PLAYER_SYNC_TEST_EXACT_HOST_ROOT and PLAYER_SYNC_TEST_EXACT_HOST_APP_DIR")
	}
	if !filepath.IsAbs(root) || !filepath.IsAbs(appDir) || filepath.Clean(root) != root {
		t.Fatal("provide absolute paths to the canonical BepInEx root and application state")
	}
	settingsPath := filepath.Join(appDir, "settings.json")
	raw, settingsRevision, err := readSettingsFile(settingsPath)
	if err != nil {
		t.Fatalf("read desktop settings: %q", exactHostLiveError(err, root, appDir))
	}
	var stored config
	if !settingsRevision.present || json.Unmarshal(raw, &stored) != nil {
		t.Fatal("the selected application state has no readable desktop settings")
	}
	if stored.Root != root {
		t.Fatal("the explicit host root differs from the saved desktop selection")
	}
	manager := selectedManager(stored, root)
	if manager == "unknown" {
		t.Fatal("the saved host root has no selected manager")
	}
	library, libraryRevision, err := loadPackLibrary(appDir)
	if err != nil {
		t.Fatalf("read active ModPack: %q", exactHostLiveError(err, root, appDir))
	}
	onDiskActivation := library.Activations[root]
	if onDiskActivation.Active == nil {
		t.Fatal("the selected host root has no active ModPack on disk")
	}
	items := onDiskActivation.Active.Items
	t.Logf("saved manager=%s, active ModPack items=%d", manager, len(items))
	t.Run("Selected", func(t *testing.T) {
		checkExactHostLive(t, root, manager, appDir, items)
	})
	if prospective != "" {
		t.Run("Prospective", func(t *testing.T) {
			resolved, err := resolveRoot(prospective)
			if err != nil || !filepath.IsAbs(prospective) || prospective != resolved || prospective == root {
				t.Fatal("provide the canonical BepInEx root of a separate prospective profile")
			}
			if otherManager := selectedManager(stored, prospective); otherManager != "unknown" && otherManager != manager {
				t.Fatal("the prospective root uses a different manager")
			}
			t.Log("using the selected host's existing manager and active pins with the prospective deployment")
			checkExactHostLive(t, prospective, manager, appDir, items)
		})
	}
	_, currentSettings, err := readSettingsFile(settingsPath)
	if err != nil || settingsRevision != currentSettings {
		t.Error("desktop settings changed during the read-only check")
	}
	_, currentLibrary, err := loadPackLibrary(appDir)
	if err != nil || libraryRevision != currentLibrary {
		t.Error("the ModPack library changed during the read-only check")
	}
}

func checkExactHostLive(t *testing.T, root, manager, appDir string, items []packItem) {
	t.Helper()
	const deployedCount, runtimeCount, companionCount = 40, 38, 2
	var offered []packItem
	t.Run("Manifest", func(t *testing.T) {
		manifest, payloads, err := snapshotSessionManifestWithPackages(t.Context(), root, manager, items, true, appDir)
		if err != nil {
			t.Fatalf("host session manifest: %q", exactHostLiveError(err, root, appDir))
		}
		offered = steamInviteRequiredPlugins(manifest)
		var plugins, configs, patchers, fonts, assets, packageAssets int
		var totalBytes int64
		packages := make(map[string]int)
		for _, file := range manifest.Files {
			totalBytes += file.Size
			isPlugin := runtimePluginPath(file.Path)
			if isPlugin {
				plugins++
			}
			if owner, _, ok := sessionPackagePath(file.Path); ok {
				packages[owner]++
				if !isPlugin {
					packageAssets++
				}
				continue
			}
			if !file.matches(payloads[file.SHA256]) {
				t.Fatalf("a transferable manifest entry lacks its verified payload (%s)", filepath.Base(file.Path))
			}
			switch {
			case sessionConfigForPath(file.Path) != nil:
				configs++
			case file.Path == sessionMenuPatcher:
				patchers++
			case strings.HasPrefix(file.Path, sessionMenuDir+"fonts/"):
				fonts++
			case sessionPluginAssetForPath(file.Path) != nil:
				assets++
			}
		}
		t.Logf("manifest files=%d bytes=%d plugin DLLs=%d config projections=%d patchers=%d menu fonts=%d plugin assets=%d package assets=%d transferable digests=%d",
			len(manifest.Files), totalBytes, plugins, configs, patchers, fonts, assets, packageAssets, len(payloads))
		owners := slices.Sorted(maps.Keys(packages))
		t.Logf("independently sourced packages=%d", len(owners))
		for _, owner := range owners {
			t.Logf("independent package %s has %d pinned files", owner, packages[owner])
		}
		if plugins != deployedCount || len(offered) != deployedCount {
			t.Errorf("expected %d manifest DLLs and required plugin pins, got %d DLLs and %d pins", deployedCount, plugins, len(offered))
		}
		if configs == 0 || patchers != 1 || fonts == 0 || assets+packageAssets == 0 {
			t.Error("the manifest is missing supported gameplay configs, menu files or plugin assets")
		}
	})
	t.Run("RuntimeInventory", func(t *testing.T) {
		proof, deployed, err := snapshotSteamHostInventory(t.Context(), root, manager, items)
		if err != nil {
			t.Fatalf("host runtime inventory: %q", exactHostLiveError(err, root, appDir))
		}
		t.Logf("verified deployed DLLs=%d expected runtime hashes=%d companions=%d unclassified=%d",
			len(deployed), len(proof.expected), proof.companions, proof.unclassified)
		if len(deployed) != deployedCount || len(proof.expected) != runtimeCount || proof.companions != companionCount {
			t.Errorf("expected %d deployed DLLs, %d runtime hashes and %d companions", deployedCount, runtimeCount, companionCount)
		}
		for _, item := range offered {
			if deployed[item.ID].digest != item.SHA256 {
				t.Errorf("manifest and runtime snapshots disagree for %s", item.ID)
			}
		}
	})
}

func exactHostLiveError(err error, root, appDir string) string {
	message := err.Error()
	for current := err; current != nil; current = errors.Unwrap(current) {
		switch pathError := current.(type) {
		case *os.PathError:
			message = strings.ReplaceAll(message, pathError.Path, "<scoped-file>")
		case *os.LinkError:
			message = strings.NewReplacer(pathError.Old, "<scoped-file>", pathError.New, "<scoped-file>").Replace(message)
		}
	}
	return strings.NewReplacer(root, "<host-profile>", appDir, "<application-state>").Replace(message)
}
