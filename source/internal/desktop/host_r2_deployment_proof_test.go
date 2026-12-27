package desktop

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newR2DeploymentProofFixture(t *testing.T, pkg, version string) (*os.Root, string) {
	t.Helper()
	directory := t.TempDir()
	managerRoot := filepath.Join(directory, "ThePlanetCrafter")
	profile := filepath.Join(managerRoot, "profiles", "Reviewed")
	root := filepath.Join(profile, "BepInEx")
	if err := os.MkdirAll(filepath.Join(root, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(profile, "_state"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(profile, "_state", "installation_state.yml"), []byte("currentState: []\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var major, minor, patch int
	if _, err := fmt.Sscanf(version, "%d.%d.%d", &major, &minor, &patch); err != nil {
		t.Fatal(err)
	}
	record := fmt.Sprintf("- name: %s\n  enabled: true\n  installMode: managed\n  versionNumber: {major: %d, minor: %d, patch: %d}\n",
		pkg, major, minor, patch)
	if err := os.WriteFile(filepath.Join(profile, "mods.yml"), []byte(record), 0600); err != nil {
		t.Fatal(err)
	}
	be, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = be.Close() })
	return be, managerRoot
}

func scanR2DeploymentProofFixture(t *testing.T, root *os.Root) ([]packItem, modpackInventory) {
	t.Helper()
	inventory, err := scanModpackWithLinks(root.Name(), nil, false)
	if err != nil || inventory.incomplete || len(inventory.warnings) > 0 {
		t.Fatalf("fixture inventory incomplete: %v %v", err, inventory.warnings)
	}
	items, _, err := nextInitializedPins(nil, inventory)
	if err != nil {
		t.Fatal(err)
	}
	return items, inventory
}

func TestManagerR2DeploymentProofAcceptsOnlyRootBoundLocalReceipt(t *testing.T) {
	root, _ := newR2DeploymentProofFixture(t, "Local-Placeholder", "1.0.0")
	state := t.TempDir()
	const id, source = "example", "https://www.nexusmods.com/planetcrafter/mods/9999"
	dll := localArchiveTestDLL()
	archive := &localArchive{ID: id, SHA256: syncDigest(dll), Files: map[string][]byte{
		"Example.dll": dll, "settings.json": []byte("reviewed asset"),
	}}
	if err := installLocalArchive(state, root.Name(), source, archive); err != nil {
		t.Fatal(err)
	}
	items, inventory := scanR2DeploymentProofFixture(t, root)
	proof, err := attestR2DeployedPlugins(t.Context(), state, root.Name(), "r2modman", nil, items, inventory)
	if err != nil || proof.local != 1 || proof.pruned != 0 {
		t.Fatalf("the verified local package failed proof: %+v, %v", proof, err)
	}
	other, _ := newR2DeploymentProofFixture(t, "Local-Placeholder", "1.0.0")
	for member, data := range archive.Files {
		fileInF7Fixture(t, other, localArchiveDestination(id)+"/files/"+member, string(data))
	}
	otherItems, otherInventory := scanR2DeploymentProofFixture(t, other)
	if _, err := attestR2DeployedPlugins(t.Context(), state, other.Name(), "r2modman", nil, otherItems, otherInventory); err == nil ||
		!strings.Contains(err.Error(), "receipt for example") {
		t.Fatalf("unrelated profile reused the receipt: %v", err)
	}
	fileInF7Fixture(t, root, localArchiveDestination(id)+"/files/settings.json", "modified")
	if _, err := attestR2DeployedPlugins(t.Context(), state, root.Name(), "r2modman", nil, items, inventory); err == nil ||
		!strings.Contains(err.Error(), "receipt for example") {
		t.Fatalf("changed local asset was not rejected: %v", err)
	}
}

func TestManagerR2DeploymentProofRequiresIndependentPrunedBuild(t *testing.T) {
	const name = "supere989-PlanetCrafterPlayerSync"
	bridge := sessionFixtureBridge(t)
	root, manager := newR2DeploymentProofFixture(t, name, DesktopVersion)
	leaf := "plugins/" + name + "/" + bridgeDLL
	fileInF7Fixture(t, root, leaf, string(bridge))
	items, inventory := scanR2DeploymentProofFixture(t, root)
	proof, err := attestR2DeployedPlugins(t.Context(), t.TempDir(), root.Name(), "r2modman", nil, items, inventory)
	if err != nil || proof.pruned != 1 || proof.local != 0 {
		t.Fatalf("the pinned bridge with pruned cache failed proof: %+v, %v", proof, err)
	}
	if err := os.MkdirAll(filepath.Join(manager, "cache", name, DesktopVersion), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := attestR2DeployedPlugins(t.Context(), t.TempDir(), root.Name(), "r2modman", nil, items, inventory); err == nil {
		t.Fatal("an existing invalid cache was silently bypassed")
	}
	loose, _ := newR2DeploymentProofFixture(t, name, DesktopVersion)
	fileInF7Fixture(t, loose, "plugins/"+bridgeDLL, string(bridge))
	items, inventory = scanR2DeploymentProofFixture(t, loose)
	if _, err := attestR2DeployedPlugins(t.Context(), t.TempDir(), loose.Name(), "r2modman", nil, items, inventory); err == nil {
		t.Fatal("an unowned loose bridge was accepted")
	}
	changed, _ := newR2DeploymentProofFixture(t, name, DesktopVersion)
	fileInF7Fixture(t, changed, leaf, string(localArchiveTestDLL()))
	items, inventory = scanR2DeploymentProofFixture(t, changed)
	if _, err := attestR2DeployedPlugins(t.Context(), t.TempDir(), changed.Name(), "r2modman", nil, items, inventory); err == nil ||
		!strings.Contains(err.Error(), "no independent build proof") {
		t.Fatalf("a different DLL in the package directory was not rejected: %v", err)
	}
}

func TestManagerR2DeploymentProofPrunedNexusMenu9RequiresMatchingAssemblies(t *testing.T) {
	archivePath := os.Getenv("PLAYER_SYNC_NEXUS_MENU9_ZIP")
	if archivePath == "" {
		t.Skip("provide the authorized ModConfMenu 9 ZIP")
	}
	archive, err := zip.OpenReader(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	const pkg = "Nexus-ModConfMenu"
	root, _ := newR2DeploymentProofFixture(t, pkg, "9.0.0")
	files := []struct {
		member, deployed string
	}{
		{"BepInEx/plugins/ModConfMenu/ModConfMenu.dll", "plugins/" + pkg + "/ModConfMenu/ModConfMenu.dll"},
		{"BepInEx/plugins/ModConfMenu/ModConfMenu.Addon.dll", "plugins/" + pkg + "/ModConfMenu/ModConfMenu.Addon.dll"},
		{"BepInEx/patchers/ModConfMenu.Patcher.dll", "patchers/" + pkg + "/ModConfMenu.Patcher.dll"},
	}
	for _, file := range files {
		entry, err := archive.Open(file.member)
		if err != nil {
			t.Fatal(err)
		}
		data, readErr := io.ReadAll(io.LimitReader(entry, addonDLLLimit+1))
		closeErr := entry.Close()
		if readErr != nil || closeErr != nil || len(data) > addonDLLLimit {
			t.Fatal("could not read the reviewed menu assembly")
		}
		fileInF7Fixture(t, root, file.deployed, string(data))
	}
	items, inventory := scanR2DeploymentProofFixture(t, root)
	proof, err := attestR2DeployedPlugins(t.Context(), t.TempDir(), root.Name(), "r2modman", nil, items, inventory)
	if err != nil || proof.pruned != 2 {
		t.Fatalf("reviewed wrapped menu package was not verified: %+v, %v", proof, err)
	}
	fileInF7Fixture(t, root, files[2].deployed, "wrong patcher")
	if _, err := attestR2DeployedPlugins(t.Context(), t.TempDir(), root.Name(), "r2modman", nil, items, inventory); err == nil ||
		!strings.Contains(err.Error(), "add-on and patcher could not be verified together") {
		t.Fatalf("different patcher accepted: %v", err)
	}
}
