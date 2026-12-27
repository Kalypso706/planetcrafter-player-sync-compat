package desktop

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"testing"
)

func TestR2BridgeRepairRecognizesInstalledProductionSource(t *testing.T) {
	for _, installed := range []struct {
		packageName, archiveSHA, dllSHA string
		version                         hostR2PackageVersion
	}{
		{
			"PlayerSync-Bridge_a8c48502ba6b",
			"a8c48502ba6b41afb8944f4a21734369d090a49dfa51aa18a59317db51402134",
			"9d69fa6933281248a6a6ff4a0fb2728da7baf89653800530407bef4f0af458bd",
			hostR2PackageVersion{Major: 1, Minor: 1, Patch: 6},
		},
		{
			"PlayerSync-Bridge_4df393e8a6f2",
			"4df393e8a6f2dccc6067647480469cacf29e8e60382cb068980c678916e3e89c",
			"c88986a85a0cd073deb93a066b650b7d6c0cd7d01f477e493fa29c92e9387b78",
			hostR2PackageVersion{Major: 1, Minor: 1, Patch: 6},
		},
		{
			"PlayerSync-Bridge_ac6508bc3722",
			"ac6508bc37220720062aeb8526d2f9f654fd7a3fe33fdc131f8d5cbbee7cab38",
			"a838b5fba2a0688bb931e870cd2ec2e692eb2c2c5ed3218b3d9fa275421a4e9e",
			hostR2PackageVersion{Major: 1, Minor: 1, Patch: 6},
		},
		{
			"PlayerSync-Bridge_ef70d2a61ea4",
			"ef70d2a61ea498474640c9b255b337f206f5961586cc16701357453710a54ee3",
			"fb658ddb3052b672a4d6b9ac28477ee8bd70413d9bb117b5f4fa7b5098f74739",
			hostR2PackageVersion{Major: 1, Minor: 2, Patch: 0},
		},
	} {
		t.Run(installed.packageName, func(t *testing.T) {
			testR2BridgeRepairProductionSource(t, installed.packageName, installed.archiveSHA, installed.dllSHA, installed.version)
		})
	}
}

func testR2BridgeRepairProductionSource(t *testing.T, packageName, archiveSHA, dllSHA string, recognized hostR2PackageVersion) {
	t.Helper()
	const unknownPackage = "PlayerSync-Bridge_000000000000"
	version := fmt.Sprintf("%d.%d.%d", recognized.Major, recognized.Minor, recognized.Patch)
	matches := 0
	for _, source := range r2OwnedBridgeSources {
		if source.name() == packageName {
			if source.archiveSHA != archiveSHA || source.dllSHA != dllSHA || source.version != version {
				t.Fatalf("the installed %s bridge must match its exact archive and DLL", version)
			}
			matches++
		}
	}
	if matches != 1 {
		t.Fatalf("want one recorded source for the installed bridge, got %d", matches)
	}
	wrongVersion := recognized
	wrongVersion.Patch++
	if !knownR2BootstrapNativeName(packageName, recognized) ||
		knownR2BootstrapNativeName(unknownPackage, recognized) ||
		knownR2BootstrapNativeName(packageName, wrongVersion) {
		t.Fatal("native recognition did not stay bound to the installed package name and version")
	}
	inspection := setupInspection{
		Root: filepath.Join(t.TempDir(), "BepInEx"), Manager: "r2modman", BepInEx: true, ModConfMenu: true,
		InstalledSHA256: dllSHA,
		f7View: f7View{
			F7Path: path.Join("plugins", packageName, bridgeDLL), F7Ownership: "external", F7FlagsVerified: true,
		},
	}
	if !r2BridgeRepairAvailable(inspection, DesktopVersion) {
		t.Fatal("the installed production bridge did not qualify for the repair check")
	}
	if r2BridgeRepairAvailable(inspection, "1.1.5") {
		t.Fatal("the installed bridge qualified for a downgrade")
	}
	inspection.F7Path = path.Join("plugins", unknownPackage, bridgeDLL)
	if r2BridgeRepairAvailable(inspection, DesktopVersion) {
		t.Fatal("the installed DLL hash admitted a different package")
	}
	inspection.F7Path = path.Join("plugins", packageName, bridgeDLL)
	inspection.InstalledSHA256 = "fe689f2878cb4441659ee14bc1063d7a658157cf99da935d4745e6e22baa8836"
	if r2BridgeRepairAvailable(inspection, DesktopVersion) {
		t.Fatal("the installed package name admitted a different release's DLL")
	}
}

// These fixtures contain a recognized earlier package and the record layout
// emitted by native r2modman after re-saving the profile. Use the public
// desktop overlay to verify the bundled bridge with the dependency records
// that reach Host/Join in production.
func TestR2BridgeRepairReleaseFixture(t *testing.T) {
	fixture := os.Getenv("PLAYER_SYNC_TEST_R2_BRIDGE_FIXTURE")
	if fixture == "" {
		t.Skip("set PLAYER_SYNC_TEST_R2_BRIDGE_FIXTURE to the ThePlanetCrafter fixture directory")
	}
	bundle, err := checkCompiledBridge()
	if err != nil {
		t.Fatal("test requires the current public overlay", err)
	}
	target, err := r2BridgeTarget(bundle)
	if err != nil {
		t.Fatal(err)
	}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	destination := filepath.Join(base, "ThePlanetCrafter")
	input := os.DirFS(fixture)
	if err := fs.WalkDir(input, ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > 2<<20 {
			t.Fatalf("invalid fixture member %q: %v", name, err)
		}
		data, err := fs.ReadFile(input, name)
		if err != nil {
			return err
		}
		writeSteamFixture(t, filepath.Join(destination, filepath.FromSlash(name)), string(data))
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	selection := managerSelection{
		Manager: "r2modman", Status: managerSelectionReady, Name: "Shared Test",
		Root: filepath.Join(destination, "profiles", "Shared Test", "BepInEx"),
	}
	profile, err := hostR2ReadProfile(t.Context(), selection.Root, selection.Manager)
	if err != nil {
		t.Fatal(err)
	}
	var source r2OwnedBridgeRelease
	for _, pkg := range profile.packages {
		for _, release := range r2OwnedBridgeSources {
			if pkg.Name != release.name() || !pkg.nativeImport() {
				continue
			}
			if source != (r2OwnedBridgeRelease{}) {
				t.Fatal("fixture contains multiple recognized source packages")
			}
			source = release
		}
	}
	if source == (r2OwnedBridgeRelease{}) || source.dllSHA == target.dllSHA {
		t.Fatal("fixture requires one recognized package with a different bridge from the current bundle")
	}
	database := filepath.Join(base, "selection-test.leveldb")
	selection.Selection = r2ManagerSelectionToken(database, selection, profile.metadata)
	repair, err := prepareR2BridgeRepair(t.Context(), selection, []r2ManagerLocation{{db: database}},
		bundle, source, target)
	if err != nil {
		t.Fatal(err)
	}
	defer repair.root.Close()
	read := func(ctx context.Context, root, manager string) (managerSelection, error) {
		current, err := hostR2ReadProfile(ctx, root, manager)
		next := selection
		next.Selection = r2ManagerSelectionToken(database, next, current.metadata)
		return next, err
	}
	next, err := repair.apply(t.Context(), read, func(context.Context) error { return nil }, func() error {
		return repair.next.deployed.verify(t.Context(), repair.root, true)
	}, func(_, _, _ string) {})
	if err != nil || next != repair.after {
		t.Fatalf("real package repair did not converge: %+v %v", next, err)
	}
	actual, err := hostR2ReadProfile(t.Context(), next.Root, next.Manager)
	if err != nil || len(actual.packages) != 3 {
		t.Fatalf("native package metadata did not survive: %+v %v", actual.packages, err)
	}
	for _, pkg := range actual.packages {
		if !pkg.nativeImport() {
			t.Fatalf("native deployment no longer recognizes %s", pkg.Name)
		}
	}
	cacheManifest := path.Join(repair.old.cache.path, "manifest.json")
	before, err := fs.ReadFile(input, cacheManifest)
	after, present, readErr := readProvisionFile(t.Context(), repair.root, cacheManifest)
	if err != nil || readErr != nil || !present || !bytes.Equal(before, after) {
		t.Fatalf("original cache manifest was altered: %v %v", err, readErr)
	}
}
