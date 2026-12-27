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
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

// The paired desktop, loopback exchange, launcher review, staged files and
// cache are real. Only Steam's OS dispatch, bridge polls and in-game signals
// are simulated.
func TestSteamInviteReturningGuestReusesOnlyTrustedFiles(t *testing.T) {
	t.Run("reviewed-saved-hashes", func(t *testing.T) {
		beta := managerPluginFixture("fixtures.returns.beta", "Return Beta", "1.0.0")
		archive := makeLocalArchiveTestZIP(t,
			localArchiveTestMember{"BepInEx/plugins/ReturnBeta.dll", beta, 0600},
			localArchiveTestMember{"manifest.json", []byte(`{"version_number":"1.0.0","dependencies":[]}`), 0600},
		)
		steamReturnTwoVisits(t, steamReturnMod{
			name: "ReturnBeta", version: "1.0.0", data: beta, archive: archive,
		}, true, false)
	})
	t.Run("reviewed-publisher-release", func(t *testing.T) {
		release := os.Getenv("PLAYER_SYNC_RETURN_MOD_ZIP")
		if release == "" {
			t.Skip("set PLAYER_SYNC_RETURN_MOD_ZIP to the reviewed Rover Gears 1.2.0 release archive")
		}
		steamReturnTwoVisits(t, steamReturnRoverRelease(t, release), false, false)
	})
	t.Run("fresh-vortex-release", func(t *testing.T) {
		release := os.Getenv("PLAYER_SYNC_RETURN_MOD_ZIP")
		if release == "" {
			t.Skip("set PLAYER_SYNC_RETURN_MOD_ZIP to the reviewed Rover Gears 1.2.0 release archive")
		}
		mod := steamReturnRoverRelease(t, release)
		mod.freshVortex = true
		steamReturnTwoVisits(t, mod, false, false)
	})
	t.Run("fresh-vortex-holds-settings", func(t *testing.T) {
		release := os.Getenv("PLAYER_SYNC_RETURN_MOD_ZIP")
		if release == "" {
			t.Skip("set PLAYER_SYNC_RETURN_MOD_ZIP to the reviewed Rover Gears 1.2.0 release archive")
		}
		mod := steamReturnRoverRelease(t, release)
		mod.freshVortex = true
		t.Run("missing", func(t *testing.T) {
			steamReturnFreshSettingsHeld(t, mod, "", "Temporary session host gameplay settings missing")
		})
		t.Run("different", func(t *testing.T) {
			settings := strings.Replace(steamReturnRoverAwakeConfig, "TrailPercent = 50", "TrailPercent = 49", 1)
			steamReturnFreshSettingsHeld(t, mod, settings, "Temporary session Steam manager offer held")
		})
	})
	t.Run("externally-reopened-host", func(t *testing.T) {
		beta := append(managerPluginFixture("fixtures.returns.beta", "Return Beta", "1.0.0"), byte(1))
		archive := makeLocalArchiveTestZIP(t, localArchiveTestMember{"plugins/ReturnBeta.dll", beta, 0600})
		steamReturnTwoVisits(t, steamReturnMod{
			name: "ReturnBeta", version: "1.0.0", data: beta, archive: archive,
		}, true, true)
	})
}

type steamReturnMod struct {
	name, version string
	data, archive []byte
	assets        []localArchiveTestMember
	config        sessionFile
	configData    []byte
	freshVortex   bool
}

// Defaults registered by Rover Gears 1.2.0 Awake. The gameplay snapshot
// includes the General flags and the Speed values. Personal controls and
// HUD preferences remain outside that snapshot.
const steamReturnRoverAwakeConfig = "[Controls]\nDownshift = LeftBracket\nUpshift = RightBracket\nMouseWheel = Normal\n" +
	"[General]\nEnabled = true\nRequireTransmissionChip = true\nStartingGear = Full\nRememberLastGear = false\n" +
	"[HUD]\nShowGearIndicator = true\nNotificationSeconds = 1.6\n" +
	"[Speed]\nLowPercent = 25\nTrailPercent = 50\nFullPercent = 100\nOverdrivePercent = 125\n"

func steamReturnRoverRelease(t *testing.T, source string) steamReturnMod {
	t.Helper()
	raw, err := os.ReadFile(source)
	if err != nil {
		t.Fatal("could not open the Rover Gears test archive")
	}
	const archiveSHA = "9fa1ec3bcb37ef072fb80e199742b73807e7e1da982ac43f5dd7408bedc72c0e"
	if syncDigest(raw) != archiveSHA {
		t.Fatal("test archive is not the reviewed Rover Gears 1.2.0 package")
	}
	files := []sessionFile{
		{Path: sessionHostDir + "RoverGears.dll", SHA256: sessionRoverGearsSHA, Size: 5459968},
		{Path: sessionHostDir + "icon.png", SHA256: "fe191dd69396be9e8ed7b51b09d6a22985fe926986397e03dd30b65aebb38837", Size: 96193},
	}
	verified, err := approvedPreparationArchiveFiles(t.Context(), raw, files)
	if err != nil || len(verified) != len(files) {
		t.Fatalf("reviewed Rover Gears package lost a required member: %v", err)
	}
	const configPath = "config/local.planetcrafter.rovergears.cfg"
	config, err := canonicalSessionConfig(sessionConfigForPath(configPath), []byte(steamReturnRoverAwakeConfig))
	if err != nil {
		t.Fatal(err)
	}
	return steamReturnMod{
		name: "RoverGears", version: "1.2.0", data: verified[sessionRoverGearsSHA], archive: raw,
		assets: []localArchiveTestMember{{"icon.png", verified[files[1].SHA256], 0600}},
		config: sessionFileRecord(configPath, config), configData: config,
	}
}

func steamReturnTwoVisits(t *testing.T, second steamReturnMod, needsGuestPin, externalSecond bool) {
	t.Helper()
	host := prepareReturnManagerFixture(t)
	alpha := managerPluginFixture("fixtures.returns.alpha", "Return Alpha", "1.0.0")
	beta := second.data
	alphaSHA, betaSHA := syncDigest(alpha), syncDigest(beta)
	host.addMod(t, "ReturnAlpha", "1.0.0", alpha)
	pins := []packItem{{ID: "returnalpha", Role: "required", SHA256: alphaSHA, Version: "1.0.0"}}
	if needsGuestPin {
		pins = append(pins, packItem{
			ID: strings.ToLower(second.name), Role: "required", SHA256: betaSHA, Version: second.version,
		})
	}
	guest, guestRoot := steamReturnGuest(t, host.root, pins)
	originDeployment := steamReturnDeployment(t, guestRoot)
	guestLibrary, originLibrary, err := loadPackLibrary(guest.dir)
	if err != nil {
		t.Fatal(err)
	}
	if !needsGuestPin {
		dll := sessionFileRecord(sessionHostDir+second.name+".dll", beta)
		if _, pinned := steamGuestSavedPin(guestLibrary, guestRoot, strings.ToLower(second.name), betaSHA); pinned ||
			!steamGuestReviewedFile(dll, strings.ToLower(second.name)) {
			t.Fatal("publisher run needs the compiled release approval and no guest pin for the new mod")
		}
	}
	pair := newSteamReturnPair(host.app, guest, steamReturnExchange(t))
	alphaRef := guestCacheRef{Digest: alphaSHA, Size: int64(len(alpha))}
	betaRef := guestCacheRef{Digest: betaSHA, Size: int64(len(beta))}

	host.launch(t)
	firstRoot := pair.prepareVisit(t, host, guestRoot, 1, map[string]string{"ReturnAlpha": alphaSHA})
	pair.beginVisit(t, host.root, firstRoot, 1, true)
	pair.joinVisit(t, 1, "")
	pair.endVisit(t, firstRoot)
	host.closeGame(t)
	waitGuestCacheWorker(t, guest)
	retained, err := guest.guestCacheVerify(t.Context(), []guestCacheRef{alphaRef, betaRef})
	if err != nil || !retained[alphaRef] || retained[betaRef] {
		t.Fatalf("first departure did not retain exactly the first mod: %v", err)
	}

	_, assets := steamReturnDeployMod(t, host, second)
	if externalSecond {
		host.processOpen.Store(true)
	} else {
		host.launch(t)
	}
	if second.freshVortex {
		steamReturnSimulateAwake(t, host, second, steamReturnRoverAwakeConfig)
	}
	secondRoot := pair.prepareVisit(t, host, guestRoot, 2, map[string]string{"ReturnAlpha": alphaSHA, second.name: betaSHA})
	pair.beginVisit(t, host.root, secondRoot, 2, !externalSecond)
	pair.joinVisit(t, 2, steamReturnID(13))
	if secondRoot == firstRoot {
		t.Fatal("returning guest reused the previous temporary deployment")
	}
	if second.freshVortex {
		steamReturnExpectAbsent(t, secondRoot, sessionHostDir+"icon.png")
		host.app.mu.Lock()
		verified := host.app.counters["Temporary session Steam manager startup defaults verified"]
		host.app.mu.Unlock()
		if verified < 1 {
			t.Fatal("the first-launch settings were not verified before transferring the offer")
		}
	}
	for _, asset := range assets {
		data, err := os.ReadFile(filepath.Join(secondRoot, filepath.FromSlash(sessionHostDir+asset.name)))
		if err != nil || len(data) != len(asset.data) || syncDigest(data) != syncDigest(asset.data) {
			t.Fatalf("the returning guest did not stage the reviewed %s asset", asset.name)
		}
		t.Logf("visit 2 verified staged %s, %d bytes, SHA-256 %s", asset.name, len(data), syncDigest(data))
	}
	if second.config.Path != "" {
		data, err := os.ReadFile(filepath.Join(secondRoot, filepath.FromSlash(second.config.Path)))
		if err != nil {
			t.Fatal("the returning guest is missing the reviewed settings")
		}
		projected, err := canonicalSessionConfig(sessionConfigForPath(second.config.Path), data)
		if err != nil || !second.config.matches(projected) {
			t.Fatal("the returning guest did not stage the reviewed gameplay settings")
		}
		t.Logf("visit 2 verified staged gameplay settings, %d bytes, SHA-256 %s", len(projected), syncDigest(projected))
	}
	pair.endVisit(t, secondRoot)
	host.closeGame(t)
	waitGuestCacheWorker(t, guest)
	guest.flushGuestHistory(true)
	history, err := guest.readGuestHistory(t.Context())
	if err != nil || len(history) != 2 || history[0].Result != guestHistoryJoined || history[1].Result != guestHistoryJoined ||
		len(history[0].Files) != 2 || !slices.Equal(history[1].Files, []guestCacheRef{alphaRef}) {
		t.Fatalf("expected two independent joined history entries: %v", err)
	}
	var historyView guestHistoryResponse
	pair.get(t, guest, "/api/guest-session/history", &historyView)
	if len(historyView.Sessions) != 2 || historyView.Sessions[0].CachedFiles != 2 || historyView.Sessions[1].CachedFiles != 1 {
		t.Fatal("guest history did not verify the retained files for both visits")
	}
	_, endLibrary, err := loadPackLibrary(guest.dir)
	if err != nil || originLibrary != endLibrary || !maps.Equal(originDeployment, steamReturnDeployment(t, guestRoot)) {
		t.Fatal("guest sessions changed the persistent mod list or deployed files")
	}
	if second.config.Path != "" {
		steamReturnExpectAbsent(t, guestRoot, second.config.Path)
	}
	if externalSecond {
		if host.launches.Load() != 1 {
			t.Fatal("an externally launched host triggered a second Player Sync launch")
		}
		return
	}
	if !needsGuestPin {
		return
	}

	// An unprepared game cannot join just because it has cached bytes.
	untrusted, untrustedRoot := steamReturnGuest(t, host.root, pins[:1])
	if err := untrusted.saveSessionCache(t.Context(), map[string][]byte{alphaSHA: alpha, betaSHA: beta}); err != nil {
		t.Fatal(err)
	}
	host.launch(t)
	rejection := newSteamReturnPair(host.app, untrusted, steamReturnExchange(t))
	rejection.beginVisit(t, host.root, untrustedRoot, 3, true)
	rejection.wait(t, "host profile required", true, func() bool {
		return rejection.view(untrusted).Phase == "failed"
	})
	refusal := rejection.view(untrusted)
	if refusal.DownloadBytes != 0 || rejection.launches.Load() != 0 ||
		(rejection.guestReply.Decision != nil && rejection.guestReply.Decision.Action != "cancel") ||
		!strings.Contains(refusal.Message, errSteamGuestNeedsHostProfile.Error()) {
		t.Fatalf("cached bytes bypassed the need for a preloaded host profile: %s", refusal.Message)
	}
	untrusted.mu.Lock()
	runtimeRoot := untrusted.runtimeRoot
	stageRoot := untrusted.guestSession.stage.Root
	untrusted.mu.Unlock()
	if runtimeRoot != "" || stageRoot != "" {
		t.Fatal("unverified mod received a temporary deployment")
	}
	rejection.endVisit(t, "")
	host.closeGame(t)
	t.Logf("cached ReturnBeta.dll SHA-256 %s did not authorize download, staging or launch", betaSHA)
}

func steamReturnDeployMod(t *testing.T, host *returnManagerFixture, mod steamReturnMod) (int64, []localArchiveTestMember) {
	t.Helper()
	dll, assets := steamReturnFetchModZIP(t, mod)
	if mod.freshVortex {
		// Vortex has a verified DLL but omitted the archive's root icon.
		// The engine has never launched this profile and has not written a cfg.
		assets = nil
	}
	host.addMod(t, mod.name, mod.version, dll, assets...)
	download := int64(len(dll)) + mod.config.Size
	for _, asset := range assets {
		download += int64(len(asset.data))
	}
	if mod.freshVortex {
		steamReturnExpectAbsent(t, host.root, mod.config.Path)
		steamReturnExpectAbsent(t, host.root, "plugins/"+mod.name+"/icon.png")
		steamReturnExpectAbsent(t, host.root, "icon.png")
	} else if mod.config.Path != "" {
		host.addModConfig(t, mod.config.Path, mod.configData)
	}
	return download, assets
}

func steamReturnExpectAbsent(t *testing.T, root, relative string) {
	t.Helper()
	if _, err := os.Lstat(filepath.Join(root, filepath.FromSlash(relative))); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s should be absent from the test deployment", relative)
	}
}

func steamReturnSimulateAwake(t *testing.T, host *returnManagerFixture, mod steamReturnMod, settings string) {
	t.Helper()
	if !host.processOpen.Load() || host.launches.Load() == 0 {
		t.Fatal("cannot model Awake before manager Host has dispatched Steam")
	}
	steamReturnExpectAbsent(t, host.root, mod.config.Path)
	if settings != "" {
		writeVortexInventoryFixtureFile(t, host.root, mod.config.Path, []byte(settings))
	}
}

func steamReturnFreshSettingsHeld(t *testing.T, mod steamReturnMod, settings, expectedAudit string) {
	t.Helper()
	host := prepareReturnManagerFixture(t)
	guest, guestRoot := steamReturnGuest(t, host.root, nil)
	steamReturnDeployMod(t, host, mod)
	host.launch(t)
	steamReturnSimulateAwake(t, host, mod, settings)
	pair := newSteamReturnPair(host.app, guest, steamReturnExchange(t))
	pair.beginVisit(t, host.root, guestRoot, 1, true)
	counter := func(name string) uint64 {
		host.app.mu.Lock()
		defer host.app.mu.Unlock()
		return host.app.counters[name]
	}
	pair.wait(t, "fresh Rover Gears offer held before transfer", true, func() bool {
		return counter(expectedAudit) != 0
	})
	for range 4 {
		pair.step(t)
		view := pair.view(guest)
		if len(view.Required) != 0 || view.DownloadBytes != 0 || pair.launches.Load() != 0 {
			t.Fatal("unverified first-launch settings reached the guest")
		}
	}
	if counter("Temporary session Steam offer queued") != 0 {
		t.Fatal("host published an offer before the first-launch settings were verified")
	}
	pair.endVisit(t, "")
	host.closeGame(t)
}

func steamReturnExchange(t *testing.T) packExchangeHTTP {
	t.Helper()
	hub, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(hub.PublicHandler())
	t.Cleanup(server.Close)
	return packExchangeHTTP{base: server.URL, client: server.Client()}
}

func steamReturnFetchModZIP(t *testing.T, mod steamReturnMod) ([]byte, []localArchiveTestMember) {
	t.Helper()
	archive := mod.archive
	publisher := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/ReturnBeta.zip" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(archive)
	}))
	defer publisher.Close()
	digest := syncDigest(archive)
	raw, err := downloadPreparationArchive(t.Context(), dependencySources{transport: publisher.Client().Transport},
		"@github", preparationArchive{url: publisher.URL + "/ReturnBeta.zip", sha256: digest, size: int64(len(archive))})
	if err != nil {
		t.Fatal(err)
	}
	dll := sessionFileRecord(sessionHostDir+mod.name+".dll", mod.data)
	want := []sessionFile{dll}
	for _, asset := range mod.assets {
		want = append(want, sessionFileRecord(sessionHostDir+asset.name, asset.data))
	}
	files, err := approvedPreparationArchiveFiles(t.Context(), raw, want)
	if err != nil || len(files) != len(want) || !bytes.Equal(files[dll.SHA256], mod.data) {
		t.Fatalf("reviewed ZIP did not contain the expected mod: %v", err)
	}
	assets := make([]localArchiveTestMember, 0, len(mod.assets))
	for i, asset := range mod.assets {
		assets = append(assets, localArchiveTestMember{asset.name, files[want[i+1].SHA256], 0600})
	}
	t.Logf("downloaded %s ZIP, %d bytes, SHA-256 %s; verified DLL SHA-256 %s", mod.name, len(raw), digest, dll.SHA256)
	return files[dll.SHA256], assets
}

func steamReturnGuest(t *testing.T, hostRoot string, pins []packItem) (*App, string) {
	t.Helper()
	guest, root := newGuestSessionFixture(t, "guest")
	for _, name := range []string{"plugins/Example.dll", "plugins/Extra.dll"} {
		if err := root.Remove(name); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"plugins/" + bridgeDLL, "plugins/ModConfMenu/ModConfMenu.dll"} {
		content, err := os.ReadFile(filepath.Join(hostRoot, filepath.FromSlash(name)))
		if err != nil {
			t.Fatal(err)
		}
		fileInF7Fixture(t, root, name, string(content))
	}
	library := emptyPackLibrary()
	if len(pins) != 0 {
		library.Profiles = []packProfile{{ID: "known-return-mods", Name: "Reviewed builds", Items: slices.Clone(pins)}}
	}
	if _, err := savePackLibrary(guest.dir, missingPackRevision, library); err != nil {
		t.Fatal(err)
	}
	return guest, root.Name()
}

// Read plugin bytes independently of the manifest, receipt or expected
// inventory so a mismatched staged file would produce a real mismatch.
func steamReturnDeployment(t *testing.T, root string) map[string]string {
	t.Helper()
	files := make(map[string]string)
	err := filepath.WalkDir(filepath.Join(root, "plugins"), func(name string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		if !strings.EqualFold(filepath.Ext(name), ".dll") {
			return nil
		}
		leaf := strings.TrimSuffix(filepath.Base(name), filepath.Ext(name))
		if files[leaf] != "" {
			return errors.New("plugin occurred twice in the test deployment")
		}
		content, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		files[leaf] = syncDigest(content)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

type steamReturnPair struct {
	host, guest               *App
	hostHandler, guestHandler http.Handler
	hostForm, guestForm       steamInviteBridgeForm
	hostReply, guestReply     steamInviteBridgeView
	guestOpen                 atomic.Bool
	launches                  atomic.Int32
}

func newSteamReturnPair(host, guest *App, exchange packExchangeHTTP) *steamReturnPair {
	p := &steamReturnPair{host: host, guest: guest, hostHandler: host.handler(exchange), guestHandler: guest.handler(exchange)}
	guest.checkGame = func(context.Context) (bool, error) { return p.guestOpen.Load(), nil }
	guest.startLaunch = func(modpackLaunchCommand, func(error)) error {
		p.guestOpen.Store(true)
		p.launches.Add(1)
		return nil
	}
	return p
}

func steamReturnID(n int) string { return fmt.Sprintf("%032x", n) }

func (p *steamReturnPair) beginVisit(t *testing.T, hostRoot, guestRoot string, visit int, playerSyncLaunch bool) {
	t.Helper()
	base := 10 * visit
	connect := fmt.Sprintf("APtStY4azry%04d", 1200+visit)
	p.hostForm = steamInviteBridgeForm{
		Protocol: steamInviteBridgeProtocol, Session: steamReturnID(base + 1),
		Self: steamTestHost, Loaded: slices.Sorted(maps.Values(steamReturnDeployment(t, hostRoot))),
		Context: &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamReturnID(base + 5), Target: syncDigest([]byte(connect))},
	}
	p.guestForm = steamInviteBridgeForm{
		Protocol: steamInviteBridgeProtocol, Session: steamReturnID(base + 2),
		Self: steamTestGuest, Loaded: slices.Sorted(maps.Values(steamReturnDeployment(t, guestRoot))),
		Context: &steamInviteContext{World: "other", Phase: "menu"},
		Pending: &steamInviteNative{ID: steamReturnID(base + 3), Peer: steamTestHost, Connect: connect},
	}
	if !p.guestOpen.Load() {
		// Simulate an external Steam launch against the personal profile.
		steamReturnPlayGame(t, p.guest, visit, connect)
		if !p.guest.deferForSteamLaunch() || steamInviteCurrentPhase(p.view(p.guest).Phase) {
			t.Fatal("Steam Play Game granted a session before an authenticated game ticket")
		}
		p.guestOpen.Store(true)
	}
	p.step(t)
	p.host.mu.Lock()
	launch := p.host.hostLaunchSnapshotLocked(time.Now())
	p.host.mu.Unlock()
	if playerSyncLaunch && launch.Phase != "hosting" {
		t.Fatalf("manager launch did not verify the actual host inventory: %s %s", launch.Phase, launch.Message)
	}
	if !playerSyncLaunch && (launch.Phase != "idle" || !p.hostReply.Armed || !p.hostReply.HostActive) {
		t.Fatalf("the externally reopened game did not establish its own host listener: %s %s", launch.Phase, launch.Message)
	}
}

func steamReturnPlayGame(t *testing.T, a *App, visit int, connect string) {
	t.Helper()
	now := time.Now().Truncate(time.Second)
	uri := "steam://rungame/1284190/" + steamTestHost + "/" + connect
	prefix := fmt.Sprintf("GameAction [AppID 1284190, ActionID %d] : LaunchApp ", 40+visit)
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, line := range []string{
		"ExecuteSteamURL: steam://open/" + uri, "ExecuteSteamURL: " + uri,
		prefix + "waiting for user response to ShowGameArgs \"" + connect + "\"",
		prefix + "continues with user response \"accepted\"",
	} {
		observation, rejected := parseSteamLaunchLogLine(steamTestLaunchLine(now, line), now)
		if rejected {
			t.Fatal("Steam Play Game fixture rejected")
		}
		a.announceSteamLaunchLocked(observation, now)
	}
}

// Exercise the real isolated staging and dispatch with bytes provided by the
// host snapshot. The paired preparation test covers the HTTP transfer.
func (p *steamReturnPair) prepareVisit(t *testing.T, host *returnManagerFixture, guestRoot string, visit int, wanted map[string]string) string {
	t.Helper()
	target, err := host.app.reviewManagerTarget(t.Context(), host.root, host.manager, "", true)
	if err != nil {
		t.Fatal(err)
	}
	manifest, files, err := host.app.snapshotHostSession(t.Context(), host.root, host.manager, target.profile.Items)
	if err != nil {
		t.Fatal(err)
	}

	p.guest.launchMu.Lock()
	p.guest.lastLaunch = time.Now().Add(-2 * modpackLaunchCooldown)
	p.guest.launchMu.Unlock()
	baseline := p.launches.Load()
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- p.guest.launchPreparationGuest(ctx, guestRoot, "manual", manifest, files, false)
	}()
	tick := time.NewTicker(25 * time.Millisecond)
	defer tick.Stop()
	menu := steamInviteBridgeForm{
		Protocol: steamInviteBridgeProtocol, Session: steamReturnID(visit*10 + 2),
		Self: steamTestGuest, Context: &steamInviteContext{World: "other", Phase: "menu"},
	}
	var stage string
	for {
		select {
		case err := <-done:
			if err != nil || stage == "" || p.launches.Load() != baseline+1 {
				t.Fatalf("visit %d failed to launch the prepared host profile: %v", visit, err)
			}
			return stage
		case <-ctx.Done():
			t.Fatal("the guest did not dispatch its prepared profile and reach the menu")
		case <-tick.C:
			if p.launches.Load() == baseline {
				continue
			}
			if stage == "" {
				p.guest.mu.Lock()
				stage = p.guest.runtimeRoot
				p.guest.mu.Unlock()
				if stage == "" || stage == guestRoot {
					t.Fatal("launch used the guest’s personal profile")
				}
				loaded := steamReturnDeployment(t, stage)
				if len(loaded) != len(wanted)+2 {
					t.Fatalf("visit %d staged plugin count %d, want %d", visit, len(loaded), len(wanted)+2)
				}
				for name, digest := range wanted {
					if loaded[name] != digest {
						t.Fatalf("visit %d staged an unexpected %s build", visit, name)
					}
				}
				menu.Loaded = slices.Sorted(maps.Values(loaded))
			}
			steamReturnProcess(p.guest, menu.Session, true)
			p.post(t, p.guest, "/api/invite/bridge", menu, nil)
		}
	}
}

func (p *steamReturnPair) joinVisit(t *testing.T, visit int, priorTicket string) {
	t.Helper()
	baseline := p.launches.Load()
	p.wait(t, "resume on the already prepared game", false, func() bool {
		return p.view(p.host).Phase == "running" && p.guestReply.Decision != nil && p.guestReply.Decision.Action == "resume"
	})
	if p.view(p.guest).DownloadBytes != 0 || p.launches.Load() != baseline {
		t.Fatal("joining downloaded a second payload or launched another game")
	}
	ticket := p.guestReply.Decision.ID
	if ticket != steamReturnID(visit*10+3) || ticket == priorTicket {
		t.Fatal("resume grant was issued for an earlier invitation")
	}
	p.guestForm.Applied, p.guestForm.Pending = []string{ticket}, nil
	p.wait(t, "consume native resume grant", false, func() bool {
		return p.view(p.guest).Phase == "running" && p.guestReply.Decision == nil
	})
	p.guestForm.Applied = nil
	unrelated := priorTicket
	if unrelated == "" {
		unrelated = steamReturnID(99)
	}
	p.guestForm.Context = &steamInviteContext{
		World: "other", Phase: "connected", Epoch: steamReturnID(visit*10 + 6), Admitted: unrelated,
	}
	p.step(t)
	if p.view(p.guest).Admission == "connected" {
		t.Fatal("another invitation's world report was admitted")
	}
	p.guestForm.Context.Admitted = ticket
	p.wait(t, "verified guest world entry", false, func() bool { return p.view(p.guest).Admission == "connected" })
	for range 4 {
		p.step(t)
		if p.view(p.guest).Admission != "connected" || p.guestReply.Decision != nil || p.launches.Load() != baseline {
			t.Fatal("verified admission disappeared or received another launch or grant")
		}
	}
}

func (p *steamReturnPair) endVisit(t *testing.T, stage string) {
	t.Helper()
	// Read the stable listener generation before disconnecting the guest.
	listener := p.view(p.host).ParentGeneration
	if listener == "" {
		t.Fatal("no host invitation listener to retire")
	}
	if current := p.view(p.guest); steamInviteCurrentPhase(current.Phase) {
		p.post(t, p.guest, "/api/guest-session", guestSessionForm{Action: "end", Generation: current.Generation}, nil)
	}
	p.post(t, p.host, "/api/guest-session", guestSessionForm{Action: "end", Generation: listener}, nil)
	p.guestOpen.Store(false)
	steamReturnProcess(p.guest, p.guestForm.Session, false)
	p.guest.mu.Lock()
	p.guest.observeConfirmedGameExitLocked(time.Now())
	p.guest.mu.Unlock()
	if stage == "" {
		return
	}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		p.guest.reconcileGuestSession(t.Context())
		if _, err := os.Stat(stage); errors.Is(err, fs.ErrNotExist) {
			p.guest.mu.Lock()
			clean := p.guest.runtimeRoot == "" && p.guest.guestSession.stage.Root == ""
			p.guest.mu.Unlock()
			if !clean {
				t.Fatal("retired files disappeared while the session still owned them")
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("temporary guest files remained after confirmed game exit")
}

func steamReturnProcess(a *App, session string, running bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gameOpen = running
	if running {
		a.gameState = "running"
		a.bindings = bindingView{Session: session, Status: "ready", Generated: time.Now().Unix()}
	} else {
		a.gameState = "closed"
	}
}

func (p *steamReturnPair) step(t *testing.T) {
	t.Helper()
	relay := func(reply steamInviteBridgeView, from, to *steamInviteBridgeForm) {
		from.Ack, from.RX = nil, nil
		if len(reply.TX) == 1 {
			packet := reply.TX[0]
			from.Ack = []string{packet.ID}
			packet.ID, packet.Peer = "", from.Self
			to.RX = []friendPacket{packet}
		}
	}
	steamReturnProcess(p.host, p.hostForm.Session, true)
	p.hostReply = steamInviteBridgeView{}
	p.post(t, p.host, "/api/invite/bridge", p.hostForm, &p.hostReply)
	relay(p.hostReply, &p.hostForm, &p.guestForm)
	if !p.guestOpen.Load() {
		return
	}
	steamReturnProcess(p.guest, p.guestForm.Session, true)
	p.guestReply = steamInviteBridgeView{}
	p.post(t, p.guest, "/api/invite/bridge", p.guestForm, &p.guestReply)
	relay(p.guestReply, &p.guestForm, &p.hostForm)
}

func (p *steamReturnPair) view(a *App) guestSessionView {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.guestSessionViewLocked(false)
}

func (p *steamReturnPair) wait(t *testing.T, label string, expectFailure bool, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		p.step(t)
		if ready() {
			return
		}
		host, guest := p.view(p.host), p.view(p.guest)
		if host.Phase == "failed" || guest.Phase == "failed" && !expectFailure {
			t.Fatalf("failed waiting for %s, host %s (%s), guest %s (%s)", label, host.Phase, host.Message, guest.Phase, guest.Message)
		}
		time.Sleep(40 * time.Millisecond)
	}
	host, guest := p.view(p.host), p.view(p.guest)
	t.Fatalf("timed out waiting for %s, host %s (%s), guest %s (%s)", label, host.Phase, host.Message, guest.Phase, guest.Message)
}

func (p *steamReturnPair) get(t *testing.T, a *App, route string, into any) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "http://"+a.address+route, nil)
	p.request(t, a, request, into)
}

func (p *steamReturnPair) post(t *testing.T, a *App, route string, form, into any) {
	t.Helper()
	raw, err := json.Marshal(form)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "http://"+a.address+route, bytes.NewReader(raw))
	request.Header.Set("Origin", "http://"+a.address)
	request.Header.Set("X-CSRF-Token", a.csrf)
	request.Header.Set("Content-Type", "application/json")
	p.request(t, a, request, into)
}

func (p *steamReturnPair) request(t *testing.T, a *App, request *http.Request, into any) {
	t.Helper()
	handler := p.guestHandler
	if a == p.host {
		handler = p.hostHandler
	}
	reply := httptest.NewRecorder()
	handler.ServeHTTP(reply, request)
	if reply.Code != http.StatusOK {
		t.Fatalf("%s returned status %d: %s", request.URL.Path, reply.Code, reply.Body.String())
	}
	if into != nil && json.Unmarshal(reply.Body.Bytes(), into) != nil {
		t.Fatalf("%s returned invalid JSON", request.URL.Path)
	}
}
