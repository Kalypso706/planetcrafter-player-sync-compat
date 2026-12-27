package desktop

import (
	"bytes"
	"encoding/json"
	"os"
	"path"
	"strconv"
	"strings"
	"testing"
)

// This opt-in integration test reads the supplied BepInEx deployment. It
// substitutes the newly embedded bridge and uses only disposable roots for
// both sides. No game process, Steam account or live writes are involved.
func TestSessionStageDeployedHostFixture(t *testing.T) {
	checkDeployedHostFixture(t, "PLAYER_SYNC_TEST_HOST_ROOT", 40)
}

func TestSessionStageVortexCloneFixture(t *testing.T) {
	checkDeployedHostFixture(t, "PLAYER_SYNC_TEST_VORTEX_CLONE_ROOT", 36)
}

func checkDeployedHostFixture(t *testing.T, variable string, expectedDLLs int) {
	t.Helper()
	source := os.Getenv(variable)
	if source == "" {
		t.Skipf("set %s to the recorded %d-DLL BepInEx deployment", variable, expectedDLLs)
	}
	bundle, err := verifiedBundledBridge()
	if err != nil || bundle.Version != DesktopVersion {
		t.Fatal("this test requires the new verified bridge embedded in the desktop build")
	}
	ctx := t.Context()
	installed, err := os.OpenRoot(source)
	if err != nil {
		t.Fatal("could not open the read-only host fixture")
	}
	defer installed.Close()
	inventory, err := scanModpackWithLinks(source, nil, false)
	if err != nil || inventory.incomplete || len(inventory.files) != expectedDLLs {
		t.Fatalf("expected the recorded %d-DLL host inventory, got %d files", expectedDLLs, len(inventory.files))
	}

	host, guest := temporaryRoot(t), temporaryRoot(t)
	// The disposable host copies selected payloads, so it does not have the
	// original Player Sync installation receipts. Keep imported packages'
	// relative files together without impersonating the receipt-owned folder.
	fixturePath := func(name string) string {
		if rest, local := strings.CutPrefix(name, "plugins/PlayerSync-Local-"); local {
			return "plugins/Fixture-Package-" + rest
		}
		return name
	}
	var items []packItem
	for _, id := range sortedModpackIDs(inventory.files) {
		file := inventory.files[id]
		data, err := sessionSourceFile(ctx, installed, nil, file.path, addonDLLLimit)
		if err != nil || syncDigest(data) != file.digest {
			t.Fatalf("deployed mod %s could not be verified", id)
		}
		if id == modpackID(bridgeDLL) {
			data = bundle.DLL
		}
		fileInF7Fixture(t, host, fixturePath(file.path), string(data))
		items = append(items, packItem{ID: id, Role: "required", SHA256: syncDigest(data)})
	}
	assetFiles := make(map[string]sessionFile)
	copyAsset := func(source, dest string, limit int64, expected string) error {
		data, err := sessionSourceFile(ctx, installed, nil, source, limit)
		if err != nil {
			return err
		}
		if expected != "" && syncDigest(data) != expected {
			t.Fatalf("deployed asset %s differs from the reviewed build", dest)
		}
		fileInF7Fixture(t, host, fixturePath(source), string(data))
		if sessionPluginAssetForPath(dest) != nil {
			assetFiles[dest] = sessionFileRecord(dest, data)
		}
		return nil
	}
	for _, id := range sortedModpackIDs(inventory.files) {
		file := inventory.files[id]
		if err := collectSessionPluginAssets(installed, id, file.path, file.digest, copyAsset); err != nil {
			t.Fatalf("could not prepare %s assets: %v", id, err)
		}
	}
	if err := collectSessionMenuSidecars(installed, path.Dir(inventory.files["modconfmenu"].path), copyAsset); err != nil {
		t.Fatal("could not prepare the deployed ModConfMenu assets")
	}
	if err := collectSessionMenuPatcher(installed, sessionMenuExpectedPatcher(inventory.files["modconfmenu"].digest), copyAsset); err != nil {
		t.Fatal("could not prepare the deployed ModConfMenu patcher")
	}

	const privateControl = "[Unreviewed]\nPrivateFixture = synthetic-private-value\n"
	reviewedConfigs := 0
	for i := range sessionConfigSchemas {
		base := &sessionConfigSchemas[i]
		schema := sessionConfigForBuild(base.path, inventory.files[base.pluginID].digest)
		if schema == nil {
			continue
		}
		data, err := sessionSourceFile(ctx, installed, nil, schema.path, sessionConfigLimit)
		if err != nil {
			t.Fatalf("expected the deployed BepInEx config for %s", schema.pluginID)
		}
		canonical, err := canonicalSessionConfig(schema, data)
		if err != nil {
			t.Fatalf("deployed gameplay settings for %s failed review: %v", schema.pluginID, err)
		}
		fileInF7Fixture(t, host, schema.path, string(canonical)+privateControl)
		reviewedConfigs++
	}
	loader, err := readSessionLoader(ctx, source, "manual")
	if err != nil {
		t.Fatal("could not verify the deployed loader fixture")
	}
	for name, data := range loader {
		fileInF7Fixture(t, guest, name, string(data))
	}
	if os.Getenv("PLAYER_SYNC_TEST_HOST_LAUNCH") == "1" {
		t.Run("RepairAndLaunch", func(t *testing.T) {
			exerciseHostDeployment(t, source, host, loader, items)
		})
	}
	baseSetting := sessionConfigSchemas[0].path
	fileInF7Fixture(t, guest, baseSetting, privateControl)

	app := newPackExchangeTestApp(t, guest.Name())
	manifest, downloads, err := app.snapshotHostSession(ctx, host.Name(), "manual", items)
	if err != nil {
		t.Fatalf("could not produce the approved deployment manifest: %v", err)
	}
	var pluginDLLs, companions, configs, patchers, menuFonts, pluginAssets int
	for _, f := range manifest.Files {
		switch {
		case f.Path == sessionMenuPatcher:
			patchers++
		case sessionPluginAssetForPath(f.Path) != nil:
			pluginAssets++
		case sessionConfigForPath(f.Path) != nil:
			configs++
			if path.Ext(f.Path) != ".cfg" || bytes.Contains(downloads[f.SHA256], []byte("PrivateFixture")) {
				t.Fatal("gameplay settings did not project to the expected BepInEx config")
			}
		case strings.HasPrefix(f.Path, sessionMenuDir+"fonts/"):
			menuFonts++
		case strings.HasPrefix(f.Path, "plugins/") && strings.EqualFold(path.Ext(f.Path), ".dll"):
			pluginDLLs++
			if sessionCompanionForMenu(f, sessionMenuMainDigest(manifest.Files)) {
				companions++
			}
		}
	}
	if pluginDLLs != expectedDLLs || companions != 2 || len(steamInviteHashes(manifest.Files)) != expectedDLLs-2 {
		t.Fatalf("expected %d approved plugin DLLs, 2 companions and %d loaded plugin digests, got %d / %d / %d", expectedDLLs, expectedDLLs-2,
			pluginDLLs, companions, len(steamInviteHashes(manifest.Files)))
	}
	if expectedDLLs == 36 && pluginAssets != 26 {
		t.Fatalf("expected all 26 reviewed plugin assets in the Vortex clone, got %d", pluginAssets)
	}
	if configs != reviewedConfigs || patchers != 1 || menuFonts == 0 {
		t.Fatalf("expected %d config files, the reviewed patcher and a menu font, got %d / %d / %d",
			reviewedConfigs, configs, patchers, menuFonts)
	}
	if pluginAssets == 0 || pluginAssets != len(assetFiles) {
		t.Fatalf("expected %d reviewed plugin assets, got %d", len(assetFiles), pluginAssets)
	}
	t.Run("FastPathChecksPluginAssets", func(t *testing.T) {
		pins := steamInviteRequiredPlugins(manifest)
		if err := app.verifyHostSession(t.Context(), host.Name(), "manual", pins, manifest); err != nil {
			t.Fatalf("an identical installation with the reviewed assets could not be verified: %v", err)
		}
		for _, name := range []string{"wall_corridors", "Presets/CompartmentRecolor_DeepOchre.json"} {
			t.Run(name, func(t *testing.T) {
				asset := sessionPluginAssetForPath(sessionHostDir + name)
				source := fixturePath(path.Join(path.Dir(inventory.files[asset.pluginID].path), asset.leaf))
				fileInF7Fixture(t, host, source, "changed asset")
				t.Cleanup(func() { fileInF7Fixture(t, host, source, string(downloads[asset.sha])) })
				if err := app.verifyHostSession(t.Context(), host.Name(), "manual", pins, manifest); err == nil {
					t.Fatal("a changed plugin asset passed matching installation checks")
				}
			})
		}
	})
	t.Run("FastPathChecksReviewedPatcher", func(t *testing.T) {
		pins := steamInviteRequiredPlugins(manifest)
		if err := app.verifyHostSession(t.Context(), host.Name(), "manual", pins, manifest); err != nil {
			t.Fatalf("an identical installation with the reviewed patcher could not be verified: %v", err)
		}
		patcherPath := sessionMenuPatcher
		if _, err := host.Stat(patcherPath); os.IsNotExist(err) {
			patcherPath = "patchers/Nexus-ModConfMenu/ModConfMenu.Patcher.dll"
		}
		fileInF7Fixture(t, host, patcherPath, "changed patcher")
		if err := app.verifyHostSession(t.Context(), host.Name(), "manual", pins, manifest); err == nil {
			t.Fatal("a changed patcher passed the matching installation check")
		}
	})
	stage, err := app.prepareSessionStage(ctx, guest.Name(), "manual", manifest, nil, downloads, nil)
	if err != nil {
		t.Fatalf("guest staging failed: %v", err)
	}
	staged, err := os.OpenRoot(stage.Root)
	if err != nil {
		t.Fatal("could not read the disposable guest stage")
	}
	defer staged.Close()
	for _, file := range assetFiles {
		stagedAsset, err := sessionSourceFile(ctx, staged, nil, file.Path, file.Size)
		if err != nil || !file.matches(stagedAsset) {
			t.Fatalf("the staged asset %s did not match its reviewed bytes", file.Path)
		}
	}
	cached, _, err := app.sessionCachePlan(ctx, manifest)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range assetFiles {
		if !file.matches(cached[file.SHA256]) {
			t.Fatalf("the verified cache did not supply %s", file.Path)
		}
	}
	for _, name := range []string{"ARCHITECT_keybinds.json", "CompartmentRecolor_targets.json"} {
		sourceName := path.Join(path.Dir(inventory.files["architect"].path), name)
		data, err := sessionSourceFile(ctx, installed, nil, sourceName, 64<<10)
		if err != nil {
			t.Fatal("expected the two startup-generated ARCHITECT JSON fixtures")
		}
		shape := anonymousSessionJSONShape(t, data)
		fileInF7Fixture(t, staged, sessionHostDir+name, string(shape))
	}
	if err := app.verifySessionStage(ctx, stage); err == nil {
		t.Fatal("generated settings were accepted before launch")
	}
	stage.launched = true
	for _, file := range manifest.Files {
		if sessionConfigForPath(file.Path) == nil {
			continue
		}
		fileInF7Fixture(t, staged, file.Path, "# BepInEx saved settings\r\n"+
			strings.ReplaceAll(string(downloads[file.SHA256])+privateControl, "\n", "\r\n"))
	}
	if err := app.verifySessionStage(ctx, stage); err != nil {
		t.Fatalf("generated local files or rewritten config invalidated the launched stage: %v", err)
	}
	saved, err := guest.ReadFile(baseSetting)
	if err != nil || string(saved) != privateControl {
		t.Fatal("temporary gameplay settings changed the guest's base profile")
	}
}

// Reuse the deployed object's structure without retaining user setting names
// or values in the disposable runtime.
func anonymousSessionJSONShape(t *testing.T, data []byte) []byte {
	t.Helper()
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}), &fields); err != nil || len(fields) == 0 {
		t.Fatal("the startup fixture is not a populated JSON object")
	}
	synthetic := make(map[string]json.RawMessage, len(fields))
	i := 0
	for _, raw := range fields {
		var value string
		switch bytes.TrimSpace(raw)[0] {
		case '[':
			value = "[]"
		case '{':
			value = "{}"
		case '"':
			value = `""`
		case 't', 'f':
			value = "false"
		case 'n':
			value = "null"
		default:
			value = "0"
		}
		synthetic["field"+strconv.Itoa(i)] = json.RawMessage(value)
		i++
	}
	result, err := json.Marshal(synthetic)
	if err != nil {
		t.Fatal("could not serialize the anonymous JSON fixture")
	}
	return result
}
