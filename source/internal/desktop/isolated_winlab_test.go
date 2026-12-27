//go:build windows

package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/assembly"
)

const winLabIsolatedAddress = "127.0.0.1:48120"
const winLabIsolatedPrefix = "playersync-isolated-"

type winLabIsolatedReview struct {
	Root       string            `json:"root"`
	Version    string            `json:"version"`
	DLLs       map[string]string `json:"dlls"`
	Runtime    []string          `json:"runtime"`
	Recovered  []string          `json:"recovered"`
	Companions []string          `json:"companions"`
}

type winLabIsolatedCommand struct {
	Executable string   `json:"executable"`
	Args       []string `json:"args"`
}

type winLabIsolatedProof struct {
	DLLs           int    `json:"dlls"`
	Runtime        int    `json:"runtime"`
	Companions     int    `json:"companions"`
	Recovered      int    `json:"recovered"`
	BundledVersion string `json:"bundled_version"`
	Phase          string `json:"phase"`
}

type winLabMenuObservation struct {
	loaded, missing, extra int
	exact                  bool
}

// TestWinLabPrepareIsolated needs the real WinLab connector and matching
// embedded release bundle. It writes a unique local rehearsal directory that
// stays available for interactive launch and inspection.
func TestWinLabPrepareIsolated(t *testing.T) {
	base := os.Getenv("PLAYER_SYNC_TEST_WINLAB_ISOLATED_HOME")
	if base == "" {
		t.Skip("set PLAYER_SYNC_TEST_WINLAB_ISOLATED_HOME to an existing local output directory")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	requireWinLabGameClosed(t, ctx)
	game, liveConfig := readWinLabActiveVortex(t)
	for _, live := range []string{game.Path, game.StagingPath, liveConfig, filepath.Join(filepath.Dir(liveConfig), "Vortex")} {
		if insideWinLabDirectory(live, base) {
			t.Fatal("Choose an output directory outside the live game, manager, and Player Sync state.")
		}
	}
	dir, err := openVortexAbsoluteDirectory(base)
	if err != nil {
		t.Fatalf("output directory could not be verified: %v", err)
	}
	defer dir.Close()
	run, err := os.MkdirTemp(dir.Name(), winLabIsolatedPrefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("WinLab run directory: %s", run)
	liveRoot := filepath.Join(game.Path, "BepInEx")
	app, err := New(Options{Dir: run, Root: liveRoot, Address: winLabIsolatedAddress, AutoProvision: false})
	if err != nil {
		t.Fatal(err)
	}
	candidate, err := app.prepareVortexVerifiedProfile(ctx, liveRoot, game.Instance, game.ActiveID, true)
	if err != nil {
		t.Fatalf("isolated Vortex reconciliation failed: %v", err)
	}
	if !insideWinLabDirectory(run, candidate.Root) || candidate.Root == run {
		t.Fatal("production reconciliation returned a location outside the rehearsal directory")
	}
	review := observeWinLabIsolatedDLLs(t, ctx, candidate.Root, candidate.Recovered)
	requireWinLabReconciledInventory(t, review)
	expected, _, verifyErr := app.verifyIsolatedProfileFiles(ctx, candidate)
	if verifyErr != nil || len(expected) != len(review.Runtime) {
		t.Fatalf("isolated play verification found %d runtime plugins, expected %d, error %v", len(expected), len(review.Runtime), verifyErr)
	}
	for _, digest := range review.Runtime {
		if !expected[digest] {
			t.Fatal("isolated play expectations differ from independently inspected plugin hashes")
		}
	}
	matches := app.counters["Vortex staged packages matched local archives"]
	t.Logf("Active packages matched against local ZIPs: %d", matches)
	if matches < 12 {
		t.Fatal("missing expected WinLab package archive evidence")
	}
	if err := app.verifyVortexVerifiedProfile(ctx, liveRoot, game.Instance, game.ActiveID, candidate); err != nil {
		t.Fatalf("the active Vortex source could not be reverified before preparing launch: %v", err)
	}
	prepared, err := app.prepareSessionLaunch(liveRoot, "vortex", candidate.Root, "")
	if err != nil {
		t.Fatalf("could not prepare the verified Steam launch: %v", err)
	}
	command, err := redirectSessionLaunch(prepared.command, candidate.Root, "windows")
	if err != nil || !slices.Equal(command.args, prepared.command.args) ||
		!slices.Contains(command.args, filepath.Join(candidate.Root, "core", "BepInEx.Preloader.dll")) {
		t.Fatalf("Steam command did not target the isolated preloader: %v", err)
	}
	writeWinLabJSON(t, run, "review.json", review)
	writeWinLabJSON(t, run, "launch.json", winLabIsolatedCommand{command.executable, command.args})
	t.Logf("Verified %d DLLs, %d runtime plugins, %d companion DLLs, %d recovered plugins, and bridge %s.",
		len(review.DLLs), len(review.Runtime), len(review.Companions), len(review.Recovered), review.Version)
}

func readWinLabActiveVortex(t *testing.T) (vortexGameProfiles, string) {
	t.Helper()
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	liveConfig := filepath.Join(config, "PlanetCrafterPlayerSync")
	raw, err := readVortexProfiles(liveConfig)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	snapshot, err := decodeVortexProfiles(raw, now)
	if err != nil || now.Sub(time.UnixMilli(snapshot.UpdatedMS)) > vortexProfilesAge {
		t.Fatal("WinLab needs a fresh connector snapshot from Vortex.")
	}
	var candidates []vortexGameProfiles
	for _, game := range snapshot.Games {
		if isVortexInventoryInstallation(game) && game.GameID == "planetcrafter" &&
			game.ActiveID != "" && game.Instance != "" && !game.HostBusy {
			candidates = append(candidates, game)
		}
	}
	if len(candidates) != 1 {
		t.Fatalf("want one active Planet Crafter selection, got %d", len(candidates))
	}
	game := candidates[0]
	if game.DeployedID != "" {
		t.Fatal("This regression fixture requires an active Vortex selection with no deployed ID.")
	}
	return game, liveConfig
}

func requireWinLabGameClosed(t *testing.T, ctx context.Context) {
	t.Helper()
	running, err := gameRunning(ctx)
	if err != nil || running {
		t.Fatalf("Close Planet Crafter before preparing or starting the rehearsal monitor. Running=%t check=%v", running, err)
	}
}

func insideWinLabDirectory(base, path string) bool {
	if base == "" || !filepath.IsAbs(base) || !filepath.IsAbs(path) {
		return false
	}
	rel, err := filepath.Rel(steamPathKey(base), steamPathKey(path))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func observeWinLabIsolatedDLLs(t *testing.T, ctx context.Context, root string, recovered []string) winLabIsolatedReview {
	t.Helper()
	bundle, err := verifiedBundledBridge()
	if err != nil || bundle.Version != DesktopVersion {
		t.Fatal("The rehearsal test binary requires the matching embedded release bundle.")
	}
	deployed, err := scanModpackWithLinks(root, nil, false)
	if err != nil || deployed.incomplete || len(deployed.warnings) != 0 {
		t.Fatalf("could not verify the rehearsal DLL inventory: %v", err)
	}
	dir, err := openVortexAbsoluteDirectory(root)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	review := winLabIsolatedReview{
		Root: root, Version: bundle.Version, DLLs: make(map[string]string, len(deployed.files)),
		Recovered: slices.Clone(recovered),
	}
	for _, id := range sortedModpackIDs(deployed.files) {
		file := deployed.files[id]
		if file.copies != 1 || !file.verifiedRead() {
			t.Fatalf("ambiguous or unverifiable candidate DLL: %s", id)
		}
		raw, err := sessionSourceFile(ctx, dir, nil, file.path, addonDLLLimit)
		if err != nil || syncDigest(raw) != file.digest {
			t.Fatalf("candidate DLL changed during review: %s", id)
		}
		runtimePlugin, err := assembly.Inspect(raw)
		if err != nil {
			t.Fatalf("could not classify candidate DLL %s: %v", id, err)
		}
		review.DLLs[id] = file.digest
		if runtimePlugin {
			review.Runtime = append(review.Runtime, file.digest)
		} else {
			review.Companions = append(review.Companions, id)
		}
	}
	if review.DLLs[modpackID(bridgeDLL)] != bundle.DLLSHA {
		t.Fatal("Candidate does not contain the matching bundled Player Sync bridge.")
	}
	slices.Sort(review.Runtime)
	slices.Sort(review.Recovered)
	return review
}

func requireWinLabReconciledInventory(t *testing.T, review winLabIsolatedReview) {
	t.Helper()
	if len(review.DLLs) != 18 || len(review.Runtime) != 14 || len(review.Companions) != 4 || len(review.Recovered) != 2 {
		t.Fatalf("want 18 DLLs, 14 plugins, 4 companions, 2 recoveries, got %d, %d, %d, %d",
			len(review.DLLs), len(review.Runtime), len(review.Companions), len(review.Recovered))
	}
	for _, id := range []string{"quickstore", "storagecustomization"} {
		if !slices.ContainsFunc(review.Recovered, func(file string) bool { return modpackID(file) == id }) ||
			!slices.Contains(review.Runtime, review.DLLs[id]) {
			t.Fatalf("missed previously misplaced runtime plugin %s", id)
		}
	}
}

func writeWinLabJSON(t *testing.T, run, name string, value any) {
	t.Helper()
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	file, err := os.OpenFile(filepath.Join(run, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		t.Fatal(err)
	}
	n, writeErr := file.Write(raw)
	closeErr := file.Close()
	if writeErr != nil || closeErr != nil || n != len(raw) {
		t.Fatalf("could not record %s: %v", name, errors.Join(writeErr, closeErr))
	}
}

// TestWinLabIsolatedMonitor serves the production bridge endpoints using
// fresh local state. The operator launches Steam separately using launch.json.
func TestWinLabIsolatedMonitor(t *testing.T) {
	run := os.Getenv("PLAYER_SYNC_TEST_WINLAB_ISOLATED_RUN")
	if run == "" {
		t.Skip("set PLAYER_SYNC_TEST_WINLAB_ISOLATED_RUN to the rehearsal output directory")
	}
	if !strings.HasPrefix(filepath.Base(run), winLabIsolatedPrefix) {
		t.Fatal("Expected the unique directory generated by TestWinLabPrepareIsolated.")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	requireWinLabGameClosed(t, ctx)
	dir, err := openVortexAbsoluteDirectory(run)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	raw, present, err := readF7File(dir, "review.json", 64<<10)
	var recorded winLabIsolatedReview
	if err != nil || !present || json.Unmarshal(raw, &recorded) != nil || recorded.Version != DesktopVersion ||
		!insideWinLabDirectory(run, recorded.Root) || recorded.Root == run {
		t.Fatal("The rehearsal review record could not be verified.")
	}
	requireWinLabReconciledInventory(t, recorded)
	requireWinLabReviewUnchanged(t, recorded, observeWinLabIsolatedDLLs(t, ctx, recorded.Root, recorded.Recovered))
	if _, err := os.Lstat(filepath.Join(recorded.Root, "LogOutput.log")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("Prepare a new rehearsal before verifying a game startup.")
	}
	listener, err := net.Listen("tcp4", winLabIsolatedAddress)
	if err != nil {
		t.Fatal("The rehearsal bridge requires port 48120. Close the regular Player Sync monitor before running it.")
	}
	defer listener.Close()
	state := filepath.Join(run, "monitor")
	if err := os.Mkdir(state, 0700); err != nil {
		t.Fatal(err)
	}
	app, err := New(Options{Dir: state, Root: recorded.Root, Address: winLabIsolatedAddress,
		Server: "http://127.0.0.1:1", AutoProvision: false})
	if err != nil {
		t.Fatal(err)
	}
	app.config.Managers[app.config.Root] = "manual"
	app.sessionLocalOnly = true
	app.startLaunch = func(modpackLaunchCommand, func(error)) error {
		return errors.New("Launch Steam separately for this rehearsal")
	}
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	expected := make(map[string]bool, len(recorded.Runtime))
	for _, digest := range recorded.Runtime {
		expected[digest] = true
	}
	menu := make(chan winLabMenuObservation, 1)
	server := &http.Server{
		Handler: winLabObservedBridge(app.Handler(), expected, menu), ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout: 15 * time.Second, WriteTimeout: 15 * time.Second,
	}
	defer server.Close()
	app.Start(ctx)
	serverErrors := make(chan error, 1)
	go func() { serverErrors <- server.Serve(listener) }()
	t.Logf("WinLab rehearsal monitor ready at %s.", winLabIsolatedAddress)
	writeWinLabJSON(t, run, "monitor-ready.json", map[string]string{"address": winLabIsolatedAddress})
	waitForWinLabProof(t, ctx, run, recorded, menu, serverErrors)
}

func winLabObservedBridge(handler http.Handler, expected map[string]bool, menu chan<- winLabMenuObservation) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/invite/bridge" {
			handler.ServeHTTP(w, r)
			return
		}
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
		r.Body.Close()
		if err != nil {
			http.Error(w, "invalid bridge request", http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(body))
		result := httptest.NewRecorder()
		handler.ServeHTTP(result, r)
		for key, values := range result.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(result.Code)
		_, _ = w.Write(result.Body.Bytes())
		var sent steamInviteBridgeForm
		var observed steamInviteBridgeView
		if result.Code == http.StatusOK && json.Unmarshal(result.Body.Bytes(), &observed) == nil && observed.Armed &&
			json.Unmarshal(body, &sent) == nil && sent.Context != nil && sent.Context.Phase == "menu" {
			observation := winLabMenuObservation{loaded: len(sent.Loaded), missing: len(expected)}
			seen := make(map[string]bool, len(sent.Loaded))
			for _, digest := range sent.Loaded {
				if seen[digest] {
					continue
				}
				seen[digest] = true
				if expected[digest] {
					observation.missing--
				} else {
					observation.extra++
				}
			}
			observation.exact = observation.loaded == len(expected) && steamInviteMatches(sent.Loaded, expected)
			select {
			case menu <- observation:
			default:
			}
		}
	})
}

func waitForWinLabProof(t *testing.T, ctx context.Context, run string, recorded winLabIsolatedReview, menu <-chan winLabMenuObservation, serverErrors <-chan error) {
	t.Helper()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	var observation winLabMenuObservation
	proved, observed := false, false
	for {
		select {
		case <-ctx.Done():
			if !proved {
				t.Fatalf("No complete menu proof was recorded before timeout. Accepted menu=%t loaded=%d missing=%d extra=%d hash match=%t.",
					observed, observation.loaded, observation.missing, observation.extra, observation.exact)
			}
			return
		case err := <-serverErrors:
			t.Fatalf("rehearsal loopback monitor stopped: %v", err)
		case observation = <-menu:
			observed = true
		case <-ticker.C:
		}
		if !proved && observation.exact && winLabChainloaderFinished(recorded.Root, observation.loaded) {
			requireWinLabReviewUnchanged(t, recorded, observeWinLabIsolatedDLLs(t, ctx, recorded.Root, recorded.Recovered))
			writeWinLabJSON(t, run, "proof.json", winLabIsolatedProof{
				DLLs: len(recorded.DLLs), Runtime: observation.loaded, Companions: len(recorded.Companions),
				Recovered: len(recorded.Recovered), BundledVersion: recorded.Version, Phase: "menu",
			})
			proved = true
			t.Logf("Accepted fresh menu bindings and exact hashes for all %d loaded plugins.", observation.loaded)
		}
		if info, err := os.Lstat(filepath.Join(run, "stop")); err == nil && info.Mode().IsRegular() && !bridgeReparse(info) {
			if !proved {
				t.Fatal("Stopped before the runtime inventory was verified.")
			}
			return
		}
	}
}

func requireWinLabReviewUnchanged(t *testing.T, recorded, current winLabIsolatedReview) {
	t.Helper()
	if recorded.Version != current.Version || !slices.Equal(recorded.Runtime, current.Runtime) ||
		len(recorded.DLLs) != len(current.DLLs) {
		t.Fatal("Candidate DLL inventory changed after review.")
	}
	for id, digest := range recorded.DLLs {
		if current.DLLs[id] != digest {
			t.Fatalf("Candidate DLL changed after review: %s", id)
		}
	}
}

func winLabChainloaderFinished(root string, plugins int) bool {
	dir, err := openVortexAbsoluteDirectory(root)
	if err != nil {
		return false
	}
	defer dir.Close()
	info, err := dir.Lstat("LogOutput.log")
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) {
		return false
	}
	log, err := setupOpenDLL(dir, "LogOutput.log", info)
	if err != nil {
		return false
	}
	defer log.Close()
	raw, err := io.ReadAll(io.LimitReader(log, 512<<10))
	return err == nil && bytes.Contains(raw, []byte(fmt.Sprintf("%d plugins to load", plugins))) &&
		bytes.Contains(raw, []byte("Chainloader startup complete"))
}
