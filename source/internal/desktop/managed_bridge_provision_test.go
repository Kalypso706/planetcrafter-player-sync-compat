package desktop

import (
	"context"
	"errors"
	"path/filepath"
	"testing"

	"planetcrafter-player-sync/internal/desktopupdate"
)

func TestManagedBridgeRequiresConfirmedDesktopActivation(t *testing.T) {
	for _, tc := range []struct {
		name  string
		state desktopupdate.Activation
	}{
		{"base", desktopupdate.Activation{}},
		{"trial", desktopupdate.Activation{Trial: DesktopVersion}},
		{"unconfirmed restart", desktopupdate.Activation{Current: DesktopVersion, Trial: "99.1.0"}},
		{"rollback", desktopupdate.Activation{Current: DesktopVersion, Failed: "99.1.0"}},
		{"other version", desktopupdate.Activation{Current: "99.1.0"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, _ := desktopRestartFixture(t)
			if err := tc.state.Save(app.desktopUpdater.root); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(t.TempDir(), "BepInEx")
			planner := func(context.Context, string, string) (managedBridgePlan, error) {
				t.Fatal("read a managed profile before the desktop activation was confirmed")
				return managedBridgePlan{}, nil
			}
			if app.reconcileManagedBridge(t.Context(), root, "r2modman", planner) {
				t.Fatal("a desktop trial or rollback took ownership of the bridge update")
			}
		})
	}
}

func TestManagedBridgeUpdatesAfterDesktopActivationWithoutStartingGame(t *testing.T) {
	for _, manager := range []string{"r2modman", "vortex"} {
		t.Run(manager, func(t *testing.T) {
			app, _ := desktopRestartFixture(t)
			activation := desktopupdate.Activation{Current: DesktopVersion}
			if err := activation.Save(app.desktopUpdater.root); err != nil {
				t.Fatal(err)
			}
			root := filepath.Join(t.TempDir(), "BepInEx")
			app.config.Root, app.config.Managers[root] = root, manager
			previous := &initializationJob{view: initializationView{Phase: "blocked"}}
			app.initialization = previous
			profile := setupDigest([]byte("first profile"))
			selection := setupDigest([]byte("first selected deployment"))
			plans, repairs := 0, 0
			planner := func(_ context.Context, gotRoot, gotManager string) (managedBridgePlan, error) {
				plans++
				if gotRoot != root || gotManager != manager {
					t.Fatal("background update was redirected to another manager or root")
				}
				return managedBridgePlan{profile: profile, selection: selection, installed: "1.1.0", repair: func(job *initializationJob) error {
					repairs++
					if job == previous || job.form.Action != "" || job.form.Source != "manager" ||
						job.form.Selection != selection || app.checkInitialization(job) != nil {
						t.Fatal("bridge update did not reserve a scoped repair without a launch")
					}
					if repairs == 1 {
						return errR2BridgeManagerRunning
					}
					return nil
				}}, nil
			}
			try := func(want string, calls int) {
				t.Helper()
				if !app.reconcileManagedBridge(t.Context(), root, manager, planner) || app.initialization != previous ||
					app.provisionSnapshot().Phase != want || repairs != calls {
					t.Fatalf("wanted %s and %d repair calls, got %+v and %d", want, calls, app.provisionSnapshot(), repairs)
				}
			}
			app.gameLaunch = &gameLaunchReservation{}
			try("waiting", 0)
			app.gameLaunch = nil
			app.checkGame = func(context.Context) (bool, error) { return true, nil }
			try("waiting", 0)
			app.checkGame = func(context.Context) (bool, error) { return false, nil }
			try("waiting", 1)
			if provisionRetry(app.provisionSnapshot()) == 0 {
				t.Fatal("waiting for the manager did not schedule a retry")
			}
			original := profile
			profile = setupDigest([]byte("different profile"))
			try("waiting", 1)
			profile = original
			try("current", 2)
			before := plans
			if app.reconcileManagedBridge(t.Context(), root, manager, planner) || plans != before ||
				app.counters["Dependency provisioning verified"] != 1 {
				t.Fatal("the same desktop activation tried to update another profile or duplicated its verification")
			}
		})
	}
}

func TestManagedVortexBridgeProfileSurvivesDeploymentChanges(t *testing.T) {
	game := t.TempDir()
	root := filepath.Join(game, "BepInEx")
	profile := vortexGameProfiles{GameID: "planetcrafter", Path: game, StagingPath: t.TempDir(),
		Instance: "manager", ActiveID: "current", DeployedID: "current", HostScope: "before"}
	original := managedVortexBridgeProfile(root, profile)
	profile.DeployedID, profile.HostScope = "", "after"
	if original == "" || original != managedVortexBridgeProfile(root, profile) {
		t.Fatal("the connector's deployment transitions must preserve the pending profile")
	}
	profile.ActiveID = "another"
	if original == managedVortexBridgeProfile(root, profile) {
		t.Fatal("a different profile was accepted as the original target")
	}
	if managedVortexBridgeProfile(filepath.Join(t.TempDir(), "BepInEx"), profile) != "" {
		t.Fatal("a different game location identified the selected profile")
	}
}

func TestManagedBridgeReportsUnverifiedDeployment(t *testing.T) {
	app, _ := desktopRestartFixture(t)
	state := desktopupdate.Activation{Current: DesktopVersion}
	if err := state.Save(app.desktopUpdater.root); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(t.TempDir(), "BepInEx")
	app.config.Root, app.config.Managers[root] = root, "vortex"
	app.reconcileManagedBridge(t.Context(), root, "vortex", func(context.Context, string, string) (managedBridgePlan, error) {
		return managedBridgePlan{
			profile: setupDigest([]byte("managed")),
			repair:  func(*initializationJob) error { return errors.New("The updated bridge could not be verified.") },
		}, nil
	})
	if app.provisionSnapshot().Phase != "blocked" || app.counters["Dependency provisioning verified"] != 0 {
		t.Fatalf("unverified update was reported as installed: %+v", app.provisionSnapshot())
	}
}
