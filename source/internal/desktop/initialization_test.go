package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInitializationSelectsManagerWithoutExistingProfile(t *testing.T) {
	installed := []installedManager{{ID: "r2modman"}, {ID: "r2modman"}}
	manager, err := chooseInitializationManager("unknown", false, installed)
	if err != nil || manager != "r2modman" {
		t.Fatalf("installed manager not detected: %q %v", manager, err)
	}
	multiple := append(installed, installedManager{ID: "vortex"})
	if _, err := chooseInitializationManager("unknown", false, multiple); err == nil {
		t.Fatal("ambiguous manager silently selected")
	}
	if manager, err := chooseInitializationManager("unknown", true, multiple); err != nil || manager != "vortex" {
		t.Fatalf("Vortex deployment ownership ignored: %q %v", manager, err)
	}
	if _, err := chooseInitializationManager("r2modman", true, multiple); err == nil {
		t.Fatal("ownership conflict accepted")
	}
	if manager, err := chooseInitializationManager("unknown", false, nil); err != nil || manager != "" {
		t.Fatalf("clean Steam without a manager did not select vanilla: %q %v", manager, err)
	}
}

func TestInitializationExplicitManagerChoice(t *testing.T) {
	installed := []installedManager{{ID: "r2modman"}, {ID: "vortex"}, {ID: "thunderstore"}}
	for _, test := range []struct {
		name, saved, requested, want string
		vortexOwned                  bool
	}{
		{name: "first run", saved: "unknown", requested: "thunderstore", want: "thunderstore"},
		{name: "switch managers", saved: "r2modman", requested: "vortex", want: "vortex"},
		{name: "switch from manual", saved: "manual", requested: "r2modman", want: "r2modman"},
		{name: "undetected manager", saved: "r2modman", requested: "manual"},
		{name: "retain Vortex ownership", saved: "modconfmenu", requested: "thunderstore", vortexOwned: true},
		{name: "honor active setup", saved: "r2modman", want: "r2modman"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveInitializationManager(test.saved, test.requested, test.vortexOwned, installed)
			if got != test.want || (err != nil) != (test.want == "") {
				t.Fatalf("manager = %q, err = %v, want %q", got, err, test.want)
			}
		})
	}
	if _, err := resolveInitializationManager("r2modman", "thunderstore", false, installed[:2]); err == nil {
		t.Fatal("accepted a manager that was not installed")
	}
}

func TestInitializationDefersOwnedSteamRouteSwitchToJoin(t *testing.T) {
	var recovery *initializationRecovery
	switchRoute := steamRouteView{State: "switch", CanSwitch: true}
	if err := initialGuestSteamRouteRecovery(switchRoute); !errors.As(err, &recovery) ||
		recovery.action != recoverySwitchSteamRoute || !strings.Contains(err.Error(), "before joining") {
		t.Fatalf("expected an explicit Join action, got %v", err)
	}
	for _, view := range []steamRouteView{{State: "enabled"}, {State: "ready"}, {State: "installable", CanEnable: true}} {
		if err := initialGuestSteamRouteRecovery(view); err != nil {
			t.Fatalf("unrelated Steam route state %q prompted for switching: %v", view.State, err)
		}
	}
}

func TestInitializationRejectsAnotherManagersRoot(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	selected := t.TempDir()
	other := t.TempDir()
	app.config.Root = selected
	app.config.Managers[selected] = "r2modman"
	app.config.Managers[other] = "vortex"
	job := &initializationJob{
		ctx: t.Context(), running: true, savedRoot: selected, savedManager: "r2modman",
		form: initializationForm{Action: "host", Manager: "thunderstore"},
	}
	app.initialization = job
	if _, err := app.activateInitialManagerProfile(job, other, "thunderstore"); err == nil ||
		!strings.Contains(err.Error(), "Another manager") {
		t.Fatalf("expected a manager ownership conflict, got %v", err)
	}
	if app.config.Root != selected || app.config.Managers[other] != "vortex" {
		t.Fatal("ownership conflict changed the saved installation")
	}
}

func TestInitializationStatusAndCancellation(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	app.sessionParent = ctx
	awaiting := make(chan struct{})
	exited := make(chan struct{})
	app.checkGame = func(ctx context.Context) (bool, error) {
		close(awaiting)
		<-ctx.Done()
		close(exited)
		return false, ctx.Err()
	}
	post := func(path, jsonBody string, authorized bool) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "http://"+app.address+path, strings.NewReader(jsonBody))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", "http://"+app.address)
		if authorized {
			request.Header.Set("X-CSRF-Token", app.csrf)
		}
		response := httptest.NewRecorder()
		app.Handler().ServeHTTP(response, request)
		return response
	}
	if got := post("/api/initialization", `{"action":"host"}`, false).Code; got != http.StatusForbidden {
		t.Fatalf("missing CSRF token returned %d", got)
	}
	for _, invalid := range []string{
		`{"action":"host","vanilla":true,"manager":"vortex"}`, `{"action":"guest","manager":"manual"}`,
		`{"action":"host","source":"other"}`, `{"action":"guest","source":"other"}`,
		`{"action":"host","source":"manager","vanilla":true}`, `{"action":"cancel","source":"manager"}`,
	} {
		if got := post("/api/initialization", invalid, true).Code; got != http.StatusConflict {
			t.Fatalf("invalid manager request returned %d", got)
		}
	}
	response := post("/api/initialization", `{"action":"host"}`, true)
	var view initializationView
	if err := json.Unmarshal(response.Body.Bytes(), &view); response.Code != http.StatusOK || err != nil ||
		view.Phase != "checking" || !view.CanCancel || view.Generation == "" {
		t.Fatalf("unexpected setup response: %d %s", response.Code, response.Body)
	}
	select {
	case <-awaiting:
	case <-time.After(time.Second):
		t.Fatal("setup worker did not run")
	}
	if response := post("/api/initialization", `{"action":"host"}`, true); !strings.Contains(response.Body.String(), view.Generation) {
		t.Fatal("repeat Host did not attach to the current request")
	}
	if response := post("/api/initialization", `{"action":"guest"}`, true); response.Code != http.StatusConflict {
		t.Fatal("accepted a competing Guest setup")
	}
	if response := post("/api/initialization", `{"action":"host","manager":"vortex"}`, true); response.Code != http.StatusConflict {
		t.Fatal("manager selection changed during active setup")
	}
	if response := post("/api/launch", `{}`, true); response.Code != http.StatusConflict {
		t.Fatal("accepted a competing legacy launch")
	}
	if response := post("/api/initialization", `{"action":"cancel","generation":"prior"}`, true); response.Code != http.StatusConflict {
		t.Fatal("accepted stale cancellation")
	}
	response = post("/api/initialization", `{"action":"cancel","generation":"`+view.Generation+`"}`, true)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"phase":"cancelled"`) {
		t.Fatalf("current request did not cancel: %d %s", response.Code, response.Body)
	}
	select {
	case <-exited:
	case <-time.After(time.Second):
		t.Fatal("cancelled worker did not exit process check")
	}
	app.mu.Lock()
	defer app.mu.Unlock()
	if app.counters["Multiplayer setup checking"] != 1 || app.counters["Multiplayer setup cancelled"] != 1 {
		t.Fatal("setup transitions were not recorded exactly once")
	}
}

func TestInitializationDoesNotProvisionWithoutSelection(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	app.reconcileProvision(context.Background(), dependencySources{}, nil)
	if got := app.provisionSnapshot().Phase; got != "idle" {
		t.Fatalf("an unselected clean installation entered dependency setup: %s", got)
	}
}

func TestInitializationClearsCompletedSetupAfterConfirmedExit(t *testing.T) {
	for _, tt := range []struct {
		phase      string
		jobRunning bool
		processUp  bool
		processErr error
		wantIdle   bool
	}{
		{phase: "guest-ready", wantIdle: true},
		{phase: "host-ready", wantIdle: true},
		{phase: "preparing", jobRunning: true},
		{phase: "host-ready", jobRunning: true},
		{phase: "blocked"},
		{phase: "cancelled"},
		{phase: "failed"},
		{phase: "guest-ready", processUp: true},
		{phase: "host-ready", processErr: errors.New("process check unavailable")},
	} {
		t.Run(tt.phase, func(t *testing.T) {
			app := newPackExchangeTestApp(t, "")
			app.gameOpen, app.gameState = true, "running"
			app.initialization = &initializationJob{
				running: tt.jobRunning, view: initializationView{Phase: tt.phase, Generation: "before"},
			}
			app.checkGame = func(context.Context) (bool, error) { return tt.processUp, tt.processErr }
			for range 2 {
				app.scanSessionState(t.Context())
			}
			rec := httptest.NewRecorder()
			app.getInitialization(rec, httptest.NewRequest(http.MethodGet, "/api/initialization", nil))
			var view initializationView
			if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
			exits := app.counters["Multiplayer setup game exits"]
			if tt.wantIdle {
				if view.Phase != "idle" || view.Generation != "" || exits != 1 {
					t.Fatalf("completed setup retained after game exit: %+v, recorded exits: %d", view, exits)
				}
			} else if view.Phase != tt.phase || view.Generation != "before" || exits != 0 {
				t.Fatalf("unrelated or unresolved state was cleared: %+v, recorded exits: %d", view, exits)
			}
		})
	}
}

func TestInitializationClosedObservationCannotRetireNewReadiness(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	job := &initializationJob{running: true, view: initializationView{Phase: "launching"}}
	app.initialization = job
	app.checkGame = func(context.Context) (bool, error) {
		// A concurrent startup worker can finish while a process check is
		// returning a sample from before that completion.
		app.mu.Lock()
		job.running = false
		job.view.Phase = "host-ready"
		app.mu.Unlock()
		return false, nil
	}
	app.scanSessionState(t.Context())
	if app.initialization != job || app.counters["Multiplayer setup game exits"] != 0 {
		t.Fatal("a prior closed observation retired newer readiness")
	}
	app.scanSessionState(t.Context())
	if app.initialization != nil || app.counters["Multiplayer setup game exits"] != 1 {
		t.Fatal("a confirmed exit after completion did not retire readiness")
	}
}

func TestInitializationColdGuestWaitsForHostPayload(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		t.Fatal("guest setup launched the game without the host’s payload")
		return errors.New("unexpected launch")
	}
	root := t.TempDir()
	app.config.Root, app.config.Managers[root] = root, "r2modman"
	job := &initializationJob{
		ctx: t.Context(), running: true, savedRoot: root, savedManager: "r2modman",
		view: initializationView{Role: "guest", Mode: "managed", Phase: "preparing"},
	}
	app.initialization = job
	if err := app.holdInitialGuestForPayload(job); err != nil {
		t.Fatal(err)
	}
	job.running = false
	app.scanSessionState(t.Context())
	if app.initialization != job || job.view.Phase != "guest-ready" || job.view.Root != root ||
		job.view.Message != guestPayloadRequired || app.counters["Guest setups waiting for host payload"] != 1 {
		t.Fatalf("guest setup did not retain its invitation prompt: %+v", job.view)
	}
}

func TestInitializationCapturesAttestedVortexPackOnly(t *testing.T) {
	bridge := sessionFixtureBridge(t)
	_, root, _ := setupVortexLinkTest(t, "symlink_activator", map[string]string{
		"BepInEx/plugins/PlayerSyncPlugin.dll": string(bridge),
		"BepInEx/plugins/Gameplay.dll":         "manager-owned gameplay bytes",
	})
	for _, unmanaged := range []bool{false, true} {
		if unmanaged {
			writeSteamFixture(t, filepath.Join(root, "plugins", "Unmanaged.dll"), "unowned bytes")
		}
		app := newPackExchangeTestApp(t, "")
		app.checkGame = func(context.Context) (bool, error) { return false, nil }
		job := &initializationJob{ctx: t.Context(), running: true, savedManager: "unknown"}
		app.initialization = job
		if err := app.ensureProvisionProfile(root); err == nil {
			t.Fatal("direct provisioning accepted a gameplay pack")
		}
		library, revision, err := loadPackLibrary(app.dir)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = app.captureInitialManagerProfile(job, root, "vortex", &library, revision)
		if unmanaged {
			if err == nil || !strings.Contains(err.Error(), "outside the verified Vortex deployment") ||
				library.Activations[root].Active != nil {
				t.Fatalf("startup accepted an unowned extra plugin: %v", err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		profile := library.Activations[root].Active
		if profile == nil || len(profile.Items) != 3 {
			t.Fatalf("expected all three manager-owned plugins, got %+v", profile)
		}
		for _, item := range profile.Items {
			if item.Role != "required" || item.SHA256 == "" {
				t.Fatalf("startup profile has an unverified pin: %+v", item)
			}
		}
	}
}

func TestInitializationAttestsR2ManagerCacheBeforeCapturing(t *testing.T) {
	fixture := setupHostR2Fixture(t)
	unmanaged := filepath.Join(fixture.profile, "plugins", "Local-Unrelated", "Unrelated.dll")
	if err := os.Remove(unmanaged); err != nil {
		t.Fatal(err)
	}
	hostR2TestWrite(t, fixture.dll, fixture.data)
	deployment, err := readInitializedDeployment(t.Context(), fixture.profile, "r2modman")
	if err != nil {
		t.Fatal(err)
	}
	for _, extra := range []bool{false, true} {
		if extra {
			hostR2TestWrite(t, unmanaged, fixture.data)
		}
		inventory, err := scanModpackWithLinks(fixture.profile, nil, false)
		if err != nil {
			t.Fatal(err)
		}
		pins, _, err := nextInitializedPins(nil, inventory)
		if err != nil {
			t.Fatal(err)
		}
		err = attestInitializedManagerFiles(t.Context(), fixture.profile, "r2modman", initializedManagerProfile{}, deployment, nil, pins, inventory)
		if !extra && err != nil || extra && (err == nil || !strings.Contains(err.Error(), "unrelated")) {
			t.Fatalf("unexpected attestation for extra=%v: %v", extra, err)
		}
	}
}

func TestInitializationPinsRetainUnchangedRoles(t *testing.T) {
	keep := strings.Repeat("1", 64)
	add := strings.Repeat("2", 64)
	old := []packItem{{ID: "existing", SHA256: keep, Role: "optional"}}
	live := modpackInventory{files: map[string]modpackLocal{
		"existing": {digest: keep},
		"added":    {digest: add},
	}}
	next, changed, err := nextInitializedPins(old, live)
	if err != nil || !changed || len(next) != 2 || next[0].Role != "required" || next[1] != old[0] {
		t.Fatalf("unexpected new profile pins: %v %v %v", next, changed, err)
	}
	if unchanged, changed, err := nextInitializedPins(next, live); err != nil || changed || len(unchanged) != 2 {
		t.Fatalf("equivalent deployment did not preserve pins: %v %v %v", unchanged, changed, err)
	}
	before := initializedProfileDigest(&packProfile{ID: "startup", Items: old})
	after := initializedProfileDigest(&packProfile{ID: "startup", Items: next})
	if before == after {
		t.Fatal("profile ownership record failed to detect changed pins")
	}
}

func TestInitializationVortexHardlinkRequiresSameStagingFile(t *testing.T) {
	stage := t.TempDir()
	file := filepath.Join(stage, "Plugin.dll")
	writeSteamFixture(t, file, "tested contents")
	staging, err := os.OpenRoot(stage)
	if err != nil {
		t.Fatal(err)
	}
	defer staging.Close()
	entry := "plugins/Plugin.dll"
	inventory := &vortexLinkInventory{staging: staging, files: map[string]string{
		steamPathKey(filepath.FromSlash(entry)): "Plugin.dll",
	}}
	ordinary := filepath.Join(t.TempDir(), "ordinary.dll")
	writeSteamFixture(t, ordinary, "tested contents")
	info, err := os.Lstat(ordinary)
	if err != nil || initializedVortexHardlink(inventory, entry, info) {
		t.Fatalf("same bytes without matching file identity accepted: %v", err)
	}
	deployed := filepath.Join(stage, "linked.dll")
	if err := os.Link(file, deployed); err != nil {
		t.Fatal(err)
	}
	info, err = os.Lstat(deployed)
	if err != nil || !initializedVortexHardlink(inventory, entry, info) {
		t.Fatalf("manifest-attested staging hardlink rejected: %v", err)
	}
}

func TestInitializationDefersUnconfiguredSteamInvitation(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	observeGuestPlayGame(t, app)
	if app.config.Root != "" {
		t.Fatal("initialization fixture unexpectedly has a manager root")
	}
	if err := app.initializationCompetingLocked(); err == nil || err.Error() != steamLaunchInProgress {
		t.Fatalf("accepted launch during a pending native invitation: %v", err)
	}
	app.steamLaunchHint.activeUntil = time.Now().Add(-time.Second)
	if err := app.initializationCompetingLocked(); err != nil {
		t.Fatalf("expired invitation still blocks launch: %v", err)
	}
}

func TestInitializationRecognizesRecentInvitationBeforeWatcherReadsLog(t *testing.T) {
	client := t.TempDir()
	log := filepath.Join(client, filepath.FromSlash(steamLaunchLogPath))
	now := time.Now().Truncate(time.Second)
	action := "ExecuteSteamURL: steam://rungame/1284190/" + steamTestHost + "/" + steamTestConnect
	writeSteamFixture(t, log, steamTestLaunchLine(now.Add(-time.Minute), action)+"\n")
	if recentInitializationInvite(client, now) {
		t.Fatal("old invitation was treated as pending")
	}
	body := strings.Repeat("discarded data\n", steamLaunchLogWindow/8)
	writeSteamFixture(t, log, body+steamTestLaunchLine(now, action)+"\n")
	if !recentInitializationInvite(client, now) {
		t.Fatal("recent invitation was missed in the bounded Steam log tail")
	}
}
