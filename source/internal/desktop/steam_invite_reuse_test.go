package desktop

import (
	"context"
	"errors"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func startupInventoryFixture(t *testing.T, offerLifetime time.Duration) (*App, *guestSession) {
	t.Helper()
	root, game := "startup-profile", steamTestID("2")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	now := time.Now()
	s := &guestSession{root: root, manager: "manual", ctx: ctx, cancel: cancel,
		view: guestSessionView{Role: "guest", Phase: "preparing"},
		steam: &steamInviteState{
			native: steamInviteNative{ID: steamTestID("3"), Peer: steamTestHost, Connect: steamTestConnect},
			self:   steamTestGuest, originalGame: game, game: game, deadline: now.Add(offerLifetime), heartbeat: now,
		},
	}
	a := &App{
		config:       config{settings: settings{Root: root}, Managers: map[string]string{root: "manual"}},
		guestSession: s, gameOpen: true, gameState: "running", counters: make(map[string]uint64),
		bindings: bindingView{Status: "ready", Session: game, Generated: now.Unix()},
		steamInvitePresence: steamInvitePresence{root: root, session: game, self: steamTestGuest, polled: now,
			heldTicket: true, context: steamInviteContext{World: "other", Phase: "loading", Share: true, policyKnown: true}},
	}
	return a, s
}

func TestSteamGuestStartupInventoryWaitDuration(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offer  time.Duration
		ready  string
		wait   time.Duration
		result string
	}{
		{"late inventory", 2 * time.Minute, "hashes", time.Minute, "completed"},
		{"late menu", 2 * time.Minute, "menu", time.Minute, "completed"},
		{"absolute startup cap", 2 * time.Minute, "", 90 * time.Second, "expired"},
		{"shorter invitation deadline", 25 * time.Second, "", 25 * time.Second, "expired"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, s := startupInventoryFixture(t, tc.offer)
				begun := time.Now()
				stop := make(chan struct{})
				defer close(stop)
				go func() {
					poll := time.NewTicker(2 * time.Second)
					defer poll.Stop()
					for {
						select {
						case <-stop:
							return
						case now := <-poll.C:
							a.mu.Lock()
							p, i := &a.steamInvitePresence, s.steam
							p.polled, i.heartbeat, a.bindings.Generated = now, now, now.Unix()
							if now.Sub(begun) >= tc.wait {
								switch tc.ready {
								case "menu":
									p.context.Phase, i.observedMenu = "menu", true
								case "hashes":
									p.hasInventory, i.startupLoaded = true, true
									i.loaded = []string{strings.Repeat("a", 64)}
								}
							}
							a.mu.Unlock()
						}
					}
				}()
				err := a.waitSteamGuestStartupInventory(t.Context(), s)
				elapsed := time.Since(begun)
				if tc.ready == "" && !errors.Is(err, errSteamInventory) || tc.ready != "" && err != nil ||
					elapsed < tc.wait || elapsed > tc.wait+steamGuestEvidencePoll {
					t.Fatalf("startup waited %s, expected %s and %s: %v", elapsed, tc.wait, tc.result, err)
				}
				a.mu.Lock()
				defer a.mu.Unlock()
				if a.counters["Temporary session Steam guest startup inventory wait started"] != 1 ||
					a.counters["Temporary session Steam guest startup inventory wait "+tc.result] != 1 {
					t.Fatalf("startup wait did not record %s", tc.result)
				}
			})
		})
	}
}

func TestSteamGuestStartupInventoryWaitNeedsOriginalScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		before bool
		change func(*steamInvitePresence, *guestSession)
		want   error
	}{
		{"previous menu", true, func(_ *steamInvitePresence, s *guestSession) { s.steam.observedMenu = true }, nil},
		{"previous inventory", true, func(_ *steamInvitePresence, s *guestSession) { s.steam.startupLoaded = true }, nil},
		{"missing ticket", true, func(p *steamInvitePresence, _ *guestSession) { p.heldTicket = false }, nil},
		{"ticket gone", false, func(p *steamInvitePresence, _ *guestSession) { p.heldTicket = false }, errSteamInventory},
		{"other account", false, func(p *steamInvitePresence, _ *guestSession) { p.self = steamTestOther }, errSteamInventory},
		{"other process", false, func(p *steamInvitePresence, _ *guestSession) { p.session = steamTestID("8") }, errSteamInventory},
		{"independent world", false, func(p *steamInvitePresence, _ *guestSession) { p.context.Epoch = steamTestID("8") }, errSteamInventory},
		{"sharing revoked", false, func(p *steamInvitePresence, _ *guestSession) { p.context.Share = false }, errSteamGuestSharing},
		{"cancelled", false, func(_ *steamInvitePresence, s *guestSession) { s.cancel() }, context.Canceled},
		{"stale", false, func(_ *steamInvitePresence, _ *guestSession) {}, errSteamInventory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, s := startupInventoryFixture(t, 2*time.Minute)
				begun := time.Now()
				change := func() {
					a.mu.Lock()
					defer a.mu.Unlock()
					tc.change(&a.steamInvitePresence, s)
				}
				if tc.before {
					change()
					if err := a.waitSteamGuestStartupInventory(s.ctx, s); err != nil ||
						!time.Now().Equal(begun) || a.counters["Temporary session Steam guest startup inventory wait started"] != 0 {
						t.Fatalf("ineligible report received the startup allowance: %v", err)
					}
					return
				}
				done := make(chan error, 1)
				go func() { done <- a.waitSteamGuestStartupInventory(s.ctx, s) }()
				synctest.Wait()
				change()
				if err := <-done; !errors.Is(err, tc.want) ||
					time.Since(begun) > steamInvitePollMaxAge+steamGuestEvidencePoll {
					t.Fatalf("startup waited after losing authority: %v", err)
				}
				if a.counters["Temporary session Steam guest startup inventory wait interrupted"] != 1 {
					t.Fatal("missing interrupted startup wait audit")
				}
			})
		})
	}
}

type steamReuseFixture struct {
	app      *App
	root     *os.Root
	session  *guestSession
	manifest sessionManifest
	bytes    map[string][]byte
	loaded   []string
	items    []packItem
}

func newSteamReuseFixture(t *testing.T) steamReuseFixture {
	t.Helper()
	a, root := newGuestSessionFixture(t, "host")
	library, _, err := loadPackLibrary(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	manifest, files, err := a.snapshotHostSession(t.Context(), root.Name(), "manual", library.Profiles[0].Items)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	a.mu.Lock()
	s, err := a.allocateSteamInviteLocked("guest", "preparing", "", now)
	if err == nil {
		s.steam.originalGame, s.steam.game, s.steam.self = steamTestID("2"), steamTestID("2"), steamTestGuest
		s.steam.manifest = sessionFilesDigest(manifest.Files)
	}
	a.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.cancel)
	return steamReuseFixture{app: a, root: root, session: s, manifest: manifest, bytes: files,
		loaded: slices.Sorted(maps.Keys(steamInviteHashes(manifest.Files))), items: steamInviteRequiredPlugins(manifest)}
}

func (f steamReuseFixture) poll(loaded []string, share bool, now time.Time) {
	a, s := f.app, f.session
	a.mu.Lock()
	defer a.mu.Unlock()
	a.gameOpen, a.gameState = true, "running"
	a.bindings = bindingView{Status: "ready", Session: s.steam.game, Generated: now.Unix()}
	s.steam.loaded, s.steam.heartbeat = loaded, now
	a.steamInvitePresence = steamInvitePresence{
		root: a.runtimeRootLocked(), session: s.steam.game, self: s.steam.self, polled: now,
		hasInventory: len(loaded) != 0, context: steamInviteContext{Share: share, Phase: "menu", World: "other"},
	}
}

func TestSteamGuestReuseWaitsForCompleteInventory(t *testing.T) {
	f := newSteamReuseFixture(t)
	f.poll(f.loaded[:1], false, time.Now())
	a, s := f.app, f.session
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	type checked struct {
		result steamGuestReuse
		err    error
	}
	done := make(chan checked, 1)
	go func() {
		result, err := a.reviewSteamGuestReuse(ctx, s, f.manifest, f.items)
		done <- checked{result, err}
	}()
	wait := time.NewTicker(10 * time.Millisecond)
	defer wait.Stop()
	for {
		a.mu.Lock()
		waiting := strings.HasPrefix(s.view.Message, "Waiting for Planet Crafter to finish verifying")
		a.mu.Unlock()
		if waiting {
			break
		}
		select {
		case got := <-done:
			t.Fatalf("an incomplete report finished review: %v, %v", got.result.kind, got.err)
		case <-wait.C:
		case <-ctx.Done():
			t.Fatal("did not observe the inventory wait")
		}
	}
	f.poll(f.loaded, false, time.Now())
	select {
	case got := <-done:
		if got.err != nil || got.result.kind != steamReuseExact {
			t.Fatalf("the complete report failed reuse: %v, %v", got.result.kind, got.err)
		}
	case <-ctx.Done():
		t.Fatal("the incomplete report did not recover")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if s.stage.Root != "" || a.counters["Temporary session Steam running guest evidence recovered"] != 1 {
		t.Fatal("the wait changed launch ownership or dropped the recovery audit")
	}
}

func TestSteamGuestReuseNeedsFreshMatchingEvidenceOfDifference(t *testing.T) {
	f := newSteamReuseFixture(t)
	otherDLL := append(localArchiveTestDLL(), byte(42))
	fileInF7Fixture(t, f.root, "plugins/Example.dll", string(otherDLL))
	changedHashes := slices.Clone(f.loaded)
	for i, hash := range changedHashes {
		if hash == packItemsByID(f.items)["example"].SHA256 {
			changedHashes[i] = syncDigest(otherDLL)
		}
	}
	observe := func() steamGuestReuse {
		t.Helper()
		result, err := f.app.inspectSteamGuestReuse(t.Context(), f.session, f.manifest, f.items)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	f.poll(nil, false, time.Now())
	if got := observe(); got.kind != steamReuseInventoryUnavailable {
		t.Fatalf("no loaded proof authorized a comparison: %v", got.kind)
	}
	f.poll(f.loaded, false, time.Now())
	if got := observe(); got.kind != steamReuseInventoryUnavailable {
		t.Fatalf("conflicting disk/report evidence authorized a comparison: %v", got.kind)
	}
	f.poll(changedHashes, false, time.Now().Add(-time.Second))
	first := observe()
	if first.kind != steamReusePluginDifference || observe().confirmsDifference(first) {
		t.Fatal("the same bridge observation confirmed a restartable plugin difference")
	}
	f.poll(changedHashes, false, time.Now())
	if second := observe(); !second.confirmsDifference(first) {
		t.Fatalf("the fresh agreeing report did not confirm a plugin difference: %v", second.kind)
	}
	fileInF7Fixture(t, f.root, "plugins/Conflict/Example.dll", string(localArchiveTestDLL()))
	if got := observe(); got.kind != steamReuseDeploymentUnverified {
		t.Fatalf("ambiguous DLLs authorized reuse or a restart: %v", got.kind)
	}
}

func TestSteamGuestReuseRetainedStageTransfersOnlyCurrentRuntime(t *testing.T) {
	f := newSteamReuseFixture(t)
	a, s := f.app, f.session
	stage, err := a.prepareSessionStage(t.Context(), s.root, s.manager, f.manifest, f.bytes, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if stage.hostManifest == "" || stage.hostManifest == stage.Digest || stage.hostManifest != s.steam.manifest {
		t.Fatal("the stage must keep the offered manifest digest separately from the loader and runtime files")
	}
	stage.launched = true
	a.mu.Lock()
	s.retainedStage, a.runtimeRoot = stage, stage.Root
	a.mu.Unlock()
	f.poll(f.loaded, false, time.Now())
	match, err := a.inspectSteamGuestReuse(t.Context(), s, f.manifest, f.items)
	if err != nil || match.kind != steamReuseExact || match.live.stage.Root != stage.Root {
		t.Fatalf("the exact retained files did not match: %v, %v", match.kind, err)
	}
	foreign := sessionManifest{Files: slices.Clone(f.manifest.Files)}
	for i, file := range foreign.Files {
		if file.Path == sessionHostDir+"Example.dll" {
			foreign.Files[i] = sessionFileRecord(file.Path, append(localArchiveTestDLL(), byte(43)))
		}
	}
	different, err := a.inspectSteamGuestReuse(t.Context(), s, foreign, steamInviteRequiredPlugins(foreign))
	if err != nil || different.kind != steamReusePluginDifference {
		t.Fatalf("a different signed offer reused the retained files: %v, %v", different.kind, err)
	}
	a.mu.Lock()
	stale := match
	stale.live.game = steamTestID("9")
	rejected := a.adoptSteamRetainedRunLocked(s, stale)
	preserved := s.retainedStage.Root == stage.Root && s.stage.Root == ""
	adopted := a.adoptSteamRetainedRunLocked(s, match)
	correct := s.stage.Root == stage.Root && s.retainedStage.Root == "" &&
		!s.steam.resumed && s.steam.challenge.nonce == "" && s.steam.grantGame == ""
	a.mu.Unlock()
	if !errors.Is(rejected, errSteamGuestDeploymentUnverified) || !preserved || adopted != nil || !correct {
		t.Fatalf("the fresh ticket did not safely adopt the verified runtime: %v, %v", rejected, adopted)
	}
}

func TestSteamGuestReuseDistinguishesGameplaySettingsFromControlsAndAssets(t *testing.T) {
	config := "config/com.frozenshtoldts.inventorystacking.cfg"
	base := "[General]\nMaxStackSize = 100\n[Drones]\nDroneItemsPerTrip = 1\n" +
		"[LaunchPlatform]\nLaunchPlatformMultiRocket = true\n[RemoteCraft]\nRemoteCraftEnabled = true\nRemoteCraftRadius = 175\n"
	projection := func(data string) sessionFile {
		t.Helper()
		canonical, err := canonicalSessionConfig(sessionConfigForPath(config), []byte(data))
		if err != nil {
			t.Fatal(err)
		}
		return sessionFileRecord(config, canonical)
	}
	host := projection(base)
	personal := projection(base + "\n[Controls]\nQuickTransferKeyboardKey = T\n")
	changed := projection(strings.Replace(base, "MaxStackSize = 100", "MaxStackSize = 200", 1))
	asset := sessionFileRecord(sessionMenuDir+"theme.json", []byte("{}"))
	for _, tc := range []struct {
		local []sessionFile
		want  steamGuestReuseKind
	}{
		{[]sessionFile{personal}, steamReuseExact},
		{[]sessionFile{changed}, steamReuseSettingsDifference},
		{[]sessionFile{personal, asset}, steamReuseAssetDifference},
		{[]sessionFile{changed, asset}, steamReuseAssetDifference},
	} {
		if got := steamGuestManifestDifference(tc.local, []sessionFile{host}); got != tc.want {
			t.Fatalf("manifest difference = %v, want %v", got, tc.want)
		}
	}
}

func TestSteamGuestReuseClassifiesOnlyVerifiedAssetDifferences(t *testing.T) {
	root := temporaryRoot(t)
	menu := "plugins/ModConfMenu/ModConfMenu.dll"
	theme := "plugins/ModConfMenu/theme.json"
	locs := map[string]modpackLocal{"modconfmenu": {path: menu, copies: 1, digest: syncDigest(localArchiveTestDLL())}}
	s := &guestSession{root: root.Name(), manager: "manual"}
	m := sessionManifest{Files: []sessionFile{sessionFileRecord(sessionMenuDir+"theme.json", []byte("{\"scale\":100}"))}}
	check := func(want steamGuestReuseKind) string {
		t.Helper()
		got, fingerprint := steamGuestObservedAssetDifference(t.Context(), s, m, locs)
		if got != want || got.differs() != (fingerprint != "") {
			t.Fatalf("asset observation = %v, want %v", got, want)
		}
		return fingerprint
	}
	missing := check(steamReuseAssetDifference)
	fileInF7Fixture(t, root, theme, "{\"scale\":75}")
	if changed := check(steamReuseAssetDifference); missing == changed {
		t.Fatal("a changed asset and an absent asset gave identical evidence")
	}
	fileInF7Fixture(t, root, theme, "{\"scale\":100}")
	check(steamReuseDeploymentUnverified)
	fileInF7Fixture(t, root, theme, "")
	check(steamReuseDeploymentUnverified)
}
