package desktop

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"slices"
	"testing"
)

func sessionPackageFixture(t *testing.T, app *App, root *os.Root, files map[string][]byte) packItem {
	t.Helper()
	if err := root.MkdirAll("plugins", 0700); err != nil {
		t.Fatal(err)
	}
	digest := syncDigest(files["Nested/Example.dll"])
	archive := &localArchive{ID: "example", SHA256: digest, Files: files}
	if err := installLocalArchive(app.dir, root.Name(), localInstallTestSource, archive); err != nil {
		t.Fatal(err)
	}
	return packItem{ID: archive.ID, SHA256: digest, Role: "required", SourceRef: localInstallTestSource}
}

func TestSessionPackageStagingRequiresCompleteIndependentInstall(t *testing.T) {
	bridge := sessionFixtureBridge(t)
	host, guest := temporaryRoot(t), temporaryRoot(t)
	app := newPackExchangeTestApp(t, guest.Name())
	packageFiles := map[string][]byte{
		"Nested/Example.dll":   append(localArchiveTestDLL(), byte(12)),
		"Nested/data/map.json": []byte("{\"fixture\":true}"),
	}
	pin := sessionPackageFixture(t, app, host, packageFiles)
	fileInF7Fixture(t, host, "plugins/ModConfMenu/ModConfMenu.dll", string(localArchiveTestDLL()))
	fileInF7Fixture(t, host, "plugins/PlayerSync/"+bridgeDLL, string(bridge))
	fileInF7Fixture(t, guest, "plugins/ModConfMenu/ModConfMenu.dll", string(localArchiveTestDLL()))
	fileInF7Fixture(t, guest, "plugins/PlayerSync/"+bridgeDLL, string(bridge))
	fileInF7Fixture(t, host, "config/private.cfg", "host-private configuration")
	writeSessionLoaderFixture(t, guest)

	manifest, transfers, err := app.snapshotHostSession(t.Context(), host.Name(), "manual", []packItem{pin})
	if err != nil {
		t.Fatal(err)
	}
	if len(manifest.Files) != 4 || !hasSessionPackages(manifest.Files) || len(transfers) != 2 {
		t.Fatalf("expected two package entries and two transferable files, got %+v", manifest)
	}
	digest := syncDigest(packageFiles["Nested/data/map.json"])
	if transfers[digest] != nil || validSessionRequests(manifest, []string{digest}) {
		t.Fatal("the companion file was made transferable")
	}
	if _, err := app.prepareSessionStage(t.Context(), guest.Name(), "manual", manifest, nil, transfers, nil); err == nil {
		t.Fatal("a guest without an independent copy of the complete package prepared the profile")
	}

	sessionPackageFixture(t, app, guest, packageFiles)
	stage, err := app.prepareSessionStage(t.Context(), guest.Name(), "manual", manifest, nil, transfers, nil)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range packageFiles {
		actual, err := os.ReadFile(filepath.Join(stage.Root, filepath.FromSlash(sessionPackageDir+"example/"+name)))
		if err != nil || !bytes.Equal(actual, want) {
			t.Fatalf("package member %s was missing or moved relative to its DLL: %v", name, err)
		}
	}
	if err := app.verifyHostSession(t.Context(), guest.Name(), "manual", steamInviteRequiredPlugins(manifest), manifest); err != nil {
		t.Fatalf("the running-game check skipped or failed to verify the complete guest package: %v", err)
	}
	partial := sessionManifest{Files: slices.DeleteFunc(slices.Clone(manifest.Files), func(f sessionFile) bool {
		return f.SHA256 == digest
	})}
	if _, err := app.prepareSessionStage(t.Context(), guest.Name(), "manual", partial, nil, transfers, nil); err == nil {
		t.Fatal("the staged profile accepted a manifest with a missing companion")
	}
	fileInF7Fixture(t, guest, path.Join(localArchiveDestination("example"), "files/Nested/data/map.json"), "changed")
	if _, err := app.prepareSessionStage(t.Context(), guest.Name(), "manual", manifest, nil, transfers, nil); err == nil {
		t.Fatal("changed guest files passed receipt verification")
	}
	fileInF7Fixture(t, host, path.Join(localArchiveDestination("example"), "files/Nested/extra.json"), "unreviewed")
	if err := app.verifyHostSession(t.Context(), host.Name(), "manual", []packItem{pin}, manifest); err == nil {
		t.Fatal("host package accepted an extra file outside its installation receipt")
	}
}

func TestSessionPackagePathRequiresPortableOwnerAndAssets(t *testing.T) {
	for _, bad := range []string{
		"example/../file.json",
		"EXAMPLE/Example.dll",
		"example/NUL.json",
		"example/companion.dll",
		"example/Nested/Tools.ps1",
		"example/Nested/Archive.zip",
	} {
		if sessionManifestPath(sessionPackageDir + bad) {
			t.Errorf("accepted invalid package member %q", bad)
		}
	}
	main := sessionFile{Path: sessionPackageDir + "example/Nested/Example.dll"}
	asset := sessionFile{Path: sessionPackageDir + "example/nested/asset.json"}
	if err := validateSessionPackages([]sessionFile{main, asset}, map[string]string{"example": "fixture"}); err == nil {
		t.Fatal("accepted directories with colliding case")
	}
	if err := validateSessionPackages([]sessionFile{asset}, map[string]string{"example": "fixture"}); err == nil {
		t.Fatal("accepted an asset without a package DLL")
	}
}

func TestSessionPackageIgnoresDisabledImportBesideRegularDeployment(t *testing.T) {
	root := temporaryRoot(t)
	dll := localArchiveTestDLL()
	active := modpackLocal{path: "plugins/Manager/Example.dll", digest: syncDigest(dll), copies: 1}
	fileInF7Fixture(t, root, active.path, string(dll))
	old := path.Join(localArchiveDestination("example"), "files")
	fileInF7Fixture(t, root, path.Join(old, "data/level.bundle"), "old asset")
	if _, err := isLocalSessionPackage(t.Context(), root, nil, "example", active); err == nil {
		t.Fatal("a regular active DLL bypassed an old local package with no disabled copy")
	}
	fileInF7Fixture(t, root, path.Join(old, "Nested/Example.DLL.disabled"), string(dll))
	if local, err := isLocalSessionPackage(t.Context(), root, nil, "example", active); err != nil || local {
		t.Fatalf("a disabled import blocked the sole exact regular DLL: local=%t error=%v", local, err)
	}
	changed := active
	changed.digest = syncDigest([]byte("different DLL"))
	if _, err := isLocalSessionPackage(t.Context(), root, nil, "example", changed); err == nil {
		t.Fatal("a changed regular DLL was accepted")
	}
	fileInF7Fixture(t, root, path.Join(old, "Nested/Other.DLL"), string(dll))
	if _, err := isLocalSessionPackage(t.Context(), root, nil, "example", active); err == nil {
		t.Fatal("an old import with an active nested DLL was treated as dormant")
	}
}

func TestVortexSessionPackageReadsOnlyItsAttestedMembers(t *testing.T) {
	fixture := missingVortexProfileFixture(t)
	const packageName = "example-package"
	const dll = "Example/Example.dll"
	const member = "Example/Data/level.bundle"
	data := map[string][]byte{
		dll:    localArchiveTestDLL(),
		member: []byte("bundle fixture"),
	}
	addMember := func(relative string, bytes []byte) {
		t.Helper()
		relative = filepath.FromSlash(relative)
		staged := filepath.Join(fixture.game.StagingPath, packageName, relative)
		deployed := filepath.Join(fixture.root, "plugins", relative)
		for _, directory := range []string{filepath.Dir(staged), filepath.Dir(deployed)} {
			if err := os.MkdirAll(directory, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(staged, bytes, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(staged, deployed); err != nil {
			t.Skipf("file symlinks unavailable: %v", err)
		}
		entries := fixture.pluginManifest["files"].([]map[string]string)
		fixture.pluginManifest["files"] = append(entries, map[string]string{"source": packageName, "relPath": relative})
		writeVortexTestJSON(t, fixture.pluginManifestFile, fixture.pluginManifest)
	}
	for relative, bytes := range data {
		addMember(relative, bytes)
	}
	root, err := os.OpenRoot(fixture.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	links := currentVortexLinks(root)
	if links == nil {
		t.Fatal("Vortex could not verify the package deployment")
	}
	defer links.close()
	if _, _, err := linkedVortexDigest(links, "plugins/"+member, 1024); err == nil {
		t.Fatal("the ordinary Vortex reader accepted an unreviewed asset")
	}
	entries, payload, err := vortexSessionPackage(t.Context(), links, nil, "example", "plugins/"+dll, syncDigest(data[dll]), false)
	entry := entries[sessionPackageDir+"example/Data/level.bundle"]
	if err != nil || len(entries) != 2 || !bytes.Equal(payload[entry.SHA256], data[member]) {
		t.Fatalf("the package reader did not verify the exact independent asset and DLL: %v", err)
	}
	t.Run("inactive import", func(t *testing.T) {
		old := path.Join(localArchiveDestination("example"), "files")
		fileInF7Fixture(t, root, path.Join(old, "Example.dll.disabled"), string(data[dll]))
		fileInF7Fixture(t, root, path.Join(old, "Data/level.bundle"), "old asset")
		active := modpackLocal{path: "plugins/" + dll, digest: syncDigest(data[dll]), copies: 1}
		if local, err := isLocalSessionPackage(t.Context(), root, links, "example", active); err != nil || local {
			t.Fatalf("a dormant local import blocked the sole verified Vortex DLL: local=%t error=%v", local, err)
		}
		if _, err := isLocalSessionPackage(t.Context(), root, nil, "example", active); err == nil {
			t.Fatal("the dormant import was ignored without Vortex ownership proof")
		}
		active.copies = 2
		if _, err := isLocalSessionPackage(t.Context(), root, links, "example", active); err == nil {
			t.Fatal("the dormant import was ignored with multiple active copies")
		}
		active.copies = 1
		fileInF7Fixture(t, root, path.Join(old, "Data/Legacy.dll"), string(data[dll]))
		if _, err := isLocalSessionPackage(t.Context(), root, links, "example", active); err == nil {
			t.Fatal("the old import with an active DLL was treated as dormant")
		}
	})
	addMember("Example/private.cfg", []byte("not approved for synchronization"))
	changed := currentVortexLinks(root)
	if changed == nil {
		t.Fatal("expected a verifiable deployment manifest after adding the test entry")
	}
	defer changed.close()
	if _, _, err := vortexSessionPackage(t.Context(), changed, nil, "example", "plugins/"+dll, syncDigest(data[dll]), false); err == nil {
		t.Fatal("an unreviewed private config did not block the package")
	}
}

func TestVortexSessionPackageRecognizesAssetsOfSelectedSibling(t *testing.T) {
	for _, tc := range []struct {
		name, plugin, sibling, siblingID, member, siblingDigest string
	}{
		{"CorridorsExtended and version check", "ModVersionCheck", "CorridorsExtended", "corridorsextended", "wall_corridors", sessionCorridorsSHA},
		{"ModConfMenu addon and fonts", "ModConfMenu.Addon", "ModConfMenu", "modconfmenu", "fonts/OFL.txt", sessionMenuLocalSHA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const deployed = "plugins/Pack/"
			dll, sibling := deployed+tc.plugin+".dll", deployed+tc.sibling+".dll"
			links := &vortexLinkInventory{files: map[string]string{}, paths: map[string]string{}}
			add := func(target, source string) {
				key := steamPathKey(filepath.FromSlash(target))
				links.paths[key] = target
				links.files[key] = filepath.FromSlash(source)
			}
			add(dll, "package/"+tc.plugin+".dll")
			add(sibling, "package/"+tc.sibling+".dll")
			add(deployed+tc.member, "package/"+tc.member)
			pin := modpackLocal{path: sibling, digest: tc.siblingDigest, copies: 1}
			selected := map[string]modpackLocal{tc.siblingID: pin}
			id := modpackID(tc.plugin + ".dll")
			collect := func(selected map[string]modpackLocal) error {
				entries, _, err := vortexSessionPackage(t.Context(), links, selected, id, dll, syncDigest([]byte(tc.plugin)), false)
				if len(entries) != 0 {
					t.Fatal("the reviewed sibling asset was offered twice")
				}
				return err
			}
			if err := collect(selected); err != nil {
				t.Fatalf("a selected sibling's reviewed asset blocked its companion: %v", err)
			}
			if err := collect(nil); err == nil {
				t.Fatal("the sibling's unselected asset was ignored")
			}
			add(sibling, "different-package/"+tc.sibling+".dll")
			if err := collect(selected); err == nil {
				t.Fatal("a DLL from a different Vortex package claimed the asset")
			}
			add(sibling, "package/"+tc.sibling+".dll")
			wrong := pin
			wrong.digest = syncDigest([]byte("wrong build"))
			if err := collect(map[string]modpackLocal{tc.siblingID: wrong}); err == nil {
				t.Fatal("an unreviewed sibling build claimed the asset")
			}
			add(deployed+"unknown.cfg", "package/unknown.cfg")
			if err := collect(selected); err == nil {
				t.Fatal("an unreviewed config was ignored in a multi-plugin package")
			}
		})
	}
}
