package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeManagedInventoryFixture(t *testing.T, base, member string, raw []byte) {
	t.Helper()
	dst := filepath.Join(base, filepath.FromSlash(member))
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func managedInventoryFixturePackage(t *testing.T, home, label string, files map[string][]byte, plugin nativePlugin) nativePackage {
	t.Helper()
	pkg := nativePackage{Label: label, Plugins: []nativePlugin{plugin}, Files: make(map[string]string)}
	for name, raw := range files {
		pkg.Files[name] = syncDigest(raw)
	}
	pkg.Key = nativeKey(pkg.Files)
	raw, err := json.Marshal(pkg)
	if err != nil {
		t.Fatal(err)
	}
	writeManagedInventoryFixture(t, home, "packages/"+pkg.Key+"/package.json", raw)
	return pkg
}

func managedInventoryFixtureProfile(t *testing.T, home, id, name string, files map[string][]byte, keys ...string) string {
	t.Helper()
	raw, err := json.Marshal(nativeProfile{Name: name, Keys: keys})
	if err != nil {
		t.Fatal(err)
	}
	writeManagedInventoryFixture(t, home, "profiles/"+id+"/profile.json", raw)
	root := filepath.Join(home, "profiles", id, "BepInEx")
	for member, data := range files {
		writeManagedInventoryFixture(t, root, member, data)
	}
	return root
}

func TestProfileInventoryManagedKeepsNamedSnapshotsSeparate(t *testing.T) {
	app := &App{dir: t.TempDir()}
	home := filepath.Join(app.dir, "Managed")
	files := map[string][]byte{
		"plugins/fixture/fixture.dll": []byte("pinned plugin"),
		"plugins/fixture/library.dat": []byte("pinned resource"),
	}
	pkg := managedInventoryFixturePackage(t, home, "Fixture Package", files, nativePlugin{
		File: "fixture.dll", ID: "fixture.plugin", Version: "1.2.3",
	})
	active := managedInventoryFixtureProfile(t, home, "pack-active", "Same name", files, pkg.Key)
	managedInventoryFixtureProfile(t, home, "pack-inactive", "Same name", files, pkg.Key)
	writeManagedInventoryFixture(t, home, "profiles/pack-broken/profile.json", []byte("truncated record"))
	result, warnings := app.scanNativeProfileInventory(t.Context(), profileInventoryScope{root: active})
	if len(warnings) != 0 || len(result) != 3 {
		t.Fatalf("Managed listing lost a profile: warnings %v, count %d", warnings, len(result))
	}
	if result[0].nativeID != "pack-active" || !result[0].Active || result[2].nativeID != "pack-inactive" || result[2].Active {
		t.Fatal("duplicate names replaced distinct native identities")
	}
	for _, entry := range []profileInventoryEntry{result[0], result[2]} {
		if entry.Status != "ready" || entry.Evidence != "staged" || !entry.cloneable || len(entry.items) != 1 ||
			entry.items[0].ID != "fixture" || entry.items[0].Version != "1.2.3" ||
			entry.items[0].SHA256 != pkg.Files["plugins/fixture/fixture.dll"] || len(entry.Packages) != 1 ||
			entry.Packages[0].SHA256 != pkg.Key {
			t.Fatalf("Managed snapshot did not match its pins: %+v", entry.profileInventoryProfile)
		}
	}
	if result[1].Status != "incomplete" || result[1].cloneable || result[1].Note == "" {
		t.Fatal("malformed Managed snapshot was not reported")
	}
}

func TestProfileInventoryManagedChecksOnlyPinnedDependencies(t *testing.T) {
	app := &App{dir: t.TempDir()}
	home := filepath.Join(app.dir, "Managed")
	files := map[string][]byte{"plugins/fixture.dll": []byte("fixture plugin")}
	pkg := managedInventoryFixturePackage(t, home, "Fixture Package", files, nativePlugin{
		File: "fixture.dll", ID: "fixture", Name: "Fixture", Version: "1.0.0", Requires: map[string]string{"required": "2.0"},
	})
	dep := managedInventoryFixturePackage(t, home, "Available Package",
		map[string][]byte{"plugins/required.dll": []byte("available dependency")},
		nativePlugin{File: "required.dll", ID: "required", Version: "2.0"})
	managedInventoryFixtureProfile(t, home, "pack-unfulfilled", "Unfulfilled", files, pkg.Key)
	files["plugins/required.dll"] = []byte("available dependency")
	managedInventoryFixtureProfile(t, home, "pack-finished", "Finished", files, pkg.Key, dep.Key)
	result, _ := app.scanNativeProfileInventory(t.Context(), profileInventoryScope{})
	if len(result) != 2 || !result[0].cloneable || result[1].cloneable ||
		!strings.Contains(result[1].Note, "requires required 2.0") {
		t.Fatalf("Managed dependency was not checked against the pinned selection: %+v", result)
	}
}

func TestProfileInventoryManagedRejectsChangedMaterial(t *testing.T) {
	for _, file := range []string{"plugins/fixture.dll", "plugins/fixture.dat", "plugins/extra.dll", "plugins/copy/fixture.dll"} {
		t.Run(file, func(t *testing.T) {
			app := &App{dir: t.TempDir()}
			home := filepath.Join(app.dir, "Managed")
			files := map[string][]byte{
				"plugins/fixture.dll": []byte("fixture plugin"),
				"plugins/fixture.dat": []byte("fixture resource"),
			}
			pkg := managedInventoryFixturePackage(t, home, "Fixture Package", files,
				nativePlugin{File: "fixture.dll", ID: "fixture", Version: "1.0.0"})
			root := managedInventoryFixtureProfile(t, home, "pack-fixture", "Fixture", files, pkg.Key)
			replacement := []byte("modified")
			if file == "plugins/copy/fixture.dll" {
				replacement = files["plugins/fixture.dll"]
			}
			writeManagedInventoryFixture(t, root, file, replacement)
			result, _ := app.scanNativeProfileInventory(t.Context(), profileInventoryScope{})
			if len(result) != 1 || result[0].cloneable || result[0].Status != "incomplete" || result[0].Note == "" {
				t.Fatalf("changed material was accepted: %+v", result)
			}
		})
	}
}

func TestProfileInventoryManagedLocal(t *testing.T) {
	dir := os.Getenv("PLAYER_SYNC_TEST_MANAGED_PROFILE_DIR")
	if dir == "" {
		t.Skip("requires the local Player Sync state directory")
	}
	app := &App{dir: dir}
	profiles, warnings := app.scanNativeProfileInventory(t.Context(), profileInventoryScope{})
	ready := 0
	for _, profile := range profiles {
		if profile.Status == "ready" && profile.Evidence == "staged" && profile.cloneable {
			ready++
			t.Logf("Verified snapshot with %d package pins and %d DLLs.", len(profile.Packages), len(profile.items))
		} else {
			t.Log(profile.Note)
		}
	}
	if ready == 0 {
		t.Fatalf("No Managed snapshot verified among %d records (%d listing warnings).", len(profiles), len(warnings))
	}
}
