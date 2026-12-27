package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestAutomaticRecoveryRequiresOriginalManagerSelection(t *testing.T) {
	original := strings.Repeat("a", 64)
	newToken := strings.Repeat("b", 64)
	observed := managerSelection{Selection: original, Status: managerSelectionReady}
	if err := checkManagerInitializationIntent(original, observed); err != nil {
		t.Fatal("matching ready selection rejected:", err)
	}
	for _, selected := range []managerSelection{
		{Selection: newToken, Status: managerSelectionReady},
		{Selection: original, Status: managerSelectionDeploying},
		{},
	} {
		var recovery *initializationRecovery
		err := checkManagerInitializationIntent(original, selected)
		if !errors.Is(err, errManagerInitializationSelectionChanged) ||
			!errors.As(err, &recovery) || recovery.action != recoveryReviewDeployment {
			t.Fatalf("accepted a different or unready selection %+v: %v", selected, err)
		}
	}
}

func TestVortexConfirmationIntentNeverAuthorizesUnconfirmedLaunch(t *testing.T) {
	now := time.Now()
	process := vortexBootstrapProcess{pid: 41, started: now.Add(-time.Second)}
	profile := vortexGameProfiles{
		Path: t.TempDir(), StagingPath: t.TempDir(), GameID: "planetcrafter", Instance: "one",
		ActiveID: "chosen", HostScope: strings.Repeat("a", 32),
		Profiles: []vortexProfile{{ID: "chosen", Name: "Test"}, {ID: "other", Name: "Test"}},
	}
	root := filepath.Join(profile.Path, "BepInEx")
	view := vortexProfilesView{Fresh: true, UpdatedMS: now.UnixMilli()}
	pending, err := vortexManagerSelection(root, profile, view)
	if err != nil || pending.Status != managerSelectionDeploying || pending.Selection != "" ||
		!modpackSHA256Pattern.MatchString(pending.DeployIntent) {
		t.Fatalf("idle unconfirmed profile should only permit deployment: %+v %v", pending, err)
	}
	if !vortexConfirmationMatches(root, pending.DeployIntent, profile, view, process, now) {
		t.Fatal("matching current profile could not be verified for confirmation")
	}

	settled := profile
	settled.DeployedID = settled.ActiveID
	ready, err := vortexManagerSelection(root, settled, view)
	if err != nil || ready.Status != managerSelectionReady || ready.Selection == pending.DeployIntent ||
		ready.DeployIntent != "" || !vortexConfirmationMatches(root, pending.DeployIntent, settled, view, process, now) {
		t.Fatalf("naturally confirmed deployment should use a distinct launch selection: %+v %v", ready, err)
	}
	for _, tc := range []struct {
		name   string
		change func(*vortexGameProfiles, *vortexProfilesView, *vortexBootstrapProcess)
	}{
		{"busy", func(p *vortexGameProfiles, _ *vortexProfilesView, _ *vortexBootstrapProcess) { p.HostBusy = true }},
		{"same name different profile", func(p *vortexGameProfiles, _ *vortexProfilesView, _ *vortexBootstrapProcess) { p.ActiveID = "other" }},
		{"different reported deployment", func(p *vortexGameProfiles, _ *vortexProfilesView, _ *vortexBootstrapProcess) { p.DeployedID = "other" }},
		{"changed enabled mods", func(p *vortexGameProfiles, _ *vortexProfilesView, _ *vortexBootstrapProcess) {
			p.HostScope = strings.Repeat("b", 32)
		}},
		{"changed staging", func(p *vortexGameProfiles, _ *vortexProfilesView, _ *vortexBootstrapProcess) { p.StagingPath = root }},
		{"changed instance", func(p *vortexGameProfiles, _ *vortexProfilesView, _ *vortexBootstrapProcess) { p.Instance = "two" }},
		{"stale", func(_ *vortexGameProfiles, v *vortexProfilesView, _ *vortexBootstrapProcess) { v.Fresh = false }},
		{"process restarted", func(_ *vortexGameProfiles, _ *vortexProfilesView, p *vortexBootstrapProcess) {
			p.started = now.Add(time.Second)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, v, proc := profile, view, process
			tc.change(&p, &v, &proc)
			if vortexConfirmationMatches(root, pending.DeployIntent, p, v, proc, now) {
				t.Fatal("changed deployment was allowed")
			}
			if p.HostBusy {
				busy, _ := vortexManagerSelection(root, p, v)
				if busy.DeployIntent != "" || busy.Selection != "" {
					t.Fatalf("busy Vortex exposed a launch or deployment token: %+v", busy)
				}
			}
		})
	}
}

func TestVortexConfirmationFormRejectsConflictingLaunchIntent(t *testing.T) {
	a := newPackExchangeTestApp(t, "")
	root := filepath.Join(t.TempDir(), "BepInEx")
	a.config.Root, a.config.Managers[root] = root, "vortex"
	a.sessionParent = t.Context()
	valid := initializationForm{Action: "host", Source: "manager", Manager: "vortex", DeployIntent: strings.Repeat("a", 64)}
	for _, change := range []func(*initializationForm){
		func(f *initializationForm) { f.Source = "" },
		func(f *initializationForm) { f.Manager = "r2modman" },
		func(f *initializationForm) { f.Selection = strings.Repeat("a", 64) },
		func(f *initializationForm) { f.Vanilla = true },
		func(f *initializationForm) { f.DeployIntent = "invalid" },
		func(f *initializationForm) { f.Action = "cancel" },
	} {
		bad := valid
		change(&bad)
		if _, err := a.changeInitialization(bad); err == nil || a.initialization != nil {
			t.Fatalf("conflicting confirmation started a request: %+v %v", bad, err)
		}
	}
	job := &initializationJob{form: valid, savedRoot: root, savedManager: "vortex"}
	job.form.Action = "guest"
	game := steamGame{dir: filepath.Dir(root)}
	var recovery *initializationRecovery
	err := a.prepareInitialManagerSession(job, game, "vortex", true)
	if !errors.As(err, &recovery) || recovery.action != recoveryReviewDeployment {
		t.Fatalf("a running guest could confirm Vortex deployment: %v", err)
	}
}

func TestAutomaticRecoveryOwnsOneCancellableManagedRequest(t *testing.T) {
	a := newPackExchangeTestApp(t, "")
	root := filepath.Join(t.TempDir(), "BepInEx")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	a.sessionParent = t.Context()
	a.config.Root, a.config.Managers[root] = root, "vortex"
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	job := &initializationJob{
		ctx: ctx, cancel: cancel, running: true,
		form:      initializationForm{Action: "guest", Source: "manager", Manager: "vortex"},
		view:      initializationView{Role: "guest", Generation: "test-generation"},
		savedRoot: root, savedManager: "vortex",
	}
	a.initialization = job
	if err := a.setAutomaticRepairPhase(job, "Waiting for Vortex."); err != nil {
		t.Fatal(err)
	}
	if !job.view.CanCancel || job.view.Phase != "repairing" {
		t.Fatalf("repair must keep cancel available: %+v", job.view)
	}
	repeat, err := a.changeInitialization(job.form)
	if err != nil || repeat.Generation != job.view.Generation {
		t.Fatalf("duplicate Host or Join attempt did not retain its generation: %+v %v", repeat, err)
	}
	if _, err := a.changeInitialization(initializationForm{Action: "host", Source: "manager"}); err == nil {
		t.Fatal("another role was allowed to start during recovery")
	}
	if err := a.checkAutomaticRepairJob(job, ctx); err != nil {
		t.Fatal("automatic worker blocked by its own active initialization:", err)
	}
	a.gameOpen = true
	a.checkGame = func(context.Context) (bool, error) { return true, nil }
	if err := a.checkAutomaticRepairJob(job, ctx); err == nil {
		t.Fatal("automatic repair was allowed after the game opened")
	}
	a.gameOpen = false
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	a.config.Root = filepath.Dir(root)
	if err := a.checkAutomaticRepairJob(job, ctx); err == nil {
		t.Fatal("automatic repair was allowed after the installation changed")
	}
	a.config.Root = root
	view, err := a.changeInitialization(initializationForm{Action: "cancel", Generation: job.view.Generation})
	if err != nil || view.Phase != "cancelled" {
		t.Fatalf("automatic recovery could not be cancelled: %+v %v", view, err)
	}
	if err := a.checkAutomaticRepairJob(job, ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled request could still advance: %v", err)
	}
}

func TestAutomaticVortexRecoveryVerifiesProfileAcrossConnectorRestart(t *testing.T) {
	now := time.Now()
	process := vortexBootstrapProcess{pid: 471, started: now.Add(-time.Second)}
	profile := vortexGameProfiles{
		Path: t.TempDir(), StagingPath: t.TempDir(), GameID: "planetcrafter",
		Instance: "instance", ActiveID: "chosen", HostScope: strings.Repeat("a", 32),
		Profiles: []vortexProfile{{ID: "chosen", Name: "Selected"}, {ID: "other", Name: "Other"}},
	}
	view := vortexProfilesView{Fresh: true, UpdatedMS: now.UnixMilli()}
	if !validAutomaticVortexProfile(profile, view, process, now) {
		t.Fatal("a current idle profile with an unconfirmed deployment should remain a recovery target")
	}
	stale := view
	stale.UpdatedMS = process.started.Add(-time.Second).UnixMilli()
	if validAutomaticVortexProfile(profile, stale, process, now) {
		t.Fatal("a heartbeat from the previous Vortex process was accepted")
	}
	rotated := profile
	rotated.HostScope = strings.Repeat("b", 32)
	if !sameHostVortexProfile(profile, rotated) || !validAutomaticVortexProfile(rotated, view, process, now) {
		t.Fatal("the new process did not preserve the stable profile across a new scope")
	}

	config := t.TempDir()
	if runtime.GOOS == "windows" {
		t.Setenv("APPDATA", config)
	} else {
		t.Setenv("XDG_CONFIG_HOME", config)
	}
	root := filepath.Join(config, "PlanetCrafterPlayerSync")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	repair := &automaticVortexRecovery{root: filepath.Join(profile.Path, "BepInEx"), profile: profile, profileSeen: view.UpdatedMS}
	for _, tc := range []struct {
		name    string
		change  func(*vortexGameProfiles)
		advance time.Duration
		want    bool
	}{
		{name: "same selected profile", want: true},
		{name: "changed selected profile", change: func(p *vortexGameProfiles) { p.ActiveID = "other" }},
		{name: "changed enabled state", change: func(p *vortexGameProfiles) { p.HostScope = rotated.HostScope }},
		{name: "different Vortex instance", change: func(p *vortexGameProfiles) { p.Instance = "other" }},
		{name: "manager busy", change: func(p *vortexGameProfiles) { p.HostBusy = true }},
		{name: "older observation", advance: -time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := profile
			if tc.change != nil {
				tc.change(&p)
			}
			writeVortexTestJSON(t, filepath.Join(root, vortexProfilesFile), vortexProfilesSnapshot{
				Schema: 1, UpdatedMS: now.Add(tc.advance).UnixMilli(), Games: []vortexGameProfiles{p},
			})
			if err := checkLastVortexRepairProfile(repair); (err == nil) != tc.want {
				t.Fatalf("last profile authorization want %v, got %v", tc.want, err)
			}
		})
	}
}
