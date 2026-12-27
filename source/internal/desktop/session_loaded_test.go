package desktop

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestSessionSteamLoadedPluginsAndCompanionAssemblies(t *testing.T) {
	var files []sessionFile
	var loaded []string
	for index := range 38 {
		name := fmt.Sprintf("Plugin%d.dll", index)
		file := sessionFile{Path: sessionHostDir + name, SHA256: syncDigest([]byte(name)), Size: 1}
		if index == 0 {
			file.Path = sessionMenuDir + "ModConfMenu.dll"
			file.SHA256 = sessionMenuV5SHA
		}
		files = append(files, file)
		loaded = append(loaded, file.SHA256)
	}
	addon := sessionFile{
		Path:   sessionMenuDir + "ModConfMenu.Addon.dll",
		SHA256: "e41f27a4aac309755102d10ead932840428616f2933c031c30567f089d3db93b",
		Size:   37376,
	}
	versionCheck := sessionFile{
		Path:   sessionHostDir + "ModVersionCheck.dll",
		SHA256: "98a9bf626e7a3f90e732390ba1a08bcd278adeae8f32bba7f1c88510aee1efb3",
		Size:   1,
	}
	files = append(files, addon, versionCheck)
	expected := steamInviteHashes(files)
	if len(files) != 40 || len(expected) != 38 || !steamInviteMatches(loaded, expected) {
		t.Fatalf("40 deployed assemblies should require exactly the 38 BepInEx plugin hashes, got %d", len(expected))
	}
	if steamInviteMatches(loaded[1:], expected) {
		t.Fatal("a missing gameplay plugin was admitted")
	}
	if steamInviteMatches(append(slices.Clone(loaded), addon.SHA256), expected) {
		t.Fatal("an unexpected loaded plugin was admitted")
	}
	for index, altered := range []sessionFile{
		{Path: addon.Path, SHA256: strings.Repeat("c", 64), Size: addon.Size},
		{Path: sessionHostDir + "Renamed.dll", SHA256: versionCheck.SHA256, Size: versionCheck.Size},
	} {
		changed := slices.Clone(files)
		changed[len(loaded)+index] = altered
		if steamInviteMatches(loaded, steamInviteHashes(changed)) {
			t.Fatalf("unclassified deployed assembly was excluded from runtime checks: %s", altered.Path)
		}
		if sessionFilesDigest(changed) == sessionFilesDigest(files) {
			t.Fatalf("changed companion did not alter the signed file inventory: %s", altered.Path)
		}
	}
}
