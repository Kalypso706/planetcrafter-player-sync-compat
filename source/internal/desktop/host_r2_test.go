package desktop

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const hostR2FixtureMods = `- manifestVersion: 1
  name: Local-InventoryLayout
  installMode: managed
  versionNumber:
    major: 1
    minor: 0
    patch: 3
  enabled: true
  loaders: &loaders []
- manifestVersion: 1
  name: Local-Unrelated
  installMode: managed
  versionNumber:
    major: 1
    minor: 0
    patch: 0
  enabled: true
  loaders: *loaders
`

type hostR2Fixture struct {
	profile string
	mods    string
	dll     string
	cache   string
	data    []byte
}

func setupHostR2Fixture(t *testing.T) hostR2Fixture {
	t.Helper()
	rootPath := t.TempDir()
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	profile := "r2modmanPlus-local/ThePlanetCrafter/profiles/Expedition"
	bepinex := profile + "/BepInEx"
	const cache = "r2modmanPlus-local/ThePlanetCrafter/cache/Local-InventoryLayout/1.0.3"
	cacheDLL := cache + "/plugins/InventoryLayout.dll"
	dll := bepinex + "/plugins/Local-InventoryLayout/InventoryLayout.dll"
	data := localArchiveTestDLL()
	fileInF7Fixture(t, root, profile+"/mods.yml", hostR2FixtureMods)
	fileInF7Fixture(t, root, profile+"/_state/installation_state.yml", "currentState: []\n")
	fileInF7Fixture(t, root, bepinex+"/plugins/Local-Unrelated/Unrelated.dll", string(data))
	fileInF7Fixture(t, root, cache+"/manifest.json", `{"name":"InventoryLayout","version_number":"1.0.3"}`)
	fileInF7Fixture(t, root, cacheDLL, string(data))
	return hostR2Fixture{profile: filepath.Join(rootPath, filepath.FromSlash(bepinex)),
		mods: filepath.Join(rootPath, filepath.FromSlash(profile+"/mods.yml")),
		dll:  filepath.Join(rootPath, filepath.FromSlash(dll)), cache: filepath.Join(rootPath, filepath.FromSlash(cacheDLL)), data: data}
}

func (f hostR2Fixture) prepare(t *testing.T, managerOpen bool) (hostReconcileApply, error) {
	t.Helper()
	items := []packItem{{ID: "inventorylayout", Version: "1.0.3", Role: "required", SHA256: syncDigest(f.data)}}
	actual, _, err := inventoryPackItems(f.profile)
	if err != nil {
		t.Fatal(err)
	}
	return prepareR2HostReconcileWithProcessCheck(t.Context(), f.profile, "r2modman", items,
		buildPackPlan(items, actual, "r2modman", bindingView{}),
		func(context.Context, string) (bool, error) { return managerOpen, nil })
}

func TestHostR2MissingExactDeclaredPackageWhileManagerOpen(t *testing.T) {
	fixture := setupHostR2Fixture(t)
	apply, err := fixture.prepare(t, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	f, err := os.ReadFile(fixture.dll)
	if err != nil || !bytes.Equal(f, fixture.data) {
		t.Fatal("the pinned package file was not restored", err)
	}
	meta, err := os.ReadFile(fixture.mods)
	if err != nil || string(meta) != hostR2FixtureMods {
		t.Fatal("repair changed manager package metadata", err)
	}
	if _, err := os.Stat(filepath.Join(fixture.profile, "plugins/Local-Unrelated/Unrelated.dll")); err != nil {
		t.Fatal("repair changed an unrelated package", err)
	}
	apply, err = fixture.prepare(t, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context()); err != nil {
		t.Fatal("an already matched profile required manager shutdown", err)
	}
}

func TestHostR2PinnedReplacementAndConcurrentManagerEdits(t *testing.T) {
	fixture := setupHostR2Fixture(t)
	if err := os.MkdirAll(filepath.Dir(fixture.dll), 0700); err != nil {
		t.Fatal(err)
	}
	old := append(bytes.Clone(fixture.data), 1)
	if err := os.WriteFile(fixture.dll, old, 0600); err != nil {
		t.Fatal(err)
	}
	apply, err := fixture.prepare(t, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context()); err == nil {
		t.Fatal("a running manager did not block replacement")
	}
	apply, err = fixture.prepare(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.mods, []byte(hostR2FixtureMods+"# manager edit\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context()); err == nil {
		t.Fatal("a stale manager metadata snapshot allowed replacement")
	}
	b, err := os.ReadFile(fixture.dll)
	if err != nil || !bytes.Equal(b, old) {
		t.Fatal("a blocked repair changed the original DLL", err)
	}
	apply, err = fixture.prepare(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	b, err = os.ReadFile(fixture.dll)
	if err != nil || !bytes.Equal(b, fixture.data) {
		t.Fatal("the repair did not restore the reviewed bytes", err)
	}
}

func TestHostR2MissingRepairNeverClobbersConcurrentInstall(t *testing.T) {
	fixture := setupHostR2Fixture(t)
	apply, err := fixture.prepare(t, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(fixture.dll), 0700); err != nil {
		t.Fatal(err)
	}
	concurrent := append(bytes.Clone(fixture.data), 99)
	if err := os.WriteFile(fixture.dll, concurrent, 0600); err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context()); err == nil {
		t.Fatal("a concurrently installed different build was accepted")
	}
	b, err := os.ReadFile(fixture.dll)
	if err != nil || !bytes.Equal(b, concurrent) {
		t.Fatal("the new manager deployment was modified", err)
	}
}

func TestHostR2RejectsChangedCacheAndRollsBackPartialRepair(t *testing.T) {
	fixture := setupHostR2Fixture(t)
	apply, err := fixture.prepare(t, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fixture.cache, append(bytes.Clone(fixture.data), 22), 0600); err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context()); err == nil {
		t.Fatal("changed cache bytes passed revalidation")
	}
	if err := os.WriteFile(fixture.cache, fixture.data, 0600); err != nil {
		t.Fatal(err)
	}
	game, err := os.OpenRoot(filepath.Dir(filepath.Dir(filepath.Dir(fixture.profile))))
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	const cache = "cache/Local-Unrelated/1.0.0"
	fileInF7Fixture(t, game, cache+"/manifest.json", `{"name":"Unrelated","version_number":"1.0.0"}`)
	otherNew := append(bytes.Clone(fixture.data), 52)
	fileInF7Fixture(t, game, cache+"/plugins/Unrelated.dll", string(otherNew))
	target := []packItem{
		{ID: "inventorylayout", Version: "1.0.3", Role: "required", SHA256: syncDigest(fixture.data)},
		{ID: "unrelated", Version: "1.0.0", Role: "required", SHA256: syncDigest(otherNew)},
	}
	actual, _, err := inventoryPackItems(fixture.profile)
	if err != nil {
		t.Fatal(err)
	}
	apply, err = prepareR2HostReconcileWithProcessCheck(t.Context(), fixture.profile, "r2modman", target,
		buildPackPlan(target, actual, "r2modman", bindingView{}),
		func(context.Context, string) (bool, error) { return true, nil })
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context()); err == nil {
		t.Fatal("a running manager did not block the second repair")
	}
	if _, err := os.Stat(fixture.dll); !os.IsNotExist(err) {
		t.Fatal("the failed transaction retained its first repair", err)
	}
}

func TestHostR2DoesNotInstallUndeclaredCachedVersion(t *testing.T) {
	fixture := setupHostR2Fixture(t)
	currentVersion := strings.Replace(hostR2FixtureMods, "patch: 3", "patch: 4", 1)
	if err := os.WriteFile(fixture.mods, []byte(currentVersion), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.prepare(t, true); err == nil {
		t.Fatal("the manager's version selection was bypassed")
	}
	if _, err := os.Stat(fixture.dll); !os.IsNotExist(err) {
		t.Fatal("the undeclared version was installed", err)
	}
}

func (f hostR2Fixture) relocateCache(t *testing.T, relative string) string {
	t.Helper()
	target := filepath.Join(filepath.Dir(filepath.Dir(f.cache)), filepath.FromSlash(relative))
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.cache, target); err != nil {
		t.Fatal(err)
	}
	return target
}

func hostR2TestWrite(t *testing.T, file string, contents []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, contents, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestHostR2UsesProvenDeploymentLayout(t *testing.T) {
	for _, test := range []struct {
		name        string
		cachePath   string
		deployed    string
		shouldExist bool
	}{
		{"flat historical import", "plugins/InventoryLayout/InventoryLayout.dll", "InventoryLayout.dll", true},
		{"nested manager deployment", "BepInEx/plugins/InventoryLayout/InventoryLayout.dll", "InventoryLayout/InventoryLayout.dll", true},
		{"missing canonical nested path", "plugins/InventoryLayout/InventoryLayout.dll", "InventoryLayout/InventoryLayout.dll", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := setupHostR2Fixture(t)
			fixture.relocateCache(t, test.cachePath)
			pkgDir := filepath.Dir(fixture.dll)
			target := filepath.Join(pkgDir, filepath.FromSlash(test.deployed))
			old := append(bytes.Clone(fixture.data), 7)
			if test.shouldExist {
				hostR2TestWrite(t, target, old)
			}
			sibling := filepath.Join(pkgDir, "layout.xml")
			hostR2TestWrite(t, sibling, []byte("keep the package settings"))
			apply, err := fixture.prepare(t, false)
			if err != nil {
				t.Fatal(err)
			}
			if err := apply(t.Context()); err != nil {
				t.Fatal(err)
			}
			if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, fixture.data) {
				t.Fatal("the pinned DLL was not restored to the verified namespace location", err)
			}
			if data, err := os.ReadFile(sibling); err != nil || string(data) != "keep the package settings" {
				t.Fatal("repair changed a sibling package file", err)
			}
			other := filepath.Join(pkgDir, "InventoryLayout", "InventoryLayout.dll")
			if target == other {
				other = fixture.dll
			}
			if _, err := os.Lstat(other); !os.IsNotExist(err) {
				t.Fatal("repair installed a second layout", err)
			}
		})
	}
}

func TestHostR2RejectsUnverifiedAlternatesAndDisabledFiles(t *testing.T) {
	for _, test := range []struct {
		name    string
		prepare func(hostR2Fixture)
	}{
		{"other wrapper", func(f hostR2Fixture) {
			f.relocateCache(t, "plugins/PackageComponent/InventoryLayout.dll")
			hostR2TestWrite(t, f.dll, append(bytes.Clone(f.data), 3))
		}},
		{"disabled profile package", func(f hostR2Fixture) {
			hostR2TestWrite(t, f.mods, []byte(strings.Replace(hostR2FixtureMods, "enabled: true", "enabled: false", 1)))
		}},
		{"disabled flat alias", func(f hostR2Fixture) {
			f.relocateCache(t, "plugins/InventoryLayout/InventoryLayout.dll")
			hostR2TestWrite(t, f.dll+".old", f.data)
		}},
		{"conflicting disabled sibling", func(f hostR2Fixture) {
			f.relocateCache(t, "plugins/InventoryLayout/InventoryLayout.dll")
			hostR2TestWrite(t, f.dll, append(bytes.Clone(f.data), 3))
			hostR2TestWrite(t, filepath.Join(filepath.Dir(f.dll), "InventoryLayout", "InventoryLayout.dll.old"), f.data)
		}},
		{"ambiguous cache siblings", func(f hostR2Fixture) {
			hostR2TestWrite(t, filepath.Join(filepath.Dir(f.cache), "InventoryLayout", "InventoryLayout.dll"),
				append(bytes.Clone(f.data), 9))
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := setupHostR2Fixture(t)
			test.prepare(fixture)
			if apply, err := fixture.prepare(t, false); err == nil {
				t.Fatal("unverified repair was offered", apply != nil)
			}
		})
	}
}

func TestHostR2MissingRepairNeverOverridesConcurrentDisable(t *testing.T) {
	fixture := setupHostR2Fixture(t)
	fixture.relocateCache(t, "plugins/InventoryLayout/InventoryLayout.dll")
	apply, err := fixture.prepare(t, true)
	if err != nil {
		t.Fatal(err)
	}
	disabled := fixture.dll + ".old"
	hostR2TestWrite(t, disabled, fixture.data)
	if err := apply(t.Context()); err == nil {
		t.Fatal("a concurrent manager disable was ignored")
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(fixture.dll), "InventoryLayout", "InventoryLayout.dll")); !os.IsNotExist(err) {
		t.Fatal("repair resurrected the disabled plugin in the canonical layout")
	}
}

const hostR2NativeRecord = `{"manifestVersion":1,"name":"Local-InventoryLayout","installMode":"",
"versionNumber":{"major":1,"minor":0,"patch":3},"enabled":true,"onlineSource":false}`

func setupHostR2NativeFixture(t *testing.T) (fixture hostR2Fixture, cacheRecord, deployedRecord, state string) {
	t.Helper()
	fixture = setupHostR2Fixture(t)
	metadata := strings.Replace(hostR2FixtureMods, "installMode: managed", "installMode: ''\n  onlineSource: false", 1)
	hostR2TestWrite(t, fixture.mods, []byte(metadata))
	cacheRecord = filepath.Join(filepath.Dir(filepath.Dir(fixture.cache)), "mm_v2_manifest.json")
	deployedRecord = filepath.Join(filepath.Dir(fixture.dll), "mm_v2_manifest.json")
	hostR2TestWrite(t, cacheRecord, []byte(hostR2NativeRecord))
	hostR2TestWrite(t, deployedRecord, []byte(hostR2NativeRecord))
	state = filepath.Join(filepath.Dir(fixture.profile), "_state", "installation_state.yml")
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Dir(state)); err != nil {
		t.Fatal(err)
	}
	return fixture, cacheRecord, deployedRecord, state
}

func TestHostR2AttestedNativeImportWithoutInstallationState(t *testing.T) {
	fixture, cacheRecord, deployedRecord, state := setupHostR2NativeFixture(t)
	apply, err := fixture.prepare(t, true)
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context()); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(fixture.dll); err != nil || !bytes.Equal(data, fixture.data) {
		t.Fatal("the attested package DLL was not restored", err)
	}
	for _, file := range []string{cacheRecord, deployedRecord} {
		if data, err := os.ReadFile(file); err != nil || string(data) != hostR2NativeRecord {
			t.Fatal("repair changed a manager record", err)
		}
	}
	if _, err := os.Stat(state); !os.IsNotExist(err) {
		t.Fatal("repair created manager installation state", err)
	}
}

func TestHostR2NativeImportRequiresMatchingManagerRecords(t *testing.T) {
	for _, side := range []string{"cache", "deployed"} {
		t.Run(side, func(t *testing.T) {
			fixture, cached, deployed, _ := setupHostR2NativeFixture(t)
			record := cached
			if side == "deployed" {
				record = deployed
			}
			hostR2TestWrite(t, record, []byte(strings.Replace(hostR2NativeRecord, `"patch":3`, `"patch":4`, 1)))
			if _, err := fixture.prepare(t, true); err == nil {
				t.Fatal("native package version mismatch was accepted")
			}
		})
	}
}

func TestHostR2NativeImportRechecksStateAndAttestations(t *testing.T) {
	for _, change := range []string{"state", "cache", "deployed"} {
		t.Run(change, func(t *testing.T) {
			fixture, cached, deployed, state := setupHostR2NativeFixture(t)
			apply, err := fixture.prepare(t, true)
			if err != nil {
				t.Fatal(err)
			}
			if change == "state" {
				hostR2TestWrite(t, state, []byte("currentState: []\n"))
			} else {
				record := cached
				if change == "deployed" {
					record = deployed
				}
				hostR2TestWrite(t, record, []byte(hostR2NativeRecord+"\n"))
			}
			if err := apply(t.Context()); err == nil {
				t.Fatal("changed manager evidence was accepted")
			}
			if _, err := os.Stat(fixture.dll); !os.IsNotExist(err) {
				t.Fatal("repair wrote the DLL despite changed manager evidence", err)
			}
		})
	}
}

func TestHostR2RejectsRedirectedProfileAncestor(t *testing.T) {
	fixture := setupHostR2Fixture(t)
	gameDir := filepath.Dir(filepath.Dir(filepath.Dir(fixture.profile)))
	alias := filepath.Join(t.TempDir(), "ThePlanetCrafter")
	if err := os.Symlink(gameDir, alias); err != nil {
		t.Skipf("directory symlinks unavailable: %v", err)
	}
	selected := filepath.Join(alias, "profiles", "Expedition", "BepInEx")
	if _, err := hostR2ReadProfile(t.Context(), selected, "r2modman"); err == nil {
		t.Fatal("a redirected ancestor was accepted as a managed game directory")
	}
}
