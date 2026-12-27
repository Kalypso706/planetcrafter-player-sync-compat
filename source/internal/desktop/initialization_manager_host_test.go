package desktop

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitialManagerHostFollowsSelectionAndOnlyBootstrapsEmpty(t *testing.T) {
	actual := filepath.Join(t.TempDir(), "Actual", "BepInEx")
	saved := filepath.Join(t.TempDir(), "Saved", "BepInEx")
	target := managerSelection{
		Root: actual, Manager: "r2modman", Status: managerSelectionReady, Selection: strings.Repeat("1", 64),
	}
	for _, tc := range []struct {
		name, hint   string
		observation  managerSelection
		reported     error
		boot, passed bool
	}{
		{name: "manager changed selection", hint: saved, observation: target, passed: true},
		{name: "first use", reported: errManagerSelectionEmpty, boot: true, passed: true},
		{name: "lost selected profile", hint: saved, reported: errManagerSelectionEmpty},
		{name: "ambiguous", reported: errors.New("Several profiles are available.")},
		{name: "in progress", observation: managerSelection{Status: managerSelectionDeploying, Message: "Finish deployment."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, bootstrapped := 0, false
			read := func(_ context.Context, hint, manager string) (managerSelection, error) {
				calls++
				if manager != "r2modman" {
					t.Fatalf("checked the wrong manager: %q", manager)
				}
				if calls == 1 {
					if hint != tc.hint {
						t.Fatalf("wrong hint: %q", hint)
					}
					return tc.observation, tc.reported
				}
				if hint != actual || !bootstrapped || calls != 2 {
					t.Fatal("unexpected reread")
				}
				return target, nil
			}
			bootstrap := func(context.Context) (string, error) {
				bootstrapped = true
				return actual, nil
			}
			selection, err := resolveInitialManagerHost(t.Context(), tc.hint, "r2modman", read, bootstrap)
			if bootstrapped != tc.boot || (err == nil) != tc.passed {
				t.Fatalf("bootstrapped %t, result %+v with %v", bootstrapped, selection, err)
			}
			if tc.passed && selection != target {
				t.Fatalf("did not use actual selection: %+v", selection)
			}
		})
	}
}

func TestInitialManagerHostSelectsInstallationWithoutSavedList(t *testing.T) {
	for _, stale := range []bool{false, true} {
		t.Run(map[bool]string{false: "current", true: "stale"}[stale], func(t *testing.T) {
			app := newPackExchangeTestApp(t, "")
			previous, actual := t.TempDir(), t.TempDir()
			app.config.Root = previous
			app.config.Managers[previous] = "r2modman"
			marker := initializedManagerProfile{Manager: "r2modman", Profile: "legacy"}
			app.config.StartupProfiles = map[string]initializedManagerProfile{previous: marker}
			app.checkGame = func(context.Context) (bool, error) { return false, nil }
			job := &initializationJob{
				ctx: t.Context(), running: true, savedRoot: previous, savedManager: "r2modman",
				form: initializationForm{Action: "host", Source: "manager"},
			}
			app.initialization = job
			// Malformed saved-list bytes make any accidental library read or
			// write visible. Selecting an installation uses only settings.
			library := filepath.Join(app.dir, "modpack-profiles.json")
			sentinel := []byte("unchanged saved-list fixture")
			if err := os.WriteFile(library, sentinel, 0600); err != nil {
				t.Fatal(err)
			}
			observed := managerSelection{
				Root: actual, Manager: "r2modman", Status: managerSelectionReady, Selection: strings.Repeat("1", 64),
			}
			read := func(_ context.Context, root, manager string) (managerSelection, error) {
				if root != actual || manager != observed.Manager {
					t.Fatalf("recheck used %q managed by %q", root, manager)
				}
				current := observed
				if stale {
					current.Selection = strings.Repeat("2", 64)
				}
				return current, nil
			}
			err := app.useInitialManagerHostSelection(job, observed, read)
			wantRoot := actual
			if stale {
				wantRoot = previous
			}
			if (err != nil) != stale || app.config.Root != wantRoot || job.savedRoot != wantRoot {
				t.Fatalf("root=%q job root=%q, err=%v, want root %q", app.config.Root, job.savedRoot, err, wantRoot)
			}
			if len(app.config.StartupProfiles) != 1 || app.config.StartupProfiles[previous] != marker {
				t.Fatal("changed legacy startup profile ownership")
			}
			if !stale && app.managerFollow.applied != observed.Selection {
				t.Fatal("verified manager selection did not reach the tracker")
			}
			current, err := os.ReadFile(library)
			if err != nil || !bytes.Equal(sentinel, current) {
				t.Fatal("saved ModPack file changed")
			}
		})
	}
}

func TestInitialManagerHostDependencyReviewNamesMissingComponent(t *testing.T) {
	err := managerHostDependencies(setupInspection{Manager: "r2modman", BepInEx: true})
	var recovery *initializationRecovery
	if !errors.As(err, &recovery) || recovery.action != recoveryReviewDeployment || !strings.Contains(err.Error(), "ModConfMenu.dll") {
		t.Fatalf("missing named dependency recovery: %v", err)
	}
}
