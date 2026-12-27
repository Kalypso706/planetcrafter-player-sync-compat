package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/presence"
)

const (
	friendDropTestSelf  = "76561198000000311"
	friendDropTestPeer  = "76561198000000312"
	friendDropTestOther = "76561198000000313"
)

func TestFriendDropRejectsStalePresenceAndUsesCurrentBridgeRoster(t *testing.T) {
	a := newModManagerTestApp(t)
	now := time.Now()
	binding := friendDropTestPresence(t, a, now)
	a.mu.Lock()
	allowed := a.friendDropAuthorizedLocked(binding, friendDropTestPeer, nil, now, true)
	unknown := a.friendDropAuthorizedLocked(binding, friendDropTestOther, nil, now, true)
	stale := a.friendDropAuthorizedLocked(binding, friendDropTestPeer, nil, now.Add(presenceAccountMaxAge), true)
	binding.lastPulse = now.Add(-presence.PeerLifetime)
	offline := a.friendDropAuthorizedLocked(binding, friendDropTestPeer, nil, now, true)
	stillListed := a.friendDropAuthorizedLocked(binding, friendDropTestPeer, nil, now, false)
	binding.lastPulse = now
	a.gameOpen = true
	a.bindings.Session = "session-observed-in-game"
	root, session := a.runtimeRootLocked(), a.bindings.Session
	a.mu.Unlock()
	if !allowed || unknown || stale || offline || !stillListed {
		t.Fatalf("unexpected permissions: allowed=%t unknown=%t stale=%t offline=%t listed=%t",
			allowed, unknown, stale, offline, stillListed)
	}
	a.friends.mu.Lock()
	a.friends.enabled = true
	a.friends.self = binding.id
	a.friends.root, a.friends.gameSession, a.friends.heartbeat = root, session, now
	// Steam currently reports an empty list. A cached desktop entry cannot
	// keep granting delivery to a peer removed during this game session.
	a.friends.friends = nil
	a.friends.mu.Unlock()
	rosters := a.friendDropRosters(friendDropTestPeer, now)
	a.mu.Lock()
	got := a.friendDropAuthorizedLocked(binding, friendDropTestPeer, rosters, now, true)
	a.mu.Unlock()
	if got {
		t.Fatal("the live Steam friends roster did not veto a cached peer")
	}
	if err := a.startVerifiedFriendDrop(friendDropTestPeer, []byte("fixture")); err == nil || a.friendDrop != nil {
		t.Fatal("a removed friend started an automatic delivery")
	}
}

func TestFriendDropReceivedArchiveStaysPrivateAndRequiresLocalInstall(t *testing.T) {
	a := newModManagerTestApp(t)
	binding := friendDropTestPresence(t, a, time.Now())
	ctx, cancel := context.WithCancel(binding.ctx)
	t.Cleanup(cancel)
	s := &friendDropSession{
		self: binding.id, peer: friendDropTestPeer, phase: "waiting",
		binding: binding, ctx: ctx, cancel: cancel, scope: a.modManagerScope(),
	}
	s.link = friendDropTestLink(t, a, binding)
	a.friendDrop = s
	plugin := managerPluginFixture("local.test.delivery", "Delivery fixture", "1.2.0")
	data := makeLocalArchiveTestZIP(t, localArchiveTestMember{"plugins/Sample.dll", plugin, 0600})
	if err := a.stageFriendDrop(s, data); err != nil {
		t.Fatal(err)
	}
	if s.phase != "waiting" {
		t.Fatal("staging must wait for the transport receipt")
	}
	if a.finishFriendDropTransfer(s, nil, false) || s.phase != "received" {
		t.Fatal("an ordinary ZIP did not enter the private review inbox")
	}
	review := s.review
	a.gameOpen = true
	if why := a.desktopRestartBlockedLocked(time.Now()); why == "" {
		t.Fatal("a desktop restart could discard the inbox")
	}
	request := map[string]string{"action": "install", "digest": review.Digest, "revision": strings.Repeat("a", 64)}
	if denied := friendDropTestRequest(t, a, request, false); denied.Code != http.StatusForbidden {
		t.Fatalf("installation did not require the local desktop CSRF token: %d", denied.Code)
	}
	if busy := friendDropTestRequest(t, a, request, true); busy.Code != http.StatusConflict {
		t.Fatalf("installation was allowed while the game ran: %d", busy.Code)
	}
	a.gameOpen = false
	a.gameState = "closed"
	a.guestSession = nil
	if why := a.desktopRestartBlockedLocked(time.Now()); !strings.Contains(why, "mod inbox") {
		t.Fatalf("the desktop must keep the received ZIP until the user clears it: %q", why)
	}
	request["digest"] = strings.Repeat("b", 64)
	if stale := friendDropTestRequest(t, a, request, true); stale.Code != http.StatusConflict {
		t.Fatalf("installation was allowed with a different digest: %d", stale.Code)
	}
	a.presence = &presenceBinding{ctx: t.Context(), id: friendDropTestOther, observed: time.Now()}
	view := a.friendDropViewLocked(time.Now())
	if view.Peer != "" || view.Review != nil || view.InstallAvailable {
		t.Fatal("a second Steam account could see the prior friend's mod")
	}
	request["digest"] = review.Digest
	if denied := friendDropTestRequest(t, a, request, true); denied.Code != http.StatusConflict {
		t.Fatalf("a second Steam account could install a received mod: %d", denied.Code)
	}
	a.presence = binding
	if closed := friendDropTestRequest(t, a, map[string]string{"action": "dismiss", "digest": review.Digest}, true); closed.Code != http.StatusAccepted {
		t.Fatalf("could not clear the private inbox: %d", closed.Code)
	}
	if a.friendDrop != nil || s.archive != nil || s.ctx.Err() == nil {
		t.Fatal("dismissing did not clear the archive and end the consent")
	}
	if _, revision, err := a.readModManagerPointer(t.Context(), a.modManagerScope()); err != nil || revision != "" {
		t.Fatalf("inbox actions modified the selected profile: %q, %v", revision, err)
	}
}

func TestFriendDropRejectsPrivateFilesAndCanceledStaging(t *testing.T) {
	a := newModManagerTestApp(t)
	binding := friendDropTestPresence(t, a, time.Now())
	ctx, cancel := context.WithCancel(binding.ctx)
	t.Cleanup(cancel)
	s := &friendDropSession{self: binding.id, peer: friendDropTestPeer, phase: "waiting", binding: binding, ctx: ctx, cancel: cancel}
	s.link = friendDropTestLink(t, a, binding)
	a.friendDrop = s
	plugin := localArchiveTestMember{"plugins/Sample.dll", managerPluginFixture("local.test.private", "Private fixture", "1.0.0"), 0600}
	private := makeLocalArchiveTestZIP(t, plugin, localArchiveTestMember{"plugins/user.cfg", []byte("[General]\nFavoriteColor=blue"), 0600})
	if err := a.stageFriendDrop(s, private); err == nil || s.archive != nil || s.review != nil {
		t.Fatal("a mod ZIP with local settings reached the inbox")
	}
	s.finish("failed", "Mod delivery was canceled.")
	clean := makeLocalArchiveTestZIP(t, plugin)
	if err := a.stageFriendDrop(s, clean); err == nil || s.archive != nil || s.phase != "failed" {
		t.Fatal("a late transfer resurrected a canceled delivery")
	}
}

func TestFriendDropSignedUpdateQueueInstallsAfterGameExit(t *testing.T) {
	file := os.Getenv("PLAYER_SYNC_TEST_FRIEND_PATCH_READ")
	if file == "" {
		t.Skip("set PLAYER_SYNC_TEST_FRIEND_PATCH_READ and link the fixture public pin")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	a, prior := newFriendDropPatchApp(t)
	binding := friendDropTestPresence(t, a, time.Now())
	ctx, cancel := context.WithCancel(binding.ctx)
	t.Cleanup(cancel)
	scope := a.modManagerScope()
	s := &friendDropSession{
		self: binding.id, peer: friendDropTestPeer, phase: "waiting",
		binding: binding, ctx: ctx, cancel: cancel, scope: scope,
		notice: friendDropNotice{Patch: true},
	}
	s.link = friendDropTestLink(t, a, binding)
	a.friendDrop = s
	if err := a.stageFriendDrop(s, data); err == nil || s.archive != nil {
		t.Fatal("a signed patch entered an inbox without support-update sharing")
	}
	a.config.SupportPatches = true
	if err := a.stageFriendDrop(s, data); err != nil {
		t.Fatal(err)
	}
	if !a.finishFriendDropTransfer(s, nil, false) || s.phase != "queued" || !s.supportPatch {
		t.Fatal("the signed patch did not enter the automatic update queue")
	}
	a.gameOpen = true
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.runFriendDropPatch(s)
	}()
	current, _, err := a.readModManagerPointer(t.Context(), scope)
	if err != nil || current.Profile != filepath.Base(filepath.Dir(prior.Root)) {
		t.Fatalf("the selected profile changed while the patch waited in-game: %v", err)
	}
	a.mu.Lock()
	a.gameOpen = false
	a.gameState = "closed"
	a.guestSession = nil
	a.mu.Unlock()
	select {
	case <-done:
	case <-time.After(2 * friendDropApplyInterval):
		t.Fatal("the queue did not apply the signed update after the game closed")
	}
	if s.phase != "installed" || s.archive != nil {
		t.Fatalf("the signed patch did not finish installing: %s", s.message)
	}
	_, expected := friendDropPatchFixtureZIP(t)
	assertFriendDropPatchInstalled(t, a, prior, expected)
}

func TestFriendDropDispatchRejectsUnauthorizedAndUnpairedCalls(t *testing.T) {
	a := newModManagerTestApp(t)
	friendDropTestPresence(t, a, time.Now())
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("peer", friendDropTestPeer); err != nil {
		t.Fatal(err)
	}
	file, err := writer.CreateFormFile("file", "fixture.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("fixture")); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	origin := "http://" + a.address
	for _, tc := range []struct {
		csrf bool
		want int
	}{{false, http.StatusForbidden}, {true, http.StatusConflict}} {
		r := httptest.NewRequest(http.MethodPost, origin+"/api/friend-drop/dispatch", bytes.NewReader(body.Bytes()))
		r.Header.Set("Content-Type", writer.FormDataContentType())
		r.Header.Set("Origin", origin)
		if tc.csrf {
			r.Header.Set("X-CSRF-Token", a.csrf)
		}
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != tc.want || a.friendDrop != nil {
			t.Fatalf("dispatch with CSRF=%t without a verified Steam session returned %d", tc.csrf, w.Code)
		}
	}
	if got := friendDropTestRequest(t, a, map[string]string{"action": "receive"}, true); got.Code != http.StatusBadRequest {
		t.Fatalf("the old code-based receive request remains available: %d", got.Code)
	}
}

func friendDropTestLink(t *testing.T, a *App, binding *presenceBinding) *friendDropLink {
	t.Helper()
	const (
		ticket = "11111111111111111111111111111111"
		game   = "22222222222222222222222222222222"
		world  = "33333333333333333333333333333333"
	)
	now := time.Now()
	digest := strings.Repeat("a", 64)
	scope := a.modManagerScope()
	s := &guestSession{
		root: scope.root, manager: scope.manager, ctx: binding.ctx,
		view: guestSessionView{Role: "guest", Phase: "running", ReadyUntil: now.Add(time.Minute).Unix(), Admission: "connected"},
		steam: &steamInviteState{
			self: binding.id, native: steamInviteNative{ID: ticket, Peer: friendDropTestPeer}, game: game,
			grantGame: game, hostEpoch: world, admitted: world, manifest: digest, resumed: true,
		},
	}
	link := newFriendDropLink(a, s, friendDropTransport{}, sessionCodePrefix+newPackInvite(), digest)
	if link == nil {
		t.Fatal("could not build verified Steam pairing fixture")
	}
	s.steam.drop = link
	close(link.ready)
	a.guestSession = s
	a.gameOpen = true
	a.bindings.Session = game
	a.steamInvitePresence = steamInvitePresence{
		root: scope.root, session: game, self: binding.id, polled: now,
		context: steamInviteContext{World: "other", Phase: "connected", Epoch: world, Admitted: ticket, Share: true, policyKnown: true},
	}
	return link
}

func friendDropTestPresence(t *testing.T, a *App, now time.Time) *presenceBinding {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	binding := &presenceBinding{
		ctx: ctx, cancel: cancel, id: friendDropTestSelf, observed: now, lastPulse: now, lease: "fixture",
		friends: map[string]string{friendDropTestPeer: "Fixture Friend"},
		peers:   []presencePeerView{{SteamID: friendDropTestPeer, Name: "Fixture Friend", State: "idle"}},
	}
	a.presence = binding
	return binding
}

func friendDropTestRequest(t *testing.T, a *App, form any, csrf bool) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(form)
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + a.address
	r := httptest.NewRequest(http.MethodPost, origin+"/api/friend-drop", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", origin)
	if csrf {
		r.Header.Set("X-CSRF-Token", a.csrf)
	}
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	return w
}
