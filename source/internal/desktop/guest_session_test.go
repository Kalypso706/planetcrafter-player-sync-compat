package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

func TestGuestCraftSettingsSummary(t *testing.T) {
	v := guestSessionSettings([]sessionFile{{Path: steamInviteStackingPath}, {Path: craftFromContainersConfig}}, "staged")
	if !v.Stacking || !v.StandaloneCraft || v.Count != 2 || v.Status != "staged" {
		t.Fatalf("missing crafting providers: %+v", v)
	}
	if guestSessionSettings([]sessionFile{{Path: sessionHostDir + "CraftFromContainers.dll"}}, "offered").StandaloneCraft {
		t.Fatal("DLL alone claimed settings coverage")
	}
}

// The host fixture uses the same verified bridge as the desktop under test.
func newGuestSessionFixture(t *testing.T, role string) (*App, *os.Root) {
	t.Helper()
	root := temporaryRoot(t)
	a := newPackExchangeTestApp(t, root.Name())
	a.sessionParent = t.Context()
	a.sessionLocalOnly = true
	a.gameOpen = false
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	a.sessionPrepareLaunch = func(configured, _, runtimeRoot, _ string) (sessionLaunch, error) {
		return sessionLaunch{configuredRoot: configured, runtimeRoot: runtimeRoot}, nil
	}
	writeSessionLoaderFixture(t, root)
	if role != "host" {
		fileInF7Fixture(t, root, "plugins/Example.dll", "guest deployment")
		fileInF7Fixture(t, root, "plugins/Extra.dll", string(localArchiveTestDLL()))
		return a, root
	}
	fileInF7Fixture(t, root, "plugins/"+bridgeDLL, string(sessionFixtureBridge(t)))
	fileInF7Fixture(t, root, "plugins/ModConfMenu/ModConfMenu.dll", string(localArchiveTestDLL()))
	authoritative := append(localArchiveTestDLL(), byte(7))
	fileInF7Fixture(t, root, "plugins/Example.dll", string(authoritative))
	target := packProfile{ID: "example", Name: "Fixture", Items: []packItem{
		{ID: "example", Role: "required", SHA256: setupDigest(authoritative)},
	}}
	lib := emptyPackLibrary()
	lib.Profiles = []packProfile{target}
	lib.Activations[root.Name()] = packActivation{Active: &target}
	if _, err := savePackLibrary(a.dir, missingPackRevision, lib); err != nil {
		t.Fatal(err)
	}
	return a, root
}

func TestGuestSessionRejectsRetiredCode(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	if _, err := a.openGuestSession(packExchangeHTTP{}, guestSessionForm{Action: "join", Code: "S-" + newPackInvite()}); err == nil ||
		!strings.Contains(err.Error(), "older Player Sync release") || a.guestSession != nil {
		t.Fatalf("retired code did not require an upgrade: %v", err)
	}
}

func TestGuestSessionPairedReadiness(t *testing.T) {
	host, _ := newGuestSessionFixture(t, "host")
	guest, guestRoot := newGuestSessionFixture(t, "guest")
	var gameOpen atomic.Bool
	guest.checkGame = func(context.Context) (bool, error) { return gameOpen.Load(), nil }
	hub, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(hub.PublicHandler())
	defer server.Close()
	h := packExchangeHTTP{base: server.URL, client: server.Client()}
	request := func(a *App, form *guestSessionForm, csrf string, want int) guestSessionView {
		t.Helper()
		method := http.MethodGet
		r := httptest.NewRequest(method, "http://"+a.address+"/api/guest-session", nil)
		if form != nil {
			values, err := json.Marshal(form)
			if err != nil {
				t.Fatal(err)
			}
			r = httptest.NewRequest(http.MethodPost, r.URL.String(), bytes.NewReader(values))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Origin", "http://"+a.address)
			r.Header.Set("X-CSRF-Token", csrf)
		}
		w := httptest.NewRecorder()
		a.handler(h).ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("temporary session status %d, expected %d", w.Code, want)
		}
		var v guestSessionView
		if want == 200 {
			if err := json.Unmarshal(w.Body.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
		}
		return v
	}
	wait := func(a *App, phase string) guestSessionView {
		t.Helper()
		deadline := time.Now().Add(22 * time.Second)
		for time.Now().Before(deadline) {
			v := request(a, nil, "", 200)
			if v.Phase == phase {
				return v
			}
			if v.Phase == "failed" {
				t.Fatalf("session failed waiting for %s: %s", phase, v.Message)
			}
			time.Sleep(50 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s", phase)
		return guestSessionView{}
	}
	request(host, &guestSessionForm{Action: "create"}, "invalid", 403)
	request(host, &guestSessionForm{Action: "create"}, host.csrf, 200)
	waiting := wait(host, "waiting")
	if waiting.Code == "" || host.snapshot().GuestSession.Code != "" {
		t.Fatal("host invitation exposure does not match the API boundary")
	}
	if waiting.HostSettings == nil || *waiting.HostSettings != (guestSessionSettingsView{Count: 0, Status: "offered"}) {
		t.Fatalf("host did not report its reviewed settings count: %+v", waiting.HostSettings)
	}
	request(guest, &guestSessionForm{Action: "join", Code: waiting.Code}, guest.csrf, 200)
	review := wait(guest, "reviewing")
	if len(review.Required) != 3 || !review.SharingDefault || review.RequiresShare ||
		request(host, nil, "", 200).Phase == "ready" {
		t.Fatal("fresh code review did not offer sharing while waiting for approval")
	}
	if review.HostSettings == nil || *review.HostSettings != *waiting.HostSettings {
		t.Fatalf("guest did not report the same count before approval: %+v", review.HostSettings)
	}
	request(guest, &guestSessionForm{Action: "approve", Generation: "outdated"}, guest.csrf, 409)
	request(guest, &guestSessionForm{Action: "approve", Generation: review.Generation, UIIDs: []string{"extra"}}, guest.csrf, 409)
	request(guest, &guestSessionForm{Action: "approve", Generation: review.Generation}, guest.csrf, 200)
	ready := wait(guest, "ready")
	hostReady := wait(host, "ready")
	if ready.DownloadBytes <= 0 || ready.ReadyUntil <= time.Now().Unix() {
		t.Fatal("ready must follow verified download and signed acknowledgment")
	}
	if ready.HostSettings == nil || *ready.HostSettings != (guestSessionSettingsView{Count: 0, Status: "staged"}) ||
		hostReady.HostSettings == nil || *hostReady.HostSettings != *waiting.HostSettings {
		t.Fatal("the signed readiness step did not distinguish the staged guest from the host offer")
	}
	launches := 0
	guest.startLaunch = func(modpackLaunchCommand, func(error)) error {
		launches++
		return nil
	}
	guest.launchMu.Lock()
	status, message := guest.launchPreparedSession(t.Context(), modpackLaunchForm{Root: guestRoot.Name(), Generation: ready.Generation})
	guest.launchMu.Unlock()
	runtimeRoot, err := guest.selectedRuntimeRoot()
	if err != nil || status != "requested" || launches != 1 || runtimeRoot == guestRoot.Name() || runtimeRoot == "" {
		t.Fatalf("could not dispatch the isolated guest launch: %s %s (%v)", status, message, err)
	}
	if policy, err := readSessionSharingPolicy(t.Context(), runtimeRoot); err != nil || policy.share {
		t.Fatalf("code review opt-out did not survive isolated launch: %+v, %v", policy, err)
	}
	if _, err := guestRoot.Lstat(guestPolicyName); !os.IsNotExist(err) {
		t.Fatal("the temporary review modified the regular profile's policy")
	}
	if payload, err := guestRoot.ReadFile("plugins/Example.dll"); err != nil || string(payload) != "guest deployment" {
		t.Fatal("guest manager deployment changed")
	}
	lib, _, err := loadPackLibrary(guest.dir)
	if err != nil || len(lib.Activations) != 0 || len(lib.Profiles) != 0 {
		t.Fatal("guest personal profile library was changed")
	}
	gameOpen.Store(true)
	guest.mu.Lock()
	observed := time.Now()
	guest.observeGameLaunchLocked(true, nil, observed)
	guest.observeGameLaunchLocked(true, nil, observed.Add(gameLaunchConfirmWindow))
	guest.mu.Unlock()
	guest.reconcileGuestSession(t.Context())
	wait(guest, "running")
	gameOpen.Store(false)
	guest.reconcileGuestSession(t.Context())
	restarted := wait(guest, "ready")
	if restarted.Generation == ready.Generation {
		t.Fatal("restart did not get a new local launch generation")
	}
	guest.launchMu.Lock()
	status, _ = guest.launchPreparedSession(t.Context(), modpackLaunchForm{Root: guestRoot.Name(), Generation: ready.Generation})
	guest.launchMu.Unlock()
	if status != "blocked" || launches != 1 {
		t.Fatal("the previous Play action remained valid after game exit")
	}
	request(guest, &guestSessionForm{Action: "end", Generation: restarted.Generation}, guest.csrf, 200)
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		guest.reconcileGuestSession(t.Context())
		guest.mu.Lock()
		cleaned := guest.guestSession.workerDone && guest.guestSession.stage.Root == ""
		guest.mu.Unlock()
		if cleaned {
			if _, err := os.Stat(runtimeRoot); !os.IsNotExist(err) {
				t.Fatal("ended runtime was not removed")
			}
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("temporary session cleanup did not finish")
}

func writeGuestStageRecoveryFixture(t *testing.T, app *App, stage sessionStage) {
	t.Helper()
	runs, err := app.privateSessionDir(sessionRunsDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer runs.Close()
	run, err := app.sessionRunBasename(stage)
	if err != nil {
		t.Fatal(err)
	}
	if err := writeSessionRecoveryReceipt(runs, run, run, stage.files); err != nil {
		t.Fatal(err)
	}
}

func TestGuestSessionPlayRechecksApprovedStagedFiles(t *testing.T) {
	for _, tc := range []struct {
		name, change string
		launched     bool
		preparation  bool
		want         error
	}{
		{name: "first launch honors local reporting revocation"},
		{name: "confirmed host change", change: "gameplay", want: errSessionGameplayChanged},
		{name: "unapproved private settings edit", change: "rewrite", want: errSessionStagedSettingsChanged},
		{name: "unapproved staged reporting change", change: "diagnostics", want: errSessionDiagnosticSettingsChange},
		{name: "cancel Play before dispatch", change: "cancel", want: context.Canceled},
		{name: "prepared link checks again", change: "gameplay", preparation: true, want: errSessionGameplayChanged},
		{name: "approved second launch with BepInEx rewrite", change: "rewrite", launched: true},
		{name: "second launch still rejects host change", change: "gameplay", launched: true, want: errSessionGameplayChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, stageDir, stage := stagedConfigFixture(t)
			stage.launched = tc.launched
			stage.diagnosticDigests = map[string]string{localReportingConfig: syncDigest([]byte(sessionDiagnosticsOptInFixture))}
			fileInF7Fixture(t, stageDir, localReportingConfig, sessionDiagnosticsOptInFixture)
			if err := app.applyGuestSharing(stage, false); err != nil {
				t.Fatal(err)
			}
			writeGuestStageRecoveryFixture(t, app, stage)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			s := &guestSession{
				ctx: t.Context(), cancel: func() {}, root: app.config.Root,
				manager: selectedManager(app.config, app.config.Root), stage: stage,
				view:   guestSessionView{Role: "guest", Phase: "ready", Generation: "approved", ReadyUntil: time.Now().Add(time.Minute).Unix()},
				launch: sessionLaunch{configuredRoot: app.config.Root, runtimeRoot: stage.Root},
			}
			app.guestSession = s
			app.checkGame = func(context.Context) (bool, error) {
				if tc.change == "cancel" {
					cancel()
				}
				return false, nil
			}
			stageConfig := stage.files[0].Path
			switch tc.change {
			case "gameplay":
				fileInF7Fixture(t, stageDir, stageConfig, strings.Replace(sessionConfigFixture, "MaxStackSize = 100", "MaxStackSize = 50", 1))
			case "rewrite":
				fileInF7Fixture(t, stageDir, stageConfig, sessionConfigFixture+"# BepInEx saved guest settings\n")
			case "diagnostics":
				fileInF7Fixture(t, stageDir, localReportingConfig, sessionDiagnosticsOptInFixture+"# Guest edit\n")
			}
			beforeReporting, err := stageDir.ReadFile(localReportingConfig)
			if err != nil {
				t.Fatal(err)
			}
			launches := 0
			app.startLaunch = func(modpackLaunchCommand, func(error)) error {
				launches++
				return nil
			}
			var status, detail string
			if tc.preparation {
				s.preparation, s.view.Phase = &guestPreparationRuntime{}, "preparing"
				if err := app.dispatchPreparationGuest(ctx, s, s.launch); err != nil {
					status, detail = "blocked", err.Error()
				}
			} else {
				app.launchMu.Lock()
				status, detail = app.launchPreparedSession(ctx, modpackLaunchForm{Root: s.root, Generation: s.view.Generation})
				app.launchMu.Unlock()
			}
			if tc.want != nil {
				if status != "blocked" || launches != 0 || app.runtimeRoot != "" || s.stage.launched != tc.launched {
					t.Fatalf("verification failure changed the launch state: %s / %s", status, detail)
				}
				if tc.change != "cancel" && detail != tc.want.Error() {
					t.Fatalf("incorrect launch failure: %s", detail)
				}
				afterReporting, err := stageDir.ReadFile(localReportingConfig)
				if err != nil || !bytes.Equal(beforeReporting, afterReporting) {
					t.Fatal("the incompatible launch reached the reporting rewrite")
				}
				return
			}
			if status != "requested" || launches != 1 || app.runtimeRoot != stage.Root || !s.stage.launched ||
				app.counters["Temporary session launch files verified"] != 1 {
				t.Fatalf("verified launch did not dispatch once: %s / %s", status, detail)
			}
			reporting, err := readLocalReporting(t.Context(), stage.Root)
			if err != nil || reporting.AutoReportErrors || reporting.ShareModDiagnostics ||
				app.counters["Temporary session reporting opt-out applied"] != 1 {
				t.Fatal("the launch did not honor the current original profile's reporting choices")
			}
		})
	}
}
