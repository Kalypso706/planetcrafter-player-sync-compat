package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

func TestRejectsEarlierPublicSteamBridge(t *testing.T) {
	view := setupInspection{
		BepInEx: true, ModConfMenu: true,
		InstalledSHA256: "7434c9a2134d7124eb0846f36fb51e910e393d3d78fefc0a982ac584e6ea880c",
		f7View:          f7View{F7FlagsVerified: true, F7Ownership: "external"},
	}
	if compatibleLaunchBridge(view) || launchBridgeVersion(view) != "" {
		t.Fatal("earlier verified bridge accepted for launch")
	}
	if knownSetupBridgeVersion(view.InstalledSHA256) != "0.5.0" {
		t.Fatal("earlier verified bridge not recognized for upgrades")
	}
	view.InstalledSHA256 = strings.Repeat("0", 64)
	if compatibleLaunchBridge(view) {
		t.Fatal("unknown bridge accepted")
	}
}

func TestModpackLaunchPreflightAndSingleRequest(t *testing.T) {
	bridge := sessionFixtureBridge(t)
	bridgeSHA := setupDigest(bridge)
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "plugins/"+bridgeDLL, string(bridge))
	fileInF7Fixture(t, root, "plugins/ModConfMenu.dll", string(localArchiveTestDLL()))
	app, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	app.config.Managers[app.config.Root] = "r2modman"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	deployment := localArchiveTestDLL()
	if err := root.WriteFile("plugins/Example.dll", deployment, 0600); err != nil {
		t.Fatal(err)
	}
	target := packProfile{ID: "example", Name: "Example", Items: []packItem{
		{ID: "example", Role: "required", SHA256: setupDigest(deployment)},
	}}
	library := emptyPackLibrary()
	library.Activations[app.config.Root] = packActivation{Active: &target}
	revision, err := savePackLibrary(app.dir, missingPackRevision, library)
	if err != nil {
		t.Fatal(err)
	}
	app.launchInspect = func(root, manager, owner string) setupInspection {
		return setupInspection{
			BepInEx: true, ModConfMenu: true,
			InstalledSHA256: bridgeSHA,
			f7View:          f7View{F7FlagsVerified: true, F7Ownership: "external"},
		}
	}
	command := makeModpackLaunchCommand("/fixture/steam", "Example", "/fixture/BepInEx.Preloader.dll", "linux")
	app.launchCommand = func(requested, manager string) (modpackLaunchCommand, error) {
		if requested != app.config.Root || manager != "r2modman" {
			t.Fatalf("launch resolver received unexpected installation/manager: %q/%q", requested, manager)
		}
		return command, nil
	}
	gameChecks := 0
	dispatched := 0
	runningAt := 0
	app.checkGame = func(context.Context) (bool, error) {
		gameChecks++
		return gameChecks == runningAt, nil
	}
	app.startLaunch = func(call modpackLaunchCommand, _ func(error)) error {
		dispatched++
		if call.executable != command.executable || !slices.Equal(call.args, command.args) {
			t.Fatalf("unexpected executable or arguments: %+v", call)
		}
		return nil
	}
	postForm := func(form modpackLaunchForm, csrf string, code int) modpackLaunchView {
		t.Helper()
		payload, err := json.Marshal(form)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://"+app.address+"/api/launch", bytes.NewReader(payload))
		req.Header.Set("Origin", "http://"+app.address)
		req.Header.Set("X-CSRF-Token", csrf)
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, req)
		if rec.Code != code {
			t.Fatalf("got HTTP %d, want %d: %s", rec.Code, code, rec.Body)
		}
		var view modpackLaunchView
		if code == http.StatusOK {
			if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
		}
		return view
	}
	post := func(ref string, dryRun bool, csrf string, code int) modpackLaunchView {
		t.Helper()
		return postForm(modpackLaunchForm{Root: app.config.Root, Revision: ref, DryRun: dryRun}, csrf, code)
	}
	post(revision, false, "", http.StatusForbidden)
	for _, compare := range []bool{false, true} {
		form := modpackLaunchForm{Root: app.config.Root, Revision: revision, Guest: true, Play: compare}
		if view := postForm(form, app.csrf, http.StatusOK); view.Status != "blocked" ||
			view.Message != guestPayloadRequired || dispatched != 0 {
			t.Fatalf("guest launch without a prepared session reached the launcher: %+v", view)
		}
	}
	if view := post("stale", false, app.csrf, http.StatusOK); view.Status != "blocked" || dispatched != 0 {
		t.Fatalf("stale active profile reached launcher: %+v", view)
	}
	inspect := app.launchInspect
	app.launchInspect = func(root, manager, owner string) setupInspection {
		return setupInspection{BepInEx: true}
	}
	if view := post(revision, false, app.csrf, http.StatusOK); view.Status != "blocked" || view.Repair != "menu" || dispatched != 0 {
		t.Fatalf("expected a ModConfMenu action and no launch: %+v", view)
	}
	app.launchInspect = inspect
	if view := post(revision, true, app.csrf, http.StatusOK); view.Status != "ready" || view.Plan == nil || view.Repair != "" || dispatched != 0 {
		t.Fatalf("dry run did not report readiness without launching: %+v", view)
	}
	fileInF7Fixture(t, root, "plugins/theme.json", "")
	if view := post(revision, true, app.csrf, http.StatusOK); view.Status != "blocked" ||
		!strings.Contains(view.Message, "ModConfMenu theme") || dispatched != 0 {
		t.Fatalf("preflight accepted an invalid invitation asset: %+v", view)
	}
	if err := root.Remove("plugins/theme.json"); err != nil {
		t.Fatal(err)
	}
	runningAt = gameChecks + 2
	if view := post(revision, false, app.csrf, http.StatusOK); view.Status != "running" || dispatched != 0 {
		t.Fatalf("game detected during dispatch reached the launcher: %+v", view)
	}
	if err := root.WriteFile("plugins/Example.dll", []byte("deployed DLL changed"), 0600); err != nil {
		t.Fatal(err)
	}
	if view := post(revision, false, app.csrf, http.StatusOK); view.Status != "blocked" || view.Plan == nil || dispatched != 0 {
		t.Fatalf("mismatching plan reached the launcher: %+v", view)
	}
	if err := root.WriteFile("plugins/Example.dll", deployment, 0600); err != nil {
		t.Fatal(err)
	}
	if view := post(revision, false, app.csrf, http.StatusOK); view.Status != "requested" || dispatched != 1 {
		t.Fatalf("expected one launch request: %+v", view)
	}
	if view := post(revision, false, app.csrf, http.StatusOK); view.Status != "running" || dispatched != 1 {
		t.Fatalf("cooldown allowed a duplicate launch request: %+v", view)
	}
}

func TestLaunchRepair(t *testing.T) {
	for _, tc := range []struct {
		view setupInspection
		want string
	}{
		{setupInspection{Problem: "scan failed"}, "inventory"},
		{setupInspection{}, "loader"},
		{setupInspection{BepInEx: true}, "menu"},
		{setupInspection{BepInEx: true, ModConfMenu: true}, "inventory"},
		{setupInspection{BepInEx: true, ModConfMenu: true, f7View: f7View{F7FlagsVerified: true, F7Disabled: true}}, "disabled"},
		{setupInspection{BepInEx: true, ModConfMenu: true, f7View: f7View{F7FlagsVerified: true, F7Pending: true}}, "pending"},
		{setupInspection{BepInEx: true, ModConfMenu: true, f7View: f7View{F7FlagsVerified: true}}, "bridge"},
	} {
		if got, msg := launchRepair(tc.view); got != tc.want || msg == "" || compatibleLaunchBridge(tc.view) {
			t.Fatalf("expected %s, got %s %q", tc.want, got, msg)
		}
	}
}

func TestModpackSteamArgumentShapes(t *testing.T) {
	for _, row := range []struct {
		platform, profile, assembly string
		wantArgs                    []string
	}{
		{"linux", "Test Mods", "/home/player/Test Mods/BepInEx.Preloader.dll", []string{"Z:/home/player/Test Mods/BepInEx.Preloader.dll", "--r2profile", "Test Mods"}},
		{"linux", "", "/Steam Game/BepInEx.Preloader.dll", []string{"Z:/Steam Game/BepInEx.Preloader.dll"}},
		{"windows", "Test Mods", `C:\Users\Player\Test Mods\BepInEx.Preloader.dll`, []string{`C:\Users\Player\Test Mods\BepInEx.Preloader.dll`}},
	} {
		command := makeModpackLaunchCommand("fixture", row.profile, row.assembly, row.platform)
		head := []string{"-applaunch", "1284190", "--doorstop-enabled", "true", "--doorstop-target-assembly"}
		if command.executable != "fixture" || !slices.Equal(command.args, append(head, row.wantArgs...)) {
			t.Fatalf("%s assembled wrong command: %+v", row.platform, command)
		}
	}
	if safeSteamLaunchArgument("malformed\npath") || safeSteamLaunchArgument(`injected"argument`) ||
		!safeSteamLaunchArgument(`C:\Normal Profile\BepInEx`) {
		t.Fatal("invalid launch path validation")
	}
}

func TestProtonDoorstopOverrideHonorsPerGameSetting(t *testing.T) {
	global := strings.Join([]string{`[Software\\Wine\\DllOverrides] 1000`, `"winhttp"="native,builtin"`}, "\n")
	perGame := strings.Join([]string{`[Software\\Wine\\AppDefaults\\Planet Crafter.exe\\DllOverrides] 1000`, `"winhttp"="builtin"`}, "\n")
	if !protonWinHTTPOverride(global) || protonWinHTTPOverride(global+"\n"+perGame) ||
		!doorstopGeneralConfigured("[General]\nenabled=true\ntarget_assembly=BepInEx/core/BepInEx.Preloader.dll\n") {
		t.Fatal("unexpected Doorstop configuration verdict")
	}
}
