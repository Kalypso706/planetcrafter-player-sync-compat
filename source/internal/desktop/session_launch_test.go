package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
	"time"
)

func TestTemporarySessionSteamArguments(t *testing.T) {
	staged := temporaryRoot(t)
	fileInF7Fixture(t, staged, "core/BepInEx.Preloader.dll", string(steamManagedPEFixture()))
	fileInF7Fixture(t, staged, "core/BepInEx.dll", string(steamManagedPEFixture()))
	assembly := filepath.Join(staged.Name(), "core", "BepInEx.Preloader.dll")
	personal := modpackLaunchCommand{"fixture-steam", []string{"--r2profile", "Personal"}}
	for _, tc := range []struct{ platform, argument string }{
		{"windows", assembly},
		{"linux", "Z:" + filepath.ToSlash(assembly)},
	} {
		t.Run(tc.platform, func(t *testing.T) {
			cmd, err := redirectSessionLaunch(personal, staged.Name(), tc.platform)
			want := []string{"-applaunch", planetCrafterAppID, "--doorstop-enabled", "true", "--doorstop-target-assembly", tc.argument}
			if err != nil || cmd.executable != personal.executable || !slices.Equal(cmd.args, want) {
				t.Fatalf("temporary launch command = %+v, error = %v", cmd, err)
			}
		})
	}
	if _, err := redirectSessionLaunch(personal, t.TempDir(), "linux"); err == nil {
		t.Fatal("temporary launch accepted a missing preloader")
	}
	fileInF7Fixture(t, staged, "core/BepInEx.dll", string(steamNativePEFixture(true)))
	if _, err := redirectSessionLaunch(personal, staged.Name(), "linux"); err == nil {
		t.Fatal("temporary launch accepted native BepInEx.dll")
	}
}

func TestTemporarySessionLaunchPreflightUsesEachDeployment(t *testing.T) {
	bridgeSHA := sessionFixtureBridgeSHA(t)
	deployed := temporaryRoot(t)
	staged := temporaryRoot(t)
	a := newPackExchangeTestApp(t, deployed.Name())
	fileInF7Fixture(t, staged, "core/BepInEx.Preloader.dll", string(steamManagedPEFixture()))
	fileInF7Fixture(t, staged, "core/BepInEx.dll", string(steamManagedPEFixture()))
	original := modpackLaunchCommand{"fixture-steam", []string{"original", "--r2profile", "Personal"}}
	a.launchCommand = func(root, manager string) (modpackLaunchCommand, error) {
		if root != a.config.Root || manager != "r2modman" {
			t.Fatalf("Steam verification unexpectedly used %q %q", root, manager)
		}
		return original, nil
	}
	var scanned []string
	a.launchInspect = func(root, manager, owner string) setupInspection {
		scanned = append(scanned, root, manager, owner)
		return setupInspection{BepInEx: true, ModConfMenu: true, f7View: f7View{F7FlagsVerified: true},
			InstalledSHA256: bridgeSHA}
	}
	host, err := a.prepareSessionLaunch(a.config.Root, "r2modman", a.config.Root, "original-owner")
	if err != nil || !slices.Equal(host.command.args, original.args) {
		t.Fatalf("host preflight routing: %+v, error %v", host, err)
	}
	guest, err := a.prepareSessionLaunch(a.config.Root, "r2modman", staged.Name(), "original-owner")
	expected := makeModpackLaunchCommand(original.executable, "", filepath.Join(staged.Name(), "core", "BepInEx.Preloader.dll"), runtime.GOOS)
	if err != nil || !slices.Equal(guest.command.args, expected.args) {
		t.Fatalf("guest preflight routing: %+v, error %v", guest, err)
	}
	if !slices.Equal(scanned, []string{a.config.Root, "r2modman", "original-owner", staged.Name(), "manual", ""}) {
		t.Fatalf("wrong dependency check scope: %q", scanned)
	}
}

func TestTemporarySessionPlayFromReceipt(t *testing.T) {
	a, staged, stage := stagedConfigFixture(t)
	if err := a.applyGuestSharing(stage, false); err != nil {
		t.Fatal(err)
	}
	writeGuestStageRecoveryFixture(t, a, stage)
	configuredRoot := a.config.Root
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	a.launchInspect = func(string, string, string) setupInspection {
		t.Fatal("ready receipt Play repeated the dependency scan")
		return setupInspection{}
	}
	a.launchCommand = func(string, string) (modpackLaunchCommand, error) {
		t.Fatal("ready receipt Play repeated Steam preflight")
		return modpackLaunchCommand{}, nil
	}
	command := modpackLaunchCommand{"fixture-steam", []string{"fixture-argument"}}
	const generation = "0123456789fedcba0123456789fedcba"
	a.guestSession = &guestSession{
		ctx: t.Context(), cancel: func() {}, root: a.config.Root,
		manager: selectedManager(a.config, a.config.Root),
		view:    guestSessionView{Role: "guest", Phase: "ready", ReadyUntil: time.Now().Add(time.Hour).Unix(), Generation: generation},
		launch:  sessionLaunch{configuredRoot: a.config.Root, runtimeRoot: staged.Name(), command: command},
		stage:   stage,
	}
	dispatched := 0
	a.startLaunch = func(got modpackLaunchCommand, _ func(error)) error {
		dispatched++
		if got.executable != command.executable || !slices.Equal(got.args, command.args) {
			t.Fatalf("dispatch used the wrong command: %+v", got)
		}
		root, _, _ := a.friendScope()
		if root != staged.Name() {
			t.Fatalf("runtime root = %q, want the staged tree", root)
		}
		return nil
	}
	post := func(id, root string, dryRun bool) modpackLaunchView {
		t.Helper()
		body, _ := json.Marshal(modpackLaunchForm{Root: root, Guest: true, Play: true, DryRun: dryRun, Generation: id})
		req := httptest.NewRequest(http.MethodPost, "http://"+a.address+"/api/launch", bytes.NewReader(body))
		req.Header.Set("Origin", "http://"+a.address)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-CSRF-Token", a.csrf)
		rec := httptest.NewRecorder()
		a.Handler().ServeHTTP(rec, req)
		var result modpackLaunchView
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &result) != nil {
			t.Fatalf("launch returned HTTP %d: %s", rec.Code, rec.Body)
		}
		return result
	}
	if result := post("", a.config.Root, false); result.Status != "blocked" || dispatched != 0 {
		t.Fatalf("personal Play was available during the temporary session: %+v", result)
	}
	if result := post("stale", a.config.Root, false); result.Status != "blocked" || dispatched != 0 {
		t.Fatalf("stale receipt Play dispatched: %+v", result)
	}
	if result := post(generation, staged.Name(), false); result.Status != "blocked" || dispatched != 0 {
		t.Fatalf("unexpected root Play dispatched: %+v", result)
	}
	if result := post(generation, a.config.Root, true); result.Status != "ready" || dispatched != 0 {
		t.Fatalf("dry run consumed receipt or launched: %+v", result)
	}
	a.guestSession.steam = &steamInviteState{deadline: time.Now().Add(time.Minute)}
	if result := post(generation, a.config.Root, false); result.Status != "blocked" || dispatched != 0 ||
		a.guestSession.view.Phase != "ready" || a.guestSession.stage.launched {
		t.Fatalf("a live Steam invitation authorized a second launch: %+v", result)
	}
	a.guestSession.steam = nil
	oldRuntime := t.TempDir()
	oldBinding := bindingView{Session: steamTestID("b"), Status: "ready"}
	a.runtimeRoot, a.bindings = oldRuntime, oldBinding
	a.guestSession.retainedStage = sessionStage{Root: oldRuntime, launched: true}
	processChecks := 0
	a.checkGame = func(context.Context) (bool, error) {
		processChecks++
		return processChecks == 2, nil
	}
	if result := post(generation, a.config.Root, false); result.Status != "running" || dispatched != 0 ||
		a.runtimeRoot != oldRuntime || a.bindings.Session != oldBinding.Session ||
		a.guestSession.retainedStage.Root != oldRuntime || a.guestSession.stage.launched {
		t.Fatalf("a competing startup displaced the old runtime or consumed the launch: %+v", result)
	}
	a.runtimeRoot, a.bindings, a.guestSession.retainedStage = "", bindingView{}, sessionStage{}
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	if result := post(generation, a.config.Root, false); result.Status != "requested" || dispatched != 1 {
		t.Fatalf("ready receipt Play failed: %+v", result)
	}
	if result := post(generation, a.config.Root, false); result.Status != "running" || dispatched != 1 {
		t.Fatalf("duplicate receipt Play dispatched: %+v", result)
	}
	if a.config.Root != configuredRoot {
		t.Fatal("temporary Play changed the configured installation")
	}
	if a.play.attempt != nil {
		t.Fatal("temporary Play launched a second desktop pairing")
	}
}
