package desktop

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"os/exec"
	"reflect"
	"sync/atomic"
	"testing"
	"time"
)

// Exercise the production UI and profile API using disposable storage.
func TestProfileCleanupBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	root := temporaryRoot(t)
	other := temporaryRoot(t)
	fileInF7Fixture(t, root, "core/BepInEx.dll", "fixture")
	dll := localArchiveTestDLL()
	fileInF7Fixture(t, root, "plugins/Example.dll", string(dll))
	items, warnings, err := inventoryPackItems(root.Name())
	if err != nil || len(warnings) != 0 || len(items) != 1 {
		t.Fatalf("fixture inventory failed: %v (%v)", err, warnings)
	}
	items[0].Role = "required"
	mapOverlay := items[0]
	mapOverlay.ID, mapOverlay.Label = "mapoverlay", "Map overlay"
	mapOverlay.SourceRef = "https://www.nexusmods.com/planetcrafter/mods/101"
	storageHelper := items[0]
	storageHelper.ID, storageHelper.Label = "storagehelper", "Storage helper"
	storageHelper.SourceRef = "https://www.nexusmods.com/planetcrafter/mods/102"

	app := newPackExchangeTestApp(t, root.Name())
	app.gameOpen = false
	app.gameState = "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	var launches atomic.Int32
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		launches.Add(1)
		return errors.New("unexpected launch")
	}
	current := packProfile{ID: "pack-current", Name: "Current profile", Items: items}
	// These IDs only differ before a long shared suffix. Expanding the
	// trailing snippet until it is unique produces an unreadable option.
	const sharedSuffix = "-1234567890123456789012345678901234567890"
	spare := packProfile{
		ID: "pack-spare-a" + sharedSuffix, Name: "Spare profile",
		Items: []packItem{storageHelper}, Description: "Retain this backup's configuration",
	}
	duplicate := packProfile{
		ID: "pack-spare-b" + sharedSuffix, Name: spare.Name,
		Items: []packItem{mapOverlay}, Description: "Keep this separate profile",
	}
	larger := packProfile{ID: "pack-spare-three", Name: spare.Name, Items: []packItem{items[0], mapOverlay, storageHelper}}
	otherActive := packProfile{ID: "pack-other-active", Name: "Other installation", Items: items}
	olderDate := time.Date(2022, 1, 2, 15, 4, 0, 0, time.UTC)
	older := packBackup{ID: "pack-older-a" + sharedSuffix, Profile: duplicate, CreatedAt: olderDate}
	previousSpare := spare
	previousSpare.Description = "Saved before the storage settings were updated"
	otherOlder := packBackup{ID: "pack-older-b" + sharedSuffix, Profile: previousSpare, CreatedAt: olderDate}
	library := emptyPackLibrary()
	library.Profiles = []packProfile{current, spare, duplicate, larger, otherActive}
	library.Backups = []packBackup{older, otherOlder}
	library.Activations[root.Name()] = packActivation{Active: &current}
	library.Activations[other.Name()] = packActivation{Active: &otherActive}
	if _, err := savePackLibrary(app.dir, missingPackRevision, library); err != nil {
		t.Fatal(err)
	}

	server := httptest.NewUnstartedServer(app.Handler())
	app.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/profile_cleanup_browser.py", server.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("profile cleanup browser trial failed: %v\n%s", err, out)
	}

	saved, _, err := loadPackLibrary(app.dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(saved.Profiles) != len(library.Profiles) || !reflect.DeepEqual(saved.Activations, library.Activations) {
		t.Fatal("cleanup changed activation or added unexpected profiles")
	}
	if findPackProfile(saved.Profiles, spare.ID) >= 0 {
		t.Fatal("removed profile survived cleanup")
	}
	var restored bool
	for _, profile := range saved.Profiles {
		if profile.Name != "Restored spare" {
			continue
		}
		if profile.Description != spare.Description || !reflect.DeepEqual(profile.Items, spare.Items) {
			t.Fatal("restored profile lost its backup data")
		}
		restored = true
	}
	if !restored {
		t.Fatal("restore did not persist an independent profile")
	}
	for _, retained := range []packProfile{duplicate, larger} {
		index := findPackProfile(saved.Profiles, retained.ID)
		if index < 0 || !reflect.DeepEqual(saved.Profiles[index], retained) {
			t.Fatal("cleanup changed another profile with the same name")
		}
	}
	if len(saved.Backups) != 3 || !reflect.DeepEqual(saved.Backups[0], older) ||
		!reflect.DeepEqual(saved.Backups[1], otherOlder) || saved.Backups[2].Profile.ID != current.ID {
		t.Fatal("discard did not preserve the other backups")
	}
	deployed, err := root.ReadFile("plugins/Example.dll")
	if err != nil || !bytes.Equal(deployed, dll) || launches.Load() != 0 {
		t.Fatal("profile maintenance touched a deployment or requested a launch")
	}
}
