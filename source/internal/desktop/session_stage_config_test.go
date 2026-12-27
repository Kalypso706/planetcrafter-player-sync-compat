package desktop

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

func stagedConfigFixture(t *testing.T) (*App, *os.Root, sessionStage) {
	t.Helper()
	app := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	root := filepath.Join(app.dir, sessionRunsDir, "run-"+strings.Repeat("1", 24), "BepInEx")
	for _, dir := range []string{"core", "plugins", "config"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	staged, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { staged.Close() })
	config := sessionFileRecord(sessionConfigSchemas[0].path, []byte(sessionConfigFixture))
	files := []sessionFile{config}
	fileInF7Fixture(t, staged, config.Path, sessionConfigFixture)
	owners := map[string]string{sessionConfigSchemas[0].pluginID: sessionConfigSchemas[0].pluginSHA256}
	return app, staged, sessionStage{Root: root, Digest: sessionFilesDigest(files), files: files, configOwners: owners}
}

func TestSessionStageConfigClassifiesVerification(t *testing.T) {
	const privateComment = "# synthetic-private-detail"
	hostChange := strings.Replace(sessionConfigFixture, "MaxStackSize = 100", "MaxStackSize = 50", 1)
	malformed := strings.Replace(sessionConfigFixture, "MaxStackSize = 100", "MaxStackSize = invalid-value", 1)
	for _, tc := range []struct {
		name, content string
		launched      bool
		want          error
	}{
		{"exact approval", sessionConfigFixture, false, nil},
		{"different staged bytes", privateComment + "\n" + sessionConfigFixture, false, errSessionStagedSettingsChanged},
		{"private edit during play", privateComment + "\n" + sessionConfigFixture, true, nil},
		{"confirmed prelaunch host change", hostChange, false, errSessionGameplayChanged},
		{"confirmed runtime host change", hostChange, true, errSessionGameplayChanged},
		{"invalid host projection", malformed, true, errSessionSettingsMalformed},
		{"empty file", "", true, errSessionSettingsMalformed},
		{"overflow", strings.Repeat("x", sessionConfigLimit+1), true, errSessionSettingsMalformed},
		{"missing", "", true, errSessionSettingsUnreadable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, root, stage := stagedConfigFixture(t)
			stage.launched = tc.launched
			if tc.name == "missing" {
				if err := root.Remove(stage.files[0].Path); err != nil {
					t.Fatal(err)
				}
			} else {
				fileInF7Fixture(t, root, stage.files[0].Path, tc.content)
			}
			err := app.verifySessionStage(t.Context(), stage)
			if !errors.Is(err, tc.want) || app.counters["Temporary session settings checks"] != 1 ||
				app.counters["Temporary session settings reread"] != 0 {
				t.Fatalf("unexpected verification result or reread: %v", err)
			}
			if tc.want == nil {
				if app.counters["Temporary session settings verified"] != 1 {
					t.Fatal("successful check was not counted")
				}
				return
			}
			message := app.events[len(app.events)-1].Message
			if app.counters["Temporary session settings verification failed"] != 1 ||
				!strings.Contains(message, sessionConfigSchemas[0].pluginID) ||
				strings.Contains(message, root.Name()) || strings.Contains(message, privateComment) || strings.Contains(message, "invalid-value") {
				t.Fatalf("unexpected settings verification audit: %s", message)
			}
		})
	}
}

func TestSessionStageConfigReadbackUsesOwnerBounds(t *testing.T) {
	app, root, stage := stagedConfigFixture(t)
	stage.configOwners["planetcrafterinventorystacking"] = inventoryStacking208SHA
	invalid := strings.Replace(sessionConfigFixture, "DroneItemsPerTrip = 1", "DroneItemsPerTrip = 1000", 1)
	config := sessionFileRecord(inventoryStackingConfig, []byte(invalid))
	stage.files[0] = config
	stage.Digest = sessionFilesDigest(stage.files)
	fileInF7Fixture(t, root, config.Path, invalid)
	if err := app.verifySessionStage(t.Context(), stage); !errors.Is(err, errSessionSettingsMalformed) {
		t.Fatalf("readback accepted verified bytes outside the 2.0.8 bounds: %v", err)
	}
	if app.counters["Temporary session settings verification failed"] != 1 {
		t.Fatal("an out-of-bounds settings read was not audited")
	}
}

func TestSessionStageConfigRejectsLegacyValueBeforeWriting(t *testing.T) {
	app := newPackExchangeTestApp(t, "")
	invalid := []byte(strings.Replace(sessionConfigFixture, "DroneItemsPerTrip = 1", "DroneItemsPerTrip = 1000", 1))
	config := sessionFileRecord(inventoryStackingConfig, invalid)
	manifest := sessionManifest{Files: []sessionFile{
		config,
		{Path: sessionHostDir + "PlanetCrafterInventoryStacking.dll", SHA256: inventoryStacking208SHA, Size: 1},
		sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t)),
		sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL()),
	}}
	downloads := map[string][]byte{config.SHA256: invalid}
	stage, err := app.prepareSessionStage(t.Context(), "", "manual", manifest, nil, downloads, nil)
	if !errors.Is(err, errSessionSettingsMalformed) || stage.Root != "" ||
		app.counters["Temporary session settings verification failed"] != 1 {
		t.Fatalf("the 2.0.8 offer bypassed the owner bounds before writing: %v", err)
	}
}

func TestSessionStageConfigRetryRequiresSameIdentity(t *testing.T) {
	// Inject the first inspection's observed identity to make write overlap
	// deterministic. The retry uses the real filesystem verifier.
	for _, tc := range []struct {
		name, change string
		first        error
		launched     bool
		retried      bool
		want         error
	}{
		{"same leaf and approved gameplay", "rewrite", nil, true, true, nil},
		{"same leaf with host drift", "gameplay", nil, true, true, errSessionGameplayChanged},
		{"replaced leaf", "replace leaf", nil, true, false, errSessionSourceUnstable},
		{"replaced settings directory", "replace directory", nil, true, false, errSessionSourceUnstable},
		{"prelaunch", "", nil, false, false, errSessionSourceUnstable},
		{"second unstable read", "still changing", nil, true, true, errSessionSourceUnstable},
		{"ambiguous instability", "", errSessionSourceUnstable, true, false, errSessionSourceUnstable},
		{"missing leaf", "", fs.ErrNotExist, true, false, fs.ErrNotExist},
		{"cancellation", "cancel", nil, true, false, context.Canceled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, root, stage := stagedConfigFixture(t)
			record := stage.files[0]
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			attempts := 0
			retried, err := readStagedSessionConfig(ctx, root, record.Path, tc.launched,
				func(ctx context.Context, folder *os.Root, leaf string, identity fs.FileInfo) ([]byte, error) {
					attempts++
					if attempts == 2 {
						if identity == nil {
							t.Fatal("second read was missing its required file identity")
						}
						if tc.change == "still changing" {
							return nil, &sessionSourceInPlaceWrite{leaf: identity}
						}
						return readStagedSessionConfigLeaf(ctx, folder, leaf, identity)
					}
					if attempts != 1 || (identity != nil) != tc.launched || leaf != path.Base(record.Path) {
						t.Fatal("unexpected settings read")
					}
					if tc.first != nil {
						return nil, tc.first
					}
					before, err := folder.Lstat(leaf)
					if err != nil {
						t.Fatal(err)
					}
					switch tc.change {
					case "cancel":
						cancel()
					case "rewrite":
						fileInF7Fixture(t, folder, leaf, sessionConfigFixture+"# Local preference save\n")
					case "gameplay":
						fileInF7Fixture(t, folder, leaf, strings.Replace(sessionConfigFixture, "MaxStackSize = 100", "MaxStackSize = 50", 1))
					case "replace leaf":
						if err := folder.Rename(leaf, leaf+".retired"); err != nil {
							t.Fatal(err)
						}
						fileInF7Fixture(t, folder, leaf, sessionConfigFixture)
					case "replace directory":
						if err := root.Rename("config", "config-retired"); err != nil {
							t.Fatal(err)
						}
						fileInF7Fixture(t, root, record.Path, sessionConfigFixture)
					}
					return nil, &sessionSourceInPlaceWrite{leaf: before}
				}, func(data []byte) error {
					return checkStagedSessionConfig(&sessionConfigSchemas[0], record, "", tc.launched, data)
				})
			if retried != tc.retried || attempts > 2 || !errors.Is(err, tc.want) {
				t.Fatalf("unexpected settings result after %d reads: retried=%t, err=%v", attempts, retried, err)
			}
		})
	}
}

func TestSessionStageConfigRecoversIncompleteRuntimeWrite(t *testing.T) {
	for _, tc := range []struct {
		name, first, final string
		launched           bool
		want               error
		rereads            uint64
	}{
		{"empty while truncated", "", sessionConfigFixture, true, nil, 1},
		{"partial header and value", "[General]\nMaxStackSize = 100\n", sessionConfigFixture, true, nil, 1},
		{"rewrite remains incomplete", "", "[General]\nMaxStackSize = 100\n", true, errSessionSettingsMalformed, 1},
		{"prelaunch truncation", "", sessionConfigFixture, false, errSessionSettingsMalformed, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, root, stage := stagedConfigFixture(t)
			expected := stage.files[0]
			fileInF7Fixture(t, root, expected.Path, tc.first)
			attempts := uint64(0)
			retried, err := readStagedSessionConfig(t.Context(), root, expected.Path, tc.launched,
				func(ctx context.Context, folder *os.Root, leaf string, identity fs.FileInfo) ([]byte, error) {
					attempts++
					data, err := readStagedSessionConfigLeaf(ctx, folder, leaf, identity)
					if attempts == 1 {
						// Finish the same write after the verifier has read the
						// incomplete bytes. Size changes even on coarse clocks.
						fileInF7Fixture(t, folder, leaf, tc.final)
					}
					return data, err
				}, func(data []byte) error {
					return checkStagedSessionConfig(&sessionConfigSchemas[0], expected, "", tc.launched, data)
				})
			err = app.auditSessionStageSettings(sessionConfigSchemas[0].pluginID, retried, classifySessionSettingsRead(err))
			if !errors.Is(err, tc.want) || attempts != 1+tc.rereads ||
				app.counters["Temporary session settings reread"] != tc.rereads {
				t.Fatalf("unexpected verification after %d reads: retried=%t, err=%v", attempts, retried, err)
			}
		})
	}
}

func TestGuestSessionStageSettingsFailureRetiresAfterExit(t *testing.T) {
	app, root, stage := stagedConfigFixture(t)
	stage.launched = true
	fileInF7Fixture(t, root, stage.files[0].Path, "[General]\nMaxStackSize = invalid\n")
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	s := &guestSession{
		ctx: ctx, cancel: cancel, root: app.config.Root, manager: selectedManager(app.config, app.config.Root),
		view: guestSessionView{Role: "guest", Phase: "running"}, stage: stage,
	}
	app.guestSession = s
	app.setSessionRuntimeRootLocked(stage.Root)
	running := true
	app.gameOpen = true
	app.checkGame = func(context.Context) (bool, error) { return running, nil }
	err := app.verifySessionStage(t.Context(), stage)
	if !errors.Is(err, errSessionSettingsMalformed) {
		t.Fatalf("failed to reproduce malformed settings: %v", err)
	}
	app.completeGuestSession(s, err)
	app.reconcileGuestSession(t.Context())
	if s.view.Phase != "failed" || s.view.Message != errSessionSettingsMalformed.Error() ||
		!s.workerDone || app.runtimeRoot != stage.Root {
		t.Fatal("settings failure dropped runtime ownership or the failure status while playing")
	}
	if _, err := os.Stat(stage.Root); err != nil {
		t.Fatal("the active temporary runtime was removed before game exit")
	}
	running = false
	app.reconcileGuestSession(t.Context())
	if s.view.Phase != "failed" || s.view.Message != errSessionSettingsMalformed.Error() ||
		s.stage.Root != "" || app.runtimeRoot != "" {
		t.Fatal("normal game exit lost the failure status or retained runtime ownership")
	}
	if _, err := os.Stat(stage.Root); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the failed session runtime was not removed after game exit")
	}
}
