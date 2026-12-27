package desktop

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func guestPackageRecords(id string, files map[string][]byte) []sessionFile {
	var result []sessionFile
	for _, name := range slices.Sorted(maps.Keys(files)) {
		result = append(result, sessionFileRecord(sessionPackageDir+id+"/"+name, files[name]))
	}
	return result
}

func TestGuestPublisherArchiveVerifiesWrapperAndEveryMember(t *testing.T) {
	files := fieldTerminalFiles()
	var members []localArchiveTestMember
	for _, name := range slices.Sorted(maps.Keys(files)) {
		members = append(members, localArchiveTestMember{name: "Publisher (MAP)/" + name, data: files[name]})
	}
	input := makeLocalArchiveTestZIP(t, members...)
	review := guestPackageRelease{id: sessionFieldTerminal, archiveSHA: syncDigest(input), archiveSize: int64(len(input))}
	manifest := guestPackageRecords(sessionFieldTerminal, files)
	payloads, err := verifyGuestPublisherArchive(t.Context(), review, manifest, input)
	if err != nil || len(payloads) != len(manifest) {
		t.Fatalf("reviewed archive failed verification: %v", err)
	}
	for _, file := range manifest {
		if !file.matches(payloads[file.SHA256]) {
			t.Fatalf("could not stage %s", file.Path)
		}
	}
	for _, change := range []struct {
		name string
		edit func([]sessionFile) []sessionFile
	}{
		{"missing member", func(files []sessionFile) []sessionFile { return files[1:] }},
		{"different hash", func(files []sessionFile) []sessionFile {
			files[0].SHA256 = syncDigest([]byte("unapproved file"))
			return files
		}},
		{"different path", func(files []sessionFile) []sessionFile {
			files[0].Path = sessionPackageDir + sessionFieldTerminal + "/somewhere/ReadMe.txt"
			return files
		}},
	} {
		t.Run(change.name, func(t *testing.T) {
			if _, err := verifyGuestPublisherArchive(t.Context(), review, change.edit(slices.Clone(manifest)), input); err == nil {
				t.Fatal("archive satisfied a changed manifest")
			}
		})
	}
	tampered := slices.Clone(input)
	tampered[0] ^= 1
	if _, err := verifyGuestPublisherArchive(t.Context(), review, manifest, tampered); err == nil {
		t.Fatal("altered archive passed release verification")
	}
}

func TestGuestPublisherArchiveRejectsUnapprovedLayout(t *testing.T) {
	dll := fieldTerminalFiles()["FieldTerminal.dll"]
	bundle := []byte("bundle fixture")
	files := map[string][]byte{"FieldTerminal.dll": dll, "fieldterminal": bundle}
	wants := guestPackageRecords(sessionFieldTerminal, files)
	for _, item := range []struct {
		name   string
		member localArchiveTestMember
	}{
		{"outside main folder", localArchiveTestMember{name: "Outside/fieldterminal", data: bundle}},
		{"traversal", localArchiveTestMember{name: "Publisher/../fieldterminal", data: bundle}},
		{"symlink", localArchiveTestMember{name: "Publisher/fieldterminal", data: bundle, mode: fs.ModeSymlink}},
		{"case collision", localArchiveTestMember{name: "publisher/FIELDTERMINAL.DLL", data: bundle}},
	} {
		t.Run(item.name, func(t *testing.T) {
			archive := makeLocalArchiveTestZIP(t, localArchiveTestMember{name: "Publisher/FieldTerminal.dll", data: dll}, item.member)
			release := guestPackageRelease{id: sessionFieldTerminal, archiveSHA: syncDigest(archive), archiveSize: int64(len(archive))}
			if _, err := verifyGuestPublisherArchive(t.Context(), release, wants, archive); err == nil {
				t.Fatal("unsupported publisher archive layout passed verification")
			}
		})
	}
}

func TestGuestPackageRequirementsAggregate(t *testing.T) {
	root := temporaryRoot(t)
	a := newPackExchangeTestApp(t, root.Name())
	files := append(guestPackageRecords(sessionWarningSounds, map[string][]byte{"WarningSounds.dll": localArchiveTestDLL()}),
		guestPackageRecords(sessionFieldTerminal, fieldTerminalFiles())...)
	_, err := a.verifiedSessionPackageFiles(t.Context(), root.Name(), "manual", sessionManifest{Files: files})
	var wanted *guestPackageRequirementsError
	if !errors.As(err, &wanted) || len(wanted.Requirements) != 2 {
		t.Fatalf("expected both missing packages, got %v", err)
	}
	for i, name := range []string{sessionFieldTerminal, sessionWarningSounds} {
		got := wanted.Requirements[i]
		if got.ID != name || got.Reason != "missing" || got.ArchiveSize <= 0 || !modpackSHA256Pattern.MatchString(got.ArchiveSHA256) {
			t.Fatalf("missing package lacked a reviewed release: %+v", got)
		}
	}
}

func TestGuestArchiveCacheWithPublisherZIP(t *testing.T) {
	archivePath := os.Getenv("PLAYERSYNC_TEST_FIELDTERMINAL_ZIP")
	if archivePath == "" {
		t.Skip("set PLAYERSYNC_TEST_FIELDTERMINAL_ZIP to the original Nexus #220 version 1.1.0 archive")
	}
	file, err := os.Open(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	review, _ := approvedGuestPackageRelease(sessionFieldTerminal)
	input, err := io.ReadAll(io.LimitReader(file, review.archiveSize+1))
	if err != nil || int64(len(input)) != review.archiveSize || syncDigest(input) != review.archiveSHA {
		t.Fatal("test archive does not match the reviewed publisher release")
	}
	z, err := openLocalZIP(input)
	if err != nil {
		t.Fatal(err)
	}
	members, _, err := localArchiveMembers(z)
	if err != nil {
		t.Fatal(err)
	}
	// Mirror the Vortex deployment using the original ZIP and the known data
	// directory name. The existing host reader produces the expected records.
	host := temporaryRoot(t)
	guest := temporaryRoot(t)
	for name, member := range members {
		payload, err := readLocalArchiveFile(member)
		if err != nil {
			t.Fatal(err)
		}
		fileInF7Fixture(t, host, "plugins/"+name, string(payload))
	}
	inventory, err := scanModpackWithLinks(host.Name(), nil, false)
	if err != nil || inventory.incomplete {
		t.Fatalf("host inventory could not be read: %v", err)
	}
	records, _, err := readLocalSessionSidecarPackage(t.Context(), host, nil, inventory.files, sessionFieldTerminal)
	if err != nil {
		t.Fatal(err)
	}
	a := newPackExchangeTestApp(t, guest.Name())
	req := newGuestPackageRequirement(sessionFieldTerminal, "missing", records)
	if err := a.cacheGuestPackageArchive(t.Context(), req, input); err != nil {
		t.Fatal(err)
	}
	if _, err := a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "manual", sessionManifest{Files: req.Files}); err != nil {
		t.Fatalf("fresh invitation did not reuse the cache: %v", err)
	}
	if installed, err := os.ReadDir(filepath.Join(guest.Name(), "plugins")); err != nil || len(installed) != 0 {
		t.Fatalf("guest profile was modified: %v", err)
	}
	req.Files[0].SHA256 = syncDigest([]byte("other file"))
	if _, err := a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "manual", sessionManifest{Files: req.Files}); err == nil {
		t.Fatal("cache passed a changed invitation")
	}
	if err := a.cacheGuestPackageArchive(t.Context(), req, input); !errors.Is(err, errGuestPublisherManifest) {
		t.Fatalf("a persistent publisher/manifest mismatch was not classified: %v", err)
	}
}

func TestGuestLooseArchiveOffersBindBuildAndAssets(t *testing.T) {
	const main = sessionHostDir + "ARCHITECT.dll"
	const asset = sessionHostDir + "architect_hud"
	const unrelated = sessionHostDir + "Other.dll"
	files := []sessionFile{
		{Path: main, SHA256: sessionArchitectSHA},
		{Path: asset},
		{Path: unrelated},
	}
	offers := guestLooseArchiveOffers(sessionManifest{Files: files})
	if len(offers) != 1 || len(offers["architect"]) != 2 || offers["architect"][asset].Path != asset {
		t.Fatalf("only the reviewed DLL and companion should be grouped: %+v", offers)
	}
	files[0].SHA256 = syncDigest([]byte("other build"))
	if len(guestLooseArchiveOffers(sessionManifest{Files: files})) != 0 {
		t.Fatal("an unreviewed build received a reviewed local ZIP offer")
	}
}

func TestGuestLooseArchiveOffersKeepModConfMenuSetTogether(t *testing.T) {
	manifest := sessionManifest{Files: []sessionFile{
		{Path: sessionMenuDir + "ModConfMenu.dll", SHA256: sessionMenuLocalSHA},
		{Path: sessionMenuDir + "ModConfMenu.Addon.dll", SHA256: sessionMenuLocalAddon},
		{Path: sessionMenuPatcher, SHA256: sessionMenuLocalPatcher},
		{Path: sessionMenuDir + "theme.json"},
		{Path: sessionMenuDir + sessionMenuFontLicense},
		{Path: sessionMenuDir + "fonts/NotoSansCJKsc-Regular.otf"},
		{Path: sessionHostDir + "Other.dll"},
	}}
	group := guestLooseArchiveOffers(manifest)["modconfmenu"]
	if len(group) != 6 || group[sessionMenuPatcher].SHA256 != sessionMenuLocalPatcher {
		t.Fatalf("local menu was not kept with its patcher and sidecars: %+v", group)
	}
	req := newGuestPackageRequirement("modconfmenu", "incomplete", group)
	err := &guestPackageRequirementsError{Requirements: []guestPackageRequirement{req}}
	if !errors.Is(err, errSessionMenuLocalInstall) || !strings.Contains(err.Error(), "ModConfMenu 9") {
		t.Fatalf("missing local menu did not identify its revision: %v", err)
	}
}

func TestGuestArchiveCacheWithLocalZIPs(t *testing.T) {
	root := os.Getenv("PLAYERSYNC_TEST_GUEST_ZIPS_DIR")
	if root == "" {
		t.Skip("set PLAYERSYNC_TEST_GUEST_ZIPS_DIR to a directory containing the reviewed test ZIPs")
	}
	dir, err := openVortexAbsoluteDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	candidates, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{sessionWarningSounds, "savekeeper", "weatherimpact", "functionalvendingmachine", "celestialcycle", "architect", "autocrafterlimits", "modconfmenu", "hudmetrics"} {
		t.Run(id, func(t *testing.T) {
			release, ok := approvedGuestPackageRelease(id)
			if !ok {
				t.Fatal("no reviewed archive entry")
			}
			var input []byte
			for _, candidate := range candidates {
				if !strings.EqualFold(filepath.Ext(candidate.Name()), ".zip") {
					continue
				}
				info, err := candidate.Info()
				if err != nil || info.Size() != release.archiveSize {
					continue
				}
				data, err := readGuestPackageArchive(t.Context(), dir, candidate.Name(), release.archiveSize)
				if err == nil && syncDigest(data) == release.archiveSHA {
					input = data
					break
				}
			}
			if input == nil {
				t.Fatal("missing the exact reviewed archive")
			}
			reader, err := openLocalZIP(input)
			if err != nil {
				t.Fatal(err)
			}
			members, dlls, err := localArchiveMembers(reader)
			if err != nil || (id != "modconfmenu" && len(dlls) != 1) {
				t.Fatalf("unexpected ZIP contents: %v", err)
			}
			prefix := ""
			if path.Dir(dlls[0]) != "." {
				prefix = path.Dir(dlls[0]) + "/"
			}
			dest := sessionPackageDir + id + "/"
			if release.looseDLLSHA != "" {
				dest = sessionHostDir
			}
			if id == "modconfmenu" {
				prefix, dest = "BepInEx/", ""
			}
			records := make(map[string]sessionFile)
			for name, member := range members {
				data, err := readLocalArchiveFile(member)
				if err != nil {
					t.Fatal(err)
				}
				destination := dest + strings.TrimPrefix(name, prefix)
				records[destination] = sessionFileRecord(destination, data)
			}
			req := newGuestPackageRequirement(id, "missing", records)
			if release.localArchiveOnly && (req.NexusID != "" || req.SourceURL == "") {
				t.Fatal("local-reviewed release should have publisher guidance and no automatic download")
			}
			guest := temporaryRoot(t)
			a := newPackExchangeTestApp(t, guest.Name())
			manifest := sessionManifest{Files: req.Files}
			if err := a.cacheGuestPackageArchive(t.Context(), req, input); err != nil {
				t.Fatal(err)
			}
			var have map[string][]byte
			if release.looseDLLSHA != "" || id == "modconfmenu" {
				var missing []guestPackageRequirement
				have, missing, err = a.cachedGuestLoosePackages(t.Context(), manifest, nil)
				if len(missing) != 0 {
					t.Fatalf("cached archive did not satisfy the invitation: %+v", missing)
				}
			} else {
				have, err = a.verifiedSessionPackageFiles(t.Context(), guest.Name(), "manual", manifest)
			}
			if err != nil || len(have) != len(records) {
				t.Fatalf("incomplete checked archive data: %v", err)
			}
			for name, record := range records {
				if !record.matches(have[record.SHA256]) {
					t.Fatalf("staged bytes differed for %s", name)
				}
			}
			if id == "modconfmenu" {
				patcher := records[sessionMenuPatcher]
				if validSessionRequests(manifest, []string{patcher.SHA256}) {
					t.Fatal("the local ModConfMenu patcher was exposed to transfer")
				}
				if err := verifyInstalledSessionMenu(manifest.Files, preparationFileIndex(manifest), have); err != nil {
					t.Fatalf("the checked complete menu did not satisfy the existing local-only gate: %v", err)
				}
				wrong := slices.Clone(req.Files)
				for i := range wrong {
					if wrong[i].Path == sessionMenuPatcher {
						wrong[i].SHA256 = syncDigest([]byte("changed patcher"))
					}
				}
				req.Files = wrong
				if err := a.cacheGuestPackageArchive(t.Context(), req, input); !errors.Is(err, errGuestPublisherManifest) {
					t.Fatalf("the local archive did not reject a different patcher: %v", err)
				}
			}
		})
	}
}

func TestGuestArchiveFileRejectsLinksPartialFilesAndCancelledPublish(t *testing.T) {
	dir := temporaryRoot(t)
	const name = "publisher.zip"
	bytes := []byte("fixture")
	if err := publishGuestArchive(t.Context(), dir, name, bytes); err != nil {
		t.Fatal(err)
	}
	if _, err := readGuestPackageArchive(t.Context(), dir, name, int64(len(bytes))); err != nil {
		t.Fatal(err)
	}
	if _, err := readGuestPackageArchive(t.Context(), dir, name, int64(len(bytes)+1)); err == nil {
		t.Fatal("wrong archive size passed")
	}
	if _, err := readGuestPackageArchive(t.Context(), dir, "../"+name, int64(len(bytes))); err == nil {
		t.Fatal("an archive path above the approved directory passed")
	}
	if err := os.Symlink(filepath.Join(dir.Name(), name), filepath.Join(dir.Name(), "symlink.zip")); err == nil {
		if _, err := readGuestPackageArchive(t.Context(), dir, "symlink.zip", int64(len(bytes))); err == nil {
			t.Fatal("archive symlink passed")
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := publishGuestArchive(ctx, dir, "cancelled.zip", bytes); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled publish returned %v", err)
	}
	if _, err := dir.Lstat("cancelled.zip"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("cancelled publish left a file: %v", err)
	}
}
