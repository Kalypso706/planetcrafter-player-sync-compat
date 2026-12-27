package desktop

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type r2BridgeFixture struct {
	location, database, metadata string
	observed                     managerSelection
	bundle                       setupBundle
	old, next                    r2BridgePackage
	mods                         []byte
}

func fixtureR2Bridge(t *testing.T, manager string, nativeResave bool) r2BridgeFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	location := filepath.Join(base, "ThePlanetCrafter")
	profile := hostR2Profile{profile: "profiles/Shared Test", bepinex: "profiles/Shared Test/BepInEx"}
	original, target := r2OwnedBridgeSources[0], r2OwnedBridgeSources[1]
	oldDLL, newDLL := steamManagedPEFixture(), append(steamManagedPEFixture(), 'a')
	original.dllSHA, target.dllSHA = setupDigest(oldDLL), setupDigest(newDLL)
	old, err := makeR2BridgePackage(profile, original, oldDLL)
	if err != nil {
		t.Fatal(err)
	}
	next, err := makeR2BridgePackage(profile, target, newDLL)
	if err != nil {
		t.Fatal(err)
	}
	for _, folder := range []r2BridgePackageFolder{old.cache, old.deployed} {
		for member, data := range folder.files {
			if nativeResave && member == "manifest.json" {
				// Observed in r2modman 3.2.16 after toggling an imported
				// bootstrap package and reopening the profile.
				data = []byte(`{"name":"Bridge_29a6e74aa9d9","version_number":"1.1.5","website_url":"","description":"Verified dependency for PlayerSync startup (1.1.5)","dependencies":[]}`)
			}
			writeSteamFixture(t, filepath.Join(location, filepath.FromSlash(path.Join(folder.path, member))), string(data))
		}
	}
	writeSteamFixture(t, filepath.Join(location, filepath.FromSlash(profile.profile), "_state", "installation_state.yml"), "currentState: []\n")
	writeSteamFixture(t, filepath.Join(location, filepath.FromSlash(profile.bepinex), "plugins", "Other-Mod", "keep.txt"), "keep this plugin")
	writeSteamFixture(t, filepath.Join(location, "profiles", "Other Test", "mods.yml"), "keep this profile")
	other := old.record
	other.Name, other.Author, other.Description, other.Enabled = "Other-Mod", "Other", "A different enabled state", false
	modRows, err := yaml.Marshal([]r2BootstrapRecord{other, old.record})
	if err != nil {
		t.Fatal(err)
	}
	if nativeResave {
		modRows = bytes.ReplaceAll(modRows, []byte("onlineSource: false"), []byte("installedAtTime: 0"))
	}
	modRows = bytes.ReplaceAll(append([]byte("# Custom comment from the player\n"), modRows...), []byte("\n"), []byte("\r\n"))
	writeSteamFixture(t, filepath.Join(location, filepath.FromSlash(profile.profile), "mods.yml"),
		string(modRows))
	selected := managerSelection{
		Manager: manager, Status: managerSelectionReady, Name: "Shared Test",
		Root: filepath.Join(location, filepath.FromSlash(profile.bepinex)),
	}
	database := filepath.Join(base, "IndexedDB", "profile-selection.leveldb")
	actual, err := hostR2ReadProfile(t.Context(), selected.Root, manager)
	if err != nil {
		t.Fatal(err)
	}
	selected.Selection = r2ManagerSelectionToken(database, selected, actual.metadata)
	return r2BridgeFixture{
		location: location, database: database, metadata: actual.metadata,
		observed: selected, bundle: setupBundle{Version: target.version, DLLSHA: target.dllSHA, DLL: newDLL},
		old: old, next: next, mods: modRows,
	}
}

func (f r2BridgeFixture) read(ctx context.Context, root, manager string) (managerSelection, error) {
	profile, err := hostR2ReadProfile(ctx, root, manager)
	if err != nil {
		return managerSelection{}, err
	}
	current := f.observed
	current.Selection = r2ManagerSelectionToken(f.database, current, profile.metadata)
	return current, nil
}

func (f r2BridgeFixture) prepare(t *testing.T, selection managerSelection) (*r2BridgeRepair, error) {
	t.Helper()
	return prepareR2BridgeRepair(t.Context(), selection, []r2ManagerLocation{
		{db: f.database}, {db: f.database + ".other"},
	}, f.bundle, f.old.release, f.next.release)
}

func (f r2BridgeFixture) file(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(f.location, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func (f r2BridgeFixture) missing(t *testing.T, name string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(f.location, filepath.FromSlash(name))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s still exists or could not be checked: %v", name, err)
	}
}

func (f r2BridgeFixture) verifyUnrelated(t *testing.T, p *r2BridgeRepair) {
	t.Helper()
	if string(f.file(t, "profiles/Other Test/mods.yml")) != "keep this profile" ||
		string(f.file(t, path.Join(p.profile.bepinex, "plugins/Other-Mod/keep.txt"))) != "keep this plugin" {
		t.Fatal("the repair changed a different plugin or profile")
	}
	if err := f.old.cache.verify(t.Context(), p.root, true); err != nil {
		t.Fatal("the old shared cache changed", err)
	}
}

func TestR2BridgeRepairPreservesNativeProfile(t *testing.T) {
	for _, manager := range []string{"r2modman", "thunderstore"} {
		t.Run(manager, func(t *testing.T) {
			f := fixtureR2Bridge(t, manager, true)
			p, err := f.prepare(t, f.observed)
			if err != nil {
				t.Fatal(err)
			}
			defer p.root.Close()
			next, err := p.apply(t.Context(), f.read, func(context.Context) error { return nil },
				func() error { return f.next.deployed.verify(t.Context(), p.root, true) }, func(_, _, _ string) {})
			if err != nil || sameReadyManagerSelection(next, f.observed) || !sameReadyManagerSelection(next, p.after) {
				t.Fatalf("repair did not return the new token for the same profile: %+v %v", next, err)
			}
			f.missing(t, f.old.deployed.path)
			f.missing(t, path.Join(p.profile.profile, r2BridgeOperationName))
			f.verifyUnrelated(t, p)
			// Reverse just the bridge spans. Every byte of the other records,
			// including the comment and CRLF, must match the pre-repair file.
			after := f.file(t, path.Join(p.profile.profile, "mods.yml"))
			original, err := replaceR2BridgeRecord(after, f.next.record, f.old.record)
			if err != nil || !bytes.Equal(original, f.mods) {
				t.Fatal("the manager metadata did not round-trip", err)
			}
			if info, err := hostR2ReadProfile(t.Context(), next.Root, manager); err != nil ||
				len(info.packages) != 2 || info.packages[0].Enabled || !info.packages[1].nativeImport() {
				t.Fatalf("native deployment did not retain its enabled/disabled records: %+v %v", info.packages, err)
			}
		})
	}
}

func TestR2BridgeRepairRefusesUnverifiedPackages(t *testing.T) {
	for _, test := range []string{"cache mismatch", "legacy manifest field", "unknown DLL", "extra file", "disabled", "duplicate record", "foreign profile token"} {
		t.Run(test, func(t *testing.T) {
			f := fixtureR2Bridge(t, "r2modman", false)
			write := func(name, data string) {
				writeSteamFixture(t, filepath.Join(f.location, filepath.FromSlash(name)), data)
			}
			modsPath := "profiles/Shared Test/mods.yml"
			switch test {
			case "cache mismatch":
				write(path.Join(f.old.cache.path, "mm_v2_manifest.json"), "{}")
			case "legacy manifest field":
				write(path.Join(f.old.cache.path, "manifest.json"),
					`{"name":"Bridge_29a6e74aa9d9","version_number":"1.1.5","website_url":"","description":"Verified dependency for PlayerSync startup (1.1.5)","dependencies":["Unknown-Package-1.0.0"]}`)
			case "unknown DLL":
				write(path.Join(f.old.deployed.path, bridgeDLL), "unexpected dll")
			case "extra file":
				write(path.Join(f.old.deployed.path, "notes.txt"), "unknown file")
			case "disabled":
				write(modsPath, strings.ReplaceAll(string(f.mods), "enabled: true", "enabled: false"))
			case "duplicate record":
				write(modsPath, strings.Replace(string(f.mods), "Other-Mod", "supere989-PlanetCrafterPlayerSync", 1))
			case "foreign profile token":
				f.observed.Selection = r2ManagerSelectionToken(f.database+".foreign", f.observed, f.metadata)
			}
			if test == "disabled" || test == "duplicate record" {
				actual, err := f.read(t.Context(), f.observed.Root, f.observed.Manager)
				if err != nil {
					t.Fatal(err)
				}
				f.observed = actual
			}
			current := f.file(t, modsPath)
			p, err := f.prepare(t, f.observed)
			if p != nil {
				p.root.Close()
			}
			if err == nil {
				t.Fatalf("%s was admitted to automatic repair", test)
			}
			if !bytes.Equal(current, f.file(t, modsPath)) {
				t.Fatal("read-only checks modified the selected profile")
			}
			f.missing(t, f.next.deployed.path)
			f.missing(t, f.next.cache.path)
			f.missing(t, "profiles/Shared Test/"+r2BridgeOperationName)
		})
	}
}

func TestR2BridgeRepairRollsBackAfterReadbackFailure(t *testing.T) {
	f := fixtureR2Bridge(t, "r2modman", false)
	p, err := f.prepare(t, f.observed)
	if err != nil {
		t.Fatal(err)
	}
	defer p.root.Close()
	errReadback := errors.New("readback failed")
	var observed []string
	_, err = p.apply(t.Context(), f.read, func(context.Context) error { return nil },
		func() error { return errReadback }, func(name, _, _ string) { observed = append(observed, name) })
	if !errors.Is(err, errReadback) || len(observed) != 1 || observed[0] != "Manager bridge updates rolled back" {
		t.Fatalf("rollback did not capture the failure: %v %v", err, observed)
	}
	if current, err := f.read(t.Context(), f.observed.Root, f.observed.Manager); err != nil || current != f.observed {
		t.Fatalf("original selection was not restored: %+v %v", current, err)
	}
	if err := f.old.deployed.verify(t.Context(), p.root, true); err != nil {
		t.Fatal("original native package was not restored", err)
	}
	f.missing(t, f.next.deployed.path)
	f.missing(t, path.Join(p.profile.profile, r2BridgeOperationName))
	f.verifyUnrelated(t, p)
}

func TestR2BridgeRepairResumesAfterCancellationBeforeMetadataCommit(t *testing.T) {
	f := fixtureR2Bridge(t, "r2modman", false)
	p, err := f.prepare(t, f.observed)
	if err != nil {
		t.Fatal(err)
	}
	defer p.root.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	idle := func(ctx context.Context) error {
		// Stop after the old DLL has been retired and before its metadata
		// row is replaced. The record is sufficient to resume even when
		// the ordinary old-DLL bridge inspection can no longer match.
		_, err := p.root.Lstat(path.Join(f.old.deployed.path, bridgeDLL))
		if errors.Is(err, fs.ErrNotExist) {
			cancel()
		}
		return ctx.Err()
	}
	verify := func() error { return f.next.deployed.verify(t.Context(), p.root, true) }
	var observed []string
	_, err = p.apply(ctx, f.read, idle, verify,
		func(name, _, _ string) { observed = append(observed, name) })
	if !errors.Is(err, context.Canceled) || len(observed) != 1 || observed[0] != "Manager bridge updates pending recovery" {
		t.Fatalf("interruption did not leave an attributable pending operation: %v %v", err, observed)
	}
	f.missing(t, path.Join(f.old.deployed.path, bridgeDLL))
	retry, err := f.prepare(t, f.observed)
	if err != nil {
		t.Fatal(err)
	}
	defer retry.root.Close()
	if !retry.resuming {
		t.Fatal("retry did not match the existing operation")
	}
	next, err := retry.apply(t.Context(), f.read, func(context.Context) error { return nil },
		verify, func(_, _, _ string) {})
	if err != nil || next != retry.after {
		t.Fatalf("repair did not resume: %+v %v", next, err)
	}
	f.missing(t, f.old.deployed.path)
	f.missing(t, path.Join(p.profile.profile, r2BridgeOperationName))
	f.verifyUnrelated(t, p)
}

func TestR2BridgeRepairRejectsSelectionChangedBeforeWriting(t *testing.T) {
	f := fixtureR2Bridge(t, "r2modman", false)
	p, err := f.prepare(t, f.observed)
	if err != nil {
		t.Fatal(err)
	}
	defer p.root.Close()
	reader := func(ctx context.Context, root, manager string) (managerSelection, error) {
		current, err := f.read(ctx, root, manager)
		current.Selection = r2ManagerSelectionToken(f.database+".other", current, f.metadata)
		return current, err
	}
	_, err = p.apply(t.Context(), reader, func(context.Context) error { return nil },
		func() error { t.Fatal("repair ran despite the selection change"); return nil }, func(_, _, _ string) {})
	if !errors.Is(err, errR2BridgeSelection) {
		t.Fatalf("update did not refuse the changed profile: %v", err)
	}
	if !bytes.Equal(f.mods, f.file(t, path.Join(p.profile.profile, "mods.yml"))) {
		t.Fatal("the refused update changed the selected profile")
	}
	if err := f.old.deployed.verify(t.Context(), p.root, true); err != nil {
		t.Fatal(err)
	}
	f.missing(t, f.next.deployed.path)
	f.missing(t, path.Join(p.profile.profile, r2BridgeOperationName))
}
