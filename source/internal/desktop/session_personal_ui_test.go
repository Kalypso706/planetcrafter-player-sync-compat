package desktop

import (
	"archive/zip"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func viewerFixture(t *testing.T) []byte {
	t.Helper()
	file := os.Getenv("PLAYER_SYNC_VIEWER_DLL")
	if file == "" {
		t.Skip("requires the original Nexus 288 DLL in PLAYER_SYNC_VIEWER_DLL")
	}
	raw, err := os.ReadFile(file)
	if err != nil || syncDigest(raw) != sessionViewerDigest || !managedLocalDLL(raw) {
		t.Fatalf("Interplanetary Inventory Viewer fixture is not the approved managed DLL: %v", err)
	}
	return raw
}

func TestViewerProfileClassificationAndReceipt(t *testing.T) {
	viewer := packItem{ID: sessionViewerID, SHA256: sessionViewerDigest, Role: "required"}
	if capturedPackRole(viewer) != "optional" || packItemRequiresTransfer(viewer) {
		t.Fatal("the verified Viewer should be optional and independently installed")
	}
	plan := buildGuestPackPlan([]packItem{viewer}, nil, "r2modman", bindingView{})
	if !plan.Ready || len(plan.Entries) != 1 || plan.Entries[0].Role != "optional" {
		t.Fatalf("a legacy Viewer pin blocked a guest without the Viewer: %+v", plan)
	}
	other := viewer
	other.SHA256 = syncDigest([]byte("another build"))
	if capturedPackRole(other) != "required" || !packItemRequiresTransfer(other) ||
		buildGuestPackPlan([]packItem{viewer}, []packItem{other}, "vortex", bindingView{}).Ready {
		t.Fatal("a different build received the Viewer exception")
	}
	excluded := viewer
	excluded.Role = "excluded"
	if buildGuestPackPlan([]packItem{excluded}, []packItem{viewer}, "vortex", bindingView{}).Ready {
		t.Fatal("a verified Viewer bypassed a profile exclusion")
	}
	digest := syncDigest([]byte("runtime"))
	receipt := preparedSessionProof(digest, []sessionFile{
		{Path: sessionUIDir + "HUDMetrics.dll", SHA256: sessionHudDigest},
		{Path: sessionUIDir + "InterplanetaryInventoryViewer.dll", SHA256: sessionViewerDigest},
	})
	if !receipt.valid() || len(receipt.UI) != 2 || !preparedSessionProof(digest, nil).valid() {
		t.Fatal("the receipt did not allow each optional UI independently")
	}
	receipt.UI[sessionViewerID] = other.SHA256
	if receipt.valid() {
		t.Fatal("the receipt accepted an unapproved Viewer hash")
	}
}

func TestViewerHostProofAndGuestReuse(t *testing.T) {
	bridge := sessionFixtureBridgeSHA(t)
	deployed := []packItem{
		{ID: modpackID(bridgeDLL), SHA256: bridge},
		{ID: "modconfmenu", SHA256: sessionMenuV5SHA},
		{ID: sessionViewerID, SHA256: sessionViewerDigest},
	}
	files, err := reviewedHostRuntimeFiles(nil, deployed)
	if err != nil || len(files) != len(deployed) || !steamInviteHashes(files)[sessionViewerDigest] {
		t.Fatalf("host runtime proof lost the verified local Viewer: %v", err)
	}
	if !hostImplicitPlugin(packPlanEntry{modpackEntry: modpackEntry{
		ID: sessionViewerID, Status: "extra", InstalledSHA256: sessionViewerDigest,
	}}) {
		t.Fatal("host comparison blocked an independently installed Viewer")
	}
	excluded := deployed[2]
	excluded.Role = "excluded"
	if _, err := reviewedHostRuntimeFiles([]packItem{excluded}, deployed); err == nil {
		t.Fatal("host proof ignored a Viewer exclusion")
	}
	inventory := make(map[string]modpackLocal)
	for _, item := range deployed {
		inventory[item.ID] = modpackLocal{path: "plugins/" + item.ID + ".dll", digest: item.SHA256, copies: 1}
	}
	files, different := steamGuestDeployedDLLs(inventory, deployed[:2])
	if different || len(files) != 3 || !steamInviteHashes(files)[sessionViewerDigest] {
		t.Fatal("guest reuse did not verify all three DLLs while permitting the Viewer")
	}
	delete(inventory, "modconfmenu")
	if _, different := steamGuestDeployedDLLs(inventory, deployed[:2]); !different {
		t.Fatal("the optional Viewer hid a missing required plugin")
	}
	inventory["modconfmenu"] = modpackLocal{path: "plugins/ModConfMenu.dll", digest: sessionMenuV5SHA, copies: 1}
	inventory[sessionViewerID] = modpackLocal{path: "plugins/InterplanetaryInventoryViewer.dll", digest: syncDigest([]byte("tampered")), copies: 1}
	if _, different := steamGuestDeployedDLLs(inventory, deployed[:2]); !different {
		t.Fatal("a renamed unreviewed DLL qualified for guest reuse")
	}
}

func TestViewerStaysOutOfHostOffers(t *testing.T) {
	app, host := newGuestSessionFixture(t, "host")
	viewer := viewerFixture(t)
	fileInF7Fixture(t, host, "plugins/Nexus-Viewer/InterplanetaryInventoryViewer.dll", string(viewer))
	lib, _, err := loadPackLibrary(app.dir)
	if err != nil {
		t.Fatal(err)
	}
	items := append(slices.Clone(lib.Profiles[0].Items), packItem{ID: sessionViewerID, Role: "required", SHA256: sessionViewerDigest})
	manifest, data, err := app.snapshotHostSession(t.Context(), host.Name(), "manual", items)
	if err != nil || data[sessionViewerDigest] != nil || steamInviteHashes(manifest.Files)[sessionViewerDigest] {
		t.Fatalf("the verified Viewer was offered by a legacy required pin: %v", err)
	}
	direct, err := snapshotDirect(host.Name(), items)
	if err != nil || len(direct) != 1 || direct[sessionViewerID] != nil {
		t.Fatalf("the Viewer was not excluded from direct sharing: %v", err)
	}
	shelf := temporaryRoot(t)
	if err := syncExport(host.Name(), items, shelf, "offer.zip"); err != nil {
		t.Fatal(err)
	}
	bundle, err := zip.OpenReader(filepath.Join(shelf.Name(), "offer.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if len(bundle.File) != 1 || bundle.File[0].Name != "example.dll" {
		t.Fatalf("incorrect exported required inventory: %v", bundle.File)
	}
}

func TestViewerStagingUsesOwnVerifiedCopy(t *testing.T) {
	hostApp, host := newGuestSessionFixture(t, "host")
	guestApp, guest := newGuestSessionFixture(t, "guest")
	viewer := viewerFixture(t)
	lib, _, err := loadPackLibrary(hostApp.dir)
	if err != nil {
		t.Fatal(err)
	}
	manifest, data, err := hostApp.snapshotHostSession(t.Context(), host.Name(), "manual", lib.Profiles[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	stage, err := guestApp.prepareSessionStageWithUI(t.Context(), guest.Name(), "r2modman", manifest, nil, data, nil, true)
	if err != nil || len(stage.UI) != 0 {
		t.Fatalf("absence of the Viewer blocked staging: %v", err)
	}
	const file = "plugins/Nexus-Viewer/InterplanetaryInventoryViewer.dll"
	fileInF7Fixture(t, guest, file, string(viewer))
	stage, err = guestApp.prepareSessionStageWithUI(t.Context(), guest.Name(), "r2modman", manifest, nil, data, nil, true)
	if err != nil || len(stage.UI) != 1 || !preparedSessionProof(stage.Digest, stage.UI).valid() {
		t.Fatalf("could not stage and attest the local Viewer: %v", err)
	}
	installed, err := os.ReadFile(filepath.Join(stage.Root, filepath.FromSlash(stage.UI[0].Path)))
	if err != nil || syncDigest(installed) != sessionViewerDigest {
		t.Fatalf("temporary Viewer does not match the locally verified DLL: %v", err)
	}
	if err := os.WriteFile(filepath.Join(stage.Root, filepath.FromSlash(stage.UI[0].Path)), []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := guestApp.verifySessionStage(t.Context(), stage); err == nil {
		t.Fatal("a changed temporary Viewer passed the launch recheck")
	}
	for name, contents := range map[string][]byte{
		"duplicate": viewer,
		"mismatch":  []byte("unreviewed"),
	} {
		t.Run(name, func(t *testing.T) {
			const duplicate = "plugins/Duplicate/InterplanetaryInventoryViewer.dll"
			fileInF7Fixture(t, guest, duplicate, string(contents))
			t.Cleanup(func() { _ = guest.Remove(duplicate) })
			if files := guestApp.sessionUIChoices(t.Context(), guest.Name(), "r2modman", manifest); len(files) != 0 {
				t.Fatal("multiple local copies qualified as a personal UI plugin")
			}
		})
	}
	guestLib, rev, err := loadPackLibrary(guestApp.dir)
	if err != nil {
		t.Fatal(err)
	}
	profile := packProfile{ID: "viewer-excluded", Name: "Exclude Viewer", Items: []packItem{{
		ID: sessionViewerID, SHA256: sessionViewerDigest, Role: "excluded",
	}}}
	guestLib.Profiles = append(guestLib.Profiles, profile)
	guestLib.Activations[guest.Name()] = packActivation{Active: &profile}
	if _, err := savePackLibrary(guestApp.dir, rev, guestLib); err != nil {
		t.Fatal(err)
	}
	stage, err = guestApp.prepareSessionStageWithUI(t.Context(), guest.Name(), "r2modman", manifest, nil, data, nil, true)
	if err != nil || len(stage.UI) != 0 {
		t.Fatalf("the explicit local exclusion did not survive staging: %v", err)
	}
}

func TestViewerManagerInventoryAndVortexLink(t *testing.T) {
	viewer := viewerFixture(t)
	profiles := t.TempDir()
	plugin := "InterplanetaryInventoryViewer.dll"
	hostR2TestWrite(t, filepath.Join(profiles, "Review", "mods.yml"), []byte(`- name: Dev-Viewer
  versionNumber: {major: 1, minor: 0, patch: 0}
  enabled: true
`))
	hostR2TestWrite(t, filepath.Join(profiles, "Review", "BepInEx", "plugins", "Dev-Viewer", plugin), viewer)
	rows, err := scanR2InventoryFolder(t.Context(), profiles, "r2modman", "")
	if err != nil || len(rows) != 1 || len(rows[0].items) != 1 || rows[0].items[0].Role != "optional" {
		t.Fatalf("r2modman capture did not preserve the verified Viewer as optional: %+v, %v", rows, err)
	}
	game, root, _ := setupVortexLinkTest(t, "symlink_activator", map[string]string{"BepInEx/plugins/" + plugin: string(viewer)})
	app := newPackExchangeTestApp(t, root)
	if files := app.sessionUIChoices(t.Context(), root, "vortex", sessionManifest{}); len(files) != 1 || files[0].SHA256 != sessionViewerDigest {
		t.Fatal("the verified Vortex deployment did not supply the linked Viewer")
	}
	if files := app.sessionUIChoices(t.Context(), root, "manual", sessionManifest{}); len(files) != 0 {
		t.Fatal("an unattested link supplied the Viewer")
	}
	staging, err := os.OpenRoot(game.StagingPath)
	if err != nil {
		t.Fatal(err)
	}
	defer staging.Close()
	pkg := inspectVortexStagedPackage(t.Context(), staging, vortexProfileInventoryPackage{
		InstallationPath: "Test-package", Version: "1.0.0",
	}, &vortexStagedBudget{})
	// The link fixture also contains dummy plugins. Check the Viewer pin
	// independently of the other members' review status.
	if packItemsByID(pkg.items)[sessionViewerID].Role != "optional" {
		t.Fatalf("Vortex capture did not label the verified Viewer optional: %+v", pkg)
	}
}
