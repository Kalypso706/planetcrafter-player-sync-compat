//go:build linux

package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// TestModManagerLinuxProfile uses a real r2modman profile as a read-only source.
// The monitor state, archives and all edits live in the test's temporary directory.
func TestModManagerLinuxProfile(t *testing.T) {
	source := os.Getenv("PLAYER_SYNC_TEST_MOD_MANAGER_LINUX_ROOT")
	if source == "" {
		t.Skip("set PLAYER_SYNC_TEST_MOD_MANAGER_LINUX_ROOT to the test profile's BepInEx directory")
	}
	if !filepath.IsAbs(source) || filepath.Base(source) != "BepInEx" {
		t.Fatal("the test source must be an absolute BepInEx directory")
	}
	root := openLinuxManagerFixture(t, source)
	defer root.Close()
	before, err := linuxManagerSourceHashes(root)
	if err != nil {
		t.Fatal(err)
	}
	// Reopen the source during cleanup to check its final on-disk contents,
	// including after a failed action.
	t.Cleanup(func() {
		fresh, err := openLocalInstallRoot(source)
		if err != nil {
			t.Errorf("reopen r2modman source: %v", err)
			return
		}
		defer fresh.Close()
		after, err := linuxManagerSourceHashes(fresh)
		if err != nil || !maps.Equal(before, after) {
			t.Errorf("r2modman's source files or selections changed during the test: %v", err)
		}
	})

	state := t.TempDir()
	options := Options{Dir: state, Root: source, Server: "http://127.0.0.1:1", Address: "127.0.0.1:48120"}
	app := linuxManagerTestApp(t, options)
	app.config.Managers[app.config.Root] = "r2modman"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	scope := app.profileInventoryScopeLocked()
	handler := app.Handler()
	get := func() managerView {
		t.Helper()
		return linuxManagerView(t, linuxManagerHTTP(app, handler, http.MethodGet, "", nil))
	}
	post := func(current managerView, action, id, value string) managerView {
		t.Helper()
		return linuxManagerView(t, linuxManagerPost(t, app, handler, managerRequest{
			Action: action, Revision: current.Revision, ID: id, Value: value,
		}))
	}

	view := get()
	if view.Prepared || view.Revision == "" {
		t.Fatal("fresh local state must offer to prepare a profile copy")
	}
	view = post(view, "prepare", "", "")
	if !view.Prepared || len(view.Packages) < 10 {
		t.Fatalf("expected the test library to produce a Manager copy, got %d packages", len(view.Packages))
	}
	autoMine := linuxManagerPackage(t, view, "AutoMine.dll")
	if !autoMine.Enabled {
		t.Fatal("AutoMine should be enabled in the test profile")
	}
	dependency := linuxManagerPost(t, app, handler, managerRequest{
		Action: "disable", Revision: view.Revision, ID: autoMine.ID,
	})
	if dependency.Code != http.StatusConflict {
		t.Fatalf("disabling Meteor Pickup's AutoMine dependency returned HTTP %d, want 409", dependency.Code)
	}
	arm := linuxManagerPackage(t, view, "ExtraArmLength.dll")
	if arm.Protected || !arm.Enabled {
		t.Fatal("Extra Arm Length should be an enabled, editable package")
	}
	view = post(view, "disable", arm.ID, "")
	if linuxManagerPackage(t, view, "ExtraArmLength.dll").Enabled {
		t.Fatal("Extra Arm Length is still enabled after disabling it")
	}
	profile := linuxManagerOwnedProfile(t, app, scope)
	stopped, _, err := readModManagerStopped(t.Context(), profile.Root)
	if err != nil || !stopped["com.lukev.extraarmlength"] {
		t.Fatalf("the desktop switch did not update F7's disabled list: %v", err)
	}
	view = post(view, "enable", arm.ID, "")
	if !linuxManagerPackage(t, view, "ExtraArmLength.dll").Enabled {
		t.Fatal("Extra Arm Length remained disabled after re-enabling it")
	}
	profile = linuxManagerOwnedProfile(t, app, scope)
	stopped, _, err = readModManagerStopped(t.Context(), profile.Root)
	if err != nil || stopped["com.lukev.extraarmlength"] {
		t.Fatalf("re-enabling Extra Arm Length did not clear F7's disabled list: %v", err)
	}

	interval := linuxManagerSetting(t, view, "AutoMine", "IntervalCheck")
	initialInterval := interval.Value
	if initialInterval != "true" && initialInterval != "false" {
		t.Fatal("AutoMine interval control is not a Boolean")
	}
	changedInterval := "true"
	if initialInterval == "true" {
		changedInterval = "false"
	}
	app.gameOpen, app.gameState = true, "running"
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	busy := get()
	if !busy.Busy || busy.CanPlay {
		t.Fatal("the mod manager offered launch or editing while the game was running")
	}
	blocked := linuxManagerPost(t, app, handler, managerRequest{
		Action: "set", Revision: busy.Revision, ID: interval.ID, Value: changedInterval,
	})
	if blocked.Code != http.StatusConflict {
		t.Fatalf("setting edit while game is running returned HTTP %d, want 409", blocked.Code)
	}
	app.gameOpen, app.gameState = false, "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	beforeEdit := view.Revision
	view = post(view, "set", interval.ID, changedInterval)
	if got := linuxManagerSetting(t, view, "AutoMine", "IntervalCheck").Value; got != changedInterval {
		t.Fatalf("interval setting readback = %q, want %q", got, changedInterval)
	}
	stale := linuxManagerPost(t, app, handler, managerRequest{
		Action: "set", Revision: beforeEdit, ID: interval.ID, Value: initialInterval,
	})
	if stale.Code != http.StatusConflict {
		t.Fatalf("stale setting edit returned HTTP %d, want 409", stale.Code)
	}

	quickStore := linuxManagerSetting(t, view, "Quick Store", "StoreItemsKey")
	scanner := linuxManagerSetting(t, view, "Resource Scan", "ToggleScanningKey")
	if quickStore.Category != "binding" || scanner.Category != "binding" || quickStore.Value == scanner.Value {
		t.Fatal("the source fixture must have distinct Quick Store and Resource Scan bindings")
	}
	view = post(view, "set", quickStore.ID, scanner.Value)
	if got := linuxManagerSetting(t, view, "Quick Store", "StoreItemsKey"); got.Value != scanner.Value || got.Status != "conflict" {
		t.Fatalf("shared gameplay binding was not detected as a conflict. Status %q", got.Status)
	}
	view = post(view, "set", quickStore.ID, quickStore.Value)
	if got := linuxManagerSetting(t, view, "Resource Scan", "ToggleScanningKey"); got.Status == "conflict" {
		t.Fatal("the original Resource Scan binding still reports the resolved conflict")
	}

	archive, pluginDigest := linuxManagerFixtureZIP(t, root, "plugins/Nexus-ExtraArmLength/ExtraArmLength.dll")
	const localControls = "plugins/PlayerSync-Local-architect/files/ARCHITECT_keybinds.json"
	sourceBindings, err := sessionSourceFile(t.Context(), root, nil, localControls, managerArchitectKeybindLimit)
	if err != nil {
		t.Fatal("read the test profile's ARCHITECT settings", err)
	}
	previous := linuxManagerOwnedProfile(t, app, scope)
	previousRoot := openLinuxManagerFixture(t, previous.Root)
	defer previousRoot.Close()
	initialBindings, err := sessionSourceFile(t.Context(), previousRoot, nil, localControls, managerArchitectKeybindLimit)
	if err != nil || !bytes.Equal(initialBindings, sourceBindings) {
		t.Fatal("the first managed copy did not preserve private ARCHITECT settings", err)
	}
	for _, key := range previous.Keys {
		packageRoot := openLinuxManagerFixture(t, filepath.Join(state, "Managed", "packages", key))
		_, err := packageRoot.Lstat(localControls)
		packageRoot.Close()
		if !errors.Is(err, fs.ErrNotExist) {
			t.Fatal("private ARCHITECT settings leaked into the package cache")
		}
	}
	// Reproduce a saved in-game binding change on the disposable profile.
	updatedBindings := []byte(`{"SD_Activate":{"kb":"F3","controller":"LeftShoulder"}}`)
	if err := previousRoot.WriteFile(localControls, updatedBindings, 0600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := app.modManagerRuntimeProof(t.Context(), previous); err != nil {
		t.Fatal("a valid local binding change invalidated runtime proof", err)
	}
	view = get()
	view = post(view, "remove", arm.ID, "")
	if _, exists := findLinuxManagerPackage(view, "ExtraArmLength.dll"); exists {
		t.Fatal("removal left ExtraArmLength in the managed profile")
	}
	view = linuxManagerZIPRequest(t, app, handler, view.Revision, "review", "", archive)
	if view.Review == nil || view.Review.Digest != syncDigest(archive) {
		t.Fatal("ZIP review did not return the exact uploaded archive digest")
	}
	view = linuxManagerZIPRequest(t, app, handler, view.Revision, "install", view.Review.Digest, archive)
	if !linuxManagerPackage(t, view, "ExtraArmLength.dll").Enabled {
		t.Fatal("the archived DLL was installed but not enabled")
	}
	profile = linuxManagerOwnedProfile(t, app, scope)
	owned := openLinuxManagerFixture(t, profile.Root)
	defer owned.Close()
	carriedBindings, err := sessionSourceFile(t.Context(), owned, nil, localControls, managerArchitectKeybindLimit)
	if err != nil || !bytes.Equal(carriedBindings, updatedBindings) {
		t.Fatal("a package removal and installation discarded the user's private bindings", err)
	}
	oldBindings, err := sessionSourceFile(t.Context(), previousRoot, nil, localControls, managerArchitectKeybindLimit)
	if err != nil || !bytes.Equal(oldBindings, updatedBindings) {
		t.Fatal("rebuilding the profile changed the previous copy's settings", err)
	}
	inventory, err := scanModpack(profile.Root, nil)
	if err != nil || inventory.files[modpackID("ExtraArmLength.dll")].digest != pluginDigest {
		t.Fatalf("managed ZIP installation did not retain the source DLL digest: %v", err)
	}

	// Reproduce a BepInEx setting update in the private runtime tree and
	// reopen the app to prove it observes the same files as ModConfMenu.
	cfg := "config/aedenthorn.AutoMine.cfg"
	body, err := sessionSourceFile(t.Context(), owned, nil, cfg, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	needle := []byte("IntervalCheck = " + changedInterval)
	if bytes.Count(body, needle) != 1 {
		t.Fatal("desktop edit was not carried forward into the current game profile")
	}
	body = bytes.Replace(body, needle, []byte("IntervalCheck = "+initialInterval), 1)
	if err := owned.WriteFile(cfg, body, 0600); err != nil {
		t.Fatal(err)
	}
	beforeReopen := view.Revision
	app = linuxManagerTestApp(t, options)
	handler = app.Handler()
	view = get()
	if !view.Prepared || view.Revision == beforeReopen ||
		linuxManagerSetting(t, view, "AutoMine", "IntervalCheck").Value != initialInterval {
		t.Fatal("reopening the manager did not reconcile the runtime configuration edit")
	}
	_ = linuxManagerPackage(t, view, "ExtraArmLength.dll")
	t.Logf("Prepared and reopened %d packages, verified settings and binding conflict resolution, and round-tripped a ZIP. Compared %d source files", len(view.Packages), len(before))
}

func linuxManagerTestApp(t *testing.T, options Options) *App {
	t.Helper()
	app, err := New(options)
	if err != nil {
		t.Fatal(err)
	}
	app.gameOpen, app.gameState = false, "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		t.Error("this test must never dispatch Steam")
		return errors.New("Steam is disabled in this test")
	}
	return app
}

func openLinuxManagerFixture(t *testing.T, path string) *os.Root {
	t.Helper()
	root, err := openLocalInstallRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func linuxManagerOwnedProfile(t *testing.T, app *App, scope profileInventoryScope) nativeProfile {
	t.Helper()
	record, _, err := app.readModManagerPointer(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	profile, err := app.openModManagerProfile(t.Context(), record)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(app.dir, "Managed", "profiles")
	relative, err := filepath.Rel(home, profile.Root)
	if err != nil || !filepath.IsLocal(relative) || filepath.Base(relative) != "BepInEx" {
		t.Fatal("unsafe managed path in disposable state")
	}
	return profile
}

func linuxManagerHTTP(app *App, handler http.Handler, method, contentType string, data []byte) *httptest.ResponseRecorder {
	origin := "http://" + app.address
	req := httptest.NewRequest(method, origin+"/api/mod-manager", bytes.NewReader(data))
	req.Header.Set("Origin", origin)
	req.Header.Set("X-CSRF-Token", app.csrf)
	req.Header.Set("Content-Type", contentType)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func linuxManagerPost(t *testing.T, app *App, handler http.Handler, request managerRequest) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return linuxManagerHTTP(app, handler, http.MethodPost, "application/json", raw)
}

func linuxManagerView(t *testing.T, response *httptest.ResponseRecorder) managerView {
	t.Helper()
	var view managerView
	if response.Code != http.StatusOK {
		var problem result
		_ = json.Unmarshal(response.Body.Bytes(), &problem)
		t.Fatalf("mod manager returned HTTP %d: %s", response.Code, problem.Error)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	return view
}

func findLinuxManagerPackage(view managerView, dll string) (managerPackage, bool) {
	for _, p := range view.Packages {
		if slices.ContainsFunc(p.Files, func(file string) bool {
			return strings.EqualFold(filepath.Base(file), dll)
		}) {
			return p, true
		}
	}
	return managerPackage{}, false
}

func linuxManagerPackage(t *testing.T, view managerView, dll string) managerPackage {
	t.Helper()
	p, ok := findLinuxManagerPackage(view, dll)
	if !ok {
		t.Fatalf("the package list has no entry for %s", dll)
	}
	return p
}

func linuxManagerSetting(t *testing.T, view managerView, mod, key string) managerSetting {
	t.Helper()
	normalize := func(s string) string { return strings.ReplaceAll(strings.ToLower(s), " ", "") }
	for _, setting := range view.Settings {
		if setting.Key == key && strings.HasSuffix(normalize(setting.Mod), normalize(mod)) {
			return setting
		}
	}
	t.Fatalf("the profile has no setting %s in %s", key, mod)
	return managerSetting{}
}

func linuxManagerFixtureZIP(t *testing.T, source *os.Root, member string) ([]byte, string) {
	t.Helper()
	dll, err := sessionSourceFile(t.Context(), source, nil, member, maxLocalZIPFileBytes)
	if err != nil {
		t.Fatal(err)
	}
	var data bytes.Buffer
	zipWriter := zip.NewWriter(&data)
	file, err := zipWriter.Create(filepath.Base(member))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(dll); err != nil {
		t.Fatal(err)
	}
	if err := zipWriter.Close(); err != nil {
		t.Fatal(err)
	}
	return data.Bytes(), syncDigest(dll)
}

func linuxManagerZIPRequest(t *testing.T, app *App, handler http.Handler, rev, action, digest string, archive []byte) managerView {
	t.Helper()
	var data bytes.Buffer
	writer := multipart.NewWriter(&data)
	fields := map[string]string{"action": action, "revision": rev}
	if digest != "" {
		fields["digest"] = digest
	}
	for key, value := range fields {
		if err := writer.WriteField(key, value); err != nil {
			t.Fatal(err)
		}
	}
	file, err := writer.CreateFormFile("file", "ExtraArmLength.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(archive); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return linuxManagerView(t, linuxManagerHTTP(app, handler, http.MethodPost, writer.FormDataContentType(), data.Bytes()))
}

func linuxManagerSourceHashes(source *os.Root) (map[string]string, error) {
	profile, err := openLocalInstallRoot(filepath.Dir(source.Name()))
	if err != nil {
		return nil, err
	}
	defer profile.Close()
	hashes := make(map[string]string)
	track := func(root *os.Root, member string) error {
		info, err := root.Lstat(member)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > 256<<20 {
			return fmt.Errorf("source member is not a bounded regular file: %s", member)
		}
		file, err := root.Open(member)
		if err != nil {
			return err
		}
		defer file.Close()
		digest := sha256.New()
		size, err := io.Copy(digest, io.LimitReader(file, info.Size()+1))
		if err != nil || size != info.Size() {
			return fmt.Errorf("source member could not be read consistently: %s", member)
		}
		hashes[member] = hex.EncodeToString(digest.Sum(nil))
		return nil
	}
	if err := track(profile, "mods.yml"); err != nil {
		return nil, err
	}
	for _, folder := range []string{"core", "plugins", "patchers", "config"} {
		if err := fs.WalkDir(source.FS(), folder, func(name string, entry fs.DirEntry, err error) error {
			if err != nil || entry.IsDir() {
				return err
			}
			if len(hashes) >= 12_000 {
				return errors.New("source profile exceeds the supported test inventory size")
			}
			return track(source, name)
		}); err != nil {
			return nil, err
		}
	}
	return hashes, nil
}
