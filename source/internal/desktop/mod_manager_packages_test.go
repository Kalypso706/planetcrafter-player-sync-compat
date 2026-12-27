package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModManagerPreservesF7Configuration(t *testing.T) {
	root := t.TempDir()
	before, err := readModManagerConfigs(t.Context(), root)
	if err != nil || len(before) != 0 {
		t.Fatal("an installation with no settings should still be importable", err)
	}
	cfg := "# User comment\r\n[Options]\r\nEnabled = true\r\n"
	stops := `{"version":1,"guids":["example.mod"]}`
	folder := openModManagerPackageFixture(t, root)
	fileInF7Fixture(t, folder, "config/example.mod.cfg", cfg)
	fileInF7Fixture(t, folder, modManagerStopFile, stops)
	fileInF7Fixture(t, folder, "config/modconfmenu.disabled-paths.json", `{"paths":["unused.dll"]}`)
	fileInF7Fixture(t, folder, "config/modconfmenu-imports/pending.json", "{}")
	copied, err := readModManagerConfigs(t.Context(), root)
	if err != nil || len(copied) != 2 {
		t.Fatal("expected only the BepInEx settings and the F7 disabled GUID file", len(copied), err)
	}
	if string(copied["config/example.mod.cfg"].data) != cfg || string(copied[modManagerStopFile].data) != stops {
		t.Fatal("F7 configuration changed during copy")
	}
}

func TestModManagerRejectsStaleAndAmbiguousStopMetadata(t *testing.T) {
	root := t.TempDir()
	folder := openModManagerPackageFixture(t, root)
	fileInF7Fixture(t, folder, modManagerStopFile, `{"version":1,"guids":["Example.Mod"]}`)
	stopped, rev, err := readModManagerStopped(t.Context(), root)
	if err != nil || !stopped["example.mod"] || rev == "" {
		t.Fatal("did not read current F7 disabled state", stopped, err)
	}
	name := filepath.Join(root, filepath.FromSlash(modManagerStopFile))
	if err := os.WriteFile(name, []byte(`{"version":1,"guids":[]}`), 0600); err != nil {
		t.Fatal(err)
	}
	next, nextRev, err := readModManagerStopped(t.Context(), root)
	if err != nil || len(next) != 0 || nextRev == rev {
		t.Fatal("a changed F7 disabled list did not invalidate the view", next, err)
	}
	if _, err := parseModManagerStopped([]byte(`{"version":1,"guids":["a","A"]}`)); err == nil {
		t.Fatal("accepted ambiguous duplicate GUIDs")
	}
}

func openModManagerPackageFixture(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	return root
}

func TestModManagerMaintainsDisabledDependencyClosure(t *testing.T) {
	evidence := []modManagerPackageEvidence{
		{pkg: nativePackage{Key: "base", Plugins: []nativePlugin{{ID: "library", Version: "2.0.0"}}}},
		{pkg: nativePackage{Key: "client", Plugins: []nativePlugin{{ID: "client", Name: "Client", Version: "1.0.0", Requires: map[string]string{"library": "2.0.0"}}}}},
	}
	if err := verifyModManagerStopDependencies(evidence, map[string]string{"library": "library"}); err == nil ||
		!strings.Contains(err.Error(), "requires library") {
		t.Fatal("allowed stopping a dependency of an enabled plugin", err)
	}
	if err := verifyModManagerStopDependencies(evidence, map[string]string{"client": "client", "library": "library"}); err != nil {
		t.Fatal("refused stopping the dependent and its library together", err)
	}
	evidence[0].pkg.Plugins[0].ID = bridgeGUID
	if err := verifyModManagerStopDependencies(evidence, map[string]string{bridgeGUID: bridgeGUID, "client": "client"}); err == nil {
		t.Fatal("allowed stopping the Player Sync bridge")
	}
}

func TestModManagerProtectsPrerequisitesByContents(t *testing.T) {
	for name, protected := range map[string]bool{
		"core/BepInEx.dll":                      true,
		"plugins/Bridge/PlayerSyncPlugin.dll":   true,
		"plugins/ModConfMenu/ModConfMenu.dll":   true,
		"patchers/ModConfMenu.Patcher.dll":      true,
		"plugins/Example/OrdinaryPlugin.dll":    false,
		"plugins/Example/Contents/unity.bundle": false,
	} {
		if modManagerProtected(nativePackage{Base: true, Files: map[string]string{name: "digest"}}) != protected {
			t.Fatalf("unexpected protection decision for %s", name)
		}
	}
}

func TestModManagerImportsActiveDLLsAndKeepsInstalledAssets(t *testing.T) {
	root := t.TempDir()
	folder := openModManagerPackageFixture(t, root)
	writeSessionLoaderFixture(t, folder)
	fileInF7Fixture(t, folder, "plugins/Test/Test.dll", string(localArchiveTestDLL()))
	fileInF7Fixture(t, folder, "plugins/Test/Test.dll.old", "inactive version")
	fileInF7Fixture(t, folder, "plugins/Test/files/guide.html", "<title>Local mod guide</title>")
	var notes nativeImportNotes
	groups, err := readNativeImportGroups(t.Context(), root, "manual", &notes)
	if err != nil || notes.inactiveDLLs != 1 {
		t.Fatal("expected one inactive source backup", notes, err)
	}
	files := groups["Test"]
	if files["plugins/Test/Test.dll"] == nil || files["plugins/Test/files/guide.html"] == nil ||
		files["plugins/Test/Test.dll.old"] != nil {
		t.Fatal("the imported package did not keep only its active files", files)
	}
	if _, err := folder.Stat("plugins/Test/Test.dll.old"); err != nil {
		t.Fatal("the original backup was changed", err)
	}
}
