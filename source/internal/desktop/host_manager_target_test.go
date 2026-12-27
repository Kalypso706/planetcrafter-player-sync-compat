package desktop

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestManagerHostAndPlayReportExactMissingDependencies(t *testing.T) {
	for _, tc := range []struct {
		name, repair, message string
		loader, menu, bridge  bool
	}{
		{name: "loader missing", repair: "loader", message: "BepInEx 5 is missing"},
		{name: "menu missing", repair: "menu", message: "ModConfMenu.dll is missing", loader: true},
		{name: "bridge missing", repair: "bridge", message: "PlayerSyncPlugin.dll is missing", loader: true, menu: true},
		{name: "bridge mismatch", repair: "bridge", message: "does not match desktop", loader: true, menu: true, bridge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			game, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(game, "BepInEx")
			if err := os.MkdirAll(filepath.Join(root, "plugins"), 0700); err != nil {
				t.Fatal(err)
			}
			deployment, err := os.OpenRoot(root)
			if err != nil {
				t.Fatal(err)
			}
			defer deployment.Close()
			if tc.loader {
				fileInF7Fixture(t, deployment, "core/BepInEx.dll", "loader")
			}
			if tc.menu {
				fileInF7Fixture(t, deployment, "plugins/ModConfMenu.dll", "menu")
			}
			if tc.bridge {
				fileInF7Fixture(t, deployment, "plugins/PlayerSyncPlugin.dll", "nonmatching bridge")
			}
			configDir := t.TempDir()
			t.Setenv("XDG_CONFIG_HOME", configDir)
			t.Setenv("APPDATA", configDir)
			writeVortexTestJSON(t, filepath.Join(configDir, "PlanetCrafterPlayerSync", vortexProfilesFile),
				vortexProfilesSnapshot{Schema: 1, UpdatedMS: time.Now().UnixMilli(),
					Games: []vortexGameProfiles{{
						Path: game, GameID: "planetcrafter", Instance: "test", ActiveID: "active",
						DeployedID: "active", StagingPath: t.TempDir(), HostScope: strings.Repeat("a", 32),
						Profiles: []vortexProfile{{ID: "active", Name: "Fixture"}},
					}}})
			app := newPackExchangeTestApp(t, root)
			app.config.Managers[root] = "vortex"
			if err := app.save(app.config); err != nil {
				t.Fatal(err)
			}
			app.sessionParent = t.Context()
			app.gameOpen, app.gameState = false, "closed"
			app.checkGame = func(context.Context) (bool, error) { return false, nil }
			var launches atomic.Int32
			app.startLaunch = func(modpackLaunchCommand, func(error)) error {
				launches.Add(1)
				return nil
			}
			selected, err := readReadyManagerHostSelection(t.Context(), root, "vortex", "")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := app.startHostLaunch(hostLaunchForm{
				Action: "start", Source: "manager", Root: root, Manager: "vortex", Selection: selected.Selection,
			}); err != nil {
				t.Fatal(err)
			}
			deadline := time.Now().Add(4 * time.Second)
			for {
				app.mu.Lock()
				view := app.hostLaunchSnapshotLocked(time.Now())
				app.mu.Unlock()
				if view.Phase == "failed" || time.Now().After(deadline) {
					if view.Phase != "failed" || view.Repair != tc.repair || !strings.Contains(view.Message, tc.message) ||
						!strings.Contains(view.Message, "Check dependencies") {
						t.Fatalf("Host did not expose the expected remedy: %+v", view)
					}
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			for _, checkOnly := range []bool{false, true} {
				status, message, repair := app.launchManagerSolo(t.Context(), modpackLaunchForm{
					Source: "manager", Root: root, Manager: "vortex", Selection: selected.Selection, DryRun: checkOnly,
				})
				if status != "blocked" || repair != tc.repair || !strings.Contains(message, tc.message) ||
					!strings.Contains(message, "Check dependencies") {
					t.Fatalf("manager local launch check=%v lacked the remedy: %s %s %s", checkOnly, status, repair, message)
				}
			}
			if launches.Load() != 0 {
				t.Fatal("the incomplete installation was launched")
			}
		})
	}
}

func TestManagerHostFormRejectsMixedOrUnsupportedSelection(t *testing.T) {
	valid := hostLaunchForm{
		Action: "start", Source: "manager", Root: "/test/profile/BepInEx",
		Manager: "vortex", Selection: strings.Repeat("a", 64),
	}
	if !validManagerHostForm(valid) {
		t.Fatal("the manager selection was rejected")
	}
	for _, change := range []func(*hostLaunchForm){
		func(form *hostLaunchForm) { form.Manager = "manual" },
		func(form *hostLaunchForm) { form.Profile = "saved-modpack" },
		func(form *hostLaunchForm) { form.Revision = "saved-revision" },
		func(form *hostLaunchForm) { form.Generation = "existing-generation" },
		func(form *hostLaunchForm) { form.Selection = "display-name" },
		func(form *hostLaunchForm) { form.Root = "" },
	} {
		invalid := valid
		change(&invalid)
		if validManagerHostForm(invalid) {
			t.Fatalf("accepted mixed manager request %+v", invalid)
		}
	}
}

func TestManagerHostRolesKeepCurrentBuildsAndExplicitRestrictions(t *testing.T) {
	deployed := []packItem{
		{ID: "first", SHA256: strings.Repeat("a", 64), Version: "2.0.0", Role: "required"},
		{ID: "personal", SHA256: strings.Repeat("b", 64), Role: "required"},
	}
	saved := &packProfile{ID: "saved-profile", Items: []packItem{
		{ID: "first", SHA256: strings.Repeat("c", 64), Version: "1.0.0", Role: "host-only"},
		{ID: "other", SHA256: strings.Repeat("d", 64), Role: "required"},
		{ID: "personal", Role: "excluded"},
	}}
	startup := initializedManagerProfile{Manager: "vortex", ManagerProfile: "selected", Profile: saved.ID}
	profile, err := managerHostRoles(deployed, saved, startup, "vortex", "selected")
	if err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(deployed)
	want[0].Role, want[1].Role = "host-only", "excluded"
	if !slices.Equal(profile, want) || deployed[0].Role != "required" || deployed[1].Role != "required" {
		t.Fatalf("manager Host altered captured builds or ignored saved restrictions: %+v", profile)
	}
	if _, err := managerHostRoles(deployed, saved, startup, "vortex", "another"); err == nil {
		t.Fatal("an unrelated Vortex profile silently widened sharing")
	}
	profile, err = managerHostRoles(deployed, saved, initializedManagerProfile{}, "r2modman", "profiles/test")
	if err != nil || !slices.Equal(profile, want) {
		t.Fatalf("the named r2modman root did not keep its own restrictions: %+v, %v", profile, err)
	}
}

func TestManagerSoloPlayRejectsHostAndSavedProfileOptions(t *testing.T) {
	valid := modpackLaunchForm{
		Source: "manager", Root: "/test/profile/BepInEx", Manager: "r2modman", Selection: strings.Repeat("a", 64),
	}
	if !validManagerSoloLaunch(valid) {
		t.Fatal("the manager Play selection was rejected")
	}
	for _, change := range []func(*modpackLaunchForm){
		func(form *modpackLaunchForm) { form.Manager = "manual" },
		func(form *modpackLaunchForm) { form.Play = true },
		func(form *modpackLaunchForm) { form.Guest = true },
		func(form *modpackLaunchForm) { form.Revision = "saved-revision" },
		func(form *modpackLaunchForm) { form.Generation = "prepared-session" },
		func(form *modpackLaunchForm) { form.Selection = "" },
	} {
		invalid := valid
		change(&invalid)
		if validManagerSoloLaunch(invalid) {
			t.Fatalf("accepted mixed manager Play request %+v", invalid)
		}
	}
	valid.DryRun = true
	if !validManagerSoloLaunch(valid) {
		t.Fatal("the manager local launch check was rejected")
	}
}

func TestManagerSoloLoadedProofDoesNotBecomeAHostLaunch(t *testing.T) {
	now := time.Now()
	root := "/test/profile/BepInEx"
	selection := managerSelection{
		Root: root, Manager: "vortex", Selection: strings.Repeat("a", 64), Status: "ready", Name: "Manager profile",
	}
	hash := strings.Repeat("b", 64)
	app := &App{
		config:   config{settings: settings{Root: root}, Managers: map[string]string{root: "vortex"}},
		counters: make(map[string]uint64),
	}
	app.managerFollow.solo = &soloManagerLaunchProof{
		selection: selection, expected: map[string]bool{hash: true},
		priorSession: "previous-game", deadline: now.Add(time.Minute),
	}
	app.observeSoloManagerLaunchBridgeLocked(steamInviteBridgeForm{Session: "previous-game", Loaded: []string{hash}}, now)
	app.observeSoloManagerLaunchBridgeLocked(steamInviteBridgeForm{Session: "new-game", Loaded: []string{strings.Repeat("c", 64)}}, now)
	if app.managerFollow.loadedGame != "" || app.managerFollow.solo == nil {
		t.Fatal("the old or mismatched game was labeled as the loaded manager profile")
	}
	app.observeSoloManagerLaunchBridgeLocked(steamInviteBridgeForm{Session: "new-game", Loaded: []string{hash}}, now)
	if app.managerFollow.loadedGame != "new-game" || app.managerFollow.loaded != selection || app.managerFollow.solo != nil {
		t.Fatal("the exact local runtime was not verified")
	}
	if app.hostLaunch != nil || app.guestSession != nil {
		t.Fatal("local Play acquired host or invitation state")
	}
}
