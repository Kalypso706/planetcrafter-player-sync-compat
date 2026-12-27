package desktop

import (
	"errors"
	"os"
	"slices"
	"testing"
)

func TestLocalModPinRollbackRemovesNewlyInstalledFiles(t *testing.T) {
	root := temporaryRoot(t)
	a := newPackExchangeTestApp(t, root.Name())
	archive, err := parseLocalArchive(localModTestZIP(t, localArchiveTestDLL(), "fixture"))
	if err != nil {
		t.Fatal(err)
	}
	source, err := newPackSourceItem("https://www.nexusmods.com/planetcrafter/mods/197", "Archive example")
	if err != nil {
		t.Fatal(err)
	}
	lib := emptyPackLibrary()
	lib.Profiles = []packProfile{{ID: "target", Name: "Original", Items: []packItem{source}}}
	initialRevision, err := savePackLibrary(a.dir, missingPackRevision, lib)
	if err != nil {
		t.Fatal(err)
	}
	lib.Profiles[0].Name = "Updated by another process"
	updatedRevision, err := savePackLibrary(a.dir, initialRevision, lib)
	if err != nil {
		t.Fatal(err)
	}
	item := source
	item.ID, item.SHA256 = archive.ID, archive.SHA256
	if err := pinLocalModBuild(&lib, "target", a.config.Root, item); err != nil {
		t.Fatal(err)
	}
	form := localModRequest{root: a.config.Root, profileID: "target", sourceRef: source.SourceRef, revision: initialRevision}
	if _, err := a.commitLocalModPin(form, archive, lib); !errors.Is(err, errPackLibraryConflict) {
		t.Fatalf("rollback lost the failure reason: %v", err)
	}
	if _, err := root.Lstat(localArchiveDestination(archive.ID)); !errors.Is(err, os.ErrNotExist) ||
		localArchiveReceiptMatches(a.dir, form.root, form.sourceRef, archive.ID, archive.SHA256) {
		t.Fatalf("rollback did not remove the newly owned install and receipt: %v", err)
	}
	disk, current, err := loadPackLibrary(a.dir)
	if err != nil || current != updatedRevision || disk.Profiles[0].Name != "Updated by another process" ||
		!slices.Equal(disk.Profiles[0].Items, []packItem{source}) {
		t.Fatalf("rollback disturbed the newer profile: %+v %v", disk, err)
	}
}
