package desktop

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

type vortexInventoryFixture struct {
	dir, game, staging string
	now                time.Time
	legacy             vortexProfilesSnapshot
	sidecar            vortexProfileInventorySnapshot
}

func makeVortexInventoryFixture(t *testing.T) vortexInventoryFixture {
	t.Helper()
	dir, game, staging := t.TempDir(), t.TempDir(), t.TempDir()
	now := time.Now()
	profiles := []vortexProfile{{ID: "active", Name: "Expedition"}, {ID: "inactive", Name: "Expedition"}}
	state := vortexGameProfiles{Path: game, GameID: "planetcrafter", Instance: "instance",
		Profiles: profiles, ActiveID: "active", DeployedID: "active", StagingPath: staging}
	legacy := vortexProfilesSnapshot{Schema: 1, UpdatedMS: now.UnixMilli(), Games: []vortexGameProfiles{state}}
	on, off := true, false
	staged := vortexProfileInventoryGame{
		GameID: "planetcrafter", Path: game, StagingPath: staging,
		Packages: []vortexProfileInventoryPackage{
			{ID: "first-8-1", InstallationPath: "First", Version: "1.0", Source: "nexus", ModID: "8", FileID: "45"},
			{ID: "second-8-2", InstallationPath: "Second", Version: "2.0", Source: "nexus", ModID: "8", FileID: "83"},
			{ID: "never-read", InstallationPath: "../unknown", Version: "3.0"},
		},
		Profiles: []vortexProfileInventoryProfile{
			{ID: "active", Name: "Expedition", Mods: []vortexProfileInventoryChoice{
				{ID: "first-8-1", Enabled: &on}, {ID: "second-8-2", Enabled: &off}, {ID: "never-read", Enabled: &off},
			}},
			{ID: "inactive", Name: "Expedition", Mods: []vortexProfileInventoryChoice{
				{ID: "first-8-1", Enabled: &off}, {ID: "second-8-2", Enabled: &on}, {ID: "never-read", Enabled: &off},
			}},
		},
	}
	sidecar := vortexProfileInventorySnapshot{Schema: 1, UpdatedMS: now.UnixMilli(), Instance: state.Instance,
		Games: []vortexProfileInventoryGame{staged}}
	writeVortexInventoryFixtureFile(t, game, "Planet Crafter.exe", []byte("inventory marker"))
	writeVortexInventoryFixtureFile(t, staging, "First/BepInEx/plugins/Example.dll", localArchiveTestDLL())
	writeVortexInventoryFixtureFile(t, staging, "First/BepInEx/config/Example.cfg", []byte("settings"))
	writeVortexInventoryFixtureFile(t, staging, "Second/Example.dll", append(localArchiveTestDLL(), 7))
	return vortexInventoryFixture{dir: dir, game: game, staging: staging, now: now, legacy: legacy, sidecar: sidecar}
}

func writeVortexInventoryFixtureFile(t *testing.T, base, file string, contents []byte) {
	t.Helper()
	path := filepath.Join(base, filepath.FromSlash(file))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
}

func (fixture vortexInventoryFixture) scan(t *testing.T, writeSidecar bool) ([]profileInventoryEntry, []string) {
	t.Helper()
	legacy, err := json.Marshal(fixture.legacy)
	if err != nil {
		t.Fatal(err)
	}
	if writeSidecar {
		sidecar, err := json.Marshal(fixture.sidecar)
		if err != nil {
			t.Fatal(err)
		}
		writeVortexInventoryFixtureFile(t, fixture.dir, vortexProfileInventoryFile, sidecar)
	}
	return readVortexProfileInventories(t.Context(), fixture.dir, legacy, fixture.now)
}

func TestVortexProfileInventoryInactiveAndDuplicateNames(t *testing.T) {
	fixture := makeVortexInventoryFixture(t)
	// A managed profile need not be deployed to provide staging evidence.
	fixture.legacy.Games[0].DeployedID = ""
	entries, notes := fixture.scan(t, true)
	if len(entries) != 2 || len(notes) != 0 {
		t.Fatalf("expected both Vortex profiles, got %d and %v", len(entries), notes)
	}
	active, inactive := entries[0], entries[1]
	if active.Name != inactive.Name || !active.Active || active.Deployed || inactive.Active || inactive.Deployed ||
		active.nativeID != "instance/active" || inactive.nativeID != "instance/inactive" ||
		active.Evidence != "staged" || inactive.Evidence != "staged" ||
		!active.cloneable || !inactive.cloneable || !strings.Contains(active.Note, "omits") {
		t.Fatalf("unexpected manager inventory: %+v %+v", active.profileInventoryProfile, inactive.profileInventoryProfile)
	}
	if len(active.items) != 1 || len(inactive.items) != 1 || active.items[0].SHA256 == inactive.items[0].SHA256 ||
		active.items[0].Version != "1.0" || inactive.items[0].Version != "2.0" {
		t.Fatal("the duplicate-name profiles must resolve distinct selected DLL pins")
	}
	pkg := inactive.Packages[1]
	if pkg.FileID != "83" || pkg.ModID != "8" || pkg.Source != "nexus" ||
		!modpackSHA256Pattern.MatchString(pkg.SHA256) || pkg.Status != "verified" ||
		inactive.Packages[2].Status != "disabled" || inactive.Packages[2].SHA256 != "" {
		t.Fatalf("enabled, disabled or source metadata evidence was lost: %+v", inactive.Packages)
	}
}

func TestVortexProfileInventoryWithAnotherManagerSelected(t *testing.T) {
	fixture := makeVortexInventoryFixture(t)
	config := t.TempDir()
	fixture.dir = filepath.Join(config, "PlanetCrafterPlayerSync")
	t.Setenv("APPDATA", config)
	t.Setenv("XDG_CONFIG_HOME", config)
	fixture.scan(t, true)
	writeVortexProfilesFixture(t, fixture.dir, fixture.legacy)
	app := &App{}
	entries, warnings := app.scanVortexProfileInventory(t.Context(), profileInventoryScope{root: t.TempDir(), manager: "r2modman"})
	if len(entries) != 2 || len(warnings) != 0 || entries[1].Evidence != "staged" {
		t.Fatalf("Vortex inventory depended on the selected manager: found %d profiles, warnings %v", len(entries), warnings)
	}
}

func TestVortexProfileInventoryMissingAndUnsupportedSelections(t *testing.T) {
	fixture := makeVortexInventoryFixture(t)
	state := &fixture.sidecar.Games[0]
	on := true
	state.Profiles[0].Mods = append(state.Profiles[0].Mods, vortexProfileInventoryChoice{ID: "missing", Enabled: &on})
	state.Packages[2].InstallationPath = "ConfigOnly"
	state.Profiles[1].Mods[2].Enabled = &on
	writeVortexInventoryFixtureFile(t, fixture.staging, "ConfigOnly/Gameplay.cfg", []byte("configuration"))
	entries, notes := fixture.scan(t, true)
	if len(entries) != 2 || len(notes) == 0 || entries[0].Status != "incomplete" ||
		entries[0].Packages[3].Status != "missing" || entries[0].cloneable ||
		entries[1].Status != "ready" || entries[1].cloneable || len(entries[1].items) != 1 ||
		!strings.Contains(entries[1].Note, "no portable DLL") {
		t.Fatalf("unexpected missing or unsupported evidence: %+v %v", entries, notes)
	}
}

func TestProfileInventoryRejectsRedirectedStaging(t *testing.T) {
	for _, kind := range []string{"absolute", "traversal", "linked package", "linked leaf"} {
		t.Run(kind, func(t *testing.T) {
			fixture := makeVortexInventoryFixture(t)
			pkg := &fixture.sidecar.Games[0].Packages[0]
			outside := t.TempDir()
			switch kind {
			case "absolute":
				pkg.InstallationPath = outside
			case "traversal":
				pkg.InstallationPath = "../unknown"
			case "linked package":
				pkg.InstallationPath = "Alias"
				if err := os.Symlink(outside, filepath.Join(fixture.staging, pkg.InstallationPath)); err != nil {
					t.Skip("symlink creation unavailable")
				}
			case "linked leaf":
				writeVortexInventoryFixtureFile(t, outside, "Other.dll", localArchiveTestDLL())
				if err := os.Symlink(filepath.Join(outside, "Other.dll"), filepath.Join(fixture.staging, "First", "Other.dll")); err != nil {
					t.Skip("symlink creation unavailable")
				}
			}
			entries, _ := fixture.scan(t, true)
			if len(entries) != 2 || len(entries[0].Packages) == 0 || entries[0].Status != "incomplete" ||
				entries[0].Packages[0].Status != "unresolved" || entries[0].cloneable || entries[0].Packages[0].SHA256 != "" {
				t.Fatal("a redirect or unsupported location supplied staged evidence")
			}
			if !entries[1].cloneable {
				t.Fatal("a disabled bad location should not affect another profile")
			}
		})
	}
}

func TestVortexProfileInventoryLegacyNamesSurviveSidecarLoss(t *testing.T) {
	for _, kind := range []string{"absent", "stale", "other instance", "other directory"} {
		t.Run(kind, func(t *testing.T) {
			fixture := makeVortexInventoryFixture(t)
			switch kind {
			case "stale":
				fixture.sidecar.UpdatedMS--
			case "other instance":
				fixture.sidecar.Instance = "wrong"
			case "other directory":
				fixture.sidecar.Games[0].StagingPath = t.TempDir()
			}
			entries, notes := fixture.scan(t, kind != "absent")
			if len(entries) != 2 || len(notes) == 0 || !entries[0].Active || !entries[0].Deployed ||
				entries[0].Evidence != "manager" || entries[0].cloneable || len(entries[0].Packages) != 0 {
				t.Fatalf("legacy profile names or active/deployed metadata was lost: %+v %v", entries, notes)
			}
		})
	}
}

func TestVortexProfileInventoryConnectorJSON(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is required to check the Vortex connector contract")
	}
	fixture := makeVortexInventoryFixture(t)
	legacy := fixture.legacy.Games[0]
	module, err := filepath.Abs("../../vortex-extension/index.js")
	if err != nil {
		t.Fatal(err)
	}
	state := map[string]any{
		"app": map[string]any{"instanceId": legacy.Instance},
		"persistent": map[string]any{
			"profiles": map[string]any{
				"active": map[string]any{"gameId": legacy.GameID, "name": "Expedition", "modState": map[string]any{
					"package": map[string]bool{"enabled": true}, "uninstalled": map[string]bool{"enabled": true},
				}},
				"inactive": map[string]any{"gameId": legacy.GameID, "name": "Expedition", "modState": map[string]any{"package": map[string]bool{"enabled": false}}},
			},
			"mods": map[string]any{legacy.GameID: map[string]any{
				"package": map[string]any{"state": "installed", "installationPath": "First",
					"attributes": map[string]any{"source": "nexus", "modId": 8, "fileId": 45, "version": "1.0"}},
			}},
		},
	}
	input, err := json.Marshal(map[string]any{"state": state,
		"result":  map[string]any{"games": fixture.legacy.Games, "omitted": 0},
		"staging": fixture.staging, "updated": fixture.legacy.UpdatedMS})
	if err != nil {
		t.Fatal(err)
	}
	const script = `
const {gatherProfileInventory} = require(process.argv[1]);
const {readFileSync} = require('node:fs');
const {state,result,staging,updated} = JSON.parse(readFileSync(0, 'utf8'));
process.stdout.write(JSON.stringify(gatherProfileInventory(state,result,()=>staging,updated)));
`
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", script, module)
	cmd.Stdin = strings.NewReader(string(input))
	raw, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	writeVortexInventoryFixtureFile(t, fixture.dir, vortexProfileInventoryFile, raw)
	entries, notes := fixture.scan(t, false)
	if len(entries) != 2 || len(notes) != 1 || len(entries[0].Packages) != 2 ||
		entries[0].Status != "incomplete" || entries[0].cloneable ||
		len(entries[1].Packages) != 1 || entries[1].Packages[0].Status != "disabled" {
		t.Fatalf("Go could not consume the connector's profile evidence: %v", notes)
	}
	for _, row := range entries[0].Packages {
		switch row.ID {
		case "package":
			if row.FileID != "45" || row.Status != "verified" {
				t.Fatal("installed connector entry lost metadata or staged evidence")
			}
		case "uninstalled":
			if row.Status != "missing" || row.SHA256 != "" {
				t.Fatal("missing connector entry did not remain visibly unverified")
			}
		default:
			t.Fatalf("unexpected connector selection %q", row.ID)
		}
	}
}

func TestProfileInventoryManagerStagingLocal(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("PLAYER_SYNC_TEST_VORTEX_STAGING") != "1" {
		t.Skip("enable on the Windows Vortex lab with PLAYER_SYNC_TEST_VORTEX_STAGING=1")
	}
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal("could not locate local Vortex connector data")
	}
	directory := filepath.Join(config, "PlanetCrafterPlayerSync")
	raw, err := readVortexProfiles(directory)
	if err != nil {
		t.Fatal("could not read the Vortex profile list")
	}
	dir, err := openVortexAbsoluteDirectory(directory)
	if err != nil {
		t.Fatal("could not open connector data")
	}
	defer dir.Close()
	templateData, err := sessionSourceFile(t.Context(), dir, nil, "vortex-template.json", vortexProfilesLimit)
	if err != nil {
		t.Fatal("could not read the assigned live Vortex template")
	}
	var template templateSource
	if json.Unmarshal(templateData, &template) != nil || template.Schema != 1 || len(template.Mods) == 0 {
		t.Fatal("the lab fixture requires a nonempty assigned Vortex template")
	}
	now := time.Now()
	list, err := decodeVortexProfiles(raw, now)
	if err != nil {
		t.Fatal("could not decode the Vortex profile list")
	}
	var game vortexGameProfiles
	for _, candidate := range list.Games {
		if candidate.Instance == template.Instance && candidate.ActiveID == template.Profile &&
			candidate.GameID == "planetcrafter" && isVortexInventoryInstallation(candidate) {
			game = candidate
			break
		}
	}
	if game.Path == "" {
		t.Fatal("template and Vortex profile list do not represent the same installation and instance")
	}
	// Create synthetic selections under a test directory, using only the real,
	// originally installed package paths and versions. Vortex stays untouched.
	const one, two = "validation_active", "validation_inactive"
	game.Profiles = []vortexProfile{{ID: one, Name: "Validation"}, {ID: two, Name: "Validation"}}
	game.ActiveID, game.DeployedID, game.HostBusy = one, one, false
	validation := vortexProfileInventoryGame{GameID: game.GameID, Path: game.Path, StagingPath: game.StagingPath,
		Profiles: []vortexProfileInventoryProfile{{ID: one, Name: "Validation"}, {ID: two, Name: "Validation"}}}
	on, off := true, false
	for i, mod := range template.Mods {
		validation.Packages = append(validation.Packages, vortexProfileInventoryPackage{
			ID: mod.ID, InstallationPath: mod.Folder, Version: mod.Version,
		})
		validation.Profiles[0].Mods = append(validation.Profiles[0].Mods, vortexProfileInventoryChoice{ID: mod.ID, Enabled: &on})
		enabled := &off
		if i == len(template.Mods)-1 {
			enabled = &on
		}
		validation.Profiles[1].Mods = append(validation.Profiles[1].Mods, vortexProfileInventoryChoice{ID: mod.ID, Enabled: enabled})
	}
	fixture := vortexInventoryFixture{
		dir: t.TempDir(), now: now,
		legacy: vortexProfilesSnapshot{Schema: 1, UpdatedMS: now.UnixMilli(), Games: []vortexGameProfiles{game}},
		sidecar: vortexProfileInventorySnapshot{Schema: 1, UpdatedMS: now.UnixMilli(), Instance: game.Instance,
			Games: []vortexProfileInventoryGame{validation}},
	}
	entries, notes := fixture.scan(t, true)
	if len(entries) != 2 {
		t.Fatalf("Windows staging verification returned %d profiles and %d warnings", len(entries), len(notes))
	}
	packageStatuses := make(map[string]int)
	for _, row := range entries[0].Packages {
		packageStatuses[row.Status]++
	}
	if len(notes) != 0 || !entries[0].Active || entries[1].Active ||
		entries[0].Status != "ready" || entries[1].Status != "ready" || len(entries[0].Packages) != len(template.Mods) {
		t.Fatalf("Windows staging verification incomplete: active %s, inactive %s, package statuses %v, warning count %d",
			entries[0].Status, entries[1].Status, packageStatuses, len(notes))
	}
	for _, row := range entries[0].Packages {
		if row.Status != "verified" || !modpackSHA256Pattern.MatchString(row.SHA256) {
			t.Fatal("the enabled Windows package set contained unverified evidence")
		}
	}
	t.Logf("verified %d enabled Windows packages and %d DLL pins, with a separate inactive selection of %d DLL pins",
		len(entries[0].Packages), len(entries[0].items), len(entries[1].items))
}
