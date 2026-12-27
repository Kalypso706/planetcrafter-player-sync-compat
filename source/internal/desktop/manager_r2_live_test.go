//go:build linux

package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestR2modmanIsolatedLive(t *testing.T) {
	archive := os.Getenv("PLAYER_SYNC_R2_TEST_BRIDGE")
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if archive == "" || python == "" {
		t.Skip("provide the r2modman test bridge archive and Playwright Python environment")
	}
	archive, err := filepath.Abs(archive)
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	runManager := func(step string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 140*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, python, "../../tests/manager_r2_linux.py", step, workspace, archive)
		if output, err := cmd.CombinedOutput(); err != nil {
			log, _ := os.ReadFile(filepath.Join(workspace, "manager-"+step+".log"))
			if len(log) > 6000 {
				log = log[len(log)-6000:]
			}
			t.Fatalf("isolated installed manager %s failed: %v\n%s\n%s", step, err, output, log)
		}
	}
	runManager("import")

	var evidence struct {
		Deployed string `json:"deployed"`
		Cached   string `json:"cached"`
	}
	raw, err := os.ReadFile(filepath.Join(workspace, "manager-observed.json"))
	if err != nil || json.Unmarshal(raw, &evidence) != nil {
		t.Fatal("could not read manager-created deployment evidence", err)
	}
	confined := func(local string) string {
		t.Helper()
		if !filepath.IsLocal(local) {
			t.Fatalf("test manager reported a path outside the fixture: %q", local)
		}
		actual := filepath.Join(workspace, local)
		resolved, err := filepath.EvalSymlinks(actual)
		if err != nil || resolved != actual {
			t.Fatalf("test manager path could not be verified: %q", local)
		}
		return actual
	}
	target, cached := confined(evidence.Deployed), confined(evidence.Cached)
	root := filepath.Dir(filepath.Dir(filepath.Dir(target)))
	if filepath.Base(root) != "BepInEx" || !strings.Contains(root, string(filepath.Separator)+"profiles"+string(filepath.Separator)) {
		t.Fatal("the manager observed an unexpected deployed package namespace")
	}
	dll, err := os.ReadFile(target)
	if err != nil || !managedLocalDLL(dll) {
		t.Fatal("the manager did not deploy the local test DLL", err)
	}
	cachedDLL, err := os.ReadFile(cached)
	if err != nil || !bytes.Equal(dll, cachedDLL) {
		t.Fatal("the manager cache differs from the UI-imported deployment", err)
	}
	mods := filepath.Join(filepath.Dir(root), "mods.yml")
	before, err := os.ReadFile(mods)
	if err != nil || !bytes.Contains(before, []byte("PlayerSyncAcceptance")) {
		t.Fatal("the manager did not register the local fixture in its own profile", err)
	}

	// Simulate a missing deployed file only after establishing that both
	// manager-generated locations are inside this test's disposable profile.
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	a := newPackExchangeTestApp(t, root)
	a.config.Managers[root] = "r2modman"
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	if err := a.save(a.config); err != nil {
		t.Fatal(err)
	}
	active := packProfile{ID: "manager-live-fixture", Name: "Manager live fixture", Items: []packItem{
		{ID: "playersyncfixture", Version: "1.0.0", Role: "required", SHA256: syncDigest(dll)},
	}}
	lib := emptyPackLibrary()
	lib.Profiles = []packProfile{active}
	lib.Activations[root] = packActivation{Active: &active}
	revision, err := savePackLibrary(a.dir, missingPackRevision, lib)
	if err != nil {
		t.Fatal(err)
	}
	if managerOpen, err := hostR2ManagerRunning(t.Context(), "r2modman"); err == nil {
		t.Logf("An external r2modman process was running during missing-file repair: %t", managerOpen)
	}
	if _, _, _, err := a.reconcileHostProfile(t.Context(), modpackLaunchForm{Root: root, Revision: revision}); err != nil {
		t.Fatalf("production host repair rejected the isolated manager's cache: %v", err)
	}
	repaired, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(repaired, dll) {
		t.Fatal("Player Sync did not restore the exact manager-deployed DLL", err)
	}
	after, err := os.ReadFile(mods)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("repair changed the manager's package metadata", err)
	}
	runManager("reopen")
	reopened, err := os.ReadFile(target)
	if err != nil || !bytes.Equal(reopened, dll) {
		t.Fatal("reopened r2modman did not retain the repaired deployment", err)
	}
	t.Logf("r2modman UI import and reopen confirmed. Player Sync repaired exact deployment from cache (%d bytes)", len(dll))
}

// Run the compiled test binary inside the manager's disposable namespace so
// the production reader sees the manager's own paths, including an open DB.
func TestR2modmanSelectionIsolatedLive(t *testing.T) {
	if expected := os.Getenv("PLAYER_SYNC_R2_SELECTION_PROBE"); expected != "" {
		checkIsolatedR2Selection(t, expected, os.Getenv("PLAYER_SYNC_R2_PREVIOUS_PROFILE"))
		return
	}
	archive := os.Getenv("PLAYER_SYNC_R2_TEST_BRIDGE")
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if archive == "" || python == "" {
		t.Skip("provide the r2modman test bridge archive and Playwright Python environment")
	}
	archive, err := filepath.Abs(archive)
	if err != nil {
		t.Fatal(err)
	}
	probe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	for _, step := range []string{"select", "check-selection"} {
		ctx, cancel := context.WithTimeout(t.Context(), 190*time.Second)
		cmd := exec.CommandContext(ctx, python, "../../tests/manager_r2_linux.py", step, workspace, archive, probe)
		output, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("isolated r2modman selection step %s failed: %v\n%s", step, err, output)
		}
	}
	t.Log("Player Sync followed both named r2modman profiles while the manager was open and read the last selection after exit.")
}

func checkIsolatedR2Selection(t *testing.T, expected, previous string) {
	t.Helper()
	wd, wdErr := os.Getwd()
	home, homeErr := os.UserHomeDir()
	config, configErr := os.UserConfigDir()
	if wdErr != nil || homeErr != nil || configErr != nil || wd != "/work" || home != "/work/home" || config != "/work/config" {
		t.Fatal("R2 profile probe: the disposable namespace is missing")
	}
	validProfile := func(name string) bool { return name == "Default" || name == "PlayerSyncSelection" }
	if !validProfile(expected) || !validProfile(previous) {
		t.Fatal("R2 profile probe: the expected profile is not a fixture profile")
	}
	profiles := filepath.Join(config, "r2modmanPlus-local", "ThePlanetCrafter", "profiles")
	selected := filepath.Join(profiles, expected, "BepInEx")
	old := filepath.Join(profiles, previous, "BepInEx")
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	observed, err := readManagerSelection(ctx, old, "r2modman")
	if err != nil {
		diagnoseIsolatedR2Selection(t, config, expected)
		t.Fatal("R2 profile probe: selection rejected after decoding the expected settings")
	}
	if observed.Status == managerSelectionDeploying {
		_, err := hostR2ReadProfile(ctx, selected, "r2modman")
		t.Fatalf("R2 profile probe: selection awaiting deployment, expected name = %t, expected root = %t, package state readable = %t",
			observed.Name == expected, observed.Root == selected, err == nil)
	}
	if observed.Status != managerSelectionReady || observed.Manager != "r2modman" || observed.Name != expected ||
		observed.Root != selected || !modpackSHA256Pattern.MatchString(observed.Selection) {
		t.Fatalf("R2 profile probe: ready = %t, expected manager = %t, expected name = %t, expected root = %t, proof present = %t",
			observed.Status == managerSelectionReady, observed.Manager == "r2modman", observed.Name == expected,
			observed.Root == selected, modpackSHA256Pattern.MatchString(observed.Selection))
	}
}

func diagnoseIsolatedR2Selection(t *testing.T, config, expected string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	location := filepath.Join(config, "r2modman", "IndexedDB", "file__0.indexeddb.leveldb")
	state, err := readR2ProfileState(ctx, location)
	switch {
	case errors.Is(err, os.ErrNotExist):
		t.Fatal("R2 profile probe: native indexeddb location absent")
	case errors.Is(err, errR2SelectionMoving):
		t.Fatal("R2 profile probe: manager database is changing")
	case errors.Is(err, errR2SelectionDB):
		for _, stage := range []string{"database CURRENT file", "database CURRENT record", "database directory bounds",
			"database directory entry", "database manifest", "database manifest log and comparator", "database name lookup",
			"settings database absent", "settings database identity", "object store lookup", "settings object store schema",
			"settings object store name", "ambiguous global settings object store", "ambiguous game settings object store",
			"settings record lookup", "ambiguous global settings entry", "ambiguous game settings entry", "settings record decoding"} {
			if strings.HasPrefix(err.Error(), stage+":") {
				t.Fatalf("R2 profile probe: unsupported %s", stage)
			}
		}
		t.Fatal("R2 profile probe: unsupported database data")
	case err != nil:
		t.Fatal("R2 profile probe: manager database could not be opened or read")
	}
	if state.Game != r2PlanetCrafterGame || state.Profile != expected {
		t.Fatalf("R2 profile probe: decoded settings, expected game = %t, expected profile = %t, custom data directory = %t",
			state.Game == r2PlanetCrafterGame, state.Profile == expected, state.DataDir != "")
	}
}
