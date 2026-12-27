package desktop

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sessionDiagnosticsOptInFixture = "[Reporting]\nEnableErrorPopup = false\nAutoReportErrors = true\nShareModDiagnostics = true\n"

func TestLocalReportingConfigConsent(t *testing.T) {
	ctx := t.Context()
	for _, tc := range []struct {
		name, config string
		want         localReporting
		invalid      bool
	}{
		{"absent", "", localReporting{EnableErrorPopup: true}, false},
		{"automatic without diagnostic consent", "[Reporting]\nAutoReportErrors = true\n", localReporting{EnableErrorPopup: true, AutoReportErrors: true}, false},
		{"diagnostics independent of popup", "\ufeff" + strings.ReplaceAll(sessionDiagnosticsOptInFixture, "\n", "\r\n"), localReporting{AutoReportErrors: true, ShareModDiagnostics: true}, false},
		{"ignore unrelated section", "[Other]\nAutoReportErrors = true\nShareModDiagnostics = true\n", localReporting{EnableErrorPopup: true}, false},
		{"ambiguous repeated key", sessionDiagnosticsOptInFixture + "ShareModDiagnostics = false\n", localReporting{}, true},
		{"wrong casing", sessionDiagnosticsOptInFixture + "[reporting]\nsharemoddiagnostics = false\n", localReporting{}, true},
		{"malformed value", "[Reporting]\nAutoReportErrors = true\nShareModDiagnostics = yes\n", localReporting{}, true},
		{"embedded carriage return", sessionDiagnosticsOptInFixture + "Ignored = 1\rAutoReportErrors = false\n", localReporting{}, true},
		{"oversized", strings.Repeat("a", sessionConfigLimit+1), localReporting{}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := temporaryRoot(t)
			if tc.config != "" {
				fileInF7Fixture(t, root, localReportingConfig, tc.config)
			}
			got, err := readLocalReporting(ctx, root.Name())
			if got != tc.want || (err != nil) != tc.invalid {
				t.Fatalf("readLocalReporting = %+v %v, want %+v invalid=%t", got, err, tc.want, tc.invalid)
			}
		})
	}
}

func TestSessionDiagnosticsRejectRedirectedConfig(t *testing.T) {
	original, redirected := temporaryRoot(t), temporaryRoot(t)
	fileInF7Fixture(t, original, localReportingConfig, sessionDiagnosticsOptInFixture)
	if err := os.Symlink(filepath.Join(original.Name(), "config"), filepath.Join(redirected.Name(), "config")); err != nil {
		t.Skip("creating symbolic links is unavailable")
	}
	policy, err := readLocalReporting(t.Context(), redirected.Name())
	if err == nil || policy.ModDiagnosticsAllowed() {
		t.Fatal("a redirected config granted diagnostic consent")
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := readLocalReporting(ctx, original.Name()); !errors.Is(err, context.Canceled) {
		t.Fatal("a canceled reporting check was not stopped")
	}
}

func TestSessionDiagnosticsKeepOnlyReviewedFields(t *testing.T) {
	const privateDebug = "[General]\nDiagnostics = true\n[Diagnostics]\nRunProbe = true\nDumpObjectPaths = true\n"
	entry := reviewedModDiagnostics[10]
	if entry.plugin != "architect" || !entry.acceptsBuild(sessionArchitectSHA) || entry.acceptsBuild(strings.Repeat("a", 64)) {
		t.Fatal("unexpected ARCHITECT debug configuration ownership")
	}
	fields := []localDiagnosticField{entry.field}
	values, err := localDiagnosticValues([]byte(privateDebug), fields)
	if err != nil || string(appendLocalDiagnosticSettings(nil, fields, values)) != "\n[General]\nDiagnostics = true\n" {
		t.Fatal("a developer action escaped the debug field allowlist")
	}
	for _, input := range []string{
		"[Harmony.Logger]\nLogChannels = Info, Warn, Error, Debug, IL\n",
		"[Logging.Disk]\nLogLevels = All, Info\n",
		"[Logging.Console]\nLogLevels = Debug, Debug\n",
	} {
		if _, err := localDiagnosticValues([]byte(input), localBepInExFields); err == nil {
			t.Fatal("invalid or unsupported logging flags were accepted")
		}
	}
	schema := sessionConfigForPath("config/com.frozenshtoldts.inventorystacking.cfg")
	stacking := reviewedModDiagnostics[9]
	if schema.pluginID != stacking.plugin || !stacking.acceptsBuild(schema.pluginSHA256) {
		t.Fatal("logging and gameplay config review disagree on the Inventory Stacking owner")
	}
	agreed := []byte(sessionConfigFixture)
	merged := appendLocalDiagnosticSettings(agreed, []localDiagnosticField{stacking.field}, map[localDiagnosticField]string{stacking.field: "true"})
	native, err := canonicalSessionConfig(schema, merged)
	if err != nil || !bytes.Equal(native, agreed) {
		t.Fatal("a private logging flag changed the canonical gameplay configuration")
	}
}

func TestSessionDiagnosticsStageLocalResearch(t *testing.T) {
	for _, tc := range []struct {
		name, config, research string
		report                 bool
	}{
		{"unset", "[Other]\nEnabled = true\n", "", false},
		{"off", "[Research]\nEnabled = false\n", "false", false},
		{"on", "[Research]\nEnabled = true\n", "true", false},
		{"invalid research leaves reporting intact", "[Research]\nEnabled = yes\n[Reporting]\nAutoReportErrors = true\n", "", true},
		{"invalid reporting leaves research intact", "[Research]\nEnabled = true\n[Reporting]\nAutoReportErrors = yes\n", "true", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			guest := temporaryRoot(t)
			fileInF7Fixture(t, guest, localReportingConfig, tc.config)
			app := newPackExchangeTestApp(t, guest.Name())
			private := app.overlaySessionDiagnostics(t.Context(), guest.Name(), "manual", &sessionStage{}, nil)
			raw := private[localReportingConfig]
			if tc.research == "" && !tc.report && len(private) != 0 {
				t.Fatal("an unrelated setting produced a diagnostics overlay")
			}
			research, err := localDiagnosticValues(raw, localResearchFields)
			if err != nil || research[localResearchFields[0]] != tc.research {
				t.Fatalf("unexpected staged research setting: %v %v", research, err)
			}
			reporting, _, err := parseLocalReporting(raw)
			if err != nil || reporting.AutoReportErrors != tc.report || reporting.ShareModDiagnostics {
				t.Fatalf("research changed reporting permissions: %+v %v", reporting, err)
			}
		})
	}
}

func TestSessionDiagnosticsStageAndRevokeBeforeLaunch(t *testing.T) {
	ctx := t.Context()
	guest := temporaryRoot(t)
	writeSessionLoaderFixture(t, guest)
	const staged = sessionDiagnosticsOptInFixture + "\n[Research]\nEnabled = true\n"
	const local = staged + "[Private]\nMetadata = no-share\n"
	fileInF7Fixture(t, guest, localReportingConfig, local)
	fileInF7Fixture(t, guest, localBepInExConfig, `[Harmony.Logger]
LogChannels = Info, Warn, Error, Debug
[Logging]
UnityLogListening = true
[Logging.Console]
Enabled = true
LogLevels = All
[Logging.Disk]
Enabled = true
WriteUnityLog = true
LogLevels = All
AppendLog = true
[Preloader]
BreakBeforeLoadAssemblies = true
`)
	fileInF7Fixture(t, guest, "config/modconfmenu.cfg", "[Debug]\nDumpTheme = true\n")
	bridge, menu := sessionFixtureBridge(t), localArchiveTestDLL()
	manifest := sessionManifest{Files: []sessionFile{
		sessionFileRecord(sessionHostDir+bridgeDLL, bridge),
		sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", menu),
	}}
	downloads := map[string][]byte{syncDigest(bridge): bridge, syncDigest(menu): menu}
	app := newPackExchangeTestApp(t, guest.Name())
	stage, err := app.prepareSessionStage(ctx, guest.Name(), "manual", manifest, nil, downloads, nil)
	if err != nil {
		t.Fatal(err)
	}
	runtime, err := os.OpenRoot(stage.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	for _, file := range stage.files {
		if strings.HasPrefix(file.Path, "config/") {
			t.Fatal("diagnostic preferences were included in the staged session receipt")
		}
	}
	if _, err := runtime.Stat("config/modconfmenu.cfg"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("an unsupported ModConfMenu build supplied its debug setting")
	}
	original, err := guest.ReadFile(localReportingConfig)
	if err != nil || string(original) != local {
		t.Fatal("the guest reporting profile changed during staging")
	}
	private, err := runtime.ReadFile(localReportingConfig)
	if err != nil || string(private) != staged {
		t.Fatal("local reporting or research settings were not isolated")
	}
	data, err := runtime.ReadFile(localBepInExConfig)
	if err != nil || bytes.Contains(data, []byte("AppendLog")) || bytes.Contains(data, []byte("BreakBeforeLoadAssemblies")) {
		t.Fatal("an unreviewed BepInEx option was staged")
	}
	flags, err := localDiagnosticValues(data, localBepInExFields)
	if err != nil || len(flags) != len(localBepInExFields) || bytes.Count(data, []byte("Enabled = true")) != 1 {
		t.Fatal("reviewed BepInEx switches or Unity logging were not preserved")
	}
	cache, err := app.privateSessionDir(sessionCacheDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer cache.Close()
	for _, raw := range [][]byte{data, private} {
		if _, err := cache.Stat(syncDigest(raw) + ".blob"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("local diagnostics leaked into the shared download cache")
		}
	}
	if err := app.verifySessionStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	active := staged + "[Other]\nKeep = yes\n"
	if err := runtime.WriteFile(localReportingConfig, []byte(active), 0600); err != nil {
		t.Fatal(err)
	}
	if err := app.verifySessionStage(ctx, stage); err == nil {
		t.Fatal("private reporting configuration changed before launch without detection")
	}
	stage.launched = true
	if err := app.verifySessionStage(ctx, stage); err != nil {
		t.Fatal("a config save after game launch invalidated reuse", err)
	}
	if err := guest.WriteFile(localReportingConfig, []byte("[Reporting]\nEnableErrorPopup = false\nAutoReportErrors = false\nShareModDiagnostics = false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := app.recheckSessionReportingBeforeLaunch(ctx, stage, guest.Name()); err != nil {
		t.Fatal("an opt-out should disable reporting before launch without blocking play", err)
	}
	policy, err := readLocalReporting(ctx, stage.Root)
	if err != nil || policy.EnableErrorPopup || policy.AutoReportErrors || policy.ShareModDiagnostics {
		t.Fatalf("unexpected reporting state after source opt-out: %+v %v", policy, err)
	}
	updated, err := runtime.ReadFile(localReportingConfig)
	if err != nil || !bytes.Contains(updated, []byte("Keep = yes\n")) {
		t.Fatal("revoking diagnostics reset unrelated temporary preferences")
	}
	research, err := localDiagnosticValues(updated, localResearchFields)
	if err != nil || research[localResearchFields[0]] != "false" {
		t.Fatal("removing the source research setting did not stop temporary recording before launch")
	}
}
