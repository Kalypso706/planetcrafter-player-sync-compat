package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPackLibraryRetainsActivationSnapshotsAcrossEdits(t *testing.T) {
	dir := t.TempDir()
	library, initial, err := loadPackLibrary(dir)
	if err != nil || initial != missingPackRevision || library.Profiles == nil || library.Activations == nil {
		t.Fatalf("load empty library: %+v, %v", library, err)
	}
	record := packProfile{
		ID: "profile-a", Name: "Fixture target", Description: "Local description",
		Items: []packItem{{ID: "example", SHA256: strings.Repeat("f", 64), Role: "required"}},
	}
	previous := packProfile{ID: "profile-b", Name: "Before activation", Items: []packItem{}}
	bepInEx := filepath.Join(dir, "fixture-installation", "BepInEx")
	library.Profiles = append(library.Profiles, record)
	library.Activations[bepInEx] = packActivation{Active: &record, Previous: &previous}
	first, err := savePackLibrary(dir, initial, library)
	if err != nil || first == initial {
		t.Fatalf("save library: %q, %v", first, err)
	}
	library, current, err := loadPackLibrary(dir)
	if err != nil || current != first {
		t.Fatalf("reload library: %q, %v", current, err)
	}
	library.Profiles[0].Name = "Renamed"
	library.Profiles[0].Items[0].Role = "optional"
	second, err := savePackLibrary(dir, first, library)
	if err != nil || second == first {
		t.Fatalf("update library: %q, %v", second, err)
	}
	if _, err := savePackLibrary(dir, first, emptyPackLibrary()); !errors.Is(err, errPackLibraryConflict) {
		t.Fatalf("a stale overwrite should be refused, got %v", err)
	}
	library, current, err = loadPackLibrary(dir)
	if err != nil || current != second {
		t.Fatalf("reload updated library: %q, %v", current, err)
	}
	active := library.Activations[bepInEx]
	if active.Active == nil || active.Active.Name != record.Name || active.Active.Items[0].Role != "required" ||
		active.Previous == nil || active.Previous.ID != previous.ID {
		t.Fatalf("editing the library changed an activation snapshot: %+v", active)
	}
}

func TestPackLibraryRejectsMalformedOrNullPrivateState(t *testing.T) {
	for _, fixture := range []string{
		"null",
		"{}",
		`{"profiles":null,"activations":{}}`,
		`{"profiles":[],"activations":null}`,
		`{"profiles":[],"activations":{},"url":"https://example.test"}`,
		`{"profiles":[],"activations":{}}null`,
	} {
		dir := t.TempDir()
		path := filepath.Join(dir, packLibraryFile)
		if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
			t.Fatal(err)
		}
		if _, _, err := loadPackLibrary(dir); err == nil {
			t.Fatalf("accepted malformed library %s", fixture)
		}
		if _, err := savePackLibrary(dir, packLibraryRevision([]byte(fixture)), emptyPackLibrary()); err == nil {
			t.Fatal("overwrote a malformed library with a matching raw revision")
		}
		current, err := os.ReadFile(path)
		if err != nil || string(current) != fixture {
			t.Fatalf("malformed library changed after a save attempt: %q, %v", current, err)
		}
	}
}

func TestPackLibraryAllowsOneConcurrentWritePerRevision(t *testing.T) {
	dir := t.TempDir()
	_, initial, err := loadPackLibrary(dir)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 2)
	start := make(chan struct{})
	for _, id := range []string{"first", "second"} {
		go func() {
			library := emptyPackLibrary()
			library.Profiles = append(library.Profiles, packProfile{ID: id, Name: id, Items: []packItem{}})
			<-start
			_, err := savePackLibrary(dir, initial, library)
			result <- err
		}()
	}
	close(start)
	var wins, conflicts int
	for range 2 {
		switch err := <-result; {
		case err == nil:
			wins++
		case errors.Is(err, errPackLibraryConflict):
			conflicts++
		default:
			t.Fatal(err)
		}
	}
	if wins != 1 || conflicts != 1 {
		t.Fatalf("expected one commit and one conflict, got %d and %d", wins, conflicts)
	}
}
