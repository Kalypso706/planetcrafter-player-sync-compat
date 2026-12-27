package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
)

const (
	friendDropFixtureGUID    = "com.test.frienddrop"
	friendDropFixtureOldDLL  = "plugins/Installed/Sample.dll"
	friendDropFixtureNewDLL  = managerZIPDir + "/sample/Sample.dll"
	friendDropFixtureMenu    = "plugins/Menu/ModConfMenu.dll"
	friendDropFixtureBridge  = "plugins/Bridge/" + bridgeDLL
	friendDropFixtureSetting = "config/" + friendDropFixtureGUID + ".cfg"
	friendDropFixtureValue   = "[General]\nEnabled = false\n"
)

func TestFriendDropZipRejectsPersonalFiles(t *testing.T) {
	pkg := localArchiveTestMember{"plugins/Sample.dll", managerPluginFixture(friendDropFixtureGUID, "Sample", "1.0.0"), 0600}
	icon := localArchiveTestMember{"icon.png", []byte("packaged icon"), 0600}
	manifest := localArchiveTestMember{"manifest.json", []byte(`{"name":"Sample","version_number":"1.0.0","dependencies":[]}`), 0600}
	if review, signed, err := inspectFriendDrop(t.Context(), makeLocalArchiveTestZIP(t, pkg, icon, manifest)); err != nil ||
		signed || review.Version != "1.0.0" {
		t.Fatalf("valid manager ZIP should produce an ordinary mod review: %+v, %t, %v", review, signed, err)
	}
	for _, name := range []string{
		"plugins/config/Private.png", "plugins/keybinds.json", "plugins/Preference.cfg",
		"plugins/Secrets.env", "plugins/LogOutput.log", "plugins/save.bin",
		"plugins/.hidden/secret.png", "plugins/extra.txt",
	} {
		t.Run(name, func(t *testing.T) {
			data := makeLocalArchiveTestZIP(t, pkg, localArchiveTestMember{name, []byte("private"), 0600})
			if _, signed, err := inspectFriendDrop(t.Context(), data); signed || !errors.Is(err, errFriendDropPrivateFiles) {
				t.Fatalf("personal archive member was accepted: signed=%t err=%v", signed, err)
			}
		})
	}
	manifest.data = []byte(`{"name":"Sample","version_number":"1.0.0","otherSettings":{"apiToken":"personal"}}`)
	if _, _, err := inspectFriendDrop(t.Context(), makeLocalArchiveTestZIP(t, pkg, manifest)); !errors.Is(err, errFriendDropPrivateFiles) {
		t.Fatal("a manifest with non-package fields entered the inbox", err)
	}
}

func TestFriendDropPatchUpdatesManagedCopy(t *testing.T) {
	app, prior := newFriendDropPatchApp(t)
	scope := app.modManagerScope()
	zip, expected := friendDropPatchFixtureZIP(t)
	archive, err := inspectManagerZIP(t.Context(), zip)
	if err != nil {
		t.Fatal(err)
	}
	patch := livemodule.FriendPatch{
		PluginID: friendDropFixtureGUID, PreviousSHA256: syncDigest(friendDropPatchOldDLL()),
		Expires: time.Now().Add(time.Hour).Unix(), ZIP: zip,
	}
	app.modManagerMu.Lock()
	app.launchMu.Lock()
	err = app.installVerifiedFriendDropPatch(t.Context(), scope, archive, patch)
	app.launchMu.Unlock()
	app.modManagerMu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	assertFriendDropPatchInstalled(t, app, prior, expected)
}

func TestFriendDropPatchRejectsUnprovenTargets(t *testing.T) {
	const installed = "base"
	old := nativePlugin{ID: friendDropFixtureGUID, File: friendDropFixtureOldDLL, Version: "1.0.0"}
	next := nativePlugin{ID: friendDropFixtureGUID, File: friendDropFixtureNewDLL, Version: "1.0.1"}
	base := nativePackage{
		Key: installed, Plugins: []nativePlugin{old}, Files: map[string]string{old.File: syncDigest(friendDropPatchOldDLL())},
	}
	replacement := nativePackage{Key: "next", Plugins: []nativePlugin{next}}
	snapshot := modManagerSnapshot{
		record: modManagerRecord{Packages: []modManagerSelection{{Key: installed, Enabled: true}}},
		view:   managerView{Packages: []managerPackage{{ID: installed, Enabled: true}}},
	}
	patch := livemodule.FriendPatch{PluginID: friendDropFixtureGUID, PreviousSHA256: base.Files[old.File]}
	if i, plugin, err := friendDropPatchTarget(snapshot, []modManagerPackageEvidence{{pkg: base}}, replacement, patch); err != nil || i != 0 || plugin.ID != old.ID {
		t.Fatalf("valid selected owner did not match: %d %+v %v", i, plugin, err)
	}
	t.Run("different base", func(t *testing.T) {
		other := patch
		other.PreviousSHA256 = syncDigest([]byte("unreviewed base"))
		if _, _, err := friendDropPatchTarget(snapshot, []modManagerPackageEvidence{{pkg: base}}, replacement, other); err == nil {
			t.Fatal("allowed replacement of unsigned base")
		}
	})
	t.Run("same or older build", func(t *testing.T) {
		downgrade := replacement
		downgrade.Plugins = []nativePlugin{next}
		for _, version := range []string{"0.9.0", "1.0.0", "1.0.0.0", "1.0.1-beta"} {
			downgrade.Plugins[0].Version = version
			if _, _, err := friendDropPatchTarget(snapshot, []modManagerPackageEvidence{{pkg: base}}, downgrade, patch); err == nil {
				t.Fatalf("allowed downgrade or ambiguous version %s", version)
			}
		}
	})
	t.Run("unrelated plugins", func(t *testing.T) {
		extra := replacement
		extra.Plugins = append(slices.Clone(replacement.Plugins), nativePlugin{ID: "com.test.second"})
		if _, _, err := friendDropPatchTarget(snapshot, []modManagerPackageEvidence{{pkg: base}}, extra, patch); err == nil {
			t.Fatal("allowed a patch to add a second plugin")
		}
		multi := base
		multi.Plugins = append(slices.Clone(base.Plugins), nativePlugin{ID: "com.test.other"})
		if _, _, err := friendDropPatchTarget(snapshot, []modManagerPackageEvidence{{pkg: multi}}, replacement, patch); err == nil {
			t.Fatal("allowed a patch to remove a second plugin")
		}
	})
	t.Run("ambiguity and protected packages", func(t *testing.T) {
		protected := base
		protected.Files = map[string]string{old.File: base.Files[old.File], "core/BepInEx.dll": "protected"}
		for _, evidence := range [][]modManagerPackageEvidence{
			{},
			{{pkg: base, unknown: true}},
			{{pkg: base}, {pkg: base}},
			{{pkg: protected}},
		} {
			if _, _, err := friendDropPatchTarget(snapshot, evidence, replacement, patch); err == nil {
				t.Fatal("allowed a patch against missing, ambiguous or protected package evidence")
			}
		}
	})
	t.Run("in-game or manager disable", func(t *testing.T) {
		disabled := snapshot
		disabled.view.Packages = []managerPackage{{ID: installed, Enabled: false}}
		if _, _, err := friendDropPatchTarget(disabled, []modManagerPackageEvidence{{pkg: base}}, replacement, patch); err == nil {
			t.Fatal("allowed update of a stopped plugin")
		}
		disabled = snapshot
		disabled.record.Packages = []modManagerSelection{{Key: installed, Enabled: false}}
		if _, _, err := friendDropPatchTarget(disabled, []modManagerPackageEvidence{{pkg: base}}, replacement, patch); err == nil {
			t.Fatal("allowed update of a disabled package")
		}
	})
}

// The runner saves only the public pin and signed fixture. The ephemeral
// signing key stays in this test process.
func TestFriendDropPatchWriteFixture(t *testing.T) {
	dir := os.Getenv("PLAYER_SYNC_TEST_FRIEND_PATCH_WRITE")
	if dir == "" {
		t.Skip("set PLAYER_SYNC_TEST_FRIEND_PATCH_WRITE to a disposable test directory")
	}
	key, err := rsa.GenerateKey(rand.Reader, livemodule.KeyBits)
	if err != nil {
		t.Fatal(err)
	}
	pin, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := friendDropPatchFixtureZIP(t)
	now := time.Now()
	signed, err := livemodule.SignFriendPatch(friendDropFixtureGUID, syncDigest(friendDropPatchOldDLL()), raw, now.Add(time.Hour).Unix(), now, key)
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string][]byte{"public-pin": []byte(base64.StdEncoding.EncodeToString(pin)), "fixture.zip": signed} {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.Write(data)
		if err := errors.Join(err, f.Close()); err != nil {
			t.Fatal(err)
		}
	}
}

// Build the test binary with the fixture's public verification pin. This
// exercises the installed-client signature checks and signed deployment path.
func TestFriendDropPatchSignedDeployment(t *testing.T) {
	file := os.Getenv("PLAYER_SYNC_TEST_FRIEND_PATCH_READ")
	if file == "" {
		t.Skip("set PLAYER_SYNC_TEST_FRIEND_PATCH_READ and link the fixture public pin")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	review, signed, err := inspectFriendDrop(t.Context(), data)
	if err != nil || !signed || review.Digest != syncDigest(data) || review.Version != "1.0.1" {
		t.Fatalf("signed fixture review failed: %+v, %t, %v", review, signed, err)
	}
	app, prior := newFriendDropPatchApp(t)
	scope := app.modManagerScope()
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	if wait, err := app.applyFriendDropPatch(t.Context(), scope, data); !wait || err != nil {
		t.Fatalf("update should wait for game exit: %t, %v", wait, err)
	}
	if current, _, err := app.readModManagerPointer(t.Context(), scope); err != nil || current.Profile != filepath.Base(filepath.Dir(prior.Root)) {
		t.Fatal("the selected profile changed while the game was open", err)
	}
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if wait, err := app.applyFriendDropPatch(ctx, scope, data); wait || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled transfer was not stopped: %t %v", wait, err)
	}
	if wait, err := app.applyFriendDropPatch(t.Context(), profileInventoryScope{}, data); wait || err == nil {
		t.Fatalf("stale profile was not refused: %t %v", wait, err)
	}
	if wait, err := app.applyFriendDropPatch(t.Context(), scope, data); wait || err != nil {
		t.Fatalf("automatic signed deployment failed: %t %v", wait, err)
	}
	_, expected := friendDropPatchFixtureZIP(t)
	assertFriendDropPatchInstalled(t, app, prior, expected)
	if wait, err := app.applyFriendDropPatch(t.Context(), scope, data); wait || err == nil {
		t.Fatalf("replaying old-base update was not refused: %t %v", wait, err)
	}
}

func assertFriendDropPatchInstalled(t *testing.T, app *App, prior nativeProfile, expected []byte) {
	t.Helper()
	record, _, err := app.readModManagerPointer(t.Context(), app.modManagerScope())
	if err != nil {
		t.Fatal(err)
	}
	profile, err := app.openModManagerProfile(t.Context(), record)
	if err != nil || profile.Root == prior.Root || len(record.Packages) != 4 {
		t.Fatalf("patch must select a new verified profile with the same number of packages: %+v %v", profile, err)
	}
	root := openModManagerPackageFixture(t, profile.Root)
	for name, want := range map[string][]byte{
		friendDropFixtureNewDLL:  expected,
		friendDropFixtureSetting: []byte(friendDropFixtureValue),
		friendDropFixtureMenu:    friendDropPatchMenuDLL(),
		friendDropFixtureBridge:  sessionFixtureBridge(t),
	} {
		raw, err := root.ReadFile(name)
		if err != nil || !bytes.Equal(raw, want) {
			t.Fatalf("unexpected file after update %s: %v", name, err)
		}
	}
	if _, err := root.Lstat(friendDropFixtureOldDLL); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("old plugin still present in the updated profile")
	}
	old := openModManagerPackageFixture(t, prior.Root)
	if raw, err := old.ReadFile(friendDropFixtureOldDLL); err != nil || !bytes.Equal(raw, friendDropPatchOldDLL()) {
		t.Fatal("previous profile's plugin changed", err)
	}
}

func newFriendDropPatchApp(t *testing.T) (*App, nativeProfile) {
	t.Helper()
	app := newModManagerTestApp(t)
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	scope := app.modManagerScope()
	root := openModManagerPackageFixture(t, scope.root)
	writeSessionLoaderFixture(t, root)
	fileInF7Fixture(t, root, friendDropFixtureSetting, friendDropFixtureValue)
	loader, err := readSessionLoader(t.Context(), scope.root, "manual")
	if err != nil {
		t.Fatal(err)
	}
	if err := openVortexPreparationDestination(app.dir); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(app.dir, "Managed")
	var packages []nativePackage
	for label, files := range map[string]nativeFiles{
		"BepInEx": loader,
		"Sample":  {friendDropFixtureOldDLL: friendDropPatchOldDLL()},
		"Menu":    {friendDropFixtureMenu: friendDropPatchMenuDLL()},
		"Bridge":  {friendDropFixtureBridge: sessionFixtureBridge(t)},
	} {
		pkg, err := modManagerSourcePackage(t.Context(), label, files)
		if err != nil {
			t.Fatal(err)
		}
		if err := storeVerifiedNativePackage(t.Context(), home, pkg, files); err != nil {
			t.Fatal(err)
		}
		packages = append(packages, pkg)
	}
	profile, err := app.createModManagerSnapshot(t.Context(), scope.root, "Patch fixture", packages, nativeProfile{})
	if err != nil {
		t.Fatal(err)
	}
	record := modManagerRecord{Schema: 1, Profile: filepath.Base(filepath.Dir(profile.Root))}
	for _, key := range profile.Keys {
		record.Packages = append(record.Packages, modManagerSelection{Key: key, Enabled: true})
	}
	if err := app.publishModManagerPointer(t.Context(), scope, "", record); err != nil {
		t.Fatal(err)
	}
	return app, profile
}

func friendDropPatchFixtureZIP(t *testing.T) ([]byte, []byte) {
	t.Helper()
	dll := managerPluginFixture(friendDropFixtureGUID, "Sample", "1.0.1")
	return makeLocalArchiveTestZIP(t, localArchiveTestMember{"plugins/Sample.dll", dll, 0600}), dll
}

func friendDropPatchOldDLL() []byte {
	return managerPluginFixture(friendDropFixtureGUID, "Sample", "1.0.0")
}

func friendDropPatchMenuDLL() []byte {
	return managerPluginFixture("modconfmenu", "Menu", "1.0.0")
}
