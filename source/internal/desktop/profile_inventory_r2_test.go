package desktop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestProfileInventoryR2ReadsInactiveAndEmpty(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ThePlanetCrafter", "profiles")
	fixture := func(profile, name, data string) {
		hostR2TestWrite(t, filepath.Join(dir, profile, filepath.FromSlash(name)), []byte(data))
	}
	const manifest = `- name: Dev-Example
  versionNumber: {major: 1, minor: 2, patch: 3}
  websiteUrl: https://www.nexusmods.com/planetcrafter/mods/42
  enabled: true
  dependencies: []
- name: Dev-Disabled
  versionNumber: {major: 4, minor: 5, patch: 6}
  enabled: false
`
	fixture("Main", "mods.yml", manifest)
	fixture("Main", "BepInEx/plugins/Dev-Example/DifferentDLLName.dll", "example v1")
	fixture("Other", "mods.yml", manifest)
	fixture("Other", "BepInEx/plugins/Dev-Example/DifferentDLLName.dll", "example v2")
	fixture("Other", "BepInEx/plugins/Manual.dll", "manual")
	fixture("Default", "mods.yml", "[]")

	for _, manager := range []string{"r2modman", "thunderstore"} {
		t.Run(manager, func(t *testing.T) {
			entries, err := scanR2InventoryFolder(t.Context(), dir, manager, filepath.Join(dir, "Main", "BepInEx"))
			if err != nil || len(entries) != 3 {
				t.Fatalf("got %d profiles, error %v", len(entries), err)
			}
			empty, main, other := entries[0], entries[1], entries[2]
			if empty.Name != "Default" || empty.Status != "unverified" || empty.Evidence != "manager" ||
				len(empty.Packages) != 0 || empty.cloneable || !strings.Contains(empty.Note, "no BepInEx") {
				t.Fatalf("empty profile: %+v", empty)
			}
			if main.Name != "Main" || main.Manager != manager || !main.Active || !main.cloneable || main.Status != "ready" {
				t.Fatalf("active profile: %+v", main)
			}
			if other.Name != "Other" || other.Active || other.Deployed || !other.cloneable || other.Evidence != "staged" ||
				len(other.items) != 2 || len(other.Packages) != 3 {
				t.Fatalf("inactive profile: %+v", other)
			}
			if p := other.Packages[0]; p.ID != "dev-example" || p.Status != "enabled" || !p.ManagerRecord || p.Version != "1.2.3" ||
				p.FileID != "differentdllname" || p.SHA256 != syncDigest([]byte("example v2")) || p.Source != "nexus" || p.ModID != "42" {
				t.Fatalf("package build: %+v", p)
			}
			if p := other.Packages[1]; p.ID != "dev-disabled" || !p.Disabled || p.Status != "disabled" || p.SHA256 != "" {
				t.Fatalf("disabled package: %+v", p)
			}
			if p := other.Packages[2]; p.ID != "manual" || p.FileID != "manual" || p.ManagerRecord || p.SHA256 != syncDigest([]byte("manual")) {
				t.Fatalf("unmanaged DLL: %+v", p)
			}
			if main.items[0].SHA256 == other.items[0].SHA256 || other.items[0].Version != "1.2.3" {
				t.Fatalf("incorrect profile file proof: main=%+v other=%+v", main.items, other.items)
			}
			items, err := normalizePackItems(other.items)
			if err != nil || items[0].SourceRef != "https://www.nexusmods.com/planetcrafter/mods/42" || items[0].Label != "Dev-Example" {
				t.Fatalf("copy cannot preserve the package source metadata: %+v, error %v", items, err)
			}
		})
	}
}

func TestProfileInventoryR2AvoidsAmbiguousSourcePins(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profiles")
	profile := filepath.Join(dir, "Other")
	hostR2TestWrite(t, filepath.Join(profile, "mods.yml"), []byte(`- name: Dev-One
  versionNumber: {major: 1, minor: 2, patch: 3}
  websiteUrl: https://nexusmods.com/planetcrafter/mods/10
  enabled: true
- name: Dev-Two
  versionNumber: {major: 1, minor: 2, patch: 3}
  websiteUrl: https://www.nexusmods.com/planetcrafter/mods/10
  enabled: true
- name: Dev-Multi
  versionNumber: {major: 1, minor: 2, patch: 3}
  websiteUrl: https://nexusmods.com/planetcrafter/mods/11
  enabled: true
`))
	for _, leaf := range []string{"Dev-One/One.dll", "Dev-Two/Two.dll", "Dev-Multi/First.dll", "Dev-Multi/Second.dll"} {
		hostR2TestWrite(t, filepath.Join(profile, "BepInEx", "plugins", filepath.FromSlash(leaf)), []byte(leaf))
	}
	entries, err := scanR2InventoryFolder(t.Context(), dir, "r2modman", "")
	if err != nil || len(entries) != 1 || !entries[0].cloneable || len(entries[0].items) != 4 {
		t.Fatalf("did not read all DLLs for the copy: %+v, error %v", entries, err)
	}
	for _, pin := range entries[0].items {
		if pin.SourceRef != "" {
			t.Errorf("ambiguous source in %s: %s", pin.ID, pin.SourceRef)
		}
	}
	if _, err := normalizePackItems(entries[0].items); err != nil {
		t.Fatal(err)
	}
}

func TestProfileInventoryR2ReportsAmbiguityAndMissingDependencies(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "profiles")
	profile := filepath.Join(dir, "Other")
	hostR2TestWrite(t, filepath.Join(profile, "mods.yml"), []byte(`- name: Dev-Example
  versionNumber: {major: 1, minor: 2, patch: 3}
  enabled: true
  dependencies: [Dev-Needed-1.0.0]
`))
	hostR2TestWrite(t, filepath.Join(profile, "BepInEx", "plugins", "Dev-Example", "Example.dll"), []byte("first"))
	hostR2TestWrite(t, filepath.Join(profile, "BepInEx", "plugins", "Unrelated", "Example.dll"), []byte("second"))
	entries, err := scanR2InventoryFolder(t.Context(), dir, "r2modman", "")
	if err != nil || len(entries) != 1 {
		t.Fatalf("got %d profiles, error %v", len(entries), err)
	}
	entry := entries[0]
	if entry.Status != "incomplete" || entry.cloneable || len(entry.items) != 0 ||
		!strings.Contains(entry.Note, "conflicting DLL") || !strings.Contains(entry.Note, "declared package dependencies") {
		t.Fatalf("ambiguous inventory: %+v", entry)
	}
}

func TestProfileInventoryR2DoesNotFollowRedirectedProfile(t *testing.T) {
	outside := t.TempDir()
	hostR2TestWrite(t, filepath.Join(outside, "mods.yml"), []byte("[]"))
	folder := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(folder, "Linked")); err != nil {
		t.Skipf("directory links unavailable: %v", err)
	}
	entries, err := scanR2InventoryFolder(t.Context(), folder, "r2modman", "")
	if err != nil || len(entries) != 1 || entries[0].Status != "incomplete" ||
		entries[0].cloneable || !strings.Contains(entries[0].Note, "redirected") {
		t.Fatalf("redirected profile scan: %+v, error %v", entries, err)
	}
}

func TestProfileInventoryLocal(t *testing.T) {
	counts := os.Getenv("PLAYER_SYNC_TEST_R2_COUNTS")
	if counts == "" {
		t.Skip("set PLAYER_SYNC_TEST_R2_COUNTS to comma-separated pairs of local r2modman DLL and disabled package counts")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	entries, notes := (&App{}).scanR2ProfileInventory(ctx, profileInventoryScope{})
	if err := ctx.Err(); err != nil {
		t.Fatal(err)
	}
	expected := strings.Split(counts, ",")
	slices.Sort(expected)
	var observed []string
	for _, entry := range entries {
		if entry.Manager != "r2modman" {
			continue
		}
		files := len(entry.items)
		disabled := 0
		for _, pkg := range entry.Packages {
			if pkg.Disabled {
				disabled++
			}
		}
		observed = append(observed, fmt.Sprintf("%d/%d", files, disabled))
		t.Logf("%d portable DLLs, %d package and manual rows, %d disabled, %s (%s)", files, len(entry.Packages), disabled, entry.Status, entry.Note)
		if slices.ContainsFunc(entry.items, func(item packItem) bool {
			return !modpackSHA256Pattern.MatchString(item.SHA256)
		}) {
			t.Errorf("a profile with %d portable DLLs contains an invalid checksum", files)
		}
	}
	slices.Sort(observed)
	if !slices.Equal(expected, observed) {
		t.Fatalf("got profile counts %v, want %v, scan notes %v", observed, expected, notes)
	}
}
