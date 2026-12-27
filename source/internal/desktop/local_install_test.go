package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

const localInstallTestSource = "https://www.nexusmods.com/planetcrafter/mods/197"

func localInstallFixture(t *testing.T) (appDir, root string, archive *localArchive) {
	t.Helper()
	appDir, root = t.TempDir(), filepath.Join(t.TempDir(), "BepInEx")
	if err := os.MkdirAll(filepath.Join(root, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	// The archive parser checks that a DLL is managed before passing its bytes here.
	dll := []byte("plugin fixture")
	archive = &localArchive{
		ID:     "architect",
		SHA256: setupDigest(dll),
		Files: map[string][]byte{
			"ARCHITECT.dll":        dll,
			"architect_hud":        []byte("asset fixture"),
			"Presets/Fixture.json": []byte("{}"),
		},
	}
	return appDir, root, archive
}

func TestLocalArchiveInstallAndRemove(t *testing.T) {
	appDir, root, archive := localInstallFixture(t)
	manager := filepath.Join(filepath.Dir(root), "mods.yml")
	if err := os.WriteFile(manager, []byte("[]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := installLocalArchive(appDir, root, localInstallTestSource, archive); err != nil {
		t.Fatal(err)
	}
	if !localArchiveReceiptMatches(appDir, root, localInstallTestSource, archive.ID, archive.SHA256) {
		t.Fatal("installation receipt does not match the reviewed DLL")
	}
	inventory, err := scanModpack(root, nil)
	if err != nil || inventory.files[archive.ID].digest != archive.SHA256 {
		t.Fatalf("archive DLL was not scanned as deployed: %v", err)
	}
	for name, expected := range archive.Files {
		file := filepath.Join(root, localArchiveDestination(archive.ID), "files", name)
		actual, err := os.ReadFile(file)
		if err != nil || string(actual) != string(expected) {
			t.Fatalf("archive member %q did not deploy as reviewed: %v", name, err)
		}
	}
	if err := removeLocalArchive(appDir, root, "https://www.nexusmods.com/planetcrafter/mods/198", archive.ID, archive.SHA256); err == nil {
		t.Fatal("the wrong source was allowed to remove an owned plugin")
	}
	if err := removeLocalArchive(appDir, root, localInstallTestSource, archive.ID, archive.SHA256); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, localArchiveDestination(archive.ID))); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("local package directory still present: %v", err)
	}
	if localArchiveReceiptMatches(appDir, root, localInstallTestSource, archive.ID, archive.SHA256) {
		t.Fatal("the receipt was retained after removal")
	}
	if contents, err := os.ReadFile(manager); err != nil || string(contents) != "[]\n" {
		t.Fatalf("manager metadata changed: %v", err)
	}
}

func TestLocalArchiveInstallRefusesOwnedOrAmbiguousLocations(t *testing.T) {
	appDir, root, archive := localInstallFixture(t)
	existing := filepath.Join(root, "plugins", "ARCHITECT.dll")
	if err := os.WriteFile(existing, []byte("manager deployed"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := installLocalArchive(appDir, root, localInstallTestSource, archive); err == nil {
		t.Fatal("manager-owned copy did not block installation")
	}
	if err := removeLocalArchive(appDir, root, localInstallTestSource, archive.ID, archive.SHA256); err == nil {
		t.Fatal("manager-owned copy did not block removal")
	}
	if got, err := os.ReadFile(existing); err != nil || string(got) != "manager deployed" {
		t.Fatal("manager-owned DLL changed")
	}
	if err := os.Remove(existing); err != nil {
		t.Fatal(err)
	}
	reserved := filepath.Join(root, localArchiveDestination(archive.ID))
	if err := os.Mkdir(reserved, 0700); err != nil {
		t.Fatal(err)
	}
	if err := installLocalArchive(appDir, root, localInstallTestSource, archive); err == nil {
		t.Fatal("existing destination directory did not block installation")
	}
	entries, err := os.ReadDir(reserved)
	if err != nil || len(entries) != 0 {
		t.Fatalf("existing destination changed: %v", err)
	}
	if localArchiveReceiptMatches(appDir, root, localInstallTestSource, archive.ID, archive.SHA256) {
		t.Fatal("failed install left a receipt")
	}
}

func TestLocalArchiveRemovalPreservesChangedAndAddedFiles(t *testing.T) {
	appDir, root, archive := localInstallFixture(t)
	if err := installLocalArchive(appDir, root, localInstallTestSource, archive); err != nil {
		t.Fatal(err)
	}
	payload := filepath.Join(root, localArchiveDestination(archive.ID), "files")
	generated := filepath.Join(payload, "Generated.json")
	if err := os.WriteFile(generated, []byte("player preferences"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := removeLocalArchive(appDir, root, localInstallTestSource, archive.ID, archive.SHA256); !errors.Is(err, errLocalArchiveChanged) {
		t.Fatalf("removal accepted extra data: %v", err)
	}
	if got, err := os.ReadFile(generated); err != nil || string(got) != "player preferences" {
		t.Fatal("additional data changed")
	}
	if err := os.Remove(generated); err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(payload, "architect_hud")
	if err := os.WriteFile(asset, []byte("different bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := removeLocalArchive(appDir, root, localInstallTestSource, archive.ID, archive.SHA256); !errors.Is(err, errLocalArchiveChanged) {
		t.Fatalf("removal accepted a changed asset: %v", err)
	}
	if got, err := os.ReadFile(asset); err != nil || string(got) != "different bytes" {
		t.Fatal("changed file was removed or rewritten")
	}
}

func TestLocalArchiveRemovalRejectsLinkedAsset(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows symlinks require developer mode or elevated permissions")
	}
	appDir, root, archive := localInstallFixture(t)
	if err := installLocalArchive(appDir, root, localInstallTestSource, archive); err != nil {
		t.Fatal(err)
	}
	asset := filepath.Join(root, localArchiveDestination(archive.ID), "files", "architect_hud")
	linkTarget := filepath.Join(t.TempDir(), "other-asset")
	if err := os.Rename(asset, linkTarget); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(linkTarget, asset); err != nil {
		t.Fatal(err)
	}
	if err := removeLocalArchive(appDir, root, localInstallTestSource, archive.ID, archive.SHA256); !errors.Is(err, errLocalArchiveChanged) {
		t.Fatalf("removal accepted a linked asset: %v", err)
	}
	if got, err := os.ReadFile(linkTarget); err != nil || string(got) != "asset fixture" {
		t.Fatal("linked data changed")
	}
}
