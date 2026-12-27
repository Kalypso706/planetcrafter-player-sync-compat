package desktop

import (
	"fmt"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestModPackBackupRemoveAndRestoreRoute(t *testing.T) {
	app, err := New(Options{Dir: t.TempDir(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	fixture := packProfileFixture{app: app}
	initial := fixture.request(t, http.MethodGet, packProfileForm{}, "", http.StatusOK)
	if initial.Backups == nil || initial.ActiveIDs == nil {
		t.Fatal("the empty backup and active ID lists must be JSON arrays")
	}
	item := packItem{ID: "example", SHA256: strings.Repeat("c", 64), Role: "optional"}
	saved := fixture.post(t, packProfileForm{
		Action: "save", Revision: initial.Revision, Name: "Fixture copy", Description: "Retain this description",
		Items: []packItem{item},
	}, http.StatusOK)
	id := saved.Profiles[0].ID

	backup := packProfileForm{Action: "backup", Revision: saved.Revision, ID: id}
	fixture.request(t, http.MethodPost, backup, "", http.StatusForbidden)
	backedUp := fixture.post(t, backup, http.StatusOK)
	if backedUp.BackupID == "" || len(backedUp.Backups) != 1 || len(backedUp.Profiles) != 1 {
		t.Fatalf("unexpected backup result: %+v", backedUp)
	}
	metadata := backedUp.Backups[0]
	if metadata.ID != backedUp.BackupID || metadata.ProfileID != id || metadata.ItemCount != 1 ||
		metadata.Name != "Fixture copy" || metadata.CreatedAt.IsZero() {
		t.Fatalf("unexpected backup metadata: %+v", metadata)
	}
	backup.Revision = backedUp.Revision
	duplicate := fixture.post(t, backup, http.StatusOK)
	if duplicate.Revision != backedUp.Revision || duplicate.BackupID != backedUp.BackupID || len(duplicate.Backups) != 1 {
		t.Fatal("an unchanged profile should reuse its backup")
	}

	edit := packProfileForm{Action: "save", Revision: backedUp.Revision, ID: id, Name: "Changed profile", Items: []packItem{}}
	edited := fixture.post(t, edit, http.StatusOK)
	remove := packProfileForm{Action: "remove", Revision: edited.Revision, ID: id}
	fixture.post(t, remove, http.StatusUnprocessableEntity)
	remove.Confirm = true
	stale := remove
	stale.Revision = backedUp.Revision
	fixture.post(t, stale, http.StatusConflict)
	removed := fixture.post(t, remove, http.StatusOK)
	if len(removed.Profiles) != 0 || len(removed.Backups) != 2 || removed.BackupID == backedUp.BackupID ||
		removed.Backups[0].Name != "Changed profile" || removed.Backups[0].ItemCount != 0 {
		t.Fatalf("removal did not back up the edited profile atomically: %+v", removed)
	}

	library, revision, err := loadPackLibrary(app.dir)
	if err != nil || revision != removed.Revision || len(library.Backups) != 2 {
		t.Fatalf("backups did not persist: %v", err)
	}
	if _, trusted := steamGuestSavedPin(library, "", item.ID, item.SHA256); trusted {
		t.Fatal("an inactive backup must not authorize a mod build")
	}
	restore := packProfileForm{Action: "restore_backup", Revision: removed.Revision, ID: backedUp.BackupID}
	restored := fixture.post(t, restore, http.StatusOK)
	if len(restored.Profiles) != 1 || len(restored.Backups) != 2 || restored.Active != nil ||
		len(restored.ActiveIDs) != 0 || restored.RestoredProfileID == "" || restored.RestoredProfileID == id {
		t.Fatalf("restore did not create a fresh inactive copy: %+v", restored)
	}
	got := restored.Profiles[0]
	if got.ID != restored.RestoredProfileID || got.Name != metadata.Name ||
		got.Description != "Retain this description" || !slices.Equal(got.Items, []packItem{item}) {
		t.Fatalf("restore changed the saved profile data: %+v", got)
	}
	restore.Revision, restore.Name = restored.Revision, "fixture COPY"
	fixture.post(t, restore, http.StatusUnprocessableEntity)
	restore.Name = ""
	other := fixture.post(t, restore, http.StatusOK)
	if len(other.Profiles) != 2 || other.Profiles[1].Name != "Fixture copy (restored)" ||
		other.Profiles[1].ID == got.ID {
		t.Fatalf("a duplicate restore should keep both profiles: %+v", other.Profiles)
	}

	discard := packProfileForm{Action: "discard_backup", Revision: other.Revision, ID: metadata.ID}
	fixture.post(t, discard, http.StatusUnprocessableEntity)
	discard.Confirm = true
	discarded := fixture.post(t, discard, http.StatusOK)
	if len(discarded.Profiles) != 2 || len(discarded.Backups) != 1 || discarded.Backups[0].ID != removed.BackupID {
		t.Fatalf("discard changed the saved profiles or the wrong backup: %+v", discarded)
	}
}

func TestModPackRemovalProtectsOtherInstallationAndLegacyDeleteArchives(t *testing.T) {
	app, err := New(Options{Dir: t.TempDir(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	library := emptyPackLibrary()
	used := packProfile{ID: "pack-active-elsewhere", Name: "Active elsewhere", Items: []packItem{}}
	unused := packProfile{ID: "pack-unused", Name: "Unused", Items: []packItem{}}
	library.Profiles = append(library.Profiles, used, unused)
	library.Activations[filepath.Join(t.TempDir(), "BepInEx")] = packActivation{Active: &used}
	initial, err := savePackLibrary(app.dir, missingPackRevision, library)
	if err != nil {
		t.Fatal(err)
	}
	fixture := packProfileFixture{app: app}
	for _, action := range []string{"remove", "delete"} {
		fixture.post(t, packProfileForm{Action: action, Revision: initial, ID: used.ID, Confirm: true}, http.StatusUnprocessableEntity)
	}
	view := fixture.request(t, http.MethodGet, packProfileForm{}, "", http.StatusOK)
	if view.Revision != initial || !slices.Equal(view.ActiveIDs, []string{used.ID}) ||
		view.Active != nil || len(view.Backups) != 0 || len(view.Profiles) != 2 {
		t.Fatalf("blocked removal changed the library: %+v", view)
	}
	view = fixture.post(t, packProfileForm{Action: "delete", Revision: initial, ID: unused.ID}, http.StatusOK)
	if len(view.Profiles) != 1 || view.Profiles[0].ID != used.ID ||
		len(view.Backups) != 1 || view.Backups[0].ProfileID != unused.ID {
		t.Fatalf("legacy removal bypassed a backup: %+v", view)
	}
}

func TestModPackBackupCapacityProtectsTheRemoval(t *testing.T) {
	library := emptyPackLibrary()
	library.Profiles = []packProfile{{ID: "pack-keep", Name: "Keep at capacity", Items: []packItem{}}}
	for i := range maxPackBackups {
		id := fmt.Sprintf("pack-fixture-%d", i)
		library.Backups = append(library.Backups, packBackup{
			ID: id, CreatedAt: time.Unix(1, 0), Profile: packProfile{ID: id, Name: id, Items: []packItem{}},
		})
	}
	remove := packProfileForm{Action: "remove", ID: library.Profiles[0].ID, Confirm: true}
	_, changed, err := applyPackProfileAction(&library, remove, packEnvironment{})
	if err == nil || changed || len(library.Profiles) != 1 || len(library.Backups) != maxPackBackups {
		t.Fatal("a full backup store must prevent a removal that cannot be recovered")
	}
	library.Backups[0].Profile = library.Profiles[0]
	view, changed, err := applyPackProfileAction(&library, remove, packEnvironment{})
	if err != nil || !changed || view.BackupID != library.Backups[0].ID ||
		len(library.Profiles) != 0 || len(library.Backups) != maxPackBackups {
		t.Fatalf("a matching recovery copy should allow removal at capacity: %v", err)
	}
}

func TestPackLibraryRejectsInvalidBackupsAndReadsOlderLibraries(t *testing.T) {
	library, err := decodePackLibrary([]byte(`{"profiles":[],"activations":{}}`))
	if err != nil || len(library.Backups) != 0 {
		t.Fatalf("older libraries must load without backups: %v", err)
	}
	backup := packBackup{ID: "pack-backup", CreatedAt: time.Unix(1, 0),
		Profile: packProfile{ID: "pack-example", Name: "Fixture", Items: []packItem{}},
	}
	for _, invalid := range [][]packBackup{
		{backup, backup},
		{{ID: backup.ID, CreatedAt: time.Time{}, Profile: backup.Profile}},
		{{ID: "../example", CreatedAt: backup.CreatedAt, Profile: backup.Profile}},
		{{ID: backup.ID, CreatedAt: backup.CreatedAt, Profile: packProfile{}}},
	} {
		library.Backups = invalid
		if err := validatePackLibrary(library); err == nil {
			t.Fatalf("accepted an invalid backup: %+v", invalid)
		}
	}
}
