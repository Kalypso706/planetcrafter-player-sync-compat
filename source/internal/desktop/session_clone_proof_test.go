package desktop

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
)

type sessionCloneFixture struct {
	appDir                 string
	origin, copy, receipts *os.Root
	files                  map[string][]byte
	review                 sessionPackageReview
	id, digest             string
}

func sessionCloneFixtureRoot(t *testing.T) *os.Root {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(parent, "BepInEx")
	if err := os.Mkdir(name, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func newSessionCloneFixture(t *testing.T) sessionCloneFixture {
	t.Helper()
	f := sessionCloneFixture{appDir: t.TempDir(), origin: sessionCloneFixtureRoot(t), copy: sessionCloneFixtureRoot(t), id: "architect"}
	f.files = map[string][]byte{
		"ARCHITECT.dll":         append(localArchiveTestDLL(), byte(28)),
		"Presets/Reviewed.json": []byte(`{"fixture":true}`),
	}
	f.digest = syncDigest(f.files["ARCHITECT.dll"])
	f.review = sessionPackageReview{source: sessionArchitectSource, dll: "ARCHITECT.dll", members: make(map[string]string)}
	for name, file := range f.files {
		f.review.members[name] = syncDigest(file)
		fileInF7Fixture(t, f.copy, f.member(name), string(file))
	}
	f.install(t, f.origin, f.review.source, f.files)
	var err error
	f.receipts, err = openLocalReceiptDirectory(f.appDir, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.receipts.Close() })
	f.savePins(t, nil)
	return f
}

func (f sessionCloneFixture) member(name string) string {
	return path.Join(localArchiveDestination(f.id), "files", name)
}

func (f sessionCloneFixture) install(t *testing.T, root *os.Root, source string, files map[string][]byte) {
	t.Helper()
	if err := root.MkdirAll("plugins", 0700); err != nil {
		t.Fatal(err)
	}
	if err := installLocalArchive(f.appDir, root.Name(), source, &localArchive{ID: f.id, SHA256: f.digest, Files: files}); err != nil {
		t.Fatal(err)
	}
}

func (f sessionCloneFixture) savePins(t *testing.T, edit func(*packLibrary)) {
	t.Helper()
	_, revision, err := loadPackLibrary(f.appDir)
	if err != nil {
		t.Fatal(err)
	}
	library := emptyPackLibrary()
	for _, root := range []*os.Root{f.origin, f.copy} {
		library.Activations[root.Name()] = packActivation{Active: &packProfile{ID: "session-fixture", Name: "Session fixture",
			Items: []packItem{{ID: f.id, SHA256: f.digest, Role: "required"}},
		}}
	}
	if edit != nil {
		edit(&library)
	}
	if _, err := savePackLibrary(f.appDir, revision, library); err != nil {
		t.Fatal(err)
	}
}

func TestSessionCloneProof(t *testing.T) {
	const otherSource = "https://www.nexusmods.com/planetcrafter/mods/335"
	for _, tc := range []struct {
		name, source, reject string
		change               func(*testing.T, sessionCloneFixture)
	}{
		{name: "ValidReadOnlyClone", change: func(t *testing.T, f sessionCloneFixture) {
			fileInF7Fixture(t, f.origin, f.member("ARCHITECT_keybinds.json"), `{"test":1}`)
			fileInF7Fixture(t, f.copy, f.member("CompartmentRecolor_targets.json"), `{"test":2}`)
			receipt, err := readLocalReceipt(f.receipts, f.origin.Name(), f.review.source, f.id, f.digest)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := inspectLocalArchiveFiles(f.origin, localArchiveDestination(f.id), receipt); err == nil {
				t.Fatal("strict removal/repair inspection accepted a generated file")
			}
		}},
		{name: "OfferedSourceConflict", source: otherSource, reject: "conflicts with the offered source"},
		{name: "MissingSelectedPin", reject: "locally active pin", change: func(t *testing.T, f sessionCloneFixture) {
			f.savePins(t, func(library *packLibrary) {
				delete(library.Activations, f.copy.Name())
			})
		}},
		{name: "ConflictingSelectedPin", reject: "locally active pin", change: func(t *testing.T, f sessionCloneFixture) {
			f.savePins(t, func(library *packLibrary) {
				pin := &library.Activations[f.copy.Name()].Active.Items[0]
				pin.SourceRef, pin.Label = otherSource, "Other source"
			})
		}},
		{name: "MissingOriginalPin", reject: "no local installation receipt", change: func(t *testing.T, f sessionCloneFixture) {
			f.savePins(t, func(library *packLibrary) {
				delete(library.Activations, f.origin.Name())
			})
		}},
		{name: "InvalidExistingTargetReceipt", reject: "absent target installation receipt", change: func(t *testing.T, f sessionCloneFixture) {
			fileInF7Fixture(t, f.receipts, localReceiptName(f.copy.Name(), f.id), "{}")
		}},
		{name: "WrongOriginalReceiptSource", reject: "original package receipt differs", change: func(t *testing.T, f sessionCloneFixture) {
			// A different canonical source cannot be used as review evidence.
			foreign := sessionCloneFixtureRoot(t)
			f.install(t, foreign, otherSource, f.files)
			f.savePins(t, func(library *packLibrary) {
				library.Activations[foreign.Name()] = library.Activations[f.origin.Name()]
				delete(library.Activations, f.origin.Name())
			})
		}},
		{name: "AmbiguousOriginalReceipts", reject: "ambiguous original installation receipts", change: func(t *testing.T, f sessionCloneFixture) {
			second := sessionCloneFixtureRoot(t)
			f.install(t, second, f.review.source, f.files)
			f.savePins(t, func(library *packLibrary) {
				library.Activations[second.Name()] = library.Activations[f.origin.Name()]
			})
		}},
		{name: "ChangedOriginalMember", reject: "original package files could not be verified", change: func(t *testing.T, f sessionCloneFixture) {
			fileInF7Fixture(t, f.origin, f.member("Presets/Reviewed.json"), "{}")
		}},
		{name: "ChangedCopy", reject: "differ from the Player Sync receipt", change: func(t *testing.T, f sessionCloneFixture) {
			fileInF7Fixture(t, f.copy, f.member("Presets/Reviewed.json"), "{}")
		}},
		{name: "UnknownCopyMember", reject: "differ from the Player Sync receipt", change: func(t *testing.T, f sessionCloneFixture) {
			fileInF7Fixture(t, f.copy, f.member("unexpected.json"), "{}")
		}},
		{name: "WrongGeneratedParent", reject: "differ from the Player Sync receipt", change: func(t *testing.T, f sessionCloneFixture) {
			fileInF7Fixture(t, f.copy, f.member("Presets/ARCHITECT_keybinds.json"), "{}")
		}},
		{name: "MalformedGeneratedFile", reject: "differ from the Player Sync receipt", change: func(t *testing.T, f sessionCloneFixture) {
			fileInF7Fixture(t, f.copy, f.member("ARCHITECT_keybinds.json"), "[]")
		}},
		{name: "HardLinkedGeneratedFile", reject: "differ from the Player Sync receipt", change: func(t *testing.T, f sessionCloneFixture) {
			fileInF7Fixture(t, f.origin, f.member("ARCHITECT_keybinds.json"), "{}")
			origin := filepath.Join(f.origin.Name(), filepath.FromSlash(f.member("ARCHITECT_keybinds.json")))
			copy := filepath.Join(f.copy.Name(), filepath.FromSlash(f.member("ARCHITECT_keybinds.json")))
			if err := os.Link(origin, copy); err != nil {
				t.Skip("hard links are unavailable on this test volume")
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSessionCloneFixture(t)
			if tc.change != nil {
				tc.change(t, f)
			}
			entries, payloads, err := readClonedSessionPackage(t.Context(), f.appDir, f.copy.Name(), f.copy, f.receipts, f.id, f.digest, tc.source, f.review)
			if tc.reject != "" {
				if err == nil || !strings.Contains(err.Error(), tc.reject) {
					t.Fatalf("expected %q, got %v", tc.reject, err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != len(f.files) || len(payloads) != len(f.files) {
				t.Fatal("the session package does not consist solely of the reviewed members")
			}
			for name, contents := range f.files {
				dest := sessionPackageDir + f.id + "/" + name
				entry := entries[dest]
				if !entry.matches(contents) || validSessionRequests(sessionManifest{Files: []sessionFile{entry}}, []string{entry.SHA256}) {
					t.Fatal("the session package changed or became transferable")
				}
			}
			if _, err := f.receipts.Lstat(localReceiptName(f.copy.Name(), f.id)); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("the read-only check created a target installation receipt")
			}
		})
	}
}

func TestSessionCloneCatalogueAndManifestPrivacy(t *testing.T) {
	architect := reviewedSessionPackage("architect", sessionArchitectSHA)
	autocrafter := reviewedSessionPackage("autocrafterlimits", sessionAutoCrafterSHA)
	if len(architect.members) != 12 || len(autocrafter.members) != 1 {
		t.Fatal("the session clone catalogue changed size")
	}
	if alternate := reviewedSessionPackage("autocrafterlimits", autoCrafterReworked110); len(alternate.members) != 0 {
		t.Fatal("an unreviewed AutoCrafterLimits build received a clone proof policy")
	}
	for _, name := range []string{"ARCHITECT_keybinds.json", "Presets/CompartmentRecolor_targets.json"} {
		if sessionManifestPath(sessionPackageDir + "architect/" + name) {
			t.Fatal("a generated ARCHITECT setting is a valid manifest path")
		}
	}
	dll := sessionFile{Path: sessionPackageDir + "architect/ARCHITECT.dll", SHA256: sessionArchitectSHA}
	alias := sessionFile{Path: sessionHostDir + "Alias.dll", SHA256: dll.SHA256}
	if err := validateSessionPackages([]sessionFile{dll, alias}, map[string]string{"architect": sessionArchitectSHA}); err == nil {
		t.Fatal("an independently sourced digest also offered as transferable passed validation")
	}
}
