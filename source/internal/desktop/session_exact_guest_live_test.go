package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestSessionExactGuestLocalMenu replays the guest's installed-file check.
// The manifest here comes from a trusted local fixture, never a captured ticket.
func TestSessionExactGuestLocalMenu(t *testing.T) {
	root := os.Getenv("PLAYER_SYNC_TEST_LOCAL_MENU_GUEST")
	if root == "" {
		t.Skip("set PLAYER_SYNC_TEST_LOCAL_MENU_GUEST to the fixture BepInEx directory")
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		t.Fatal("use an absolute BepInEx root")
	}
	items, warnings, err := inventoryPackItems(root)
	if err != nil || len(warnings) != 0 || len(items) == 0 {
		t.Fatal("could not verify the guest's deployed plugins")
	}
	for i := range items {
		items[i].Role = "required"
	}
	proof, deployed, err := snapshotSteamHostInventory(t.Context(), root, "r2modman", items)
	if err != nil {
		t.Fatal("guest runtime inventory could not be verified")
	}
	t.Logf("deployed=%d expected runtime hashes=%d companions=%d unclassified=%d",
		len(deployed), len(proof.expected), proof.companions, proof.unclassified)
	manifest, _, err := snapshotSessionManifestWithPackages(t.Context(), root, "r2modman", items, false, "")
	if err != nil {
		t.Fatalf("fixture preparation: %q", exactHostLiveError(err, root, root))
	}
	if _, err := sessionManifestDigest(manifest); err != nil {
		t.Fatal("invalid local fixture manifest")
	}
	if len(steamInviteRequiredPlugins(manifest)) != len(items) {
		t.Fatal("fixture must cover the entire deployed plugin selection")
	}
	checked := 0
	for _, f := range manifest.Files {
		if sessionMenuLocalFile(f) {
			checked++
		}
	}
	if checked != 3 {
		t.Fatalf("expected all three locally approved ModConfMenu components, found %d", checked)
	}
	index := preparationFileIndex(manifest)
	installed := preparationInstalledFiles(t.Context(), root, "r2modman", index, nil)
	for _, file := range manifest.Files {
		if sessionMenuLocalFile(file) {
			t.Logf("%s verified=%t", filepath.Base(file.Path), file.matches(installed[file.SHA256]))
		}
	}
	if err := verifyInstalledSessionMenu(manifest.Files, index, installed); err != nil {
		t.Fatal("guest cannot satisfy the local-only ModConfMenu requirement")
	}
	t.Logf("verified local menu members=%d manifest files=%d locally matched digests=%d", checked, len(manifest.Files), len(installed))
	if alternate := os.Getenv("PLAYER_SYNC_TEST_OTHER_MENU_ROOT"); alternate != "" {
		if !filepath.IsAbs(alternate) || filepath.Clean(alternate) != alternate || alternate == root {
			t.Fatal("provide a separate absolute path for the other menu build")
		}
		other := preparationInstalledFiles(t.Context(), alternate, "r2modman", index, nil)
		if err := verifyInstalledSessionMenu(manifest.Files, index, other); !errors.Is(err, errSessionMenuLocalInstall) {
			t.Fatal("other menu build should require the exact local set")
		}
		t.Log("the previous guest deployment reproduced the local menu rejection")
	}
}
