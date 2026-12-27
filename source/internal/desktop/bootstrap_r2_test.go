package desktop

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func testR2BootstrapPlan(t *testing.T) r2BootstrapPlan {
	t.Helper()
	plan := r2BootstrapPlan{
		profile: "profiles/PlayerSync Startup " + DesktopVersion,
		files:   map[string][]byte{},
		loader:  map[string][]byte{},
	}
	add := func(id, version string, files map[string][]byte) {
		t.Helper()
		if err := plan.add(dependencyRelease{ID: id, Version: version, SHA256: syncDigest([]byte(id))}, files); err != nil {
			t.Fatal(err)
		}
	}
	add(dependencyBepInEx, "5.4.23.6", map[string][]byte{
		"winhttp.dll":                        steamNativePEFixture(true),
		"doorstop_config.ini":                []byte(steamRouteFixtureINI),
		".doorstop_version":                  []byte("4.6.0"),
		"BepInEx/core/BepInEx.dll":           steamManagedPEFixture(),
		"BepInEx/core/BepInEx.Preloader.dll": steamManagedPEFixture(),
	})
	add(dependencyBridge, DesktopVersion, map[string][]byte{
		"BepInEx/" + manualSetupPath: steamManagedPEFixture(),
	})
	add(dependencyModConfMenu, "5", map[string][]byte{
		"BepInEx/plugins/ModConfMenu/ModConfMenu.dll": steamManagedPEFixture(),
		"BepInEx/plugins/ModConfMenu/fonts/OFL.txt":   []byte("font license"),
	})
	return plan
}

func TestR2BootstrapCreatesNativeProfileAndPreservesExistingProfile(t *testing.T) {
	for _, manager := range []string{"r2modman", "thunderstore"} {
		t.Run(manager, func(t *testing.T) {
			config, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			directory, err := r2BootstrapDataDirectory(manager, config)
			if err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(directory, "profiles", "Default", "mods.yml")
			writeSteamFixture(t, old, "custom profile")
			game := steamGame{dir: filepath.Join(config, "Steam", "The Planet Crafter")}
			writeSteamFixture(t, filepath.Join(game.dir, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
			plan := testR2BootstrapPlan(t)
			root, err := installR2Bootstrap(t.Context(), game, config, directory, manager, plan,
				func(context.Context) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			profile, err := hostR2ReadProfile(t.Context(), root, manager)
			if err != nil || len(profile.packages) != 3 {
				t.Fatalf("native package records not recognized: %v", err)
			}
			for _, pkg := range profile.packages {
				if !pkg.nativeImport() {
					t.Fatalf("package %s is missing its local import record", pkg.Name)
				}
			}
			for name, want := range plan.loader {
				got, err := os.ReadFile(filepath.Join(game.dir, name))
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("Steam loader file %s did not match: %v", name, err)
				}
			}
			if got, err := os.ReadFile(old); err != nil || string(got) != "custom profile" {
				t.Fatalf("existing manager profile changed: %q %v", got, err)
			}
			reused, err := installR2Bootstrap(t.Context(), game, config, directory, manager, plan,
				func(context.Context) error { return nil })
			if err != nil || reused != root {
				t.Fatalf("verified startup profile was not reused: %v", err)
			}
			writeSteamFixture(t, filepath.Join(game.dir, "doorstop_config.ini"), "other profile")
			if _, err := installR2Bootstrap(t.Context(), game, config, directory, manager, plan,
				func(context.Context) error { return nil }); err == nil {
				t.Fatal("startup retry accepted modified loader state")
			}
		})
	}
}

func TestR2BootstrapRollsBackWhenManagerOpens(t *testing.T) {
	config, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	directory, err := r2BootstrapDataDirectory("r2modman", config)
	if err != nil {
		t.Fatal(err)
	}
	game := steamGame{dir: filepath.Join(config, "Steam", "The Planet Crafter")}
	writeSteamFixture(t, filepath.Join(game.dir, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
	plan := testR2BootstrapPlan(t)
	busy := errors.New("manager opened")
	calls := 0
	_, err = installR2Bootstrap(t.Context(), game, config, directory, "r2modman", plan, func(context.Context) error {
		calls++
		if calls > 1 {
			return busy
		}
		return nil
	})
	if !errors.Is(err, busy) {
		t.Fatalf("expected manager activity to interrupt bootstrap: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(directory, filepath.FromSlash(plan.profile))); !os.IsNotExist(err) {
		t.Errorf("incomplete profile remains: %v", err)
	}
	if !cleanProvisionGame(game.dir) {
		t.Error("interrupted bootstrap changed the Steam loader")
	}
}

func TestR2BootstrapReusesVerifiedLoaderAcrossManagers(t *testing.T) {
	config, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game := steamGame{dir: filepath.Join(config, "Steam", "The Planet Crafter")}
	writeSteamFixture(t, filepath.Join(game.dir, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
	plan := testR2BootstrapPlan(t)
	idle := func(context.Context) error { return nil }
	r2Directory, err := r2BootstrapDataDirectory("r2modman", config)
	if err != nil {
		t.Fatal(err)
	}
	r2Root, err := installR2Bootstrap(t.Context(), game, config, r2Directory, "r2modman", plan, idle)
	if err != nil {
		t.Fatal(err)
	}
	before := make(map[string]os.FileInfo)
	for name := range plan.loader {
		before[name], err = os.Lstat(filepath.Join(game.dir, name))
		if err != nil {
			t.Fatal(err)
		}
	}
	thunderDirectory, err := r2BootstrapDataDirectory("thunderstore", config)
	if err != nil {
		t.Fatal(err)
	}
	var events []string
	plan.observe = func(name, _, _ string) { events = append(events, name) }
	thunderRoot, err := installR2Bootstrap(t.Context(), game, config, thunderDirectory, "thunderstore", plan, idle)
	if err != nil || thunderRoot == r2Root {
		t.Fatalf("expected a separate Thunderstore profile: %q %v", thunderRoot, err)
	}
	if len(events) != 1 || events[0] != "Manager startup loader reused" {
		t.Fatalf("missing shared loader observation: %v", events)
	}
	for name, original := range before {
		member := filepath.Join(game.dir, name)
		after, err := os.Lstat(member)
		if err != nil || !os.SameFile(original, after) || original.ModTime() != after.ModTime() {
			t.Fatalf("shared loader file %s changed: %v", name, err)
		}
		got, err := os.ReadFile(member)
		if err != nil || !bytes.Equal(got, plan.loader[name]) {
			t.Fatalf("shared loader file %s content changed: %v", name, err)
		}
	}
	if profile, err := hostR2ReadProfile(t.Context(), r2Root, "r2modman"); err != nil || len(profile.packages) != 3 {
		t.Fatalf("original r2 profile no longer verifies: %v", err)
	}
}

func TestR2BootstrapRejectsIncompleteOrConflictingSharedLoader(t *testing.T) {
	for _, name := range []string{"partial loader", "different loader", "mixed deployment", "Vortex deployment", "linked loader"} {
		t.Run(name, func(t *testing.T) {
			config, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			game := steamGame{dir: filepath.Join(config, "Steam", "The Planet Crafter")}
			writeSteamFixture(t, filepath.Join(game.dir, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
			plan := testR2BootstrapPlan(t)
			for file, data := range plan.loader {
				if file == "winhttp.dll" {
					switch name {
					case "partial loader":
						continue
					case "different loader":
						data = []byte("unknown winhttp.dll")
					case "linked loader":
						source := filepath.Join(config, "original-winhttp.dll")
						writeSteamFixture(t, source, string(data))
						if err := os.Link(source, filepath.Join(game.dir, file)); err != nil {
							t.Skipf("hard links are unavailable: %v", err)
						}
						continue
					}
				}
				writeSteamFixture(t, filepath.Join(game.dir, file), string(data))
			}
			switch name {
			case "mixed deployment":
				writeSteamFixture(t, filepath.Join(game.dir, "BepInEx", "plugins", "extra.dll"), "existing mod")
			case "Vortex deployment":
				writeSteamFixture(t, filepath.Join(game.dir, "vortex.deployment.bepinex-root.json"), "{}")
			}
			directory, err := r2BootstrapDataDirectory("thunderstore", config)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := installR2Bootstrap(t.Context(), game, config, directory, "thunderstore", plan, func(context.Context) error { return nil }); err == nil {
				t.Fatal("accepted an incomplete or conflicting loader")
			}
			if _, err := os.Lstat(directory); !os.IsNotExist(err) {
				t.Errorf("conflicting loader created manager data: %v", err)
			}
		})
	}
}

func TestR2BootstrapRollsBackProfileWhenSharedLoaderChanges(t *testing.T) {
	config, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game := steamGame{dir: filepath.Join(config, "Steam", "The Planet Crafter")}
	writeSteamFixture(t, filepath.Join(game.dir, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
	plan := testR2BootstrapPlan(t)
	for name, data := range plan.loader {
		writeSteamFixture(t, filepath.Join(game.dir, name), string(data))
	}
	directory, err := r2BootstrapDataDirectory("thunderstore", config)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(game.dir, steamDoorstopName)
	changed := []byte("changed by another process")
	checks := 0
	_, err = installR2Bootstrap(t.Context(), game, config, directory, "thunderstore", plan, func(context.Context) error {
		checks++
		if checks == 2 {
			writeSteamFixture(t, marker, string(changed))
		}
		return nil
	})
	if err == nil {
		t.Fatal("accepted loader drift during profile installation")
	}
	if _, err := os.Lstat(directory); !os.IsNotExist(err) {
		t.Errorf("incomplete profile remains: %v", err)
	}
	got, err := os.ReadFile(marker)
	if err != nil || !bytes.Equal(got, changed) {
		t.Errorf("rollback altered the other process's loader change: %v", err)
	}
}

func TestR2BootstrapRetryWithManagerAdditions(t *testing.T) {
	for _, scenario := range []string{"native import", "unowned sidecar", "modified DLL", "changed dependency", "disabled dependency", "disabled addition"} {
		t.Run(scenario, func(t *testing.T) {
			config, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			game := steamGame{dir: filepath.Join(config, "Steam", "The Planet Crafter")}
			writeSteamFixture(t, filepath.Join(game.dir, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
			plan := testR2BootstrapPlan(t)
			directory, err := r2BootstrapDataDirectory("thunderstore", config)
			if err != nil {
				t.Fatal(err)
			}
			idle := func(context.Context) error { return nil }
			root, err := installR2Bootstrap(t.Context(), game, config, directory, "thunderstore", plan, idle)
			if err != nil {
				t.Fatal(err)
			}
			const pkg = "Local-InventoryLayout"
			installed := filepath.Join(root, "plugins", pkg)
			cache := filepath.Join(directory, "cache", pkg, "1.0.3")
			for name, contents := range map[string]string{
				"mm_v2_manifest.json": hostR2NativeRecord,
				"manifest.json":       `{"name":"InventoryLayout","version_number":"1.0.3"}`,
				"README.md":           "Imported by the mod manager",
			} {
				writeSteamFixture(t, filepath.Join(cache, name), contents)
				writeSteamFixture(t, filepath.Join(installed, name), contents)
			}
			for name, contents := range map[string]string{
				"InventoryLayout.dll": string(localArchiveTestDLL()),
				"translations/en.cfg": "Example",
			} {
				writeSteamFixture(t, filepath.Join(cache, "plugins", name), contents)
				writeSteamFixture(t, filepath.Join(installed, name), contents)
			}
			records := append([]r2BootstrapRecord{{
				ManifestVersion: 1, Name: pkg, Enabled: true,
				Version: r2BootstrapVersion{Major: 1, Patch: 3},
			}}, plan.records...)
			switch scenario {
			case "unowned sidecar":
				writeSteamFixture(t, filepath.Join(installed, "unowned.cfg"), "not installed by a package")
			case "modified DLL":
				writeSteamFixture(t, filepath.Join(installed, "InventoryLayout.dll"), "modified")
			case "changed dependency":
				records[1].Version.Patch++
			case "disabled dependency":
				records[1].Enabled = false
			case "disabled addition":
				records[0].Enabled = false
			}
			metadata, err := yaml.Marshal(records)
			if err != nil {
				t.Fatal(err)
			}
			mods := filepath.Join(filepath.Dir(root), "mods.yml")
			formatted := "# The manager rewrote metadata and prepended the new package.\n" + string(metadata)
			formatted = strings.ReplaceAll(formatted, "\n", "\r\n")
			writeSteamFixture(t, mods, formatted)
			retried, err := installR2Bootstrap(t.Context(), game, config, directory, "thunderstore", plan, idle)
			if scenario == "native import" && (err != nil || retried != root) {
				t.Fatalf("verified manager addition could not be reused: %v", err)
			}
			if scenario != "native import" && err == nil {
				t.Fatal("retry accepted an unverified profile")
			}
			got, err := os.ReadFile(mods)
			if err != nil || string(got) != formatted {
				t.Fatalf("retry changed package metadata: %v", err)
			}
		})
	}
}
