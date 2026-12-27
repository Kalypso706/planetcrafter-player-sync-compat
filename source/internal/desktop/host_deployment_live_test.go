package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

// Replay a missing manager-owned DLL using the opted-in fixture's package.
// All writes, including any background repair, are confined to disposable
// profiles. Intercept the process boundary before Steam receives anything.
func exerciseHostDeployment(t *testing.T, source string, host *os.Root, loader map[string][]byte, items []packItem) {
	for _, manager := range []string{"r2modman", "thunderstore"} {
		t.Run(manager, func(t *testing.T) {
			exerciseHostManager(t, source, host, loader, items, manager)
		})
	}
}

func exerciseHostManager(t *testing.T, source string, host *os.Root, loader map[string][]byte, items []packItem, selected string) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	folder := "r2modmanPlus-local"
	if selected == "thunderstore" {
		folder = filepath.Join("Thunderstore Mod Manager", "DataFolder")
	}
	base := filepath.Join(t.TempDir(), folder, "ThePlanetCrafter")
	profile := filepath.Join(base, "profiles", "Host fixture")
	root := filepath.Join(profile, "BepInEx")
	if err := os.CopyFS(root, host.FS()); err != nil {
		t.Fatal(err)
	}
	for name, data := range loader {
		writeSteamFixture(t, filepath.Join(root, filepath.FromSlash(name)), string(data))
	}
	manager := filepath.Dir(filepath.Dir(filepath.Dir(source)))
	const pkg = "Local-InventoryLayout"
	leaf := filepath.Join("plugins", "InventoryLayout.dll")
	cache := filepath.Join("cache", pkg, "1.0.3")
	for _, name := range []string{"manifest.json", leaf} {
		data, err := os.ReadFile(filepath.Join(manager, cache, name))
		if err != nil {
			t.Fatal(err)
		}
		writeSteamFixture(t, filepath.Join(base, cache, name), string(data))
	}
	for _, name := range []string{"mods.yml", "_state/installation_state.yml"} {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(source), name))
		if err != nil {
			t.Fatal(err)
		}
		writeSteamFixture(t, filepath.Join(profile, name), string(data))
	}
	target := filepath.Join(root, "plugins", pkg, "InventoryLayout.dll")
	want, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	// A package installed by a different manager version may be flat even
	// though the cache has a self-named wrapper. Repair it in place.
	const quartz = "NoXie-QuartzExtractors"
	flat := filepath.Join(root, "plugins", quartz, "QuartzExtractors.dll")
	original, err := os.ReadFile(flat)
	if err != nil {
		t.Fatal(err)
	}
	for _, leaf := range []string{"manifest.json", "plugins/QuartzExtractors/QuartzExtractors.dll"} {
		path := filepath.Join("cache", quartz, "1.0.0", leaf)
		data, err := os.ReadFile(filepath.Join(manager, path))
		if err != nil {
			t.Fatal(err)
		}
		writeSteamFixture(t, filepath.Join(base, path), string(data))
	}
	writeSteamFixture(t, flat, string(append(original[:len(original):len(original)], 1)))
	a := newPackExchangeTestApp(t, root)
	a.sessionParent = ctx
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	// No running manager owns this private copy of the profile.
	a.checkHostManager = func(context.Context, string) (bool, error) { return false, nil }
	a.config.Managers[root] = selected
	if err := a.save(a.config); err != nil {
		t.Fatal(err)
	}
	active := packProfile{ID: "host-fixture", Name: "Host fixture", Items: items}
	lib := emptyPackLibrary()
	lib.Profiles = []packProfile{active}
	lib.Activations[root] = packActivation{Active: &active}
	revision, err := savePackLibrary(a.dir, missingPackRevision, lib)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan modpackLaunchCommand, 1)
	a.startLaunch = func(cmd modpackLaunchCommand, _ func(error)) error {
		select {
		case started <- cmd:
		default:
			t.Error("duplicate Steam dispatch")
		}
		return nil
	}
	data, err := json.Marshal(map[string]string{"action": "start", "root": root, "revision": revision, "profile": active.ID})
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodPost, "http://"+a.address+"/api/host-launch", bytes.NewReader(data))
	req.Header.Set("Origin", "http://"+a.address)
	req.Header.Set("X-CSRF-Token", a.csrf)
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	a.Handler().ServeHTTP(out, req)
	if out.Code/100 != 2 {
		t.Fatalf("host launch request failed (%d): %s", out.Code, out.Body.String())
	}
	select {
	case cmd := <-started:
		repaired, err := os.ReadFile(flat)
		if err != nil || !bytes.Equal(repaired, original) {
			t.Fatal("flat installation was not restored from the nested manager cache")
		}
		data, err := os.ReadFile(target)
		if err != nil || !bytes.Equal(data, want) || !hostUsesProfile(cmd, root) {
			t.Fatal("Steam launch did not select the repaired profile and its preloader")
		}
	case <-time.After(15 * time.Second):
		data, _ := json.Marshal(a.snapshot())
		var snapshot map[string]json.RawMessage
		_ = json.Unmarshal(data, &snapshot)
		t.Fatalf("no Steam launch after one host request: %.500s", snapshot["host_launch"])
	}
}

func hostUsesProfile(cmd modpackLaunchCommand, root string) bool {
	target := filepath.Join(root, "core", "BepInEx.Preloader.dll")
	if runtime.GOOS == "linux" {
		target = "Z:" + filepath.ToSlash(target)
	}
	want := []string{"-applaunch", planetCrafterAppID, "--doorstop-enabled", "true", "--doorstop-target-assembly", target}
	if runtime.GOOS == "linux" {
		want = append(want, "--r2profile", filepath.Base(filepath.Dir(root)))
	}
	return slices.Equal(cmd.args, want)
}

// Exercise both native Steam argument formats with a disposable manager
// cache and embedded release bridge. Only the final process start is intercepted.
func TestHostManagerNativeLaunch(t *testing.T) {
	for _, manager := range []string{"r2modman", "thunderstore"} {
		t.Run(manager, func(t *testing.T) {
			a, steam, game := steamRouteFixture(t, "r2modman", runtime.GOOS)
			root := a.config.Root
			profile := filepath.Dir(root)
			cache := filepath.Join(filepath.Dir(filepath.Dir(profile)), "cache", "Local-InventoryLayout", "1.0.3")
			writeSteamFixture(t, filepath.Join(profile, "mods.yml"), hostR2FixtureMods)
			writeSteamFixture(t, filepath.Join(profile, "_state", "installation_state.yml"), "currentState: []\n")
			writeSteamFixture(t, filepath.Join(cache, "manifest.json"), `{"name":"InventoryLayout","version_number":"1.0.3"}`)
			dll := append(localArchiveTestDLL(), 1)
			writeSteamFixture(t, filepath.Join(cache, "plugins", "InventoryLayout.dll"), string(dll))
			writeSteamFixture(t, filepath.Join(game, steamDoorstopName), steamRouteFixtureINI)
			a.config.Managers[root] = manager
			if err := a.save(a.config); err != nil {
				t.Fatal(err)
			}
			a.sessionParent = t.Context()
			a.launchInspect = inspectSetup
			a.launchCommand = func(selected, owner string) (modpackLaunchCommand, error) {
				if selected != root || owner != manager {
					t.Errorf("unexpected manager selection %q", owner)
				}
				name, preloader, err := r2modmanLaunchProfile(selected)
				if err != nil {
					return modpackLaunchCommand{}, err
				}
				return verifiedSteamLaunch(steam, name, preloader, "", runtime.GOOS)
			}
			started := make(chan modpackLaunchCommand, 1)
			a.startLaunch = func(c modpackLaunchCommand, _ func(error)) error {
				started <- c
				return nil
			}
			items, warnings, err := inventoryPackItems(root)
			if err != nil || len(warnings) != 0 || len(items) != 2 {
				t.Fatal("expected only the bridge and ModConfMenu", err)
			}
			for i := range items {
				items[i].Role = "required"
			}
			items = append(items, packItem{ID: "inventorylayout", SHA256: syncDigest(dll), Version: "1.0.3", Role: "required"})
			items, err = normalizePackItems(items)
			if err != nil {
				t.Fatal(err)
			}
			form := hostReconcileTestProfile(t, a, items)
			lib, _, err := loadPackLibrary(a.dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := a.startHostLaunch(hostLaunchForm{Action: "start", Root: root,
				Profile: lib.Activations[root].Active.ID, Revision: form.Revision}); err != nil {
				t.Fatal(err)
			}
			select {
			case cmd := <-started:
				data, err := os.ReadFile(filepath.Join(root, "plugins", "Local-InventoryLayout", "InventoryLayout.dll"))
				if err != nil || !bytes.Equal(data, dll) || !hostUsesProfile(cmd, root) {
					t.Fatal("wrong manager package or Steam target", err)
				}
			case <-time.After(8 * time.Second):
				t.Fatal(a.snapshot().HostLaunch.Message)
			}
		})
	}
}
