package desktop

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func hostReconcileTestProfile(t *testing.T, app *App, items []packItem) modpackLaunchForm {
	t.Helper()
	library, revision, err := loadPackLibrary(app.dir)
	if err != nil {
		t.Fatal(err)
	}
	profile := packProfile{ID: "verified-host-test", Name: "Host fixture", Items: items}
	library.Profiles = []packProfile{profile}
	library.Activations[app.config.Root] = packActivation{Active: &profile}
	revision, err = savePackLibrary(app.dir, revision, library)
	if err != nil {
		t.Fatal(err)
	}
	return modpackLaunchForm{Root: app.config.Root, Revision: revision}
}

func TestHostReconcileDirectBuildsPreservePins(t *testing.T) {
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	ctx := t.Context()
	buildA := append(localArchiveTestDLL(), 'A')
	buildB := append(localArchiveTestDLL(), 'B')
	for _, raw := range [][]byte{buildA, buildB} {
		pin := packItem{ID: "example", Role: "required", SHA256: syncDigest(raw)}
		if err := app.saveSessionCache(ctx, map[string][]byte{pin.SHA256: raw}); err != nil {
			t.Fatal(err)
		}
		form := hostReconcileTestProfile(t, app, []packItem{pin, {
			ID: "optional", Role: "optional", SHA256: strings.Repeat("a", 64),
		}})
		if _, active, _, err := app.reconcileHostProfile(ctx, form); err != nil || active.Active == nil || active.Active.Items[0] != pin {
			t.Fatalf("Host did not apply the checked pin: %v", err)
		}
		deployed, err := root.ReadFile(hostDirectDLLPath(pin.ID))
		if err != nil || !bytes.Equal(deployed, raw) {
			t.Fatal("The deployed host DLL did not match the active pin", err)
		}
		if _, err := root.Lstat(hostDirectDLLPath("optional")); !os.IsNotExist(err) {
			t.Fatal("Host installed an optional missing item")
		}
		if _, revision, err := loadPackLibrary(app.dir); err != nil || revision != form.Revision {
			t.Fatal("Host changed the selected profile library", err)
		}
	}
}

func TestHostReconcileDirectRejectsUnownedAndDisabledCopies(t *testing.T) {
	for _, scenario := range []string{"unowned", "disabled", "extra"} {
		t.Run(scenario, func(t *testing.T) {
			root := temporaryRoot(t)
			app := newPackExchangeTestApp(t, root.Name())
			app.checkGame = func(context.Context) (bool, error) { return false, nil }
			old := append(localArchiveTestDLL(), 'A')
			target := append(localArchiveTestDLL(), 'B')
			pin := packItem{ID: "example", Role: "required", SHA256: syncDigest(target)}
			ctx := t.Context()
			if err := app.saveSessionCache(ctx, map[string][]byte{pin.SHA256: target}); err != nil {
				t.Fatal(err)
			}
			name := "plugins/OriginalPackage/Example.dll"
			switch scenario {
			case "disabled":
				name += ".disabled"
			case "extra":
				name = "plugins/Unrelated.dll"
			}
			fileInF7Fixture(t, root, name, string(old))
			form := hostReconcileTestProfile(t, app, []packItem{pin})
			if _, _, _, err := app.reconcileHostProfile(ctx, form); err == nil {
				t.Fatal("Host reconciled a profile whose existing files need review")
			}
			current, err := root.ReadFile(name)
			if err != nil || !bytes.Equal(current, old) {
				t.Fatal("Host changed an existing file it did not own", err)
			}
			if _, err := root.Lstat(hostDirectDLLPath(pin.ID)); !os.IsNotExist(err) {
				t.Fatal("Host partially deployed an incompatible workflow")
			}
		})
	}
}

func TestHostReconcileChecksGameAndSettingsBeforeApply(t *testing.T) {
	for _, scenario := range []string{"running", "profile changed"} {
		t.Run(scenario, func(t *testing.T) {
			root := temporaryRoot(t)
			app := newPackExchangeTestApp(t, root.Name())
			app.checkGame = func(context.Context) (bool, error) { return scenario == "running", nil }
			pin := packItem{ID: "example", Role: "required", SHA256: strings.Repeat("b", 64)}
			form := hostReconcileTestProfile(t, app, []packItem{pin})
			prepare := func(context.Context, string, string, []packItem, hostReconcileInventory) (hostReconcileApply, error) {
				if scenario == "profile changed" {
					pin.SHA256 = strings.Repeat("c", 64)
					hostReconcileTestProfile(t, app, []packItem{pin})
				}
				return func(context.Context) error {
					t.Fatal("applied repair after the game started or selection changed")
					return nil
				}, nil
			}
			if _, _, _, err := app.reconcileHostProfileWith(t.Context(), form, prepare); err == nil {
				t.Fatal("the host repair was not blocked")
			}
		})
	}
}

func TestHostReconcileVortexSelectedModConfMenuDeploysActive(t *testing.T) {
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	app.config.Managers[app.config.Root] = "modconfmenu"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	config := t.TempDir()
	t.Setenv("APPDATA", config)
	t.Setenv("XDG_CONFIG_HOME", config)
	game := vortexGameProfiles{
		Path: filepath.Dir(root.Name()), StagingPath: t.TempDir(), GameID: "planetcrafter", Instance: "vortex-host-test",
		Profiles: []vortexProfile{{ID: "active", Name: "Active"}}, ActiveID: "active", HostScope: strings.Repeat("b", 32),
	}
	snapshotDir := filepath.Join(config, "PlanetCrafterPlayerSync")
	writeVortexLinkSnapshot(t, snapshotDir, game, time.Now())
	fileInF7Fixture(t, root, "__folder_managed_by_vortex", "Vortex")
	build := localArchiveTestDLL()
	fileInF7Fixture(t, root, "plugins/Example.dll", string(build))
	pin := packItem{ID: "example", Role: "required", SHA256: syncDigest(build)}
	form := hostReconcileTestProfile(t, app, []packItem{pin})
	calls := 0
	prepare := func(_ context.Context, path, manager string, target []packItem, inventory hostReconcileInventory) (hostReconcileApply, error) {
		if path != root.Name() || manager != "vortex" || !inventory.plan.Ready || len(target) != 1 || target[0] != pin {
			t.Fatal("the host did not ask Vortex to confirm its active profile even though disk hashes matched")
		}
		return func(context.Context) error {
			if !app.operations.TryLock() {
				t.Fatal("external Vortex deployment was called while setup status was locked")
			}
			app.operations.Unlock()
			calls++
			game.DeployedID = game.ActiveID
			writeVortexLinkSnapshot(t, snapshotDir, game, time.Now())
			return nil
		}, nil
	}
	var review hostDispatchReview
	env, active, owner, err := app.reconcileHostWithDispatchReview(t.Context(), form, prepare, &review)
	if err != nil || calls != 1 || env.manager != "modconfmenu" {
		t.Fatalf("active profile deployment did not preserve the selected manager: %+v, %v", env, err)
	}
	if err := review.verify(t.Context(), form.Root, env, active, owner); err != nil {
		t.Fatal("the completed selected deployment could not pass the final guard", err)
	}
	app.checkGame = func(context.Context) (bool, error) {
		// The manager may switch enabled packages or profile after the
		// desktop prepares the Steam command, even with identical DLLs.
		game.HostScope = strings.Repeat("c", 32)
		writeVortexLinkSnapshot(t, snapshotDir, game, time.Now())
		return false, nil
	}
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		t.Fatal("Steam started after the reviewed Vortex profile changed")
		return nil
	}
	status, message := app.finishModpackLaunchWithGuard(t.Context(), form, env, modpackLaunchCommand{}, nil,
		func(ctx context.Context, current packEnvironment, profile packActivation, bridgeOwner string) error {
			return review.verify(ctx, form.Root, current, profile, bridgeOwner)
		})
	if status != "blocked" || !strings.Contains(message, "profile or package records changed") {
		t.Fatalf("new Vortex scope was not blocked at dispatch: %s %q", status, message)
	}
}

func TestHostLaunchRejectsFileLayoutDriftAfterReconcile(t *testing.T) {
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	build := localArchiveTestDLL()
	const original = "plugins/Original/Example.dll"
	fileInF7Fixture(t, root, original, string(build))
	pin := packItem{ID: "example", Role: "required", SHA256: syncDigest(build)}
	form := hostReconcileTestProfile(t, app, []packItem{pin})
	var review hostDispatchReview
	env, _, _, err := app.reconcileHostWithDispatchReview(t.Context(), form, app.prepareHostReconcile, &review)
	if err != nil {
		t.Fatal(err)
	}
	app.checkGame = func(context.Context) (bool, error) {
		if err := root.Remove(original); err != nil {
			t.Fatal(err)
		}
		fileInF7Fixture(t, root, "plugins/Replacement/Example.dll", string(build))
		return false, nil
	}
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		t.Fatal("identical hashes hid a deployment layout change at the Steam dispatch boundary")
		return nil
	}
	status, message := app.finishModpackLaunchWithGuard(t.Context(), form, env, modpackLaunchCommand{}, nil,
		func(ctx context.Context, current packEnvironment, profile packActivation, owner string) error {
			return review.verify(ctx, form.Root, current, profile, owner)
		})
	if status != "blocked" || !strings.Contains(message, "inventory changed") {
		t.Fatalf("changed layout was not blocked at dispatch: %s %q", status, message)
	}
}

func TestOrdinaryPlayBlocksVortexDeploymentBeforeSteam(t *testing.T) {
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	app.config.Managers[app.config.Root] = "vortex"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	config := t.TempDir()
	t.Setenv("APPDATA", config)
	t.Setenv("XDG_CONFIG_HOME", config)
	snapshotDir := filepath.Join(config, "PlanetCrafterPlayerSync")
	game := vortexGameProfiles{
		Path: filepath.Dir(root.Name()), StagingPath: t.TempDir(), GameID: "planetcrafter", Instance: "vortex-launch-test",
		Profiles: []vortexProfile{{ID: "active", Name: "Active"}}, ActiveID: "active", DeployedID: "active",
		HostScope: strings.Repeat("b", 32), HostBusy: true,
	}
	writeVortexLinkSnapshot(t, snapshotDir, game, time.Now())
	form := hostReconcileTestProfile(t, app, []packItem{{ID: "example", Role: "required", SHA256: strings.Repeat("a", 64)}})
	env, _, _, err := app.readLaunchTarget(form)
	if err != nil {
		t.Fatal(err)
	}
	starts := 0
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		starts++
		return nil
	}
	status, message := app.finishModpackLaunch(t.Context(), form, env, modpackLaunchCommand{}, nil)
	if starts != 0 || status != "blocked" || !strings.Contains(message, "deployment") {
		t.Fatalf("ordinary Play sent Steam a request during Vortex deployment: %s %q", status, message)
	}
	game.HostBusy = false
	writeVortexLinkSnapshot(t, snapshotDir, game, time.Now())
	status, message = app.finishModpackLaunch(t.Context(), form, env, modpackLaunchCommand{}, nil)
	if starts != 1 || status != "requested" {
		t.Fatalf("ordinary Play stayed blocked after Vortex settled: %s %q", status, message)
	}
}

func TestHostReconcileMatchingDeploymentSeedsPrivateCache(t *testing.T) {
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	build := append(localArchiveTestDLL(), 'A')
	pin := packItem{ID: "example", Role: "host-only", SHA256: syncDigest(build)}
	fileInF7Fixture(t, root, "plugins/Example.dll", string(build))
	form := hostReconcileTestProfile(t, app, []packItem{pin})
	if _, _, _, err := app.reconcileHostProfile(t.Context(), form); err != nil {
		t.Fatal("the exact host-only pin was rejected", err)
	}
	if got, err := app.hostPinnedDLL(t.Context(), pin); err != nil || !bytes.Equal(got, build) {
		t.Fatal("the checked build did not seed the private cache", err)
	}
}

func TestHostReconcileUsesMatchingBundledBridgeOnly(t *testing.T) {
	bridge := sessionFixtureBridge(t)
	app := newPackExchangeTestApp(t, "")
	pin := packItem{ID: modpackID(bridgeDLL), SHA256: syncDigest(bridge)}
	if got, err := app.hostPinnedDLL(t.Context(), pin); err != nil || !bytes.Equal(got, bridge) {
		t.Fatal("the exact bundled bridge was not available as a repair source", err)
	}
	pin.SHA256 = strings.Repeat("a", 64)
	if _, err := app.hostPinnedDLL(t.Context(), pin); err == nil {
		t.Fatal("a different bundled bridge silently replaced the pinned version")
	}
}
