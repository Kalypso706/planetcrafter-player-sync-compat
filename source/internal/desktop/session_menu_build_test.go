package desktop

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

func sessionLocalMenuFixture(t *testing.T) sessionManifest {
	t.Helper()
	return sessionManifest{Files: []sessionFile{
		{Path: sessionMenuDir + "ModConfMenu.dll", SHA256: sessionMenuLocalSHA, Size: 311808},
		{Path: sessionMenuDir + "ModConfMenu.Addon.dll", SHA256: sessionMenuLocalAddon, Size: 37376},
		{Path: sessionMenuPatcher, SHA256: sessionMenuLocalPatcher, Size: 1},
		sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t)),
	}}
}

func TestSessionLocalModConfMenuRequiresMatchingBuild(t *testing.T) {
	matched := sessionLocalMenuFixture(t)
	if err := validateSessionManifest(matched); err != nil {
		t.Fatal(err)
	}

	for _, test := range []struct {
		name   string
		index  int
		digest string
		path   string
	}{
		{name: "mixed main", index: 0, digest: sessionMenuV5SHA},
		{name: "mixed add-on", index: 1, digest: sessionMenuV5AddonSHA},
		{name: "mixed patcher", index: 2, digest: sessionMenuPatchSHA},
		{name: "missing add-on", index: 1},
		{name: "missing patcher", index: 2},
		{name: "renamed add-on", index: 1, digest: sessionMenuLocalAddon, path: sessionHostDir + "Other.dll"},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := slices.Clone(matched.Files)
			if test.digest != "" {
				files[test.index].SHA256 = test.digest
				if test.path != "" {
					files[test.index].Path = test.path
				}
			} else {
				files = slices.Delete(files, test.index, test.index+1)
			}
			if err := validateSessionManifest(sessionManifest{Files: files}); err == nil {
				t.Fatal("incomplete or mixed ModConfMenu build accepted")
			}
		})
	}
}

func TestSteamLocalModConfMenuRuntimeProof(t *testing.T) {
	manifest := sessionLocalMenuFixture(t)
	const versionCheck = "98a9bf626e7a3f90e732390ba1a08bcd278adeae8f32bba7f1c88510aee1efb3"
	manifest.Files = append(manifest.Files, sessionFile{
		Path: sessionHostDir + "ModVersionCheck.dll", SHA256: versionCheck, Size: 1,
	})
	for n := range 32 {
		label := fmt.Sprintf("Plugin%d.dll", n)
		manifest.Files = append(manifest.Files, sessionFileRecord(sessionHostDir+label, []byte(label)))
	}
	var deployed, pinned []packItem
	for _, file := range manifest.Files {
		if file.Path == sessionMenuPatcher {
			continue
		}
		id := preparationOwningDLL(file)
		if file.SHA256 == sessionMenuLocalAddon {
			id = "modconfmenu.addon"
		}
		item := packItem{ID: id, Role: "required", SHA256: file.SHA256}
		deployed = append(deployed, item)
		if item.SHA256 != sessionMenuLocalAddon && item.SHA256 != versionCheck {
			pinned = append(pinned, item)
		}
	}
	guest := steamInviteHashes(manifest.Files)
	host, err := steamHostInventoryHashes(pinned, deployed)
	if err != nil || len(deployed) != 36 || len(guest) != 34 || len(host) != 34 {
		t.Fatalf("36 deployed plugin DLLs should require 34 running plugin hashes on each side: %v", err)
	}
	if host[sessionMenuLocalAddon] || guest[sessionMenuLocalAddon] || !host[sessionMenuLocalSHA] || !guest[sessionMenuLocalSHA] {
		t.Fatal("running proof did not separate the main plugin and companion")
	}
}

func TestSteamLocalModConfMenuRequiresInstalledBytesAndRejectsTransfer(t *testing.T) {
	manifest := sessionLocalMenuFixture(t)
	app, guest := newGuestSessionFixture(t, "guest")
	pins := &packProfile{Items: steamInviteRequiredPlugins(manifest)}
	library := packLibrary{Activations: map[string]packActivation{guest.Name(): {Active: pins}}}
	_, _, err := app.steamGuestFilePlan(t.Context(), &guestSession{root: guest.Name(), manager: "manual"}, manifest, library)
	if !errors.Is(err, errSessionMenuLocalInstall) {
		t.Fatalf("pins cannot replace the local ModConfMenu installation: %v", err)
	}
	for _, file := range manifest.Files[:3] {
		if validSessionRequests(manifest, []string{file.SHA256}) ||
			steamGuestReviewedFile(file, preparationOwningDLL(file)) {
			t.Fatalf("local ModConfMenu file could be transferred: %s", file.Path)
		}
	}
	if !validSessionRequests(manifest, []string{manifest.Files[3].SHA256}) {
		t.Fatal("local ModConfMenu prevented requesting an unrelated verified file")
	}
}

func TestPreparationInstalledMenuAddonUsesOwnInventoryEntry(t *testing.T) {
	main := localArchiveTestDLL()
	addon := append(slices.Clone(main), 1)
	want := sessionManifest{Files: []sessionFile{
		sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", main),
		sessionFileRecord(sessionMenuDir+"ModConfMenu.Addon.dll", addon),
	}}
	index := preparationFileIndex(want)
	for _, tc := range []struct {
		name, member string
		data         []byte
		match        bool
	}{
		{"exact", "ModConfMenu.Addon.dll", addon, true},
		{"case-insensitive", "modconfmenu.addon.DLL", addon, true},
		{"wrong bytes", "ModConfMenu.Addon.dll", main, false},
		{"wrong identity", "Other.dll", addon, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := temporaryRoot(t)
			fileInF7Fixture(t, root, "plugins/Menu/ModConfMenu.dll", string(main))
			fileInF7Fixture(t, root, "plugins/Menu/"+tc.member, string(tc.data))
			have := preparationInstalledFiles(t.Context(), root.Name(), "r2modman", index, nil)
			if !want.Files[0].matches(have[want.Files[0].SHA256]) ||
				want.Files[1].matches(have[want.Files[1].SHA256]) != tc.match {
				t.Fatal("main plugin and add-on must each match their own name and digest")
			}
		})
	}
}

func TestSteamNexusModConfMenuBuild(t *testing.T) {
	bridge := sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t))
	files := append(slices.Clone(sessionMenuNexusMembers[:]), bridge)
	if err := validateSessionManifest(sessionManifest{Files: files}); err != nil {
		t.Fatal(err)
	}
	for _, index := range []int{0, 1, 2} {
		missing := append(slices.Clone(files[:index]), files[index+1:]...)
		if err := validateSessionManifest(sessionManifest{Files: missing}); err == nil {
			t.Fatalf("accepted missing %s", files[index].Path)
		}
	}
	for index, digest := range []string{sessionMenuV5SHA, sessionMenuV5AddonSHA, sessionMenuLocalPatcher} {
		changed := slices.Clone(files)
		changed[index].SHA256 = digest
		if err := validateSessionManifest(sessionManifest{Files: changed}); err == nil {
			t.Fatalf("accepted different build for %s", files[index].Path)
		}
	}
	for _, file := range files[:len(files)-1] {
		if !steamGuestReviewedFile(file, preparationOwningDLL(file)) {
			t.Fatalf("guest rejected reviewed package file %s", file.Path)
		}
	}
	want := steamInviteHashes(files)
	if len(want) != 2 || !want[sessionMenuNexusV5SHA] || !want[bridge.SHA256] {
		t.Fatalf("expected only the reviewed main and bridge to appear in Chainloader: %v", want)
	}
}

func TestSteamNexusModConfMenuProvisionedArchive(t *testing.T) {
	archive := os.Getenv("PLAYER_SYNC_TEST_MENU_ZIP")
	if archive == "" {
		t.Skip("provide the reviewed ModConfMenu Nexus ZIP")
	}
	raw, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	release, _ := approvedNexusMenuRelease("5")
	provisioned, err := unpackProvisionRelease(release, raw)
	if err != nil || len(provisioned) != len(sessionMenuNexusMembers) {
		t.Fatalf("unexpected provisioned archive file count %d: %v", len(provisioned), err)
	}
	host := temporaryRoot(t)
	for _, file := range sessionMenuNexusMembers {
		data := provisioned["BepInEx/"+file.Path]
		if !file.matches(data) {
			t.Fatalf("reviewed pin differs from provisioned %s", file.Path)
		}
		member := file.Path
		if leaf, contained := strings.CutPrefix(member, sessionMenuDir); contained {
			member = "plugins/PlayerSync-ModConfMenu_5284c01441bb/" + leaf
		}
		fileInF7Fixture(t, host, member, string(data))
	}
	bridge := sessionFixtureBridge(t)
	fileInF7Fixture(t, host, "plugins/"+bridgeDLL, string(bridge))
	ctx := t.Context()
	manifest, transfer, err := snapshotSessionManifest(ctx, host.Name(), "r2modman", nil, true)
	if err != nil || len(manifest.Files) != len(sessionMenuNexusMembers)+1 {
		t.Fatalf("unexpected assembled manifest file count %d: %v", len(manifest.Files), err)
	}
	hostHashes, err := snapshotSteamHostHashes(ctx, host.Name(), "r2modman", nil)
	if err != nil || len(hostHashes) != 2 || !hostHashes[sessionMenuNexusV5SHA] || !hostHashes[setupDigest(bridge)] {
		t.Fatalf("host runtime proof did not match the provisioned menu and bridge: %v", err)
	}
	app, guest := newGuestSessionFixture(t, "guest")
	have, requests, err := app.steamGuestFilePlan(ctx, &guestSession{root: guest.Name(), manager: "r2modman"}, manifest, emptyPackLibrary())
	if err != nil || len(requests) != len(sessionMenuNexusMembers) || !validSessionRequests(manifest, requests) {
		t.Fatalf("guest could not request the full reviewed menu package: %v", err)
	}
	delete(transfer, setupDigest(bridge))
	stage, err := app.prepareSessionStage(ctx, guest.Name(), "r2modman", manifest, have, transfer, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.verifySessionStage(ctx, stage); err != nil {
		t.Fatal(err)
	}
	staged, err := os.OpenRoot(stage.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer staged.Close()
	for _, file := range sessionMenuNexusMembers {
		data, err := sessionSourceFile(ctx, staged, nil, file.Path, file.Size)
		if err != nil || !file.matches(data) {
			t.Fatalf("incorrect guest bytes for %s: %v", file.Path, err)
		}
	}
}

func TestSteamGuestBuildingUpgradeReviewedOnly(t *testing.T) {
	file := sessionFile{Path: sessionHostDir + "BuildingUpgrade.dll", SHA256: sessionBuildingUpgradeSHA, Size: 1}
	if !steamGuestReviewedFile(file, "buildingupgrade") {
		t.Fatal("guest rejected the independently reviewed Building Upgrade")
	}
	file.SHA256 = setupDigest([]byte("different build"))
	if steamGuestReviewedFile(file, "buildingupgrade") {
		t.Fatal("guest accepted a changed Building Upgrade digest")
	}
	file.SHA256 = sessionBuildingUpgradeSHA
	file.Path = sessionHostDir + "Another.dll"
	if steamGuestReviewedFile(file, "buildingupgrade") {
		t.Fatal("guest accepted a renamed Building Upgrade DLL")
	}
}
