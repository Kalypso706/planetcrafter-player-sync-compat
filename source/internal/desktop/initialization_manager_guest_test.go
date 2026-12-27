package desktop

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInitialManagerGuestReviewsExistingVortexProfileWithoutSavedList(t *testing.T) {
	game, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(game, "BepInEx")
	if err := os.MkdirAll(filepath.Join(root, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	deployed, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer deployed.Close()
	fileInF7Fixture(t, deployed, "core/BepInEx.dll", "loader")
	settingsHome := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", settingsHome)
	t.Setenv("APPDATA", settingsHome)
	writeVortexTestJSON(t, filepath.Join(settingsHome, "PlanetCrafterPlayerSync", vortexProfilesFile),
		vortexProfilesSnapshot{Schema: 1, UpdatedMS: time.Now().UnixMilli(),
			Games: []vortexGameProfiles{{
				Path: game, GameID: "planetcrafter", Instance: "fixture", StagingPath: t.TempDir(),
				ActiveID: "game", DeployedID: "game", HostScope: strings.Repeat("a", 32),
				Profiles: []vortexProfile{{ID: "game", Name: "Selected Vortex profile"}},
			}}})
	app := newPackExchangeTestApp(t, "")
	app.gameState = "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		t.Fatal("the incomplete guest inventory launched")
		return errors.New("unexpected launch")
	}
	library := filepath.Join(app.dir, "modpack-profiles.json")
	preserved := []byte("existing saved list remains independent")
	if err := os.WriteFile(library, preserved, 0600); err != nil {
		t.Fatal(err)
	}
	job := &initializationJob{
		ctx: t.Context(), running: true, savedManager: "unknown",
		form: initializationForm{Action: "guest", Source: "manager", Manager: "vortex"},
	}
	app.initialization = job
	err = app.prepareInitialManagerSession(job, steamGame{dir: game}, "vortex", false)
	var recovery *initializationRecovery
	if !errors.As(err, &recovery) || recovery.action != recoveryReviewDeployment ||
		!strings.Contains(err.Error(), "ModConfMenu.dll") {
		t.Fatalf("missing existing-profile dependency remedy: %v", err)
	}
	if app.config.Root != root || selectedManager(app.config, root) != "vortex" ||
		app.managerFollow.observed.Name != "Selected Vortex profile" || len(app.config.StartupProfiles) != 0 {
		t.Fatal("setup did not keep the actual manager selection and leave saved startup profiles alone")
	}
	current, err := os.ReadFile(library)
	if err != nil || !bytes.Equal(preserved, current) {
		t.Fatal("managed Join changed the saved profile library")
	}
}

func TestInitialManagerGuestRequiresExplicitSteamRouteConsent(t *testing.T) {
	for _, tc := range []struct {
		view steamRouteView
		want string
	}{
		{steamRouteView{State: "disabled", CanEnable: true}, recoveryEnableSteamRoute},
		{steamRouteView{State: "switch", CanSwitch: true}, recoverySwitchSteamRoute},
		{steamRouteView{State: "ready"}, ""},
		{steamRouteView{State: "enabled"}, ""},
		{steamRouteView{State: "conflict", Message: "Review the third-party launch options."}, "conflict"},
	} {
		t.Run(tc.view.State, func(t *testing.T) {
			err := initialManagerGuestRouteError(tc.view)
			var recovery *initializationRecovery
			switch tc.want {
			case "":
				if err != nil {
					t.Fatal(err)
				}
			case "conflict":
				if !errors.As(err, &recovery) || recovery.action != recoveryReviewSteamRoute ||
					err.Error() != tc.view.Message {
					t.Fatalf("expected a read-only route conflict, got %v", err)
				}
			default:
				if !errors.As(err, &recovery) || recovery.action != tc.want {
					t.Fatalf("expected %q recovery, got %v", tc.want, err)
				}
			}
		})
	}
}

func TestInitialManagerGuestRequestKeepsLegacyAndCompetingWorkSeparate(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	app.sessionParent = ctx
	app.checkGame = func(ctx context.Context) (bool, error) {
		<-ctx.Done()
		return false, ctx.Err()
	}
	form := initializationForm{Action: "guest", Source: "manager", Manager: "vortex"}
	view, err := app.changeInitialization(form)
	if err != nil || view.Role != "guest" || view.Phase != "checking" || view.Generation == "" {
		t.Fatalf("managed Join was not accepted: %+v %v", view, err)
	}
	repeat, err := app.changeInitialization(form)
	if err != nil || repeat.Generation != view.Generation {
		t.Fatalf("repeated Join started another worker: %+v %v", repeat, err)
	}
	for _, other := range []initializationForm{
		{Action: "host", Source: "manager", Manager: "vortex"},
		{Action: "guest", Manager: "vortex"},
		{Action: "guest", Source: "manager", Manager: "r2modman"},
	} {
		if _, err := app.changeInitialization(other); err == nil {
			t.Fatalf("accepted concurrent setup: %+v", other)
		}
	}
	if canceled, err := app.changeInitialization(initializationForm{Action: "cancel", Generation: view.Generation}); err != nil ||
		canceled.Phase != "cancelled" {
		t.Fatalf("managed Join cancellation: %+v, %v", canceled, err)
	}
}

func TestInitialManagerGuestRequiresExactCurrentRunningBridge(t *testing.T) {
	for _, manager := range []string{"r2modman", "thunderstore", "vortex"} {
		t.Run(manager, func(t *testing.T) {
			app := newPackExchangeTestApp(t, "")
			root := filepath.Join(t.TempDir(), "BepInEx")
			selected := managerSelection{
				Root: root, Manager: manager, Name: "Selected",
				Status: managerSelectionReady, Selection: strings.Repeat("1", 64),
			}
			now := time.Now()
			job := &initializationJob{view: initializationView{Role: "guest"}, running: true, savedRoot: root, savedManager: manager}
			app.mu.Lock()
			defer app.mu.Unlock()
			app.initialization = job
			app.config.Root, app.config.Managers[root] = root, manager
			app.gameOpen, app.gameState = true, "running"
			app.bindings = bindingView{Session: "current-game", Status: "ready", Generated: now.Unix()}
			app.steamInvitePresence = steamInvitePresence{
				root: root, session: "current-game", hasInventory: true, polled: now,
				context: steamInviteContext{Phase: "menu"},
			}
			game, err := app.currentManagerGuestMenuLocked(selected, now)
			if err != nil || game != "current-game" {
				t.Fatalf("failed to identify the running bridge: %q, %v", game, err)
			}
			app.steamInvitePresence.heldTicket = true
			if _, err := app.currentManagerGuestMenuLocked(selected, now); err == nil {
				t.Fatal("an already-held invitation was accepted as idle")
			}
			app.steamInvitePresence.heldTicket = false
			app.managerFollow.loadedGame = game
			app.managerFollow.loaded = selected
			app.managerFollow.loaded.Selection = strings.Repeat("2", 64)
			if _, err := app.currentManagerGuestMenuLocked(selected, now); !errors.Is(err, errManagerGuestRunningSelection) {
				t.Fatalf("wrong loaded profile did not require restart: %v", err)
			}
			app.managerFollow.loaded = selected
			hash := setupDigest([]byte("reviewed plugin"))
			app.armInitialManagerGuestLocked(job, game, runtimeInventory{expected: map[string]bool{hash: true}}, now)
			if app.counters["Manager Join existing games checked"] != 1 || job.view.Phase != "launching" {
				t.Fatal("running bridge verification was not recorded")
			}
			poll := steamInviteBridgeForm{
				Session: "different-game", Context: &steamInviteContext{Phase: "menu"}, Loaded: []string{hash},
			}
			app.observeInitialGuestRuntimeLocked(poll, now)
			if app.verifiedManagerGuestMenuLocked(job, now) != "" {
				t.Fatal("proof from another game was accepted")
			}
			poll.Session = game
			app.observeInitialGuestRuntimeLocked(poll, now.Add(-time.Second))
			if app.verifiedManagerGuestMenuLocked(job, now) != "" {
				t.Fatal("an older proof was accepted")
			}
			poll.Loaded = append(poll.Loaded, setupDigest([]byte("extra plugin")))
			app.observeInitialGuestRuntimeLocked(poll, now)
			if app.verifiedManagerGuestMenuLocked(job, now) != "" || app.counters["Initialized guest plugin inventory mismatches"] != 1 {
				t.Fatal("the mismatch was accepted or not audited")
			}
			poll.Loaded = []string{hash}
			app.observeInitialGuestRuntimeLocked(poll, now)
			if app.verifiedManagerGuestMenuLocked(job, now) != game {
				t.Fatal("fresh exact proof for the reviewed existing game was not accepted")
			}
			app.steamInvitePresence.context.Phase = "hosting"
			if app.verifiedManagerGuestMenuLocked(job, now) != "" {
				t.Fatal("a game that left the menu remained ready to Join")
			}
		})
	}
}
