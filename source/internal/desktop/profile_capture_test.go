package desktop

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

const vaultFixtureSession = "0123456789abcdef0123456789abcdef"

func TestProfileCapturePreservesLastUseAndManualDisableReason(t *testing.T) {
	now := time.Now().Truncate(time.Millisecond)
	id := "example.mod"
	profile := func(elapsed time.Duration, current vaultMod) vaultProfile {
		return vaultProfile{ID: strings.Repeat("a", 64), Manager: "manual", ObservedAt: now.Add(elapsed).UnixMilli(),
			Mods: []vaultMod{current}, filesComplete: true, packagesComplete: true, settingsComplete: true}
	}
	rows := func(elapsed time.Duration, disabled bool) (vaultProfile, vaultRuntimeDocument) {
		at := now.Add(elapsed)
		mod := newVaultMod(id, at)
		mod.Installed, mod.Version, mod.SHA256 = vaultYes, "1.2.3", strings.Repeat("b", 64)
		mods := map[string]vaultMod{id: mod}
		settings := []managerSetting{
			{GUID: "Example.Mod", Section: "Options", Key: "Range", Value: "20", Kind: "number", ValueType: "Int32"},
			{GUID: "Example.Mod", Section: "Options", Key: "JoinCode", Value: "111111", Kind: "number", ValueType: "Int32"},
			{GUID: "Example.Mod", Section: "Options", Key: "Data", Value: "/home/private-path", Kind: "text", ValueType: "String"},
			{GUID: "Example.Mod", Section: "Synthetic Private Profile", Key: "Range", Value: "20", Kind: "number", ValueType: "Int32"},
			{GUID: "Example.Mod", Section: "Options", Key: "Mode", Value: "hidden-custom-token", Kind: "choice", ValueType: "Options",
				Options: []string{"hidden-custom-token", "Auto"}},
		}
		allowed, skipped := filterVaultSettings(settings, []string{"Synthetic Private Profile"})
		if skipped != 4 || len(allowed[id]) != 1 {
			t.Fatal("The setting allowlist did not preserve just the bounded numeric setting.")
		}
		mod.Settings = allowed[id]
		mods[id] = mod
		enabled := vaultYes
		if disabled {
			enabled = vaultNo
		}
		runtime := vaultRuntimeDocument{
			Schema: 1, Session: vaultFixtureSession, Generated: at.UnixMilli(), Sequence: 1 + int(elapsed/time.Second), Role: "solo",
			Mods: []vaultRuntimeMod{{GUID: "Example.Mod", Version: mod.Version, Loaded: vaultYes, Active: vaultYes, Enabled: enabled}},
		}
		raw, _ := json.Marshal(runtime)
		parsed, err := parseVaultRuntime(raw, vaultFixtureSession, at)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := parseVaultRuntime(raw, strings.Repeat("f", 32), at); err == nil {
			t.Fatal("A sidecar from a different game was accepted.")
		}
		if _, err := parseVaultRuntime(raw, vaultFixtureSession, at.Add(time.Minute)); err == nil {
			t.Fatal("A stale runtime sidecar was accepted.")
		}
		result := profile(elapsed, mods[id])
		observeVaultRuntime(mods, parsed, liverepair.Receipt{}, &result)
		result.Mods = sortedVaultMods(mods)
		return result, parsed
	}
	active, _ := rows(0, false)
	disabled, _ := rows(time.Second, true)
	merged := mergeVaultProfile(active, disabled)
	if merged.Mods[0].Enabled != vaultNo || merged.Mods[0].Reason != "unknown" ||
		merged.Mods[0].LastUsedAt != now.UnixMilli() || merged.Mods[0].LastUsed == nil ||
		len(merged.Mods[0].LastUsed.Settings) != 1 {
		t.Fatal("Disable observation did not preserve the last used build and settings.")
	}
	if !annotateVaultMod(&merged, id, "preference") || annotateVaultMod(&merged, id, "unrecognized motive") {
		t.Fatal("Manual reason was not constrained to known evidence and accepted choices.")
	}
	closed := profile(2*time.Second, newVaultMod(id, now.Add(2*time.Second)))
	closed.Mods[0].Installed, closed.Mods[0].Version, closed.Mods[0].SHA256 = vaultYes, "1.2.3", strings.Repeat("b", 64)
	closed = mergeVaultProfile(merged, closed)
	if closed.Mods[0].Enabled != vaultNo || closed.Mods[0].Reason != "preference" ||
		closed.Mods[0].ReasonSource != "manual" || closed.Mods[0].LastUsed.Settings[0].Value != "20" {
		t.Fatal("Closing the game erased the observed disabled state, its reason, or the last-used setting.")
	}
	liveAgain, _ := rows(3*time.Second, false)
	enabled := mergeVaultProfile(closed, liveAgain)
	if enabled.Mods[0].Reason != "unknown" || enabled.Mods[0].LastUsedAt != now.Add(3*time.Second).UnixMilli() {
		t.Fatal("Re-enabling the plugin did not clear the old reason and record last use.")
	}
	for _, snapshot := range []vaultProfile{active, merged, closed, enabled} {
		doc := vaultDocument{Schema: 1, SupportAccess: true, Profiles: []vaultProfile{snapshot}}
		if !doc.valid(now.Add(5 * time.Second)) {
			t.Fatal("A normal runtime snapshot failed service validation.")
		}
	}
}

func TestProfileCaptureTemporaryGuestRetainsStableSeparateIdentity(t *testing.T) {
	base := filepath.Join(t.TempDir(), "Private profile", "BepInEx")
	staged := filepath.Join(t.TempDir(), "slot-one", "BepInEx")
	restart := filepath.Join(t.TempDir(), "slot-two", "BepInEx")
	for _, dir := range []string{base, staged, restart} {
		if err := os.MkdirAll(filepath.Join(dir, "plugins"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	app := &App{config: config{settings: settings{Root: base}}, counters: make(map[string]uint64)}
	baseState, err := app.captureVaultProfile(t.Context(), [32]byte{2})
	if err != nil {
		t.Fatal(err)
	}
	app.gameState = "running"
	app.bindings = bindingView{Status: "ready", Session: vaultFixtureSession, Generated: time.Now().Unix()}
	app.guestSession = &guestSession{root: base, view: guestSessionView{Role: "guest"}}
	var prior string
	for i, run := range []string{staged, restart} {
		app.guestSession.stage.Root, app.runtimeRoot = run, run
		doc := vaultRuntimeDocument{Schema: 1, Session: vaultFixtureSession, Generated: time.Now().UnixMilli(),
			Role: "guest", Sequence: i + 1, Mods: []vaultRuntimeMod{
				{GUID: "example.guest-only", Version: "1.0.0", Loaded: vaultYes, Active: vaultYes},
			}}
		raw, _ := json.Marshal(doc)
		hostR2TestWrite(t, filepath.Join(run, "PlayerSync", vaultRuntimeFilename), raw)
		got, err := app.captureVaultProfile(t.Context(), [32]byte{2})
		if err != nil || got.ID == baseState.ID || got.Manager != "guest" || (prior != "" && got.ID != prior) ||
			len(got.Mods) != 1 || got.Mods[0].ID != "example.guest-only" {
			t.Fatal("Guest launch did not record a separate stable private profile.")
		}
		prior = got.ID
	}
	app.runtimeRoot, app.gameState = "", "closed"
	finished, err := app.captureVaultProfile(t.Context(), [32]byte{2})
	if err != nil || finished.ID != baseState.ID || len(finished.Mods) != 0 {
		t.Fatal("Guest observations leaked into the permanent profile.")
	}
}

func TestProfileCaptureKeepsDisabledManagerPackage(t *testing.T) {
	root := filepath.Join(t.TempDir(), "profile", "BepInEx")
	hostR2TestWrite(t, filepath.Join(filepath.Dir(root), "mods.yml"), []byte(`- name: Dev-Disabled
  versionNumber: {major: 1, minor: 2, patch: 3}
  enabled: false
`))
	if err := os.MkdirAll(filepath.Join(root, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	app := &App{
		config:   config{settings: settings{Root: root}, Managers: map[string]string{root: "r2modman"}},
		counters: make(map[string]uint64),
	}
	profile, err := app.captureVaultProfile(t.Context(), [32]byte{2})
	if err != nil || len(profile.Mods) != 1 || profile.Mods[0].ID != "package:dev-disabled" ||
		!profile.Mods[0].Package || profile.Mods[0].ManagerEnabled != vaultNo || profile.Mods[0].Reason != "unknown" {
		t.Fatal("A disabled manager selection without a deployed DLL was omitted or mislabeled.")
	}
}

func TestProfileCaptureManagedCopyTracksNewBuildAcrossPointerUpdates(t *testing.T) {
	app := newModManagerTestApp(t)
	app.gameState, app.gameOpen = "closed", false
	scope := app.modManagerScope()
	const pluginID = "example.managed"
	const member = "plugins/Example.dll"
	oldBytes := managerPluginFixture(pluginID, "Example", "1.0.0")
	newBytes := managerPluginFixture(pluginID, "Example", "1.0.1")
	hostR2TestWrite(t, filepath.Join(scope.root, filepath.FromSlash(member)), oldBytes)
	home := filepath.Join(app.dir, "Managed")
	if err := openVortexPreparationDestination(app.dir); err != nil {
		t.Fatal(err)
	}
	stage := func(id, previous string, data []byte) string {
		t.Helper()
		files := nativeFiles{member: data}
		pkg, err := modManagerSourcePackage(t.Context(), "Fixture", files)
		if err != nil {
			t.Fatal(err)
		}
		if err := storeVerifiedNativePackage(t.Context(), home, pkg, files); err != nil {
			t.Fatal(err)
		}
		folder := filepath.Join(home, "profiles", id)
		runtime := filepath.Join(folder, "BepInEx")
		hostR2TestWrite(t, filepath.Join(runtime, filepath.FromSlash(member)), data)
		meta, err := json.Marshal(nativeProfile{
			Name: "Fixture private profile", Instance: "instance", SourceID: "source", Keys: []string{pkg.Key},
		})
		if err != nil {
			t.Fatal(err)
		}
		hostR2TestWrite(t, filepath.Join(folder, "profile.json"), meta)
		record := modManagerRecord{Schema: 1, Profile: id, Packages: []modManagerSelection{{Key: pkg.Key, Enabled: true}}}
		if err := app.publishModManagerPointer(t.Context(), scope, previous, record); err != nil {
			t.Fatal(err)
		}
		return runtime
	}
	key := [32]byte{6}
	getPlugin := func(profile vaultProfile) vaultMod {
		t.Helper()
		index := slices.IndexFunc(profile.Mods, func(m vaultMod) bool { return m.ID == pluginID })
		if index < 0 {
			t.Fatal("The deployed plugin was omitted.")
		}
		return profile.Mods[index]
	}
	stage("fixture-first", "", oldBytes)
	old, err := app.captureManagedVaultProfile(t.Context(), key)
	if err != nil || old.Manager != "managed" || getPlugin(old).SHA256 != syncDigest(oldBytes) ||
		getPlugin(old).ManagerEnabled != vaultYes || !validVaultObservation(old) {
		t.Fatal("The verified closed-game Managed copy was omitted.")
	}
	_, revision, err := app.readModManagerPointer(t.Context(), scope)
	if err != nil {
		t.Fatal(err)
	}
	updatedRoot := stage("fixture-second", revision, newBytes)
	new, err := app.captureManagedVaultProfile(t.Context(), key)
	if err != nil || new.ID != old.ID || getPlugin(new).SHA256 != syncDigest(newBytes) ||
		getPlugin(new).Version != "1.0.1" || getPlugin(new).ManagerEnabled != vaultYes {
		t.Fatal("Advancing the Managed pointer lost the profile identity or the new installed build.")
	}
	source, err := app.captureVaultProfile(t.Context(), key)
	if err != nil || source.ID == new.ID || getPlugin(source).SHA256 != syncDigest(oldBytes) {
		t.Fatal("The Managed update hid or replaced the external installation's inventory.")
	}
	job := profileVaultJob{owner: [32]byte{9}}
	app.collectProfileVault(t.Context(), &job)
	if len(job.observed) != 2 {
		t.Fatal("The background capture did not retain both the external installation and Managed copy.")
	}
	app.gameOpen, app.gameState, app.runtimeRoot = true, "running", updatedRoot
	now := time.Now()
	app.bindings = bindingView{Status: "ready", Session: vaultFixtureSession, Generated: now.Unix()}
	runtime, err := json.Marshal(vaultRuntimeDocument{
		Schema: 1, Session: vaultFixtureSession, Generated: now.UnixMilli(), Sequence: 1, Role: "solo",
		Mods: []vaultRuntimeMod{{GUID: pluginID, Version: "1.0.1", Loaded: vaultYes, Active: vaultYes, Enabled: vaultYes}},
	})
	if err != nil {
		t.Fatal(err)
	}
	hostR2TestWrite(t, filepath.Join(updatedRoot, "PlayerSync", vaultRuntimeFilename), runtime)
	playing, err := app.captureManagedVaultProfile(t.Context(), key)
	if err != nil || playing.ID != new.ID || getPlugin(playing).LastUsedAt == 0 {
		t.Fatal("Managed gameplay was assigned to another profile or was not observed.")
	}
	sourceAgain, err := app.captureVaultProfile(t.Context(), key)
	if err != nil || sourceAgain.ID != source.ID || getPlugin(sourceAgain).Loaded != vaultUnknown {
		t.Fatal("Managed gameplay was attributed to the external installation.")
	}
}

func TestProfileCaptureRealReadOnly(t *testing.T) {
	root := os.Getenv("PLAYERSYNC_TEST_VAULT_ROOT")
	if root == "" {
		t.Skip("Set PLAYERSYNC_TEST_VAULT_ROOT to exercise a read-only profile capture.")
	}
	manager := os.Getenv("PLAYERSYNC_TEST_VAULT_MANAGER")
	if manager == "" {
		manager = "manual"
	}
	app := &App{
		config:   config{settings: settings{Root: root}, Managers: map[string]string{root: manager}},
		counters: make(map[string]uint64),
	}
	result, err := app.captureVaultProfile(t.Context(), [32]byte{3})
	if err != nil {
		t.Fatal("The selected local profile could not be read.")
	}
	doc := vaultDocument{Schema: 1, SupportAccess: true, Profiles: []vaultProfile{result}}
	raw, _ := json.Marshal(doc)
	if !doc.valid(time.Now()) || len(result.Mods) == 0 ||
		strings.Contains(string(raw), filepath.Base(filepath.Dir(root))) && filepath.Base(filepath.Dir(root)) != "profile" {
		t.Fatal("Local deployed data failed the bounded profile schema or exposed the local profile name.")
	}
	var disabled, settings, packages int
	for _, row := range result.Mods {
		settings += len(row.Settings)
		if row.Package {
			packages++
		}
		if row.vaultDisabled() {
			disabled++
		}
	}
	if slices.IndexFunc(result.Mods, func(m vaultMod) bool { return !m.Package && m.Installed == vaultYes }) < 0 {
		t.Fatal("No installed BepInEx plugin identity was verified.")
	}
	t.Logf("Verified %d mod rows, %d manager packages, %d disabled and %d allowed settings.", len(result.Mods), packages, disabled, settings)
}
