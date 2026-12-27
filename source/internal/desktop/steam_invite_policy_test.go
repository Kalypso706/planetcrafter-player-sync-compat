package desktop

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSteamInviteSharingPolicyMustBeExplicitOnWire(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	raw, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		edit []byte
		want int
	}{
		{raw, http.StatusOK},
		{bytes.Replace(raw, []byte(`"enforce":false,`), nil, 1), http.StatusUpgradeRequired},
		{bytes.Replace(raw, []byte(`"share":false`), []byte(`"share":null`), 1), http.StatusUpgradeRequired},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/invite/bridge", bytes.NewReader(tc.edit))
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		a.handleSteamInviteBridge(packExchangeHTTP{}).ServeHTTP(w, r)
		if w.Code != tc.want {
			t.Fatalf("bridge sharing policy returned %d, want %d", w.Code, tc.want)
		}
	}
	hello := hostTestHello(steamTestGuest, "b", syncDigest([]byte(steamTestConnect)), now.Add(time.Minute))
	wire, err := base64.StdEncoding.DecodeString(hello.Data)
	if err != nil {
		t.Fatal(err)
	}
	hello.Data = base64.StdEncoding.EncodeToString(bytes.Replace(wire, []byte(`,"requireShare":false`), nil, 1))
	if _, ok := decodeSteamInviteFrame(hello, now); ok {
		t.Fatal("peer frame with unspecified inventory sharing policy was accepted")
	}
}

func TestSteamInviteRequiredSharingNeedsExplicitGuestApproval(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	s := a.guestSession
	s.steam.requiresShare, s.view.RequiresShare = true, true
	s.view.Phase = "reviewing"
	request := guestSessionForm{Action: "approve", Generation: s.view.Generation}
	if _, err := a.changeGuestSessionWithExchange(packExchangeHTTP{}, request); err == nil ||
		s.view.Phase != "reviewing" || s.shareManifest || len(s.approve) != 0 {
		t.Fatal("guest approval without required sharing escaped review")
	}
	request.ShareManifest = true
	if _, err := a.changeGuestSessionWithExchange(packExchangeHTTP{}, request); err != nil ||
		s.view.Phase != "syncing" || !s.shareManifest || len(s.approve) != 1 {
		t.Fatalf("explicit sharing approval did not prepare the session: %v", err)
	}
}

func TestSteamInviteRequiredSharingGatesExactInventoryProof(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	a.steamInviteBridge(h, f, now)
	s := a.guestSession
	s.steam.requiresShare = true
	steamTestMarkReady(s, f, "joining", now)
	v, _ := a.steamInviteBridge(h, f, now)
	if a.steamGuestSharingAvailable(s, now) || v.Decision != nil || len(v.TX) != 0 {
		t.Fatal("matching plugins bypassed required inventory sharing")
	}
	f.Context.Share = true
	frame := steamTestChallenge(t, a, f, now)
	if !frame.RequireShare || !a.steamGuestSharingAvailable(s, now) {
		t.Fatal("the current guest sharing state and challenge were not bound to the policy")
	}
	frame.Kind, frame.RequireShare = "proof", false
	steamTestDeliver(&f, steamTestHost, frame)
	v, _ = a.steamInviteBridge(h, f, now)
	if v.Decision != nil {
		t.Fatal("host proof downgraded the sharing policy")
	}
	frame.RequireShare = true
	steamTestDeliver(&f, steamTestHost, frame)
	v, _ = a.steamInviteBridge(h, f, now)
	if v.Decision == nil || v.Decision.Action != "resume" || !v.Decision.RequireShare {
		t.Fatal("fresh policy-bound proof and live sharing did not authorize resume")
	}
	f.RX, f.Context.Share = nil, false
	v, _ = a.steamInviteBridge(h, f, now)
	if v.Decision == nil || v.Decision.Action != "cancel" || s.view.Phase != "ended" || s.steam.resumed {
		t.Fatal("disabling sharing before resume did not retire the grant")
	}
}

func TestSteamInviteHostPolicyChangeRejectsProof(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	a.steamHostOfferWorker = func(packExchangeHTTP, *guestSession) {}
	f.Pending = nil
	target := syncDigest([]byte(steamTestConnect))
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("d"), Target: target, Enforce: true}
	f.RX = []friendPacket{hostTestHello(steamTestHost, "b", target, now.Add(time.Minute))}
	a.steamInviteBridge(h, f, now)
	s := a.guestSession.steam.host.peers[0]
	s.view.Phase, s.view.ReadyUntil = "running", now.Add(time.Minute).Unix()
	s.steam.manifest, s.steam.requiresShare = strings.Repeat("e", 64), true
	s.steam.expected = map[string]bool{f.Loaded[0]: true}
	frame := steamInviteFrame{Version: steamInviteFrameVersion, Kind: "challenge", ID: s.steam.native.ID,
		Target: target, Epoch: f.Context.Epoch, Manifest: s.steam.manifest, Nonce: steamTestID("e"),
		Expires: now.Add(steamProofLifetime).Unix(), RequireShare: true}
	steamTestDeliver(&f, steamTestHost, frame)
	f.Context.Enforce = false
	v, _ := a.steamInviteBridge(h, f, now)
	if len(v.TX) != 1 {
		t.Fatal("changed host policy did not respond to the guest’s challenge")
	}
	response, ok := decodeSteamInviteFrame(v.TX[0], now)
	if !ok || response.Kind != "stale" || !response.RequireShare || response.Nonce != frame.Nonce {
		t.Fatal("changed host policy authorized the guest or lost the scoped rejection")
	}
}
