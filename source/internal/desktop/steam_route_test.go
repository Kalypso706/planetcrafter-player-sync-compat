package desktop

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

const steamRouteFixtureINI = "\ufeff; Doorstop fixture\r\n[General]\r\n" +
	"target_assembly=BepInEx\\core\\BepInEx.Preloader.dll  \r\n" +
	"enabled = False  \r\nredirect_output_log = false\r\n\r\n" +
	"[UnityMono]\r\nenabled = false\r\n; preserve other settings\r\n"

func TestSteamRouteDoorstopSpans(t *testing.T) {
	original := []byte(steamRouteFixtureINI)
	options, err := readDoorstopOptions(original)
	if err != nil {
		t.Fatal(err)
	}
	target := "Z:/home/example/Profile With Spaces/BepInEx/core/BepInEx.Preloader.dll"
	changed := options.withValues(original, "true", target)
	expected := strings.Replace(steamRouteFixtureINI, options.target.text, target, 1)
	expected = strings.Replace(expected, "False", "true", 1)
	if string(changed) != expected {
		t.Fatalf("the INI changed outside its two value spans:\n%s", changed)
	}
	current, err := readDoorstopOptions(changed)
	if err != nil || !bytes.Equal(current.withValues(changed, options.enabled.text, options.target.text), original) {
		t.Fatal("the original INI could not be reconstructed")
	}
	for _, candidate := range []string{
		"[General]\nenabled = true\ntarget_assembly=a.dll\n[GENERAL]\n",
		"[General]\nenabled = true\nENABLED = false\ntarget_assembly=a.dll\n",
		"[General]\nenabled = true\ntarget_assembly=\ntarget_assembly=a.dll\n",
		"[General]\nenabled = yes\ntarget_assembly=a.dll\n",
		"[General]\nenabled = true\n",
	} {
		if _, err := readDoorstopOptions([]byte(candidate)); err == nil {
			t.Fatalf("ambiguous or unsupported INI accepted: %q", candidate)
		}
	}
}

func steamRouteFixture(t *testing.T, manager, platform string) (*App, string, string) {
	t.Helper()
	bridge := sessionFixtureBridge(t)
	steam, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game := filepath.Join(steam, "steamapps", "common", "The Planet Crafter")
	writeSteamFixture(t, filepath.Join(steam, "steamapps", "appmanifest_"+planetCrafterAppID+".acf"),
		"\"AppState\"\n{\n\"appid\" \"1284190\"\n\"installdir\" \"The Planet Crafter\"\n}\n")
	writeSteamFixture(t, filepath.Join(game, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
	writeSteamFixture(t, filepath.Join(game, "winhttp.dll"), string(steamNativePEFixture(true)))
	if platform == "linux" {
		writeSteamFixture(t, filepath.Join(steam, "steam.sh"), "steam")
		if err := os.Chmod(filepath.Join(steam, "steam.sh"), 0700); err != nil {
			t.Fatal(err)
		}
		prefix := filepath.Join(steam, "steamapps", "compatdata", planetCrafterAppID, "pfx")
		writeSteamFixture(t, filepath.Join(prefix, "user.reg"), "[Software\\\\Wine\\\\DllOverrides]\n\"winhttp\"=\"native,builtin\"\n")
		if err := os.Mkdir(filepath.Join(prefix, "dosdevices"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/", filepath.Join(prefix, "dosdevices", "z:")); err != nil {
			t.Fatal(err)
		}
	} else {
		writeSteamFixture(t, filepath.Join(steam, "steam.exe"), "steam")
	}
	root := filepath.Join(game, "BepInEx")
	if manager == "r2modman" || manager == "thunderstore" {
		managerRoot := "r2modmanPlus-local"
		if manager == "thunderstore" {
			managerRoot = filepath.Join("Thunderstore Mod Manager", "DataFolder")
		}
		profile := filepath.Join(t.TempDir(), managerRoot, "ThePlanetCrafter", "profiles", "Player Sync Host")
		root = filepath.Join(profile, "BepInEx")
		writeSteamFixture(t, filepath.Join(profile, "mods.yml"), "[]")
	}
	writeSteamFixture(t, filepath.Join(root, "core", "BepInEx.Preloader.dll"), string(steamManagedPEFixture()))
	writeSteamFixture(t, filepath.Join(root, "core", "BepInEx.dll"), string(steamManagedPEFixture()))
	writeSteamFixture(t, filepath.Join(root, "plugins", "ModConfMenu", "ModConfMenu.dll"), string(localArchiveTestDLL()))
	writeSteamFixture(t, filepath.Join(root, "plugins", bridgeDLL), string(bridge))
	app := newPackExchangeTestApp(t, root)
	app.config.Managers[app.config.Root] = manager
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	app.launchInspect = func(root, manager, owner string) setupInspection {
		t.Fatal("Steam route status must not call the launch-only inspector")
		return setupInspection{}
	}
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	return app, steam, game
}

func TestSteamRouteEnableRestoreAndDrift(t *testing.T) {
	for _, manager := range []string{"r2modman", "thunderstore"} {
		t.Run(manager, func(t *testing.T) {
			testSteamRouteEnableRestoreAndDrift(t, manager)
		})
	}
}

func testSteamRouteEnableRestoreAndDrift(t *testing.T, manager string) {
	t.Helper()
	app, steam, game := steamRouteFixture(t, manager, "windows")
	name := filepath.Join(game, steamDoorstopName)
	writeSteamFixture(t, name, steamRouteFixtureINI)
	ctx := t.Context()
	starts := []string{steam}
	plan := app.planSteamRoute(ctx, starts, "windows")
	if plan.State != "disabled" || !plan.CanEnable || plan.CanRestore || plan.Revision == "" {
		t.Fatalf("clean %s route could not be enabled: %+v", manager, plan.steamRouteView)
	}
	action := func(action, revision string) (steamRouteView, error) {
		return app.changeSteamRouteFor(ctx, action, revision, starts, "windows")
	}
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	if _, err := action("enable", plan.Revision); err == nil {
		t.Fatal("running game did not block routing")
	}
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	if _, err := action("enable", "stale"); err == nil {
		t.Fatal("stale routing revision reached the writer")
	}
	enabled, err := action("enable", plan.Revision)
	if err != nil || enabled.State != "enabled" || enabled.CanEnable || !enabled.CanRestore {
		t.Fatalf("verified route failed to enable: %+v %v", enabled, err)
	}
	record := app.planSteamRoute(ctx, starts, "windows").receipt
	if record.Manager != manager {
		t.Fatalf("receipt recorded manager %q, want %q", record.Manager, manager)
	}
	actual, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	options, err := readDoorstopOptions(actual)
	if err != nil || options.enabled.text != "true" || options.target.text != filepath.Join(app.config.Root, "core", "BepInEx.Preloader.dll") {
		t.Fatalf("incorrect deployed launch options %+v: %v", options, err)
	}
	changed := append(bytes.Clone(actual), []byte("\r\n; change made by another process\r\n")...)
	writeSteamFixture(t, name, string(changed))
	plan = app.planSteamRoute(ctx, starts, "windows")
	if plan.State != "conflict" || plan.CanRestore || plan.CanEnable {
		t.Fatalf("unexpected handling of changed Doorstop: %+v", plan.steamRouteView)
	}
	if _, err := action("restore", enabled.Revision); err == nil {
		t.Fatal("restore ignored another writer")
	}
	writeSteamFixture(t, name, string(actual))
	restored, err := action("restore", enabled.Revision)
	if err != nil || restored.State != "disabled" || !restored.CanEnable || restored.CanRestore {
		t.Fatalf("verified route failed to restore: %+v %v", restored, err)
	}
	raw, err := os.ReadFile(name)
	if err != nil || string(raw) != steamRouteFixtureINI {
		t.Fatal("restore changed original Doorstop bytes")
	}
	if _, err := os.Lstat(filepath.Join(app.dir, steamRouteReceiptName(game))); !os.IsNotExist(err) {
		t.Fatal("completed restore retained the scoped receipt")
	}
}

func TestSteamRouteStaleReceiptClearsWithoutRewritingOriginal(t *testing.T) {
	app, steam, game := steamRouteFixture(t, "r2modman", "windows")
	gameFile := filepath.Join(game, steamDoorstopName)
	writeSteamFixture(t, gameFile, steamRouteFixtureINI)
	starts := []string{steam}
	ctx := t.Context()

	plan := app.planSteamRoute(ctx, starts, "windows")
	record := plan.enableReceipt()
	record.Manager = "" // persisted by the earlier r2modman-only release
	receiptFile := filepath.Join(app.dir, steamRouteReceiptName(game))
	writeVortexTestJSON(t, receiptFile, record)
	plan = app.planSteamRoute(ctx, starts, "windows")
	if plan.State != "disabled" || !plan.CanEnable || !plan.CanRestore {
		t.Fatalf("legacy receipt could not be reused for its original manager: %+v", plan.steamRouteView)
	}

	app.config.Managers[app.config.Root] = "thunderstore"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	plan = app.planSteamRoute(ctx, starts, "windows")
	if plan.State != "conflict" || plan.CanEnable || !plan.CanRestore {
		t.Fatalf("another manager could not safely clear the stale receipt: %+v", plan.steamRouteView)
	}
	before, err := os.Lstat(gameFile)
	if err != nil {
		t.Fatal(err)
	}
	cleared, err := app.changeSteamRouteFor(ctx, "restore", plan.Revision, starts, "windows")
	if err != nil || cleared.State != "disabled" || !cleared.CanEnable || cleared.CanRestore {
		t.Fatalf("stale receipt could not be cleared: %+v, %v", cleared, err)
	}
	now, err := os.Lstat(gameFile)
	if err != nil || !sameVortexFile(before, now) {
		t.Fatal("clearing a stale receipt replaced the original configuration", err)
	}
	if _, err := os.Lstat(receiptFile); !os.IsNotExist(err) {
		t.Fatal("the stale receipt was retained", err)
	}
}

func TestSteamRouteRestoreKeepsNewGameLocalDeploymentReadOnly(t *testing.T) {
	app, steam, game := steamRouteFixture(t, "thunderstore", "windows")
	gameFile := filepath.Join(game, steamDoorstopName)
	writeSteamFixture(t, gameFile, steamRouteFixtureINI)
	starts := []string{steam}
	ctx := t.Context()
	plan := app.planSteamRoute(ctx, starts, "windows")
	if _, err := app.changeSteamRouteFor(ctx, "enable", plan.Revision, starts, "windows"); err != nil {
		t.Fatal(err)
	}
	config, err := os.ReadFile(gameFile)
	if err != nil {
		t.Fatal(err)
	}
	writeSteamFixture(t, filepath.Join(game, "BepInEx", "plugins", "Other.dll"), "other deployment")
	plan = app.planSteamRoute(ctx, starts, "windows")
	if plan.State != "conflict" || plan.CanRestore || plan.CanEnable {
		t.Fatalf("a new local deployment remained writable: %+v", plan.steamRouteView)
	}
	if _, err := app.changeSteamRouteFor(ctx, "restore", plan.Revision, starts, "windows"); err == nil {
		t.Fatal("restore ignored the game-local deployment")
	}
	if after, err := os.ReadFile(gameFile); err != nil || !bytes.Equal(config, after) {
		t.Fatal("another deployment's config changed during a blocked restore", err)
	}
}

func TestSteamRouteWritesWaitForSteamInvitationPrompt(t *testing.T) {
	app, steam, game := steamRouteFixture(t, "thunderstore", "windows")
	gameFile := filepath.Join(game, steamDoorstopName)
	writeSteamFixture(t, gameFile, steamRouteFixtureINI)
	starts := []string{steam}
	ctx := t.Context()
	plan := app.planSteamRoute(ctx, starts, "windows")
	app.steamLaunchHint = steamLaunchHintState{
		observation: steamLaunchObservation{target: "fixture", confirmation: true},
		root:        app.config.Root, manager: "thunderstore", activeUntil: time.Now().Add(time.Minute),
	}
	if _, err := app.changeSteamRouteFor(ctx, "enable", plan.Revision, starts, "windows"); err == nil ||
		!strings.Contains(err.Error(), "Steam prompt") {
		t.Fatalf("an active Steam invitation did not block route writes: %v", err)
	}
	if after, err := os.ReadFile(gameFile); err != nil || string(after) != steamRouteFixtureINI {
		t.Fatal("blocked action changed Doorstop")
	}
	if _, err := os.Lstat(filepath.Join(app.dir, steamRouteReceiptName(game))); !os.IsNotExist(err) {
		t.Fatalf("blocked action created a receipt: %v", err)
	}
	app.steamLaunchHint.activeUntil = time.Now().Add(-time.Second)
	if view, err := app.changeSteamRouteFor(ctx, "enable", plan.Revision, starts, "windows"); err != nil || view.State != "enabled" {
		t.Fatalf("expired invitation still blocked routing: %+v, %v", view, err)
	}
}

func TestSteamRouteCompetingDeployment(t *testing.T) {
	app, steam, game := steamRouteFixture(t, "r2modman", "windows")
	name := filepath.Join(game, steamDoorstopName)
	ini := strings.Replace(steamRouteFixtureINI, "False", "true", 1)
	writeSteamFixture(t, name, strings.Replace(ini, "BepInEx\\core\\BepInEx.Preloader.dll", "C:\\Other\\Loader.dll", 1))
	plan := app.planSteamRoute(t.Context(), []string{steam}, "windows")
	if plan.State != "conflict" || plan.CanEnable {
		t.Fatal("an existing custom Steam route was eligible for replacement")
	}
	writeSteamFixture(t, name, ini)
	if err := os.Mkdir(filepath.Join(game, "BepInEx"), 0700); err != nil {
		t.Fatal(err)
	}
	plan = app.planSteamRoute(t.Context(), []string{steam}, "windows")
	if plan.State != "conflict" || plan.CanEnable {
		t.Fatal("an existing game-local BepInEx deployment was eligible for replacement")
	}
}

func TestSteamRouteRejectsDirectRootOutsideGameBeforeReviewingConfig(t *testing.T) {
	app, steam, game := steamRouteFixture(t, "r2modman", "windows")
	app.config.Managers[app.config.Root] = "manual"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(game, "BepInEx"), 0700); err != nil {
		t.Fatal(err)
	}
	writeSteamFixture(t, filepath.Join(game, steamDoorstopName), "[General]\ninvalid")
	plan := app.planSteamRoute(t.Context(), []string{steam}, "windows")
	if plan.State != "unavailable" || !strings.Contains(plan.Message, "outside") || len(plan.config) != 0 {
		t.Fatalf("read Steam Doorstop before confirming the direct root: %+v", plan.steamRouteView)
	}
}

func TestSteamRouteRecognizesDirectAndPreservesTemporaryOverride(t *testing.T) {
	for _, manager := range []string{"manual", "vortex"} {
		t.Run(manager, func(t *testing.T) {
			app, steam, game := steamRouteFixture(t, manager, "windows")
			writeSteamFixture(t, filepath.Join(game, steamDoorstopName), strings.Replace(steamRouteFixtureINI, "False", "true", 1))
			plan := app.planSteamRoute(t.Context(), []string{steam}, "windows")
			if plan.State != "ready" || plan.CanEnable || plan.CanRestore {
				t.Fatalf("existing game-local routing should be read-only: %+v", plan.steamRouteView)
			}
		})
	}
	if runtime.GOOS != "linux" {
		return
	}
	app, steam, game := steamRouteFixture(t, "r2modman", "linux")
	writeSteamFixture(t, filepath.Join(game, steamDoorstopName), steamRouteFixtureINI)
	starts := []string{steam}
	ctx := t.Context()
	plan := app.planSteamRoute(ctx, starts, "linux")
	view, err := app.changeSteamRouteFor(ctx, "enable", plan.Revision, starts, "linux")
	if plan.target != "Z:"+filepath.ToSlash(filepath.Join(app.config.Root, "core", "BepInEx.Preloader.dll")) ||
		err != nil || view.State != "enabled" {
		t.Fatalf("Proton route failed: %+v, %v", view, err)
	}
	temp := t.TempDir()
	preloader := filepath.Join(temp, "core", "BepInEx.Preloader.dll")
	writeSteamFixture(t, preloader, string(steamManagedPEFixture()))
	writeSteamFixture(t, filepath.Join(temp, "core", "BepInEx.dll"), string(steamManagedPEFixture()))
	command, err := redirectSessionLaunch(makeModpackLaunchCommand("steam.sh", "host", plan.target, "linux"), temp, "linux")
	if err != nil || !slices.Contains(command.args, "Z:"+filepath.ToSlash(preloader)) || slices.Contains(command.args, "--r2profile") {
		t.Fatalf("temporary launch did not retain its explicit target: %+v %v", command, err)
	}
}

func TestSteamRouteRejectsChangeDuringCommit(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, steamDoorstopName)
	writeSteamFixture(t, name, steamRouteFixtureINI)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	external := steamRouteFixtureINI + "\r\n; external change\r\n"
	err = replaceSteamDoorstop(t.Context(), root, []byte(steamRouteFixtureINI), []byte("should never commit"), func() error {
		return os.WriteFile(name, []byte(external), 0600)
	})
	if err == nil {
		t.Fatal("another writer's change did not stop replacement")
	}
	got, err := os.ReadFile(name)
	if err != nil || string(got) != external {
		t.Fatal("the changed configuration was overwritten")
	}
}

func TestSteamRouteVerifiedVortexBootstrap(t *testing.T) {
	app, steam, gameDir := steamRouteFixture(t, "modconfmenu", "windows")
	configHome := t.TempDir()
	t.Setenv("APPDATA", configHome)
	t.Setenv("XDG_CONFIG_HOME", configHome)
	game := vortexGameProfiles{
		Path: gameDir, StagingPath: t.TempDir(), GameID: "planetcrafter", Instance: "vortex-steam",
		Profiles: []vortexProfile{{ID: "active", Name: "Active"}}, ActiveID: "active", DeployedID: "active",
	}
	ini := strings.Replace(steamRouteFixtureINI, "False", "true", 1)
	assets := map[string]string{
		"winhttp.dll":                        string(steamNativePEFixture(true)),
		"doorstop_config.ini":                ini,
		"BepInEx/core/BepInEx.dll":           string(steamManagedPEFixture()),
		"BepInEx/core/BepInEx.Preloader.dll": string(steamManagedPEFixture()),
	}
	const packageDir = "Test-package"
	var records []map[string]string
	for name, content := range assets {
		leaf := filepath.FromSlash(name)
		source := filepath.Join(game.StagingPath, packageDir, leaf)
		destination := filepath.Join(gameDir, leaf)
		writeSteamFixture(t, source, content)
		if err := os.Remove(destination); err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		if err := os.Symlink(source, destination); err != nil {
			t.Skipf("file symlinks unavailable: %v", err)
		}
		records = append(records, map[string]string{"source": packageDir, "relPath": leaf})
	}
	writeVortexTestJSON(t, filepath.Join(gameDir, "vortex.deployment.bepinex.json"), map[string]any{
		"version": 1, "instance": game.Instance, "gameId": game.GameID,
		"targetPath": game.Path, "stagingPath": game.StagingPath,
		"deploymentMethod": "symlink_activator", "files": records,
	})
	writeVortexLinkSnapshot(t, filepath.Join(configHome, "PlanetCrafterPlayerSync"), game, time.Now())
	root := app.config.Root
	preloader := filepath.Join(root, "core", "BepInEx.Preloader.dll")
	if _, err := verifiedSteamLaunchScoped(steam, "", preloader, root, "windows", true); err != nil {
		t.Fatalf("verified Vortex profile could not be launched: %v", err)
	}
	if _, err := verifiedSteamLaunch(steam, "", preloader, root, "windows"); err == nil {
		t.Fatal("strict launch trusted a linked bootstrap")
	}
	plan := app.planSteamRoute(t.Context(), []string{steam}, "windows")
	if plan.State != "ready" || plan.CanEnable || plan.CanRestore {
		check := inspectSetup(root, "modconfmenu", "")
		dir, openErr := os.OpenRoot(root)
		if openErr == nil {
			defer dir.Close()
			links := currentVortexLinks(dir)
			defer links.close()
			_, scanErr := scanSetupPlugins(dir, check.F7Path, links)
			t.Logf("plugin scan detail: %v", scanErr)
		}
		t.Fatalf("linked Vortex route %s (%s), loader=%v menu=%v bridgeMatch=%v flags=%v owner=%s problem=%q F7=%q",
			plan.State, plan.Message, check.BepInEx, check.ModConfMenu, launchBridgeVersion(check) != "",
			check.F7FlagsVerified, check.F7Ownership, check.Problem, check.F7Problem)
	}
	for name, content := range assets {
		leaf := filepath.FromSlash(name)
		source := filepath.Join(game.StagingPath, packageDir, leaf)
		target, err := os.Readlink(filepath.Join(gameDir, leaf))
		raw, readErr := os.ReadFile(source)
		if err != nil || target != source || readErr != nil || string(raw) != content {
			t.Fatalf("launch preflight modified %s rather than reading its verified link", name)
		}
	}
	wrongTarget := filepath.Join(game.StagingPath, packageDir, "wrong.dll")
	writeSteamFixture(t, wrongTarget, assets["winhttp.dll"])
	if err := os.Remove(filepath.Join(gameDir, "winhttp.dll")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(wrongTarget, filepath.Join(gameDir, "winhttp.dll")); err != nil {
		t.Fatal(err)
	}
	if _, err := verifiedSteamLaunchScoped(steam, "", preloader, root, "windows", true); !errors.Is(err, errVortexLink) {
		t.Fatalf("launch trusted an unapproved Vortex link target: %v", err)
	}
}

func TestSteamRouteVortexDoorstopHardLink(t *testing.T) {
	for _, manager := range []string{"vortex", "modconfmenu", "manual"} {
		t.Run(manager, func(t *testing.T) {
			app, steam, gameDir := steamRouteFixture(t, manager, "windows")
			configHome := t.TempDir()
			t.Setenv("APPDATA", configHome)
			t.Setenv("XDG_CONFIG_HOME", configHome)
			game := vortexGameProfiles{
				Path: gameDir, StagingPath: t.TempDir(), GameID: "planetcrafter", Instance: "vortex-steam",
				Profiles: []vortexProfile{{ID: "active", Name: "Active"}}, ActiveID: "active", DeployedID: "active",
			}
			ini := strings.Replace(steamRouteFixtureINI, "False", "true", 1)
			const owner = "PlayerSync-Prerequisites-1234"
			source := filepath.Join(game.StagingPath, owner, steamDoorstopName)
			deployed := filepath.Join(gameDir, steamDoorstopName)
			writeSteamFixture(t, source, ini)
			if err := os.Link(source, deployed); err != nil {
				t.Fatal(err)
			}
			manifest := map[string]any{
				"version": 1, "instance": game.Instance, "gameId": game.GameID,
				"targetPath": game.Path, "stagingPath": game.StagingPath,
				"deploymentMethod": "hardlink_activator",
				"files":            []map[string]string{{"source": owner, "relPath": steamDoorstopName}},
			}
			writeVortexTestJSON(t, filepath.Join(gameDir, "vortex.deployment.playersync-prerequisites.json"), manifest)
			snapshot := filepath.Join(configHome, "PlanetCrafterPlayerSync")
			writeVortexLinkSnapshot(t, snapshot, game, time.Now())
			check := func() steamRoutePlan { return app.planSteamRoute(t.Context(), []string{steam}, "windows") }
			plan := check()
			if manager == "manual" {
				if plan.State != "unavailable" || plan.CanEnable || plan.CanRestore {
					t.Fatalf("manual manager trusted a Vortex hard link: %+v", plan.steamRouteView)
				}
				return
			}
			if plan.State != "ready" || plan.CanEnable || plan.CanRestore || string(plan.config) != ini {
				t.Fatalf("Vortex route was not read-only and byte-exact: %+v", plan.steamRouteView)
			}
			for _, action := range []string{"enable", "restore"} {
				if _, err := app.changeSteamRouteFor(t.Context(), action, plan.Revision, []string{steam}, "windows"); err == nil {
					t.Fatalf("%s was allowed for a Vortex hard link", action)
				}
			}
			sourceInfo, sourceErr := os.Stat(source)
			deployedInfo, deployedErr := os.Stat(deployed)
			raw, readErr := os.ReadFile(deployed)
			if sourceErr != nil || deployedErr != nil || readErr != nil ||
				!os.SameFile(sourceInfo, deployedInfo) || string(raw) != ini {
				t.Fatal("Steam route changed or unlinked the Vortex deployment")
			}
			if app.counters["Vortex Steam hard links verified"] != 3 {
				t.Fatal("verification outcomes were not counted")
			}

			assertRefused := func(reason string) {
				t.Helper()
				result := check()
				if result.State != "unavailable" || result.Message != unverifiedVortexSteamRoute ||
					result.CanEnable || result.CanRestore {
					t.Fatalf("%s was accepted: %+v", reason, result.steamRouteView)
				}
			}
			writeVortexLinkSnapshot(t, snapshot, game, time.Now().Add(-2*vortexProfilesAge))
			assertRefused("expired snapshot")
			unconfirmed := game
			unconfirmed.DeployedID = ""
			writeVortexLinkSnapshot(t, snapshot, unconfirmed, time.Now())
			assertRefused("unconfirmed deployment")
			busy := game
			busy.HostBusy = true
			writeVortexLinkSnapshot(t, snapshot, busy, time.Now())
			assertRefused("Vortex deployment in progress")
			writeVortexLinkSnapshot(t, snapshot, game, time.Now())

			duplicate := filepath.Join(gameDir, "vortex.deployment.duplicate.json")
			writeVortexTestJSON(t, duplicate, manifest)
			assertRefused("duplicate manifest member")
			if err := os.Remove(duplicate); err != nil {
				t.Fatal(err)
			}
			// Identical bytes under an unrelated hard link cannot stand in for a
			// link to the manifested staging file.
			unrelated := filepath.Join(game.StagingPath, "other", steamDoorstopName)
			writeSteamFixture(t, unrelated, ini)
			if err := os.Remove(deployed); err != nil {
				t.Fatal(err)
			}
			if err := os.Link(unrelated, deployed); err != nil {
				t.Fatal(err)
			}
			assertRefused("unrelated hard link")
			if app.counters["Vortex Steam hard links rejected"] != 5 ||
				app.counters["Vortex Steam hard link review"] != 1 {
				t.Fatal("rejected verifications were not counted and recorded")
			}
		})
	}
}
