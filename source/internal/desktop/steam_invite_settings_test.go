package desktop

import (
	"bytes"
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func steamSettingsConfigs(t *testing.T, radius, launch string) ([]byte, []byte) {
	t.Helper()
	schema := sessionConfigForPath(steamInviteStackingPath)
	template := "[General]\nMaxStackSize = @size\n[Drones]\nDroneItemsPerTrip = @trip\n" +
		"[LaunchPlatform]\nLaunchPlatformMultiRocket = @launch\n" +
		"[RemoteCraft]\nRemoteCraftEnabled = true\nRemoteCraftRadius = @radius\n"
	config := func(size, trip, multiple, reach string) []byte {
		raw := strings.NewReplacer("@size", size, "@trip", trip, "@launch", multiple, "@radius", reach).Replace(template)
		canonical, err := canonicalSessionConfig(schema, []byte(raw))
		if err != nil {
			t.Fatal(err)
		}
		return canonical
	}
	return config("100", "1", "false", "175"), config("200", "100", launch, radius)
}

func TestSteamInviteSettingsReviewDelta(t *testing.T) {
	for _, c := range []struct {
		name, radius, launch string
		eligible             bool
	}{
		{"observed differences", "500", "false", true},
		{"different live unsafe flag", "500", "true", false},
		{"nonintegral radius", "499.1", "false", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			before, after := steamSettingsConfigs(t, c.radius, c.launch)
			initial, desired, ok := steamStackingSettingsDelta(before, after)
			if ok != c.eligible || ok && (initial != "I1:100,1,0,1,175" || desired != "I1:200,100,0,1,500") {
				t.Fatal("unexpected overlay eligibility or representation")
			}
		})
	}
}

func steamSettingsReviewFixture(t *testing.T, phase string, supportsSettings bool) (*App, steamInviteBridgeForm, *guestSession, *steamInviteSettingsTransfer, []byte, []byte) {
	t.Helper()
	a, f, now := steamInviteFixture(t)
	a.gameState = "running"
	f.SettingsSupported = supportsSettings
	f.SettingsCapable = supportsSettings && phase == "menu"
	f.Context.Phase = phase
	f.Loaded = []string{steamInviteStackingHash, strings.Repeat("d", 64)}
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	s := a.guestSession
	before, after := steamSettingsConfigs(t, "500", "false")
	localFile, offeredFile := sessionFileRecord(steamInviteStackingPath, before), sessionFileRecord(steamInviteStackingPath, after)
	bridge := sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t))
	menu := sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL())
	plugin := sessionFile{Path: sessionHostDir + "PlanetCrafterInventoryStacking.dll", SHA256: steamInviteStackingHash, Size: 1000}
	initial := sessionManifest{Files: []sessionFile{bridge, menu, plugin, localFile}}
	offered := sessionManifest{Files: []sessionFile{bridge, menu, plugin, offeredFile}}
	s.steam.manifest = sessionFilesDigest(offered.Files)
	s.steam.hostEpoch = steamTestID("c")
	s.steam.tx = nil
	s.view.Phase = "syncing"
	expected := map[string]bool{f.Loaded[0]: true, f.Loaded[1]: true}
	if x := steamInviteSettingsReview(offered, initial, expected); x == nil {
		t.Fatal("matching game with one reviewed configuration difference was not eligible")
	}
	altered := offered
	altered.Files = append([]sessionFile{}, offered.Files...)
	altered.Files[2].Size++
	s.steam.manifest = sessionFilesDigest(altered.Files)
	if x := steamInviteSettingsReview(altered, initial, expected); x != nil {
		t.Fatal("a second file difference was eligible for the settings overlay")
	}
	s.steam.manifest = sessionFilesDigest(offered.Files)
	x := steamInviteSettingsReview(offered, initial, expected)
	s.steam.expected = expected
	root, err := os.OpenRoot(s.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	original := append([]byte("# local control preference\n[Controls]\nMenuKey = F7\n"), before...)
	fileInF7Fixture(t, root, steamInviteStackingPath, string(original))
	return a, f, s, x, original, after
}

type steamSettingsApplyResult struct {
	applied bool
	err     error
}

func awaitSteamSettingsOffer(t *testing.T, app *App, f steamInviteBridgeForm, s *guestSession, x *steamInviteSettingsTransfer, data []byte) (steamInviteSettingsOffer, <-chan steamSettingsApplyResult) {
	t.Helper()
	result := startSteamSettingsApply(t.Context(), app, s, x, data, nil)
	return pollSteamSettingsOffer(t, app, f, result), result
}

func startSteamSettingsApply(ctx context.Context, app *App, s *guestSession, x *steamInviteSettingsTransfer, data []byte, revalidate func(context.Context) error) <-chan steamSettingsApplyResult {
	result := make(chan steamSettingsApplyResult, 1)
	go func() {
		applied, err := app.applySteamInviteSettings(ctx, s, x, nil, map[string][]byte{x.wanted.SHA256: data}, revalidate)
		result <- steamSettingsApplyResult{applied, err}
	}()
	return result
}

func pollSteamSettingsOffer(t *testing.T, app *App, f steamInviteBridgeForm, result <-chan steamSettingsApplyResult) steamInviteSettingsOffer {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatal("did not receive the settings overlay offer")
		case <-result:
			t.Fatal("settings preparation completed without the game's evidence")
		case <-poll.C:
			view, _ := app.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
			if view.Decision != nil {
				t.Fatal("settings overlay offered a native grant before verification")
			}
			if view.Settings != nil {
				return *view.Settings
			}
		}
	}
}

func waitSteamSettingsResult(t *testing.T, result <-chan steamSettingsApplyResult) steamSettingsApplyResult {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	select {
	case outcome := <-result:
		return outcome
	case <-deadline.C:
		t.Fatal("settings preparation did not finish after the current game responded")
		return steamSettingsApplyResult{}
	}
}

func TestSteamInviteSettingsRequiresEffectiveProofAndKeepsProfile(t *testing.T) {
	a, f, s, x, initial, after := steamSettingsReviewFixture(t, "menu", true)
	t.Cleanup(s.cancel)
	offer, result := awaitSteamSettingsOffer(t, a, f, s, x, after)
	if offer.Action != "apply" || offer.Before != "I1:100,1,0,1,175" || offer.After != "I1:200,100,0,1,500" ||
		offer.Session != f.Session || offer.ID != f.Pending.ID || offer.Peer != f.Pending.Peer ||
		offer.Manifest != x.manifest || offer.Generation != s.view.Generation || !steamSettingsNonce.MatchString(offer.Nonce) {
		t.Fatal("settings offer was not scoped to the verified config and Steam invitation")
	}
	for _, report := range []steamInviteSettingsObservation{
		{Nonce: steamTestID("d"), Status: "active", Effective: syncDigest([]byte(offer.After))},
		{Nonce: offer.Nonce, Status: "active", Effective: syncDigest([]byte(offer.Before))},
	} {
		f.Settings = &report
		if view, _ := a.steamInviteBridge(packExchangeHTTP{}, f, time.Now()); view.Decision != nil {
			t.Fatal("invalid settings evidence authorized the invitation")
		}
		if result := a.verifySteamInviteSettings(t.Context(), s, x); result == nil {
			t.Fatal("invalid settings evidence passed readback")
		}
	}
	f.Settings = &steamInviteSettingsObservation{Nonce: offer.Nonce, Status: "active", Effective: syncDigest([]byte(offer.After))}
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	if got := waitSteamSettingsResult(t, result); !got.applied || got.err != nil {
		t.Fatalf("confirmed settings apply failed: %v", got.err)
	}
	now := time.Now()
	s.view.Phase, s.view.ReadyUntil = "joining", now.Add(time.Minute).Unix()
	v := steamTestGrantProof(t, a, &f, now)
	if v.Decision.SettingsNonce != offer.Nonce {
		t.Fatal("native resume grant did not require the verified settings lease")
	}
	f.Applied, f.Pending, f.Context.Phase = []string{v.Decision.ID}, nil, "joining"
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	if !s.steam.resumed {
		t.Fatal("the matching game did not consume the grant without a restart")
	}
	f.Context.Phase, f.Context.Epoch, f.Context.Admitted = "connected", steamTestID("e"), v.Decision.ID
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	s.cancel() // The native world can keep its settings after the direct channel closes.
	if reply, _ := a.steamInviteBridge(packExchangeHTTP{}, f, time.Now()); reply.Settings != nil {
		t.Fatal("a connected guest world was told to restore its settings")
	}
	f.Context.Phase, f.Context.Epoch, f.Context.Admitted, f.Applied = "menu", "", "", nil
	f.Settings.Status, f.Settings.Effective = "released", ""
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	if a.counters["Temporary session Steam guest temporary settings offered"] != 1 ||
		a.counters["Temporary session Steam guest temporary settings verified"] != 1 ||
		a.counters["Temporary session Steam guest temporary settings restored"] != 1 {
		t.Fatal("settings workflow lacked the offered, verified, and restored events")
	}
	root, err := os.OpenRoot(s.root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	raw, err := root.ReadFile(steamInviteStackingPath)
	if err != nil || !bytes.Equal(raw, initial) {
		t.Fatal("applying temporary settings changed the local profile")
	}
}

func TestSteamInviteSettingsRejectsUnverifiedTransfer(t *testing.T) {
	a, _, s, x, _, after := steamSettingsReviewFixture(t, "menu", true)
	after[0] = '!'
	applied, err := a.applySteamInviteSettings(t.Context(), s, x, nil, map[string][]byte{x.wanted.SHA256: after}, nil)
	if applied || !errors.Is(err, errSessionData) || s.steam.settings.phase != 0 {
		t.Fatal("bad signed settings content armed an overlay or received restart eligibility")
	}
}

func TestSteamInviteSettingsReleaseAndLateReply(t *testing.T) {
	a, f, s, x, _, after := steamSettingsReviewFixture(t, "menu", true)
	t.Cleanup(s.cancel)
	offer, result := awaitSteamSettingsOffer(t, a, f, s, x, after)
	f.Pending, f.Cancelled = nil, []string{offer.ID}
	v, _ := a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	if v.Settings == nil || v.Settings.Action != "release" || v.Settings.Nonce != offer.Nonce ||
		v.Settings.Before != "" || v.Settings.After != "" {
		t.Fatal("cancel did not request a scoped cleanup of the pending overlay")
	}
	if got := waitSteamSettingsResult(t, result); got.applied || !errors.Is(got.err, errSteamSettingsUnavailable) {
		t.Fatal("cancelled overlay was confirmed or armed a restart")
	}
	f.Cancelled = nil
	f.Settings = &steamInviteSettingsObservation{Nonce: offer.Nonce, Status: "active", Effective: syncDigest([]byte(offer.After))}
	if v, _ := a.steamInviteBridge(packExchangeHTTP{}, f, time.Now()); v.Decision != nil {
		t.Fatal("late proof from the cancelled invitation granted a native join")
	}
	nextTicket := &steamInviteNative{ID: steamTestID("e"), Peer: offer.Peer, Connect: steamTestConnect}
	f.Pending = nextTicket
	if v, _ := a.steamInviteBridge(packExchangeHTTP{}, f, time.Now()); a.guestSession != s || v.Settings == nil ||
		v.Settings.Action != "release" || v.Settings.Nonce != offer.Nonce {
		t.Fatal("a queued invitation displaced the old settings lease before restitution")
	}
	f.Settings.Status, f.Settings.Effective = "released", ""
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	if a.guestSession == s || a.guestSession.steam.native != *nextTicket ||
		a.guestSession.steam.settings.phase != 0 {
		t.Fatal("a verified settings release did not allow a fresh unleased invitation")
	}
	if a.counters["Temporary session Steam guest temporary settings unavailable"] != 1 ||
		a.counters["Temporary session Steam guest temporary settings restored"] != 1 ||
		a.counters["Temporary session Steam guest temporary settings verified"] != 0 {
		t.Fatal("settings rollback was not accounted for exactly once")
	}
}

func TestSteamInviteSettingsCleanupUsesOriginalBoundGame(t *testing.T) {
	a, f, s, x, _, after := steamSettingsReviewFixture(t, "menu", true)
	t.Cleanup(s.cancel)
	offer, result := awaitSteamSettingsOffer(t, a, f, s, x, after)
	afterWorld := time.Unix(offer.Expires, 0).Add(time.Hour)
	a.mu.Lock()
	needsRelease, premature := steamInviteSettingsCleanupPending(s, f, afterWorld)
	a.endSteamInviteSettingsLocked(&s.steam.settings, true, afterWorld)
	expired := afterWorld.Add(steamInvitePollMaxAge)
	pending, timedOut := steamInviteSettingsCleanupPending(s, f, expired)
	f.Session = steamTestID("d")
	newGamePending, _ := steamInviteSettingsCleanupPending(s, f, expired)
	a.mu.Unlock()
	if !needsRelease || premature || !pending || !timedOut || newGamePending {
		t.Fatal("settings cleanup blocked the wrong game or failed to report expiry")
	}
	f.Session = offer.Session
	f.Settings = &steamInviteSettingsObservation{Nonce: offer.Nonce, Status: "failed"}
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	if got := waitSteamSettingsResult(t, result); got.applied || !errors.Is(got.err, errSteamSettingsUnavailable) ||
		s.steam.settings.phase != steamSettingsReleased {
		t.Fatal("a managed failure must end preparation and confirm cleanup")
	}
}

func waitSteamSettingsMenuEvidence(t *testing.T, a *App, result <-chan steamSettingsApplyResult) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	poll := time.NewTicker(5 * time.Millisecond)
	defer poll.Stop()
	for {
		select {
		case <-deadline.C:
			t.Fatal("the settings worker did not wait for the cold startup menu")
		case got := <-result:
			t.Fatalf("eligible preparation ended before the cold startup menu: %v", got.err)
		case <-poll.C:
			a.mu.Lock()
			waiting := a.counters["Temporary session Steam guest temporary settings waiting for menu"] == 1
			a.mu.Unlock()
			if waiting {
				return
			}
		}
	}
}

func TestSteamInviteSettingsWaitsForColdMenu(t *testing.T) {
	a, f, s, x, _, after := steamSettingsReviewFixture(t, "loading", true)
	t.Cleanup(s.cancel)
	rechecked := make(chan struct{}, 1)
	result := startSteamSettingsApply(t.Context(), a, s, x, after, func(context.Context) error {
		rechecked <- struct{}{}
		return nil
	})
	waitSteamSettingsMenuEvidence(t, a, result)
	select {
	case <-rechecked:
		t.Fatal("the profile was rechecked before the held menu was confirmed")
	default:
	}
	pending := f.Pending
	f.Context.Phase, f.Pending = "menu", nil
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	a.mu.Lock()
	ready := a.steamInviteSettingsCanOfferLocked(s, x, time.Now())
	a.mu.Unlock()
	if ready {
		t.Fatal("a menu poll without the original ticket could authorize temporary settings")
	}
	f.Pending, f.SettingsSupported = pending, false
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	a.mu.Lock()
	retainedSupport := s.steam.settings.supported
	a.mu.Unlock()
	if !retainedSupport {
		t.Fatal("a transient ready poll removed known support and could report a false lack of support")
	}
	f.SettingsCapable = true
	offer := pollSteamSettingsOffer(t, a, f, result)
	select {
	case <-rechecked:
	default:
		t.Fatal("the startup menu led to a settings offer before profile revalidation")
	}
	f.Settings = &steamInviteSettingsObservation{Nonce: offer.Nonce, Status: "active", Effective: syncDigest([]byte(offer.After))}
	a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	if got := waitSteamSettingsResult(t, result); !got.applied || got.err != nil || s.stage.Root != "" {
		t.Fatal("a verified cold menu with only supported setting differences did not reuse the game")
	}
}

func TestSteamInviteSettingsWaitEndsOnIndependentStart(t *testing.T) {
	a, f, s, x, _, after := steamSettingsReviewFixture(t, "loading", true)
	t.Cleanup(s.cancel)
	result := startSteamSettingsApply(t.Context(), a, s, x, after, nil)
	waitSteamSettingsMenuEvidence(t, a, result)
	f.Pending, f.Context.Phase, f.Context.Epoch = nil, "connected", steamTestID("e")
	v, _ := a.steamInviteBridge(packExchangeHTTP{}, f, time.Now())
	outcome := waitSteamSettingsResult(t, result)
	if outcome.applied || !errors.Is(outcome.err, errGuestSessionChanged) && !errors.Is(outcome.err, context.Canceled) ||
		v.Settings != nil || v.Decision != nil || s.stage.Root != "" {
		t.Fatal("an independent join did not safely end the wait")
	}
}

func TestSteamInviteSettingsLegacyBridgeCannotApplyLiveSettings(t *testing.T) {
	a, _, s, x, _, after := steamSettingsReviewFixture(t, "menu", false)
	t.Cleanup(s.cancel)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	applied, err := a.applySteamInviteSettings(ctx, s, x, nil, map[string][]byte{x.wanted.SHA256: after}, nil)
	if applied || err != nil || s.steam.settings.phase != 0 ||
		a.counters["Temporary session Steam guest temporary settings waiting for menu"] != 0 {
		t.Fatal("a legacy menu applied settings without reporting support")
	}
}

func steamSettingsStartupPoll(a *App, f steamInviteBridgeForm) steamInviteBridgeView {
	now := time.Now()
	a.mu.Lock()
	a.bindings.Generated = now.Unix()
	a.mu.Unlock()
	v, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now)
	return v
}

func TestSteamInviteSettingsReusesColdMenuAfterSixtySeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a, f, s, x, _, after := steamSettingsReviewFixture(t, "loading", true)
		t.Cleanup(s.cancel)
		ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
		defer cancel()
		result := startSteamSettingsApply(ctx, a, s, x, after, nil)
		waitSteamSettingsMenuEvidence(t, a, result)

		for range 12 {
			time.Sleep(5 * time.Second)
			v := steamSettingsStartupPoll(a, f)
			if v.Settings != nil || v.Decision != nil {
				t.Fatal("startup tried to change settings or start a game before the menu")
			}
			select {
			case outcome := <-result:
				t.Fatalf("Player Sync stopped waiting during the held startup: %v", outcome.err)
			default:
			}
		}

		f.Context.Phase, f.SettingsCapable = "menu", true
		steamSettingsStartupPoll(a, f)
		offer := pollSteamSettingsOffer(t, a, f, result)
		f.Settings = &steamInviteSettingsObservation{Nonce: offer.Nonce, Status: "active", Effective: syncDigest([]byte(offer.After))}
		steamSettingsStartupPoll(a, f)
		if outcome := waitSteamSettingsResult(t, result); !outcome.applied || outcome.err != nil ||
			s.stage.Root != "" {
			t.Fatal("the original game did not take the settings after reaching the delayed menu")
		}
	})
}

func TestSteamInviteSettingsStartupWaitIsBounded(t *testing.T) {
	for _, tc := range []struct {
		name, startingPhase string
		parent, invitation  time.Duration
		menuAt, lostAt      time.Duration
		wantAt              time.Duration
		wantErr             error
	}{
		{name: "fixed cold startup limit", startingPhase: "loading", wantAt: 90 * time.Second, wantErr: errSteamSettingsMenuTimeout},
		{name: "ordinary menu", startingPhase: "menu", wantAt: 30 * time.Second, wantErr: errSteamSettingsMenuTimeout},
		{name: "late menu", startingPhase: "loading", menuAt: 40 * time.Second, wantAt: 70 * time.Second, wantErr: errSteamSettingsMenuTimeout},
		{name: "original ticket lost", startingPhase: "loading", lostAt: 40 * time.Second, wantAt: 40 * time.Second, wantErr: errSteamSettingsMenuTimeout},
		{name: "parent deadline", startingPhase: "loading", parent: 42 * time.Second, wantAt: 42 * time.Second, wantErr: context.DeadlineExceeded},
		{name: "invitation deadline", startingPhase: "loading", invitation: 42 * time.Second, wantAt: 42 * time.Second, wantErr: errGuestSessionChanged},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				a, f, s, x, _, after := steamSettingsReviewFixture(t, tc.startingPhase, true)
				t.Cleanup(s.cancel)
				f.SettingsCapable = false
				steamSettingsStartupPoll(a, f)
				started := time.Now()
				parent := tc.parent
				if parent == 0 {
					parent = 2 * time.Minute
				}
				ctx, cancel := context.WithTimeout(t.Context(), parent)
				defer cancel()
				if tc.invitation != 0 {
					s.steam.deadline = started.Add(tc.invitation)
				}
				result := startSteamSettingsApply(ctx, a, s, x, after, nil)
				waitSteamSettingsMenuEvidence(t, a, result)

				for time.Since(started) <= tc.wantAt+2*time.Second {
					time.Sleep(time.Second)
					elapsed := time.Since(started)
					if tc.menuAt != 0 && elapsed >= tc.menuAt {
						f.Context.Phase = "menu"
					}
					if tc.lostAt != 0 && elapsed >= tc.lostAt {
						f.Pending = nil
					}
					v := steamSettingsStartupPoll(a, f)
					if v.Settings != nil || v.Decision != nil && v.Decision.Action != "cancel" {
						t.Fatal("a startup with missing evidence altered settings or tried to restart")
					}
					synctest.Wait()
					select {
					case outcome := <-result:
						canceledAtExpiry := tc.invitation != 0 && errors.Is(outcome.err, context.Canceled)
						if outcome.applied || !errors.Is(outcome.err, tc.wantErr) && !canceledAtExpiry ||
							elapsed < tc.wantAt || elapsed > tc.wantAt+2*time.Second ||
							s.stage.Root != "" || s.steam.settings.phase != 0 {
							t.Fatalf("startup wait ended at %s with %v, expected %s with %v", elapsed, outcome.err, tc.wantAt, tc.wantErr)
						}
						return
					default:
					}
				}
				t.Fatal("startup wait outlived its limit")
			})
		})
	}
}
