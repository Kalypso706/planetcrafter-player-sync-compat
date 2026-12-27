package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

const (
	exactHandoffStackingConfig = "config/com.frozenshtoldts.inventorystacking.cfg"
	exactHandoffFileCount      = 72
	exactHandoffConfigCount    = 7
)

type exactHandoffFixture struct {
	files  map[string][]byte
	items  []packItem
	loaded []string
}

type exactHandoffCase struct {
	name     string
	changed  map[string][]byte
	overlay  bool
	coldLoad bool
	slowMenu bool
}

type exactHandoffRoundTripFunc func(*http.Request) (*http.Response, error)

func (fn exactHandoffRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return fn(r)
}

// The deployed mods and their reviewed sidecars are real. The desktop state,
// code exchange, guest staging and signed receipt are created for this test.
// Steam identities, bridge polls, process changes and game admission are
// simulated. The session transfer itself uses the loopback test service.
func TestSessionExactHandoff(t *testing.T) {
	source := os.Getenv("PLAYER_SYNC_TEST_HANDOFF_ROOT")
	if source == "" {
		t.Skip("set PLAYER_SYNC_TEST_HANDOFF_ROOT to the 36-plugin BepInEx fixture")
	}
	if resolved, err := resolveRoot(source); err != nil || !filepath.IsAbs(source) || source != resolved {
		t.Fatal("provide the canonical absolute BepInEx root")
	}
	if os.Getenv("PLAYER_SYNC_TEST_HANDOFF_USE_BUNDLED") == "1" {
		source = exactHandoffWithBundledBridge(t, source)
	}
	fixture := readExactHandoffFixture(t, source)
	approved := map[string][]byte{
		exactHandoffStackingConfig: exactHandoffConfigProjection(t, fixture, exactHandoffStackingConfig,
			map[string]string{"MaxStackSize": "200", "DroneItemsPerTrip": "100", "RemoteCraftRadius": "500"}),
		storageSessionConfig: exactHandoffConfigProjection(t, fixture, storageSessionConfig,
			map[string]string{"IconScale": "0.75", "Backpack5Adds": "30", "LockerStorageSize": "56"}),
		autoMineSessionConfig: exactHandoffConfigProjection(t, fixture, autoMineSessionConfig,
			map[string]string{"Enabled": "true", "IntervalCheck": "true", "CheckInterval": "1", "IncludeGrabbables": "true", "MaxRange": "500"}),
	}
	previous := map[string][]byte{
		exactHandoffStackingConfig: exactHandoffConfigProjection(t, fixture, exactHandoffStackingConfig,
			map[string]string{"MaxStackSize": "100", "DroneItemsPerTrip": "1", "RemoteCraftRadius": "175"}),
		storageSessionConfig: exactHandoffConfigProjection(t, fixture, storageSessionConfig,
			map[string]string{"IconScale": "1", "Backpack5Adds": "23", "LockerStorageSize": "35"}),
		autoMineSessionConfig: exactHandoffConfigProjection(t, fixture, autoMineSessionConfig,
			map[string]string{"Enabled": "false", "IntervalCheck": "false", "CheckInterval": "6", "IncludeGrabbables": "false", "MaxRange": "150"}),
	}
	for name, data := range approved {
		if bytes.Equal(data, previous[name]) {
			t.Fatalf("changed case needs a different settings projection for %s", path.Base(name))
		}
	}
	contentSHA := os.Getenv("PLAYER_SYNC_TEST_HANDOFF_CONTENT_SHA")
	slowMenu := os.Getenv("PLAYER_SYNC_TEST_HANDOFF_SLOW_MENU") == "1"
	stackingOnly := map[string][]byte{exactHandoffStackingConfig: previous[exactHandoffStackingConfig]}
	for _, tc := range []exactHandoffCase{
		{name: "Matching"},
		{name: "ChangedStackingOnly", changed: stackingOnly, overlay: true},
		{name: "ColdStartupStackingOnly", changed: stackingOnly, overlay: true, coldLoad: true, slowMenu: slowMenu},
		{name: "ChangedStackingWithoutOverlay", changed: stackingOnly},
		{name: "ChangedSettings", changed: previous, overlay: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testExactHandoff(t, fixture, approved, tc, contentSHA)
		})
	}
}

// Read only the fixture inputs that can participate in the session. Copy
// them to a private test deployment so current bridge validation still
// checks the actual bytes, without modifying the recorded fixture.
func exactHandoffWithBundledBridge(t *testing.T, source string) string {
	t.Helper()
	ctx := t.Context()
	src, err := openLocalInstallRoot(source)
	if err != nil {
		t.Fatal("could not open the recorded fixture")
	}
	defer src.Close()
	inventory, err := scanModpackWithLinks(source, nil, false)
	if err != nil || inventory.incomplete || len(inventory.warnings) != 0 || len(inventory.files) != 36 {
		t.Fatal("the recorded fixture must contain 36 verified plugin DLLs")
	}
	bridge := inventory.files[modpackID(bridgeDLL)]
	menu := inventory.files["modconfmenu"]
	if !bridge.verifiedRead() || !menu.verifiedRead() {
		t.Fatal("the original fixture requires a single Player Sync bridge and ModConfMenu")
	}
	replacement := sessionFixtureBridge(t)
	dst := temporaryRoot(t)
	copied := make(map[string]bool)
	var total int64
	write := func(name string, data []byte) error {
		if !fs.ValidPath(name) || name == "." || strings.ContainsAny(name, "\\:") ||
			copied[strings.ToLower(name)] || len(copied) >= sessionMaxFiles || int64(len(data)) > sessionMaxBytes-total {
			return errors.New("the disposable fixture has an invalid or duplicate path or exceeds its transfer limits")
		}
		if err := dst.MkdirAll(path.Dir(name), 0700); err != nil {
			return err
		}
		if err := syncWrite(dst, name, data); err != nil {
			return err
		}
		copied[strings.ToLower(name)] = true
		total += int64(len(data))
		return nil
	}
	copyAsset := func(name, _ string, limit int64, expected string) error {
		data, err := sessionSourceFile(ctx, src, nil, name, min(limit, sessionMaxBytes-total))
		if err != nil || (expected != "" && syncDigest(data) != expected) {
			return errors.New("the original fixture file could not be verified")
		}
		return write(name, data)
	}
	for _, id := range sortedModpackIDs(inventory.files) {
		file := inventory.files[id]
		if !file.verifiedRead() {
			t.Fatalf("could not approve fixture plugin %s", id)
		}
		if file.path == bridge.path {
			if err := write(file.path, replacement); err != nil {
				t.Fatal("could not write the verified bundled bridge in the disposable fixture")
			}
		} else if err := copyAsset(file.path, "", addonDLLLimit, file.digest); err != nil {
			t.Fatalf("could not copy the fixture plugin %s: %v", id, err)
		}
		if err := collectSessionPluginAssets(src, id, file.path, file.digest, copyAsset); err != nil {
			t.Fatalf("could not copy the reviewed assets for %s: %v", id, err)
		}
	}
	if err := collectSessionMenuSidecars(src, path.Dir(menu.path), copyAsset); err != nil {
		t.Fatal("could not copy the fixture ModConfMenu assets")
	}
	if err := collectSessionMenuPatcher(src, sessionMenuExpectedPatcher(menu.digest), copyAsset); err != nil {
		t.Fatal("could not copy the fixture ModConfMenu patcher")
	}
	for _, schema := range sessionConfigSchemas {
		if !schema.acceptsBuild(inventory.files[schema.pluginID].digest) {
			continue
		}
		raw, err := sessionSourceFile(ctx, src, nil, schema.path, sessionConfigLimit)
		if err != nil {
			t.Fatalf("could not read the reviewed fixture settings for %s", schema.pluginID)
		}
		projected, err := canonicalSessionConfig(&schema, raw)
		if err != nil {
			t.Fatalf("could not project the reviewed fixture settings for %s: %v", schema.pluginID, err)
		}
		if err := write(schema.path, projected); err != nil {
			t.Fatalf("could not copy the reviewed fixture settings for %s", schema.pluginID)
		}
	}
	t.Logf("disposable fixture uses bundled bridge %s in place of recorded bridge %s", syncDigest(replacement), bridge.digest)
	return dst.Name()
}

// The same production snapshot that prepares a Steam offer bounds all live
// file reads. Keep the deployed filenames and subdirectories for the fixtures,
// and copy only manifest-approved content, with canonical config values.
func readExactHandoffFixture(t *testing.T, source string) exactHandoffFixture {
	t.Helper()
	items, warnings, err := inventoryPackItems(source)
	if err != nil || len(warnings) != 0 || len(items) != 36 {
		t.Fatal("the fixture must have 36 distinct readable plugin DLLs")
	}
	for i := range items {
		items[i].Role = "required"
	}
	proof, deployed, err := snapshotSteamHostInventory(t.Context(), source, "r2modman", items)
	if err != nil {
		t.Fatalf("fixture plugin proof failed: %s", exactHostLiveError(err, source, source))
	}
	if len(deployed) != 36 || len(proof.expected) != 34 || proof.companions != 2 {
		t.Fatalf("expected 36 deployed DLLs, 34 runtime hashes and 2 companions, got %d, %d, %d",
			len(deployed), len(proof.expected), proof.companions)
	}
	manifest, payloads, err := snapshotSessionManifest(t.Context(), source, "r2modman", items, true)
	if err != nil {
		t.Fatalf("fixture manifest failed: %s", exactHostLiveError(err, source, source))
	}
	if len(manifest.Files) != exactHandoffFileCount || len(steamInviteRequiredPlugins(manifest)) != 36 {
		t.Fatalf("expected %d manifest files covering all 36 DLLs, got %d", exactHandoffFileCount, len(manifest.Files))
	}
	root, err := openLocalInstallRoot(source)
	if err != nil {
		t.Fatal("could not pin the fixture directory")
	}
	defer root.Close()
	files := make(map[string][]byte, len(manifest.Files))
	for _, entry := range manifest.Files {
		data := payloads[entry.SHA256]
		relative := ""
		switch asset := sessionPluginAssetForPath(entry.Path); {
		case sessionConfigForPath(entry.Path) != nil:
			relative = entry.Path
		case runtimePluginPath(entry.Path):
			file := deployed[modpackID(path.Base(entry.Path))]
			if file.digest == entry.SHA256 {
				relative = file.path
			}
		case asset != nil:
			if owner := deployed[asset.pluginID]; owner.path != "" && asset.matchesOwner(owner.digest) {
				relative = path.Join(path.Dir(owner.path), asset.leaf)
			}
		case entry.Path == sessionMenuPatcher:
			// Snapshotting already required that only one approved patcher exists.
			for _, candidate := range []string{sessionMenuPatcher, "patchers/Nexus-ModConfMenu/ModConfMenu.Patcher.dll"} {
				if info, err := root.Lstat(candidate); err == nil && info.Mode().IsRegular() && !bridgeReparse(info) {
					if relative != "" {
						t.Fatal("the fixture patcher layout changed")
					}
					relative = candidate
				}
			}
		case sessionMenuSidecarPath(entry.Path):
			relative = path.Join(path.Dir(deployed["modconfmenu"].path), strings.TrimPrefix(entry.Path, sessionMenuDir))
		}
		if !fs.ValidPath(relative) || strings.Contains(relative, "\\") || relative == "." ||
			!entry.matches(data) || files[relative] != nil {
			t.Fatalf("could not retain the verified layout for %s", path.Base(entry.Path))
		}
		files[relative] = data
	}
	return exactHandoffFixture{files: files, items: items, loaded: slices.Sorted(maps.Keys(proof.expected))}
}

func exactHandoffConfigProjection(t *testing.T, fixture exactHandoffFixture, name string, overrides map[string]string) []byte {
	t.Helper()
	schema := sessionConfigForPath(name)
	source, err := canonicalSessionConfig(schema, fixture.files[name])
	if err != nil {
		t.Fatalf("could not read the reviewed settings for %s: %v", path.Base(name), err)
	}
	lines := strings.Split(string(source), "\n")
	for i, line := range lines {
		key, _, found := strings.Cut(line, " = ")
		if value, ok := overrides[key]; found && ok {
			lines[i] = key + " = " + value
		}
	}
	result, err := canonicalSessionConfig(schema, []byte(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatalf("the requested projection for %s is invalid: %v", path.Base(name), err)
	}
	return result
}

func exactHandoffApp(t *testing.T, ctx context.Context, server *httptest.Server, fixture exactHandoffFixture, projections map[string][]byte) (*App, *os.Root) {
	t.Helper()
	root := temporaryRoot(t)
	// Avoid ordinary app construction, which discovers installations under
	// the live user's directories. No background workers or Steam are started.
	a := &App{
		address: "127.0.0.1:48120", csrf: "test-exact-handoff", dir: t.TempDir(),
		config: config{
			settings: settings{Root: root.Name(), Server: server.URL},
			Managers: map[string]string{root.Name(): "r2modman"},
		},
		counters: make(map[string]uint64), suppressed: make(map[string]bool),
		refresh: make(chan struct{}, 1), client: server.Client(),
		sessionParent: ctx, sessionLocalOnly: true,
	}
	if err := a.save(a.config); err != nil {
		t.Fatal("could not create isolated desktop settings")
	}
	for relative, data := range fixture.files {
		if projection, ok := projections[relative]; ok {
			data = projection
		}
		fileInF7Fixture(t, root, relative, string(data))
	}
	writeSessionLoaderFixture(t, root)
	lib := emptyPackLibrary()
	profile := packProfile{ID: "exact-handoff", Name: "Exact handoff fixture", Items: slices.Clone(fixture.items)}
	lib.Profiles = []packProfile{profile}
	lib.Activations[a.config.Root] = packActivation{Active: &profile}
	if _, err := savePackLibrary(a.dir, missingPackRevision, lib); err != nil {
		t.Fatal("could not save the exact fixture profile pins")
	}
	return a, root
}

func testExactHandoff(t *testing.T, fixture exactHandoffFixture, approved map[string][]byte, tc exactHandoffCase, contentSHA string) {
	t.Helper()
	hub, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal("could not create the isolated session exchange")
	}
	server := httptest.NewTLSServer(hub.PublicHandler())
	defer server.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	exchange := packExchangeHTTP{base: server.URL, client: server.Client()}
	hostExchange := exchange
	var exchangeLimited atomic.Int32
	if tc.slowMenu {
		// Loopback mode polls for answers every 50ms. Use the normal 3s
		// host cadence for this long wait while preserving the real service
		// handler, authenticated requests, and its rate limits.
		measuredClient := func(paceHostClaims bool) *http.Client {
			client := *server.Client()
			transport := client.Transport
			client.Transport = exactHandoffRoundTripFunc(func(r *http.Request) (*http.Response, error) {
				if paceHostClaims && r.Method == http.MethodPost && r.URL.Path == packExchangePath {
					delay := time.NewTimer(3 * time.Second)
					defer delay.Stop()
					select {
					case <-r.Context().Done():
						return nil, r.Context().Err()
					case <-delay.C:
					}
				}
				reply, err := transport.RoundTrip(r)
				if reply != nil && reply.StatusCode == http.StatusTooManyRequests {
					exchangeLimited.Add(1)
				}
				return reply, err
			})
			return &client
		}
		exchange.client, hostExchange.client = measuredClient(false), measuredClient(true)
	}
	previous := tc.changed
	useOverlay := tc.overlay && len(previous) == 1 && previous[exactHandoffStackingConfig] != nil
	needsPreparation := len(previous) != 0 && !useOverlay
	guestInitial := maps.Clone(approved)
	maps.Copy(guestInitial, previous)
	// Different local controls alone must allow immediate reuse.
	guestInitial[autoMineSessionConfig] = []byte(string(guestInitial[autoMineSessionConfig]) +
		"\n[Options]\nManualCheckKey = K\nDisallowList = Seed0Growable,Tree1Growable\n[Private]\nComment = guest-only\n")
	guestInitial[exactHandoffStackingConfig] = []byte(string(guestInitial[exactHandoffStackingConfig]) +
		"\n[Controls]\nQuickTransferKeyboardKey = T\n")
	host, hostRoot := exactHandoffApp(t, ctx, server, fixture, approved)
	guest, guestRoot := exactHandoffApp(t, ctx, server, fixture, guestInitial)
	// Opposite local choices make it clear which machine owns diagnostics.
	// Neither is part of the host's signed settings payload.
	fileInF7Fixture(t, hostRoot, localReportingConfig, "[Reporting]\nAutoReportErrors = false\nShareModDiagnostics = false\n")
	seedExactHandoffDiagnostics(t, guestRoot, fixture.items, guestInitial)
	localSettings := exactHandoffLocalSettings(t, guestRoot)
	manifest, _, err := host.snapshotHostSession(ctx, hostRoot.Name(), "r2modman", fixture.items)
	if err != nil || len(manifest.Files) != exactHandoffFileCount || len(steamInviteRequiredPlugins(manifest)) != 36 {
		t.Fatalf("the host fixture did not offer the approved %d files: %v", exactHandoffFileCount, err)
	}
	lines := make([]string, 0, len(manifest.Files))
	for _, f := range manifest.Files {
		lines = append(lines, fmt.Sprintf("%s %d\n", f.SHA256, f.Size))
	}
	slices.Sort(lines)
	fixtureSHA := syncDigest([]byte(strings.Join(lines, "")))
	t.Logf("host manifest digest by content SHA and byte size = %s", fixtureSHA)
	if contentSHA != "" && fixtureSHA != contentSHA {
		t.Fatal("fixture host files differ from the recorded host manifest content")
	}
	manifestDigest, err := sessionManifestDigest(manifest)
	if err != nil {
		t.Fatal("the host fixture did not produce a valid signed manifest input")
	}
	installed := preparationInstalledFiles(ctx, guestRoot.Name(), "r2modman", preparationFileIndex(manifest), nil)
	if err := verifyInstalledSessionMenu(manifest.Files, preparationFileIndex(manifest), installed); err != nil {
		t.Fatal("guest fixture did not satisfy the exact local ModConfMenu files")
	}
	for _, file := range manifest.Files {
		_, changed := previous[file.Path]
		if file.matches(installed[file.SHA256]) == changed {
			t.Fatalf("unexpected offered-file difference for %s", path.Base(file.Path))
		}
	}
	installed = nil

	var hostLaunches, launches atomic.Int32
	host.checkGame = func(context.Context) (bool, error) { return true, nil }
	guest.checkGame = func(context.Context) (bool, error) { return true, nil }
	host.startLaunch = func(modpackLaunchCommand, func(error)) error {
		hostLaunches.Add(1)
		return errors.New("an invitation must not start the host game")
	}
	guest.startLaunch = func(modpackLaunchCommand, func(error)) error {
		launches.Add(1)
		return errors.New("an already running guest must not launch")
	}
	setProcess := func(a *App, session string, open bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.gameOpen, a.gameState = open, "closed"
		if open {
			a.gameState = "running"
		}
		a.bindings = bindingView{Status: "ready", Session: session, Generated: time.Now().Unix()}
	}
	hf := steamInviteBridgeForm{
		Protocol: steamInviteBridgeProtocol, Session: steamTestID("1"), Self: steamTestHost, Loaded: fixture.loaded,
		Context: &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("a"),
			Target: syncDigest([]byte(steamTestConnect)), Enforce: true},
	}
	gf := steamInviteBridgeForm{
		Protocol: steamInviteBridgeProtocol, Session: steamTestID("2"), Self: steamTestGuest, Loaded: fixture.loaded,
		RestartCapable: true, SettingsSupported: tc.overlay, SettingsCapable: tc.overlay && !tc.coldLoad,
		Context: &steamInviteContext{World: "other", Phase: "menu", Share: true},
		Pending: &steamInviteNative{ID: steamTestID("3"), Peer: steamTestHost, Connect: steamTestConnect},
	}
	if tc.coldLoad {
		gf.Context.Phase = "loading"
	}
	if tc.slowMenu {
		gf.Loaded = nil
	}
	originalGame, invitation := gf.Session, *gf.Pending
	setProcess(host, hf.Session, true)
	observeGuestPlayGame(t, guest)
	if !guest.deferForSteamLaunch() || guest.guestSession != nil {
		t.Fatal("the simulated Play Game must wait for an actual bridge ticket")
	}

	post := func(a *App, stage, endpoint string, form, into any) {
		t.Helper()
		body, err := json.Marshal(form)
		if err != nil {
			t.Fatal("could not encode the fixture poll")
		}
		r := httptest.NewRequest(http.MethodPost, "http://"+a.address+endpoint, bytes.NewReader(body))
		r.Header.Set("Origin", "http://"+a.address)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", a.csrf)
		w := httptest.NewRecorder()
		via := exchange
		if a == host {
			via = hostExchange
		}
		a.handler(via).ServeHTTP(w, r)
		if w.Code != http.StatusOK {
			var failure result
			detail := "No error detail"
			if json.Unmarshal(w.Body.Bytes(), &failure) == nil && failure.Error != "" {
				clean := strings.NewReplacer(host.dir, "<host-state>", guest.dir, "<guest-state>").Replace(failure.Error)
				detail = exactHostLiveError(errors.New(redact(clean)), hostRoot.Name(), guestRoot.Name())
			}
			a.mu.Lock()
			phase := a.guestSessionViewLocked(false).Phase
			a.mu.Unlock()
			t.Fatalf("%s at session phase %s: %s returned %d (%s)", stage, phase, endpoint, w.Code, detail)
		}
		if into != nil && json.Unmarshal(w.Body.Bytes(), into) != nil {
			t.Fatalf("%s: %s returned invalid JSON", stage, endpoint)
		}
	}
	relay := func(out steamInviteBridgeView, from, to *steamInviteBridgeForm) {
		from.Ack, from.RX = nil, nil
		if len(out.TX) == 1 {
			packet := out.TX[0]
			from.Ack = []string{packet.ID}
			packet.ID, packet.Peer = "", from.Self
			to.RX = []friendPacket{packet}
		}
	}
	var gv steamInviteBridgeView
	var resumeDecisions int
	step := func() {
		setProcess(host, hf.Session, true)
		var hv steamInviteBridgeView
		post(host, "Host bridge poll", "/api/invite/bridge", hf, &hv)
		relay(hv, &hf, &gf)
		gv = steamInviteBridgeView{}
		setProcess(guest, gf.Session, true)
		post(guest, "Guest bridge poll", "/api/invite/bridge", gf, &gv)
		relay(gv, &gf, &hf)
		if !useOverlay && gv.Settings != nil {
			t.Fatal("the bridge received temporary settings outside the reviewed configuration-only case")
		}
		if gv.Decision != nil && gv.Decision.Action == "resume" {
			resumeDecisions++
		}
	}
	view := func(a *App) guestSessionView {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.guestSessionViewLocked(false)
	}
	counter := func(name string) uint64 {
		guest.mu.Lock()
		defer guest.mu.Unlock()
		return guest.counters[name]
	}
	if counter("Steam launch requests observed") != 1 || counter("Steam launch log duplicates") == 0 {
		t.Fatal("the repeated Steam URL did not collapse into one Play Game observation")
	}
	assertGuestSettings := func(expected string) {
		t.Helper()
		settings := view(guest).HostSettings
		if settings == nil || settings.Status != expected || settings.Count != exactHandoffConfigCount {
			t.Fatalf("guest did not report %d %s host config projections: %+v", exactHandoffConfigCount, expected, settings)
		}
	}
	wait := func(description string, done func() bool) {
		t.Helper()
		deadline := time.Now().Add(50 * time.Second)
		for time.Now().Before(deadline) {
			step()
			if done() {
				return
			}
			if state := view(guest); state.Phase == "failed" || state.Phase == "ended" {
				t.Fatalf("guest %s waiting for %s: %s", state.Phase, description,
					exactHostLiveError(errors.New(state.Message), hostRoot.Name(), guestRoot.Name()))
			}
			time.Sleep(45 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s (host %s, guest %s)", description, view(host).Phase, view(guest).Phase)
	}
	noLaunchOrJoin := func() {
		t.Helper()
		if launches.Load() != 0 || hostLaunches.Load() != 0 || resumeDecisions != 0 {
			t.Fatalf("launch or native join before readiness (guest launches=%d, host launches=%d, resumes=%d)",
				launches.Load(), hostLaunches.Load(), resumeDecisions)
		}
	}
	var settingsNonce string
	if useOverlay {
		if tc.coldLoad {
			// Hold the original cold-start ticket through the verified file
			// transfer. Only the game's subsequent menu report may start
			// applying the host values.
			var coldGeneration string
			failLoading := func(reason string, state guestSessionView) {
				t.Helper()
				// These diagnostics report only flags, counters, and protocol
				// categories. Invitation data and status message text stay out.
				decision, settings := "", ""
				if gv.Decision != nil {
					decision = exactHandoffLoadingAction(gv.Decision.Action)
				}
				if gv.Settings != nil {
					settings = exactHandoffLoadingAction(gv.Settings.Action)
				}
				hostState := view(host)
				t.Fatalf("%s (guest phase=%q, host phase=%q, guest error=%s, game preserved=%t, ticket present=%t, ticket preserved=%t, generation preserved=%t, bridge armed=%t, loaded hashes=%d, guest ready=%t, host ready=%t, decision=%q, settings=%q, stage writes=%d, restart offers=%d, settings offers=%d, inventory waits started/completed/interrupted/expired=%d/%d/%d/%d, files verified=%d, menu waits=%d, exchange 429s=%d)",
					reason, state.Phase, hostState.Phase, exactHandoffLoadingError(state.Message),
					gf.Session == originalGame, gf.Pending != nil, gf.Pending != nil && *gf.Pending == invitation,
					coldGeneration == "" || state.Generation == coldGeneration, gv.Armed, len(gf.Loaded),
					state.ReadyUntil != 0, hostState.ReadyUntil != 0, decision, settings,
					counter("Temporary session Steam files staged"), counter("Steam guest restart offers issued"),
					counter("Temporary session Steam guest temporary settings offered"),
					counter("Temporary session Steam guest startup inventory wait started"),
					counter("Temporary session Steam guest startup inventory wait completed"),
					counter("Temporary session Steam guest startup inventory wait interrupted"),
					counter("Temporary session Steam guest startup inventory wait expired"),
					counter("Temporary session requested files verified"),
					counter("Temporary session Steam guest temporary settings waiting for menu"), exchangeLimited.Load())
			}
			assertStillLoading := func() {
				t.Helper()
				noLaunchOrJoin()
				state := view(guest)
				switch {
				case exchangeLimited.Load() != 0:
					failLoading("the exchange rate-limited the fixture's signaling", state)
				case gf.Session != originalGame || gf.Pending == nil || *gf.Pending != invitation:
					failLoading("the fixture lost the original game or invitation", state)
				case coldGeneration != "" && state.Generation != coldGeneration:
					failLoading("the desktop replaced the original invitation generation during loading", state)
				case gv.Decision != nil:
					failLoading("the desktop returned a native decision during loading", state)
				case gv.Settings != nil:
					failLoading("the desktop returned a temporary settings command during loading", state)
				case state.ReadyUntil != 0 || view(host).Phase == "running":
					failLoading("the desktop accepted a signed readiness receipt during loading", state)
				case state.Phase == "awaitingExit" || counter("Temporary session Steam files staged") != 0:
					failLoading("the desktop staged or armed a temporary profile during loading", state)
				case counter("Steam guest restart offers issued") != 0:
					failLoading("the desktop issued a restart offer during loading", state)
				case counter("Temporary session Steam guest temporary settings offered") != 0:
					failLoading("the desktop offered host settings during loading", state)
				case state.Phase != "idle" && state.Phase != "waiting" && state.Phase != "preparing" && state.Phase != "syncing":
					failLoading("the desktop left the loading workflow", state)
				}
			}
			holdLoading := func(duration time.Duration, check func()) {
				t.Helper()
				deadline := time.Now().Add(duration)
				poll := time.NewTicker(500 * time.Millisecond)
				defer poll.Stop()
				for {
					step()
					assertStillLoading()
					check()
					if !time.Now().Before(deadline) {
						return
					}
					select {
					case <-ctx.Done():
						t.Fatal("the replay ended before the loading interval completed")
					case <-poll.C:
					}
				}
			}
			if tc.slowMenu {
				// Start the clock after the authenticated host offer has
				// reached the worker's explicit inventory wait.
				wait("verified invite waiting for the loaded mod inventory", func() bool {
					assertStillLoading()
					return counter("Temporary session Steam guest startup inventory wait started") > 0
				})
				coldGeneration = view(guest).Generation
				if coldGeneration == "" || counter("Temporary session offer accepted") != 1 ||
					counter("Temporary session Steam guest startup inventory wait started") != 1 {
					failLoading("the startup inventory wait did not belong to one authenticated host offer", view(guest))
				}
				holdLoading(22*time.Second, func() {
					if counter("Temporary session Steam guest startup inventory wait completed") != 0 ||
						counter("Temporary session requested files verified") != 0 {
						failLoading("the desktop prepared files before the loaded inventory arrived", view(guest))
					}
				})
				gf.Loaded = fixture.loaded
				t.Log("the original invitation stayed live through 22 seconds without loaded mod hashes")
			}
			wait("verified temporary settings waiting for the original game's menu", func() bool {
				assertStillLoading()
				return counter("Temporary session Steam guest temporary settings waiting for menu") > 0
			})
			if counter("Temporary session requested files verified") != 1 ||
				counter("Temporary session Steam guest temporary settings waiting for menu") != 1 {
				failLoading("the loading gate did not follow a single verified host file transfer", view(guest))
			}
			if tc.slowMenu {
				if counter("Temporary session Steam guest startup inventory wait completed") != 1 {
					failLoading("the original invitation did not recover after the loaded mod hashes arrived", view(guest))
				}
				holdLoading(45*time.Second, func() {
					if counter("Temporary session requested files verified") != 1 ||
						counter("Temporary session Steam guest temporary settings waiting for menu") != 1 {
						failLoading("the desktop prepared the host settings again during the menu wait", view(guest))
					}
				})
				t.Log("the verified settings continued waiting for the same menu for another 45 seconds")
			}
			step()
			assertStillLoading()
			gf.Context.Phase = "menu"
			gf.SettingsCapable = true
			t.Log("the verified settings waited through loading without staging or requesting a restart")
		}
		wait("temporary Inventory Stacking settings offer", func() bool { return gv.Settings != nil })
		offer := *gv.Settings
		settingsNonce = offer.Nonce
		before := exactHandoffStackingVector(t, previous[exactHandoffStackingConfig])
		after := exactHandoffStackingVector(t, approved[exactHandoffStackingConfig])
		target := syncDigest([]byte(invitation.Connect))
		if offer.Action != "apply" || !bindingSessionID.MatchString(settingsNonce) ||
			offer.ID != invitation.ID || offer.Peer != invitation.Peer || offer.Session != originalGame ||
			offer.Target != target || offer.Manifest != manifestDigest || offer.Generation != view(guest).Generation ||
			!offer.Share || offer.Expires <= time.Now().Unix() || offer.Before != before || offer.After != after {
			t.Fatal("temporary settings offer diverged from the held invitation or the signed host projection")
		}
		// Poll again without readback. The signed receipt and native join must
		// wait for the game to report these exact effective values.
		step()
		noLaunchOrJoin()
		if view(host).Phase == "running" || view(guest).ReadyUntil != 0 ||
			gv.Settings == nil || *gv.Settings != offer {
			t.Fatal("temporary settings were accepted before effective readback, or the offer was not idempotent")
		}
		effective := syncDigest([]byte(after))
		staleNonce := steamTestID("e")
		if staleNonce == settingsNonce {
			staleNonce = steamTestID("f")
		}
		gf.Settings = &steamInviteSettingsObservation{Nonce: staleNonce, Status: "active", Effective: effective}
		step()
		noLaunchOrJoin()
		if view(host).Phase == "running" || view(guest).ReadyUntil != 0 || gv.Settings == nil || *gv.Settings != offer {
			t.Fatal("temporary settings readback for an earlier offer accepted the current one")
		}
		gf.Settings.Nonce = settingsNonce
	}
	if needsPreparation {
		wait("host profile required before launching", func() bool {
			return view(guest).Phase == "failed" && strings.Contains(view(guest).Message, errSteamGuestNeedsHostProfile.Error())
		})
		step()
		noLaunchOrJoin()
		runs, err := os.ReadDir(filepath.Join(guest.dir, sessionRunsDir))
		if len(runs) != 0 || err != nil && !errors.Is(err, fs.ErrNotExist) ||
			view(guest).DownloadBytes != 0 || gf.Session != originalGame ||
			gv.Decision == nil || gv.Decision.Action != "cancel" {
			t.Fatal("a mismatched game staged files, downloaded bytes, or failed to cancel its invitation")
		}
		verifyExactHandoffOriginal(t, guestRoot, localSettings)
		return
	}
	wait("one proof-gated resume", func() bool {
		return view(host).Phase == "running" && gv.Decision != nil && gv.Decision.Action == "resume"
	})
	if resumeDecisions != 1 || !gv.Decision.RequireShare || gv.Decision.ProofExpires <= time.Now().Unix() ||
		gv.Decision.ID != invitation.ID || gv.Decision.SettingsNonce != settingsNonce {
		t.Fatal("the native resume lost its proof, invitation identity or sharing requirement")
	}
	ticket := gv.Decision.ID
	settingsStatus := "matched"
	if useOverlay {
		settingsStatus = "temporary"
	}
	assertGuestSettings(settingsStatus)
	gf.Applied, gf.Pending = []string{ticket}, nil
	gf.Context.Phase = "joining"
	wait("consumed native resume", func() bool { return view(guest).Phase == "running" && gv.Decision == nil })
	gf.Applied = nil
	gf.Context = &steamInviteContext{World: "other", Phase: "connected", Epoch: steamTestID("8"),
		Admitted: steamTestID("9"), Share: true}
	step()
	if view(guest).Admission == "connected" {
		t.Fatal("an unrelated simulated connection counted as invited-world entry")
	}
	gf.Context.Admitted = ticket
	wait("invited-world admission", func() bool { return view(guest).Admission == "connected" })
	assertGuestSettings(settingsStatus)
	if limited := exchangeLimited.Load(); limited != 0 {
		t.Fatalf("the exchange rate-limited %d fixture signaling requests", limited)
	}
	if hint := guest.snapshot().SteamLaunchHint; hint == nil || hint.Phase != "connected" || hint.PendingLaunch ||
		resumeDecisions != 1 || launches.Load() != 0 || hostLaunches.Load() != 0 ||
		counter("Temporary session guest admitted") != 1 {
		t.Fatal("the open game did not resume and join its invitation")
	}
	guest.mu.Lock()
	staged := guest.guestSession.stage.Root != "" || guest.guestSession.retainedStage.Root != "" || guest.runtimeRoot != ""
	game := guest.bindings.Session
	guest.mu.Unlock()
	expectedBytes := int64(0)
	if useOverlay {
		expectedBytes = int64(len(approved[exactHandoffStackingConfig]))
		if counter("Temporary session Steam guest temporary settings offered") != 1 ||
			counter("Temporary session Steam guest temporary settings verified") != 1 ||
			counter("Temporary session Steam guest temporary settings unavailable") != 0 {
			t.Fatal("the temporary settings ledger did not record exactly one verified offer")
		}
	}
	runs, err := os.ReadDir(filepath.Join(guest.dir, sessionRunsDir))
	if staged || len(runs) != 0 || err != nil && !errors.Is(err, fs.ErrNotExist) ||
		game != originalGame || gf.Session != originalGame || view(guest).DownloadBytes != expectedBytes ||
		counter("Temporary session Steam running guest reused") != 1 {
		t.Fatal("the running game was not reused, or the transfer exceeded the necessary config bytes")
	}
	verifyExactHandoffOriginal(t, guestRoot, localSettings)
	hostListener := view(host).ParentGeneration
	if hostListener == "" {
		t.Fatal("the host did not retain its independent invitation listener after admission")
	}
	post(guest, "End admitted guest session", "/api/guest-session",
		guestSessionForm{Action: "end", Generation: view(guest).Generation}, nil)
	if useOverlay {
		// Ending the desktop session while connected cannot restore values in
		// the active world. The native bridge reports restoration at the menu.
		step()
		if gv.Settings != nil || counter("Temporary session Steam guest temporary settings restored") != 0 {
			t.Fatal("the desktop tried to undo verified settings inside the admitted world")
		}
		gf.Context = &steamInviteContext{World: "other", Phase: "menu", Share: true}
		gf.Settings = &steamInviteSettingsObservation{Nonce: settingsNonce, Status: "released"}
		step()
		if gv.Settings != nil || gv.Decision != nil || launches.Load() != 0 ||
			counter("Temporary session Steam guest temporary settings restored") != 1 {
			t.Fatal("the menu's restoration report did not close the settings lease without another launch")
		}
		verifyExactHandoffOriginal(t, guestRoot, localSettings)
	}
	// Closing the guest can terminate the host's per-guest offer worker.
	// Pause the independent listener, which remains available after that.
	post(host, "Pause host invitation listener", "/api/guest-session",
		guestSessionForm{Action: "end", Generation: hostListener}, nil)
	t.Logf("%d offered files, 36 required DLLs, 34 runtime hashes, 2 companions, one resume and confirmed simulated admission", exactHandoffFileCount)
}

func exactHandoffLoadingAction(action string) string {
	switch action {
	case "cancel", "resume", "apply", "release":
		return action
	default:
		return "other"
	}
}

func exactHandoffLoadingError(message string) string {
	switch message {
	case "":
		return "none"
	case errSessionLink.Error():
		return "session-transport"
	case errPackExchangeGone.Error():
		return "exchange-closed"
	case errPackExchangeBusy.Error():
		return "exchange-busy"
	case errSessionData.Error():
		return "session-data"
	case errGuestSessionChanged.Error():
		return "session-scope"
	case errSteamInventory.Error():
		return "loaded-inventory"
	case errSteamGuestSharing.Error(), errSteamGuestSharingDisabled.Error():
		return "inventory-sharing"
	case errSteamSettingsMenuTimeout.Error():
		return "settings-menu-timeout"
	case errSteamSettingsUnavailable.Error():
		return "settings-unavailable"
	default:
		return "unclassified"
	}
}

// The fixture uses known integer settings and the same two booleans on
// both profiles. Derive the simulated bridge readback independently of
// the desktop's offer so a changed vector or incorrect digest fails.
func exactHandoffStackingVector(t *testing.T, config []byte) string {
	t.Helper()
	entries := make(map[string]string)
	for _, line := range strings.Split(string(config), "\n") {
		if key, value, ok := strings.Cut(line, " = "); ok {
			entries[key] = value
		}
	}
	flag := func(key string) string {
		switch entries[key] {
		case "false":
			return "0"
		case "true":
			return "1"
		default:
			t.Fatalf("the Inventory Stacking fixture needs a boolean %s", key)
			return ""
		}
	}
	return fmt.Sprintf("I1:%s,%s,%s,%s,%s", entries["MaxStackSize"], entries["DroneItemsPerTrip"],
		flag("LaunchPlatformMultiRocket"), flag("RemoteCraftEnabled"), entries["RemoteCraftRadius"])
}

func exactHandoffLocalSettings(t *testing.T, root *os.Root) map[string]string {
	t.Helper()
	digests := make(map[string]string)
	err := fs.WalkDir(root.FS(), "config", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := sessionSourceFile(t.Context(), root, nil, name, sessionConfigLimit)
		if err != nil {
			return err
		}
		digests[name] = syncDigest(data)
		return nil
	})
	if err != nil || len(digests) == 0 {
		t.Fatal("could not snapshot the guest's saved settings")
	}
	return digests
}

func verifyExactHandoffOriginal(t *testing.T, root *os.Root, original map[string]string) {
	t.Helper()
	if !maps.Equal(exactHandoffLocalSettings(t, root), original) {
		t.Fatal("joining changed the guest's saved config files")
	}
}

func seedExactHandoffDiagnostics(t *testing.T, guestRoot *os.Root, items []packItem, guestInitial map[string][]byte) []localModDiagnostic {
	t.Helper()
	fileInF7Fixture(t, guestRoot, localReportingConfig, sessionDiagnosticsOptInFixture)
	fileInF7Fixture(t, guestRoot, localBepInExConfig, "[Logging]\nUnityLogListening = true\n[Logging.Disk]\nEnabled = true\nWriteUnityLog = true\nLogLevels = All\n")
	pins := packItemsByID(items)
	applicable := make([]localModDiagnostic, 0, len(reviewedModDiagnostics))
	for _, entry := range reviewedModDiagnostics {
		pin := pins[entry.plugin]
		if pin.SHA256 == "" {
			continue
		}
		if !entry.acceptsBuild(pin.SHA256) {
			t.Fatalf("fixture debug config does not match the reviewed %s build", entry.plugin)
		}
		prior, err := guestRoot.ReadFile(entry.config)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("fixture config could not be read for %s", entry.plugin)
		}
		updated := fmt.Sprintf("%s\n[%s]\n%s = true\n[Unreviewed]\nDoNotCopy = true\n", prior, entry.field.section, entry.field.key)
		if guestInitial[entry.config] != nil {
			guestInitial[entry.config] = []byte(updated)
		}
		fileInF7Fixture(t, guestRoot, entry.config, updated)
		applicable = append(applicable, entry)
	}
	if len(applicable) != 11 {
		t.Fatalf("expected 11 reviewed diagnostic settings owners in the fixture, got %d", len(applicable))
	}
	return applicable
}
