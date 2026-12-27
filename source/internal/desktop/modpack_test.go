package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestModpackSourcesRequireExactReleaseIdentity(t *testing.T) {
	const playerSyncHash = "04dda57cff03146c99a8413eb98b9aa8a7034c72b3b436ea18a40763dde4c688"
	const roverHash = "a145ed0673e60d2c190159d8e854ea7b70204a60e217f72169237c8eb9e87fa7"
	playerSync := modpackID(bridgeDLL)
	rover := modpackID("RoverGears.dll")
	plan := modpackPlan{Entries: []modpackEntry{
		{ID: playerSync, SHA256: playerSyncHash, Status: "missing", Version: "5.0.0", ReleaseURL: "https://example.org"},
		{ID: playerSync, SHA256: roverHash, Status: "mismatch", Source: "manager", ManagerURL: "https://example.org"},
		{ID: rover, SHA256: roverHash, Status: "missing"},
	}}
	resolveModpackSources(&plan, "r2modman")
	exact, wrong, roverExact := plan.Entries[0], plan.Entries[1], plan.Entries[2]
	if exact.Version != "0.4.0" || exact.Source != "manager" ||
		exact.ReleaseURL != playerSyncReleases+"/tag/v0.4.0" ||
		exact.ManagerURL != playerSyncReleases+"/download/v0.4.0/PlanetCrafterPlayerSync-0.4.0-thunderstore.zip" {
		t.Fatalf("expected the reviewed Player Sync release, got %+v", exact)
	}
	if wrong.Source != "manual" || wrong.ReleaseURL != "" || wrong.ManagerURL != "" || len(plan.Warnings) != 1 {
		t.Fatalf("unverified release did not require review: %+v (%v)", wrong, plan.Warnings)
	}
	if roverExact.Source != "github" || roverExact.Version != "1.2.0" ||
		roverExact.ReleaseURL != "https://github.com/supere989/RoverGears/releases/tag/v1.2.0" || roverExact.ManagerURL != "" {
		t.Fatalf("expected the exact Rover Gears GitHub release, got %+v", roverExact)
	}
}

func TestSaveModpackCleansStagingFileOnConflict(t *testing.T) {
	downloadHome := t.TempDir()
	t.Setenv("HOME", downloadHome)
	t.Setenv("USERPROFILE", downloadHome)
	conflict := errors.New("profile changed")
	path, err := saveModpackFile("PCSMP1.fixture", func() error { return conflict })
	if !errors.Is(err, conflict) || path != "" {
		t.Fatalf("stale profile resulted in an export: %q (%v)", path, err)
	}
	entries, err := os.ReadDir(filepath.Join(downloadHome, exportFolder))
	if err != nil || len(entries) != 0 {
		t.Fatalf("export left a partial file: %v (%v)", entries, err)
	}
}
