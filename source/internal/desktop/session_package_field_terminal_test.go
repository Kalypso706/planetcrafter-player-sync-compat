package desktop

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fieldTerminalFiles() map[string][]byte {
	return map[string][]byte{
		"FieldTerminal.dll":      append(localArchiveTestDLL(), 1),
		"MP3Sharp.dll":           append(runtimeCompanionFixture(), 2),
		"NLayer.dll":             append(runtimeCompanionFixture(), 3),
		"NVorbis.dll":            append(runtimeCompanionFixture(), 4),
		"fieldterminal":          []byte("bundle fixture"),
		"Backgrounds/ReadMe.txt": []byte("installation notes"),
	}
}

func deployLinkedSessionPackage(t *testing.T, fixture vortexDeploymentFixture, owner, folder string, files map[string][]byte) map[string]bool {
	t.Helper()
	ids := make(map[string]bool)
	for member, data := range files {
		relative := filepath.Join(folder, member)
		staged := filepath.Join(fixture.game.StagingPath, owner, relative)
		deployed := filepath.Join(fixture.root, "plugins", relative)
		for _, dir := range []string{filepath.Dir(staged), filepath.Dir(deployed)} {
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(staged, data, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(staged, deployed); err != nil {
			t.Skipf("file symlinks unavailable: %v", err)
		}
		fixture.pluginManifest["files"] = append(fixture.pluginManifest["files"].([]map[string]string),
			map[string]string{"source": owner, "relPath": relative})
		if id := modpackID(member); id != "" {
			ids[id] = true
		}
	}
	writeVortexTestJSON(t, fixture.pluginManifestFile, fixture.pluginManifest)
	return ids
}

func TestVortexFieldTerminalRetainsInstalledBundleAndCompanions(t *testing.T) {
	for _, folder := range []string{"", "FieldTerminal"} {
		t.Run("deployment/"+folder, func(t *testing.T) {
			f := missingVortexProfileFixture(t)
			files := fieldTerminalFiles()
			ids := deployLinkedSessionPackage(t, f, "terminal", folder, files)
			root, err := os.OpenRoot(f.root)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			links := currentVortexLinks(root)
			if links == nil {
				t.Fatal("no current Vortex deployment proof")
			}
			defer links.close()
			inventory, err := scanModpackWithLinks(root.Name(), ids, true)
			if err != nil || inventory.incomplete {
				t.Fatalf("incomplete Vortex inventory: %v", err)
			}
			filesByPath, payload, err := readLocalSessionSidecarPackage(t.Context(), root, links, inventory.files, sessionFieldTerminal)
			if err != nil || len(filesByPath) != len(files) {
				t.Fatalf("incomplete Field Terminal package: %v", err)
			}
			for leaf, data := range files {
				path := sessionPackageDir + sessionFieldTerminal + "/" + leaf
				rec := filesByPath[path]
				if !rec.matches(payload[syncDigest(data)]) || rec.Path != path {
					t.Fatalf("missing or changed package member %s", leaf)
				}
			}
			delete(inventory.files, "nlayer")
			if _, _, err := readLocalSessionSidecarPackage(t.Context(), root, links, inventory.files, sessionFieldTerminal); err == nil ||
				!strings.Contains(err.Error(), "nlayer") {
				t.Fatalf("unselected companion did not block the offer: %v", err)
			}
		})
	}
}

func TestWarningSoundsRequiresExactLocalFiles(t *testing.T) {
	f := missingVortexProfileFixture(t)
	files := map[string][]byte{
		"WarningSounds.dll":                 append(localArchiveTestDLL(), 7),
		"WarningSounds/hunger_critical.wav": []byte("hunger critical fixture"),
		"WarningSounds/hunger_warning.wav":  []byte("hunger warning fixture"),
		"WarningSounds/oxygen_critical.wav": []byte("oxygen critical fixture"),
		"WarningSounds/oxygen_warning.wav":  []byte("oxygen warning fixture"),
		"WarningSounds/thirst_critical.wav": []byte("thirst critical fixture"),
		"WarningSounds/thirst_warning.wav":  []byte("thirst warning fixture"),
	}
	ids := deployLinkedSessionPackage(t, f, "warning-sounds", "", files)
	host, err := os.OpenRoot(f.root)
	if err != nil {
		t.Fatal(err)
	}
	defer host.Close()
	links := currentVortexLinks(host)
	if links == nil {
		t.Fatal("no current Vortex deployment proof")
	}
	defer links.close()
	inventory, err := scanModpackWithLinks(host.Name(), ids, true)
	if err != nil || inventory.incomplete {
		t.Fatalf("incomplete Vortex inventory: %v", err)
	}
	entries, _, err := readLocalSessionSidecarPackage(t.Context(), host, links, inventory.files, sessionWarningSounds)
	if err != nil || len(entries) != len(files) {
		t.Fatalf("Vortex Warning Sounds package was not verified: %v", err)
	}
	guest := temporaryRoot(t)
	a := newPackExchangeTestApp(t, guest.Name())
	const directory = "plugins/Nexus-WarningSounds/"
	manifest := sessionManifest{}
	for leaf, data := range files {
		fileInF7Fixture(t, guest, directory+leaf, string(data))
		entry := entries[sessionPackageDir+sessionWarningSounds+"/"+leaf]
		if !entry.matches(data) {
			t.Fatalf("the manifest does not pin %s", leaf)
		}
		manifest.Files = append(manifest.Files, entry)
	}
	for _, file := range manifest.Files {
		if validSessionRequests(manifest, []string{file.SHA256}) {
			t.Fatal("an independently installed Warning Sounds file was available for transfer")
		}
	}
	if fromGuest, err := a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "r2modman", manifest); err != nil ||
		len(fromGuest) != len(files) {
		t.Fatalf("r2modman Warning Sounds files were not independently verified: %v", err)
	}
	fileInF7Fixture(t, guest, directory+"WarningSounds/extra.wav", "unexpected fixture")
	if _, err := a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "r2modman", manifest); err == nil {
		t.Fatal("an unreviewed WAV was accepted from the guest package")
	}
	if err := guest.Remove(directory + "WarningSounds/extra.wav"); err != nil {
		t.Fatal(err)
	}
	fileInF7Fixture(t, guest, directory+"WarningSounds/thirst_warning.wav", "changed fixture")
	if _, err := a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "r2modman", manifest); err == nil {
		t.Fatal("a changed sound was accepted from the guest package")
	}
	if err := guest.Remove(directory + "WarningSounds/thirst_warning.wav"); err != nil {
		t.Fatal(err)
	}
	if _, err := a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "r2modman", manifest); err == nil {
		t.Fatal("a missing warning sound was accepted from the guest package")
	}
}

func TestFieldTerminalGuestUsesOnlyItsInstalledBundle(t *testing.T) {
	a, host := newGuestSessionFixture(t, "host")
	guest := temporaryRoot(t)
	const folder = "plugins/Nexus-FieldTerminal/FieldTerminal/"
	files := fieldTerminalFiles()
	lib, _, err := loadPackLibrary(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	items := slices.Clone(lib.Activations[host.Name()].Active.Items)
	for leaf, data := range files {
		fileInF7Fixture(t, host, folder+leaf, string(data))
		fileInF7Fixture(t, guest, folder+leaf, string(data))
		if id := modpackID(leaf); id != "" {
			items = append(items, packItem{ID: id, Role: "required", SHA256: syncDigest(data)})
		}
	}
	manifest, transferred, err := a.snapshotHostSession(t.Context(), host.Name(), "manual", items)
	if err != nil {
		t.Fatal(err)
	}
	for _, data := range files {
		if _, ok := transferred[syncDigest(data)]; ok {
			t.Fatal("Field Terminal requires an independent install")
		}
	}
	local, err := a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "r2modman", manifest)
	if err != nil || len(local) != len(files) {
		t.Fatalf("guest did not verify its complete Field Terminal install: %v", err)
	}
	for name, data := range files {
		if !slices.Equal(local[syncDigest(data)], data) {
			t.Fatalf("the independently installed %s differs", name)
		}
	}
	for _, missing := range []string{"fieldterminal", "MP3Sharp.dll", "Backgrounds/ReadMe.txt"} {
		t.Run("missing/"+missing, func(t *testing.T) {
			if err := guest.Remove(folder + missing); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { fileInF7Fixture(t, guest, folder+missing, string(files[missing])) })
			if _, err := a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "r2modman", manifest); err == nil {
				t.Fatal("the guest accepted an incomplete Field Terminal install")
			}
		})
	}
	unpinned := slices.Clone(items)
	for i, item := range unpinned {
		if item.ID == "nvorbis" {
			unpinned[i].SHA256 = ""
		}
	}
	if _, _, err := a.snapshotHostSession(t.Context(), host.Name(), "manual", unpinned); err == nil {
		t.Fatal("the host accepted an unpinned Field Terminal companion")
	}
	changed := maps.Clone(files)
	changed["NLayer.dll"] = append(slices.Clone(changed["NLayer.dll"]), 5)
	fileInF7Fixture(t, guest, folder+"NLayer.dll", string(changed["NLayer.dll"]))
	if _, err := a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "r2modman", manifest); err == nil {
		t.Fatal("the guest accepted a different Field Terminal companion build")
	}
}
