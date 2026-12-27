package desktop

import (
	"bytes"
	"errors"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSessionManifestRejectsEarlierBridge(t *testing.T) {
	m := sessionManifest{Files: []sessionFile{
		{Path: sessionHostDir + bridgeDLL, SHA256: "3ea542bb83e6aadfac725b52796b34fba225fa577f44a7c66a8f5d0bc62146d4", Size: 1},
		sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL()),
	}}
	if err := validateSessionManifest(m); err == nil || !strings.Contains(err.Error(), "bridge bundled") {
		t.Fatalf("unexpected result for a previous bridge: %v", err)
	}
}

func TestSessionManifestPathsAndDigest(t *testing.T) {
	valid := sessionManifest{Files: []sessionFile{
		sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t)),
		sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL()),
		sessionFileRecord(sessionMenuDir+"translation/aedenthorn.AutoMine/en.cfg", []byte("translation fixture")),
	}}
	base, err := sessionManifestDigest(valid)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		file string
		size int64
		ok   bool
	}{
		{"fonts/NotoSansCJKsc-Regular.otf", 16437364, true},
		{"fonts/example.ttf", sessionFontLimit, true},
		{"fonts/example.ttf", sessionFontLimit + 1, false},
		{"theme.json", sessionSidecarLimit + 1, false},
		{"translation/example/en.cfg", sessionSidecarLimit + 1, false},
	} {
		f := sessionFile{Path: sessionMenuDir + tc.file, Size: tc.size, SHA256: syncDigest([]byte(tc.file))}
		m := sessionManifest{Files: append(slices.Clone(valid.Files), f)}
		if err := validateSessionManifest(m); (err == nil) != tc.ok {
			t.Errorf("unexpected asset validation for %s (%d bytes): %v", tc.file, tc.size, err)
		}
	}
	slices.Reverse(valid.Files)
	reordered, err := sessionManifestDigest(valid)
	if err != nil || reordered != base {
		t.Fatalf("manifest order changed its digest: %v", err)
	}
	for _, bad := range []string{
		"plugins/HostSession/../Wrong.dll", "plugins/HostSession/Foo/Hidden.dll",
		"plugins/HostSession/CON.dll", "plugins/HostSession/C:\\Foo.dll",
		"plugins/PersonalUI/HudMetrics.dll", "plugins/ModConfMenu/config.cfg",
		"plugins/ModConfMenu/translation/../../Escape.cfg",
		"plugins/ModConfMenu/translation/example/more/en.cfg",
		"plugins/ModConfMenu/fonts/Unapproved.exe",
		"plugins/ModConfMenu/Other.dll",
		"patchers/Extra.dll",
	} {
		t.Run(bad, func(t *testing.T) {
			m := sessionManifest{Files: append(slices.Clone(valid.Files), sessionFileRecord(bad, []byte("fixture")))}
			if _, err := sessionManifestDigest(m); err == nil {
				t.Fatal("accepted an unapproved path")
			}
		})
	}
	duplicate := sessionFileRecord(sessionMenuDir+"modconfmenu.DLL", localArchiveTestDLL())
	if _, err := sessionManifestDigest(sessionManifest{Files: append(valid.Files, duplicate)}); err == nil {
		t.Fatal("accepted a case-insensitive duplicate")
	}
}

func sessionFixtureBridge(t *testing.T) []byte {
	t.Helper()
	if !bundledSetupAvailable() {
		t.Skip("requires the current desktop bridge build overlay")
	}
	bundle, err := verifiedBundledBridge()
	if err != nil || bundle.Version != DesktopVersion {
		t.Fatalf("expected verified bridge %s, found %q (%v)", DesktopVersion, bundle.Version, err)
	}
	return bundle.DLL
}

func sessionFixtureBridgeSHA(t *testing.T) string {
	t.Helper()
	return syncDigest(sessionFixtureBridge(t))
}

func writeSessionLoaderFixture(t *testing.T, root *os.Root) {
	t.Helper()
	for _, file := range sessionLoaderFiles {
		data := localArchiveTestDLL()
		if file == "BepInEx.dll" || file == "BepInEx.Preloader.dll" {
			data = steamManagedPEFixture()
		}
		fileInF7Fixture(t, root, "core/"+file, string(data))
	}
}

func TestSessionLoaderRejectsIncompatibleBepInExCore(t *testing.T) {
	root := temporaryRoot(t)
	writeSessionLoaderFixture(t, root)
	if _, err := readSessionLoader(t.Context(), root.Name(), "manual"); err != nil {
		t.Fatalf("valid local loader was rejected: %v", err)
	}
	for _, name := range []string{"BepInEx.dll", "BepInEx.Preloader.dll"} {
		fileInF7Fixture(t, root, "core/"+name, string(localArchiveTestDLL()))
		if _, err := readSessionLoader(t.Context(), root.Name(), "manual"); err == nil ||
			!strings.Contains(err.Error(), "Windows x64 or Proton") {
			t.Fatalf("wrong-platform %s was not rejected: %v", name, err)
		}
		fileInF7Fixture(t, root, "core/"+name, string(steamManagedPEFixture()))
	}
}

func TestSessionLoaderUsesAttestedVortexCoreWithModConfMenu(t *testing.T) {
	game, root, config := setupVortexLinkTest(t, "symlink_activator")
	deployment, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer deployment.Close()
	for _, file := range sessionLoaderFiles {
		data := localArchiveTestDLL()
		if file == "BepInEx.dll" || file == "BepInEx.Preloader.dll" {
			data = steamManagedPEFixture()
		}
		name := "core/" + file
		if _, err := deployment.Lstat(name); errors.Is(err, os.ErrNotExist) {
			fileInF7Fixture(t, deployment, name, string(data))
		} else if err != nil {
			t.Fatal(err)
		} else {
			staged := filepath.Join(game.StagingPath, "Test-package", "BepInEx", "core", file)
			if err := os.WriteFile(staged, data, 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, manager := range []string{"vortex", "modconfmenu"} {
		loader, err := readSessionLoader(t.Context(), root, manager)
		if err != nil || !bytes.Equal(loader["core/BepInEx.Preloader.dll"], steamManagedPEFixture()) {
			t.Fatalf("%s did not verify the Vortex linked preloader: %v", manager, err)
		}
	}
	if _, err := readSessionLoader(t.Context(), root, "manual"); err == nil {
		t.Fatal("manual reading trusted Vortex loader links")
	}
	writeVortexLinkSnapshot(t, config, game, time.Now().Add(-2*time.Minute))
	if _, err := readSessionLoader(t.Context(), root, "modconfmenu"); err == nil {
		t.Fatal("ModConfMenu trusted a stale Vortex deployment")
	}
}

func TestSessionStageHostAuthorityCacheAndIsolation(t *testing.T) {
	bridge := sessionFixtureBridge(t)
	ctx := t.Context()
	host, guest := temporaryRoot(t), temporaryRoot(t)
	proposed := append(localArchiveTestDLL(), 1)
	old := append(localArchiveTestDLL(), 2)
	fileInF7Fixture(t, host, "plugins/OriginalPackage/Example.dll", string(proposed))
	fileInF7Fixture(t, host, "plugins/OriginalPackage/PrivateConfig.cfg", "host-only data")
	fileInF7Fixture(t, host, "plugins/ModConfMenu/ModConfMenu.dll", string(localArchiveTestDLL()))
	fileInF7Fixture(t, host, "plugins/ModConfMenu/translation/aedenthorn.AutoMine/en.cfg", "translation fixture")
	fileInF7Fixture(t, host, "plugins/PlayerSync/"+bridgeDLL, string(bridge))
	fileInF7Fixture(t, guest, "plugins/LocalExample/Example.dll", string(old))
	fileInF7Fixture(t, guest, "plugins/ExtraGameplay.dll", string(old))
	writeSessionLoaderFixture(t, guest)
	app := newPackExchangeTestApp(t, guest.Name())
	items := []packItem{{ID: "example", Role: "required", SHA256: syncDigest(old)}}
	if m, data, err := app.snapshotHostSession(ctx, host.Name(), "manual", items); err == nil ||
		!strings.Contains(err.Error(), "does not match the active profile pin: example") ||
		len(m.Files) != 0 || data != nil {
		t.Fatalf("expected stale pin to block manifest generation: %v", err)
	}
	items[0].SHA256 = syncDigest(proposed)
	manifest, downloads, err := app.snapshotHostSession(ctx, host.Name(), "manual", items)
	if err != nil {
		t.Fatal(err)
	}
	if got := downloads[syncDigest(proposed)]; !bytes.Equal(got, proposed) || len(manifest.Files) != 4 {
		t.Fatal("host selection did not use the pinned deployed files and reviewed menu assets")
	}
	for _, f := range manifest.Files {
		if strings.Contains(f.Path, "OriginalPackage") || strings.Contains(f.Path, "PrivateConfig") {
			t.Fatal("host manifest exposed a private path")
		}
	}
	choices := app.sessionUIChoices(ctx, guest.Name(), "manual", manifest)
	if len(choices) != 0 {
		t.Fatal("unverified local gameplay DLL was offered as UI")
	}
	if _, err := app.prepareSessionStage(ctx, guest.Name(), "manual", manifest, nil, downloads, []string{"extragameplay"}); err == nil {
		t.Fatal("guest accepted an unverified UI selection")
	}
	stage, err := app.prepareSessionStage(ctx, guest.Name(), "manual", manifest, nil, downloads, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stage.CacheHits != 0 || stage.CacheMisses != len(downloads) || stage.DownloadBytes <= 0 {
		t.Fatal("first staging did not record the expected downloads")
	}
	for _, name := range []string{"plugins/LocalExample/Example.dll", "plugins/ExtraGameplay.dll"} {
		actual, err := guest.ReadFile(name)
		if err != nil || !bytes.Equal(actual, old) {
			t.Fatalf("private staging altered the guest profile: %v", err)
		}
	}
	if out, err := os.ReadFile(filepath.Join(stage.Root, filepath.FromSlash(sessionHostDir+"Example.dll"))); err != nil || !bytes.Equal(out, proposed) {
		t.Fatalf("private staging did not use host bytes: %v", err)
	}
	cached, missing, err := app.sessionCachePlan(ctx, manifest)
	if err != nil || len(missing) != 0 || len(cached) != len(downloads) {
		t.Fatalf("repeat session did not reuse the verified cache: %v", err)
	}
	rejoined, err := app.prepareSessionStage(ctx, guest.Name(), "manual", manifest, cached, nil, nil)
	if err != nil || rejoined.Root == stage.Root || rejoined.Digest != stage.Digest || rejoined.DownloadBytes != 0 {
		t.Fatalf("repeat session did not stage a fresh copy: %v", err)
	}
	corruptDigest := syncDigest(proposed)
	cachePath := filepath.Join(app.dir, sessionCacheDir, corruptDigest+".blob")
	if err := os.WriteFile(cachePath, []byte("wrong"), 0600); err != nil {
		t.Fatal(err)
	}
	cached, missing, err = app.sessionCachePlan(ctx, manifest)
	if err != nil || !slices.Equal(missing, []string{corruptDigest}) || cached[corruptDigest] != nil {
		t.Fatalf("corrupt cache did not request just the affected file: %v", err)
	}
	if err := app.verifySessionStage(ctx, rejoined); err != nil {
		t.Fatal("updating the cache altered staged files", err)
	}
	stageRoot, err := os.OpenRoot(stage.Root)
	if err != nil {
		t.Fatal(err)
	}
	stageConfig := sessionFileRecord(sessionConfigSchemas[0].path, []byte(sessionConfigFixture))
	stage.configOwners[sessionConfigSchemas[0].pluginID] = sessionConfigSchemas[0].pluginSHA256
	stage.files = append(stage.files, stageConfig)
	stage.Digest = sessionFilesDigest(stage.files)
	fileInF7Fixture(t, stageRoot, stageConfig.Path, sessionConfigFixture)
	if err := app.verifySessionStage(ctx, stage); err != nil {
		t.Fatal("approved gameplay settings failed stage verification", err)
	}
	fileInF7Fixture(t, stageRoot, stageConfig.Path, "# BepInEx saved\n"+sessionConfigFixture)
	if err := app.verifySessionStage(ctx, stage); err == nil {
		t.Fatal("a staged gameplay config was changed before launch")
	}
	fileInF7Fixture(t, stageRoot, sessionHostDir+"ARCHITECT.dll", string(proposed))
	stage.files = append(stage.files, sessionFileRecord(sessionHostDir+"ARCHITECT.dll", proposed))
	stage.Digest = sessionFilesDigest(stage.files)
	for _, file := range []string{"ARCHITECT_keybinds.json", "CompartmentRecolor_targets.json"} {
		fileInF7Fixture(t, stageRoot, sessionHostDir+file, "{\"local\":true}")
	}
	if err := app.verifySessionStage(ctx, stage); err == nil {
		t.Fatal("runtime settings accepted before launch")
	}
	stage.launched = true
	if err := app.verifySessionStage(ctx, stage); err != nil {
		t.Fatal("runtime settings invalidated the running session", err)
	}
	fileInF7Fixture(t, stageRoot, stageConfig.Path, strings.Replace(sessionConfigFixture, "MaxStackSize = 100", "MaxStackSize = 50", 1))
	if err := app.verifySessionStage(ctx, stage); err == nil {
		t.Fatal("changed gameplay settings failed to invalidate the running session")
	}
	fileInF7Fixture(t, stageRoot, stageConfig.Path, sessionConfigFixture)
	for _, bad := range []string{"not JSON", "[]", strings.Repeat(" ", 65536) + "{}"} {
		fileInF7Fixture(t, stageRoot, sessionHostDir+"ARCHITECT_keybinds.json", bad)
		if err := app.verifySessionStage(ctx, stage); err == nil {
			t.Fatal("invalid generated file accepted")
		}
	}
	fileInF7Fixture(t, stageRoot, sessionHostDir+"ARCHITECT_keybinds.json", "{}")
	fileInF7Fixture(t, stageRoot, path.Join(sessionHostDir, "Unexpected.dll"), string(old))
	stageRoot.Close()
	if err := app.verifySessionStage(ctx, stage); err == nil {
		t.Fatal("an unauthorized staged plugin did not invalidate readiness")
	}
	if err := app.verifyHostSession(ctx, host.Name(), "manual", items, manifest); err != nil {
		t.Fatal(err)
	}
	fileInF7Fixture(t, host, "plugins/OriginalPackage/Example.dll", string(old))
	if err := app.verifyHostSession(ctx, host.Name(), "manual", items, manifest); err == nil {
		t.Fatal("a changed live host file did not invalidate readiness")
	}
	if err := app.removeSessionStage(stage); err != nil {
		t.Fatal(err)
	}
	if err := app.removeSessionStage(rejoined); err != nil {
		t.Fatal(err)
	}
	if err := app.removeSessionStage(sessionStage{Root: guest.Name()}); err == nil {
		t.Fatal("session cleanup accepted the personal mod folder")
	}
}
