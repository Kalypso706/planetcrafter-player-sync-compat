package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"planetcrafter-player-sync/internal/desktopupdate"
)

func TestProvisionUpdateTrialNeedsARealTarget(t *testing.T) {
	app, _ := desktopRestartFixture(t)
	token := desktopupdate.Activation{Trial: DesktopVersion}
	if err := token.Save(app.desktopUpdater.root); err != nil {
		t.Fatal(err)
	}
	if app.desktopProvisionAllowed() {
		t.Fatal("unconfirmed trial allowed an installation")
	}
	sources := dependencySources{transport: dependencyTransportFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("unexpected publisher lookup")
		return nil, errors.New("unexpected request")
	})}
	app.reconcileProvision(t.Context(), sources, nil)
	if v := app.provisionSnapshot(); v.Phase != "idle" || v.Message != "" {
		t.Fatalf("discovery was mistaken for an installation: %+v", v)
	}
	app.config.Root = t.TempDir()
	app.config.Managers[app.config.Root] = "vortex"
	app.reconcileProvision(t.Context(), sources, nil)
	if v := app.provisionSnapshot(); v.Phase != "waiting" || v.Message != provisionDesktopConfirmation {
		t.Fatalf("trial did not defer selected deployment: %+v", v)
	}
	app.config.Root = ""
	app.reconcileProvision(t.Context(), sources, nil)
	if v := app.provisionSnapshot(); v.Phase != "idle" || v.Message != "" || app.suppressed["Dependency provisioning waiting"] {
		t.Fatalf("stale update warning survived clearing the target: %+v", v)
	}
	token = desktopupdate.Activation{Current: DesktopVersion}
	if err := token.Save(app.desktopUpdater.root); err != nil {
		t.Fatal(err)
	}
	if !app.desktopProvisionAllowed() {
		t.Fatal("confirmed release was still blocked")
	}
}

func TestProvisionReportsManagerOwnershipWithoutPublisherRequests(t *testing.T) {
	for _, manager := range []string{"vortex", "r2modman", "thunderstore", "modconfmenu"} {
		t.Run(manager, func(t *testing.T) {
			root := temporaryRoot(t)
			app := newPackExchangeTestApp(t, root.Name())
			app.config.Managers[root.Name()] = manager
			if err := app.save(app.config); err != nil {
				t.Fatal(err)
			}
			app.publishProvision("blocked", "A previous direct request failed.", []provisionComponent{{ID: "bepinex", Status: "blocked"}})
			app.checkGame = func(context.Context) (bool, error) {
				t.Fatal("manager observation checked for permission to install")
				return false, nil
			}
			source := dependencySources{
				transport: dependencyTransportFunc(func(*http.Request) (*http.Response, error) {
					t.Fatal("manager observation fetched dependency releases")
					return nil, errors.New("unexpected dependency request")
				}),
			}
			for range 2 {
				app.reconcileProvision(t.Context(), source, nil)
				view := app.provisionSnapshot()
				if view.Phase != "manager" || len(view.Components) != 0 {
					t.Fatalf("expected ownership information without component statuses: %+v", view)
				}
			}
			if app.counters["Dependency provisioning manager"] != 2 ||
				app.counters["Dependency provisioning delegated to selected manager"] != 1 ||
				app.counters["Dependency provisioning verified"] != 0 ||
				app.suppressed["Dependency provisioning blocked"] {
				t.Fatal("manager handoff, verification and prior failures were not distinguished")
			}
			if entries, err := os.ReadDir(root.Name()); err != nil || len(entries) != 1 || entries[0].Name() != "plugins" {
				t.Fatal("observing a manager selection changed its files", err)
			}
		})
	}
}

func TestProvisionManagerSelectionKeepsExplicitSetupFailure(t *testing.T) {
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	app.config.Managers[root.Name()] = "vortex"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	app.chooseProvisionTarget(filepath.Join(t.TempDir(), "missing-game"))
	source := dependencySources{transport: dependencyTransportFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("publisher fixture unavailable")
	})}
	app.reconcileProvision(t.Context(), source, nil)
	if view := app.provisionSnapshot(); view.Phase != "blocked" || !strings.Contains(view.Message, "could not be verified") {
		t.Fatalf("manager observation hid an explicit setup failure: %+v", view)
	}
}

func provisionTestFiles() (provisionReceipt, map[string][]byte) {
	files := make(map[string][]byte)
	receipt := provisionReceipt{Components: make(map[string]provisionRecord)}
	for _, id := range provisionIDs {
		record := provisionRecord{Version: "5.4.23.6", SHA256: setupDigest([]byte(id)), Files: make(map[string]string)}
		for _, name := range provisionRequiredFiles(id) {
			value := bytes.Clone(localArchiveTestDLL())
			switch name {
			case "winhttp.dll":
				value = steamNativePEFixture(true)
			case "BepInEx/core/BepInEx.dll", "BepInEx/core/BepInEx.Preloader.dll":
				value = steamManagedPEFixture()
			case "doorstop_config.ini":
				value = []byte("[General]\nenabled=true\ntarget_assembly=BepInEx/core/BepInEx.Preloader.dll\n")
			}
			files[name] = value
			record.Files[name] = setupDigest(value)
		}
		receipt.Components[id] = record
	}
	return receipt, files
}

func TestProvisionArchivePathsAndBounds(t *testing.T) {
	_, files := provisionTestFiles()
	archive := func(extra string) []byte {
		var raw bytes.Buffer
		writer := zip.NewWriter(&raw)
		for _, path := range append(provisionRequiredFiles("bepinex"), extra) {
			f, err := writer.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			value := files[path]
			if len(value) == 0 {
				value = []byte("unrelated")
			}
			if _, err := f.Write(value); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		return raw.Bytes()
	}
	raw := archive("changelog.txt")
	release := dependencyRelease{ID: "bepinex", Version: "5.4.23.6", SHA256: setupDigest(raw)}
	found, err := unpackProvisionRelease(release, raw)
	if err != nil || len(found) != len(provisionRequiredFiles(release.ID)) {
		t.Fatalf("verified archive did not unpack: %v", err)
	}
	for _, bad := range []string{"../escape.dll", "BepInEx/core/BEPINEX.dll", "C:\\host.dll"} {
		raw := archive(bad)
		release.SHA256 = setupDigest(raw)
		if _, err := unpackProvisionRelease(release, raw); err == nil {
			t.Errorf("unsafe entry %q accepted", bad)
		}
	}
	for _, wrong := range []string{"winhttp.dll", "BepInEx/core/BepInEx.dll", "BepInEx/core/BepInEx.Preloader.dll"} {
		original := files[wrong]
		files[wrong] = localArchiveTestDLL()
		raw := archive("changelog.txt")
		release.SHA256 = setupDigest(raw)
		if _, err := unpackProvisionRelease(release, raw); !errors.Is(err, errProvisionLoaderArchitecture) {
			t.Errorf("wrong-platform BepInEx file %q did not fail architecture verification: %v", wrong, err)
		}
		files[wrong] = original
	}
}

func TestProvisionRejectsIncompatibleGameBeforeWritingDependencies(t *testing.T) {
	library, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game := steamGame{library, filepath.Join(library, "steamapps", "common", "The Planet Crafter")}
	writeSteamFixture(t, filepath.Join(library, "steamapps", "appmanifest_"+planetCrafterAppID+".acf"),
		"\"AppState\"\n{\n\"appid\" \"1284190\"\n\"installdir\" \"The Planet Crafter\"\n}\n")
	writeSteamFixture(t, filepath.Join(game.dir, "Planet Crafter.exe"), "unsupported executable")
	app := newPackExchangeTestApp(t, "")
	next, files := provisionTestFiles()
	if err := app.applyProvision(t.Context(), "", "", game, provisionReceipt{}, next, files); err == nil ||
		!strings.Contains(err.Error(), "Windows x64") {
		t.Fatalf("an incompatible game did not block provisioning: %v", err)
	}
	if !cleanProvisionGame(game.dir) {
		t.Fatal("incompatible game got dependency files")
	}
}

func TestProvisionTransactionRollsBackAndRecovers(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	next, files := provisionTestFiles()
	empty := provisionReceipt{}
	ok := func() error { return nil }
	failed := func() error { return errors.New("fixture finalization failure") }
	if err := installProvisionFiles(ctx, dir, empty, next, files, ok, failed); err == nil {
		t.Fatal("failed finalization accepted")
	}
	if !cleanProvisionGame(dir) {
		t.Fatal("rollback left installed files")
	}
	if err := installProvisionFiles(ctx, dir, empty, next, files, ok, ok); err != nil {
		t.Fatal(err)
	}
	if err := verifyProvisionFiles(dir, provisionFileMap(next)); err != nil {
		t.Fatal(err)
	}

	// Simulate an interruption after the bridge write and before its receipt.
	game, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer game.Close()
	originalReceipt, err := game.ReadFile(provisionReceiptName)
	if err != nil {
		t.Fatal(err)
	}
	bridge := "BepInEx/" + manualSetupPath
	updated := append(bytes.Clone(files[bridge]), '!')
	record := next.Components["bridge"]
	nextRecord := provisionRecord{Version: "5.4.23.7", SHA256: setupDigest(updated), Files: map[string]string{bridge: setupDigest(updated)}}
	pending := provisionReceipt{Components: make(map[string]provisionRecord)}
	for key, value := range next.Components {
		pending.Components[key] = value
	}
	pending.Components["bridge"] = nextRecord
	pendingJSON, _ := json.Marshal(pending)
	if err := writeProvisionJournal(game, next, pending,
		map[string][]byte{bridge: files[bridge], provisionReceiptName: originalReceipt},
		map[string][]byte{bridge: updated, provisionReceiptName: pendingJSON}); err != nil {
		t.Fatal(err)
	}
	if err := game.WriteFile(bridge, updated, 0600); err != nil {
		t.Fatal(err)
	}
	if err := recoverProvisionFiles(context.Background(), dir); err != nil {
		t.Fatal(err)
	}
	if err := verifyProvisionFiles(dir, record.Files); err != nil {
		t.Fatal("interrupted install did not restore the bridge", err)
	}
	if _, err := os.Lstat(filepath.Join(dir, provisionJournalName)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("completed recovery left an operation record")
	}
}

func TestProvisionDoesNotReplaceUnownedLoaderOrAllowDowngrade(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "winhttp.dll"), []byte("already owned"), 0600); err != nil {
		t.Fatal(err)
	}
	next, files := provisionTestFiles()
	ok := func() error { return nil }
	if err := installProvisionFiles(t.Context(), dir, provisionReceipt{}, next, files, ok, ok); err == nil {
		t.Fatal("a preexisting loader was overwritten")
	}
	want := "already owned"
	if value, err := os.ReadFile(filepath.Join(dir, "winhttp.dll")); err != nil || string(value) != want {
		t.Fatal("the existing loader changed")
	}
	if validVersionOrder("5.4.23.6", "5.4.23.5") || !validVersionOrder("5.4.23.6", "5.4.23.10") ||
		validVersionOrder("5.4.23.6", "not a release") {
		t.Fatal("dependency version ordering failed")
	}
}

func TestProvisionCleanSteamEndToEnd(t *testing.T) {
	menuPath := os.Getenv("PLAYER_SYNC_TEST_MENU_ZIP")
	if menuPath == "" {
		t.Skip("set PLAYER_SYNC_TEST_MENU_ZIP to the reviewed ModConfMenu 5 fixture")
	}
	bundle, err := verifiedBundledBridge()
	if err != nil {
		t.Skip("test requires the embedded Player Sync bridge")
	}
	menu, err := os.ReadFile(menuPath)
	if err != nil || int64(len(menu)) != menuArchiveSizeV5 || setupDigest(menu) != menuArchiveSHA256V5 {
		t.Fatalf("fixture must be the approved menu archive: %v", err)
	}
	library, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	game := steamGame{library, filepath.Join(library, "steamapps", "common", "The Planet Crafter")}
	writeSteamFixture(t, filepath.Join(library, "steamapps", "appmanifest_"+planetCrafterAppID+".acf"),
		"\"AppState\"\n{\n\"appid\" \"1284190\"\n\"installdir\" \"The Planet Crafter\"\n}\n")
	writeSteamFixture(t, filepath.Join(game.dir, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
	root := filepath.Join(game.dir, "BepInEx")
	app := newPackExchangeTestApp(t, "")
	running := true
	app.checkGame = func(context.Context) (bool, error) { return running, nil }
	app.launchCommand = func(target, manager string) (modpackLaunchCommand, error) {
		if target != root || manager != "manual" || !verifiedLocalPreloader(root) {
			return modpackLaunchCommand{}, errors.New("launch route does not point to fixture")
		}
		dir, err := os.OpenRoot(game.dir)
		if err != nil {
			return modpackLaunchCommand{}, err
		}
		defer dir.Close()
		config, present, err := readF7File(dir, "doorstop_config.ini", 128<<10)
		if err != nil || !present || !doorstopGeneralConfigured(string(config)) ||
			!launchRegularFile(dir, "winhttp.dll", false) {
			return modpackLaunchCommand{}, errors.New("missing Doorstop bootstrap")
		}
		return modpackLaunchCommand{}, nil
	}

	_, fixture := provisionTestFiles()
	var members []localArchiveTestMember
	for _, name := range provisionRequiredFiles(dependencyBepInEx) {
		members = append(members, localArchiveTestMember{name: name, data: fixture[name], mode: 0600})
	}
	loader := string(makeLocalArchiveTestZIP(t, members...))
	loaderVersion := "5.4.23.6"
	loaderMetadata, _ := json.Marshal([]githubDependencyRelease{bepInExTestRelease(loaderVersion, loader)})
	_, loaderLocation := bepInExAsset(loaderVersion)
	const menuLocation = "https://files.nexusmods.com/fixtures/modconfmenu.zip"
	downloads := 0
	source := dependencySources{
		downloads: t.TempDir(), nexusKey: "test-only-nexus-api-key",
		transport: dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case bepInExReleaseAPI + "?per_page=100&page=1":
				return dependencyResponse(string(loaderMetadata)), nil
			case loaderLocation:
				downloads++
				return dependencyResponse(loader), nil
			case nexusMenuFilesAPI + ".json":
				return dependencyResponse(`{"files":[{"file_id":10,"category_name":"MAIN","version":"5","uploaded_timestamp":5}]}`), nil
			case nexusMenuFilesAPI + "/10/download_link.json":
				return dependencyResponse(`[{"URI":"` + menuLocation + `"}]`), nil
			case menuLocation:
				downloads++
				return dependencyResponse(string(menu)), nil
			case playerSyncReleaseAPI:
				return dependencyResponse(`{"tag_name":"v` + bundle.Version + `"}`), nil
			default:
				t.Fatalf("unexpected dependency request to %s", r.URL.Host)
				return nil, errors.New("unexpected dependency request")
			}
		}),
	}
	ctx := t.Context()
	app.runProvision(ctx, source, "", "", game, nil)
	if app.provisionSnapshot().Phase != "waiting" || !cleanProvisionGame(game.dir) || downloads != 0 {
		t.Fatal("provisioning changed an installation while the game was running")
	}
	running = false
	app.runProvision(ctx, source, "", "", game, nil)
	v := app.provisionSnapshot()
	if v.Phase != "current" || downloads != 2 || app.config.Root != root || selectedManager(app.config, root) != "manual" {
		t.Fatalf("first-time dependency setup did not finish: %+v, downloads %d", v, downloads)
	}
	lib, rev, err := loadPackLibrary(app.dir)
	profile := lib.Activations[root].Active
	if err != nil || profile == nil || len(profile.Items) != 3 {
		t.Fatalf("verified dependencies did not produce the initial profile: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(root, "plugins", "QuickStashNearby")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("provisioning unexpectedly installed a gameplay mod")
	}
	marker := filepath.Join(game.dir, provisionReceiptName)
	first, err := os.Stat(marker)
	if err != nil {
		t.Fatal(err)
	}
	app.runProvision(ctx, source, root, "", game, nil)
	next, err := os.Stat(marker)
	_, newRevision, profileErr := loadPackLibrary(app.dir)
	if app.provisionSnapshot().Phase != "current" || downloads != 2 || err != nil ||
		!os.SameFile(first, next) || !first.ModTime().Equal(next.ModTime()) || profileErr != nil || rev != newRevision {
		t.Fatal("rechecking current dependencies rewrote the profile or deployment")
	}

	for i := range members {
		if members[i].name == "BepInEx/core/BepInEx.dll" {
			members[i].data = append(bytes.Clone(members[i].data), '!')
		}
	}
	loader = string(makeLocalArchiveTestZIP(t, members...))
	loaderVersion = "5.4.23.7"
	loaderMetadata, _ = json.Marshal([]githubDependencyRelease{bepInExTestRelease(loaderVersion, loader)})
	_, loaderLocation = bepInExAsset(loaderVersion)
	running = true
	app.runProvision(ctx, source, root, "", game, nil)
	paused := app.provisionSnapshot()
	stillFirst, err := os.Stat(marker)
	if paused.Phase != "waiting" || downloads != 2 || err != nil || !os.SameFile(first, stillFirst) ||
		paused.Components[0].Installed != "5.4.23.6" || paused.Components[0].Latest != loaderVersion {
		t.Fatal("a running game did not defer the latest loader update")
	}
	running = false
	app.runProvision(ctx, source, root, "", game, nil)
	updated := app.provisionSnapshot()
	_, newRevision, profileErr = loadPackLibrary(app.dir)
	if updated.Phase != "current" || updated.Components[0].Installed != loaderVersion || downloads != 3 ||
		profileErr != nil || rev != newRevision {
		t.Fatalf("loader update did not preserve the active profile: %+v", updated)
	}

	// Model a previous Player Sync-owned bridge in this disposable Steam
	// installation. The new desktop's authenticated package is already here.
	if bundle.Version == DesktopVersion {
		gameRoot, err := os.OpenRoot(game.dir)
		if err != nil {
			t.Fatal(err)
		}
		defer gameRoot.Close()
		receipt, _, err := readProvisionReceipt(gameRoot)
		if err != nil {
			t.Fatal(err)
		}
		path := "BepInEx/" + manualSetupPath
		priorDLL := append(bytes.Clone(bundle.DLL), '!')
		prior := provisionRecord{Version: "0.0.1", SHA256: setupDigest([]byte("previous archive")),
			Files: map[string]string{path: setupDigest(priorDLL)}}
		receipt.Components[dependencyBridge] = prior
		raw, err := json.Marshal(receipt)
		if err != nil {
			t.Fatal(err)
		}
		if err := gameRoot.WriteFile(provisionReceiptName, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := gameRoot.WriteFile(path, priorDLL, 0600); err != nil {
			t.Fatal(err)
		}
		lib, revision, err := loadPackLibrary(app.dir)
		if err != nil {
			t.Fatal(err)
		}
		active := lib.Activations[root].Active
		found := false
		for i := range active.Items {
			if active.Items[i].ID == modpackID(bridgeDLL) {
				active.Items[i].Version, active.Items[i].SHA256 = prior.Version, prior.Files[path]
				found = true
			}
		}
		if !found {
			t.Fatal("the bootstrap profile is missing the verified bridge")
		}
		if _, err := savePackLibrary(app.dir, revision, lib); err != nil {
			t.Fatal(err)
		}
		offline := dependencySources{transport: dependencyTransportFunc(func(*http.Request) (*http.Response, error) {
			t.Fatal("an owned bundled bridge upgrade contacted a publisher")
			return nil, errors.New("unexpected publisher request")
		})}
		running = true
		app.runProvision(ctx, offline, root, "", game, nil)
		if payload, err := gameRoot.ReadFile(path); err != nil || !bytes.Equal(payload, priorDLL) ||
			app.provisionSnapshot().Phase != "waiting" {
			t.Fatal("the owned bridge was not preserved during play", err)
		}
		running = false
		app.runProvision(ctx, offline, root, "", game, nil)
		if payload, err := gameRoot.ReadFile(path); err != nil || !bytes.Equal(payload, bundle.DLL) ||
			app.provisionSnapshot().Phase != "current" {
			t.Fatal("the matching bridge was not applied after game exit", err)
		}
		lib, _, err = loadPackLibrary(app.dir)
		if err != nil {
			t.Fatal(err)
		}
		pin := packItemsByID(lib.Activations[root].Active.Items)[modpackID(bridgeDLL)]
		if pin.Version != bundle.Version || pin.SHA256 != bundle.DLLSHA {
			t.Fatal("the matching active pin did not advance after the verified installation")
		}
	}
}
