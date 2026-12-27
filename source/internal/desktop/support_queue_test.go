package desktop

import (
	"bytes"
	"context"
	"encoding/base64"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestSupportPatchSharingIsExplicit(t *testing.T) {
	for _, tc := range []struct {
		config string
		share  bool
		valid  bool
	}{
		{"", true, false},
		{"[other]\nShareManifestWithHost = true", true, false},
		{"[Multiplayer]\nShareManifestWithHost = false", false, true},
		{"[Multiplayer]\nShareManifestWithHost = true", true, true},
	} {
		got, err := parseSessionSharingPolicy([]byte(tc.config))
		if err != nil || got.share != tc.share || got.shareExplicit != tc.valid {
			t.Errorf("unexpected multiplayer sharing policy %+v, %v", got, err)
		}
	}
}

func TestSupportPatchConsentRequiresProfileSync(t *testing.T) {
	a := newModManagerTestApp(t)
	a.config.Server = defaultService
	if code, err := a.changeProfileVaultLocked(profileVaultForm{Action: "support-patches-on"}); code != http.StatusConflict || err == nil {
		t.Fatalf("support consent was accepted without saved profile sync: %d %v", code, err)
	}
	for _, action := range []string{"enable", "support-patches-on"} {
		if code, err := a.changeProfileVaultLocked(profileVaultForm{Action: action}); code != http.StatusOK || err != nil {
			t.Fatalf("%s: %d %v", action, code, err)
		}
	}
	if !a.profileVaultViewLocked().SupportPatches {
		t.Fatal("support consent was not reflected in the saved profile view")
	}
	if code, err := a.changeProfileVaultLocked(profileVaultForm{Action: "disable"}); code != http.StatusOK || err != nil ||
		a.profileVaultViewLocked().SupportPatches {
		t.Fatalf("disabling profile sync did not revoke support: %d %v", code, err)
	}
}

func TestSupportPatchTransportRejectsInvalidScope(t *testing.T) {
	owner := [32]byte{1}
	remote, err := newProfileVaultTransport(owner[:])
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	profile := strings.Repeat("3", 64)
	archive := []byte("bounded transport fixture")
	for _, tc := range []struct {
		name, profile, reference, etag string
	}{
		{"wrong profile", strings.Repeat("4", 64), remote.reference, profileVaultETag(archive)},
		{"wrong vault", profile, strings.Repeat("5", 64), profileVaultETag(archive)},
		{"bad digest", profile, remote.reference, profileVaultETag([]byte("other payload"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set(profileVaultReference, tc.reference)
				w.Header().Set(supportPatchProfile, tc.profile)
				w.Header().Set("ETag", tc.etag)
				_, _ = w.Write(archive)
			}))
			defer server.Close()
			remote.endpoint, remote.client = server.URL+profileVaultRemotePath, server.Client()
			got, err := remote.getSupportPatch(t.Context(), profile)
			if err == nil || got.archive != nil {
				t.Fatal("transport accepted an unverified delivery")
			}
		})
	}
}

// Run with the public pin and fixture produced by TestFriendDropPatchWriteFixture.
// The poll goes through actual TLS exchange, validation and Managed commits.
func TestSupportPatchWorkerUsesFinalClaim(t *testing.T) {
	fixture := os.Getenv("PLAYER_SYNC_TEST_FRIEND_PATCH_READ")
	if fixture == "" {
		t.Skip("set PLAYER_SYNC_TEST_FRIEND_PATCH_READ and link the fixture's public pin")
	}
	data, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, result string
		revoked      bool
		returned     bool
	}{
		{"accept", "applied", false, true},
		{"server revokes just before claim", "", true, false},
		{"sharing disabled during claim", "retry", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			testSupportPatchClaim(t, data, tc.result, tc.revoked, tc.returned)
		})
	}
}

func testSupportPatchClaim(t *testing.T, data []byte, outcome string, revoked, grant bool) {
	t.Helper()
	a, prior := newFriendDropPatchApp(t)
	scope := a.modManagerScope()
	owner := [32]byte{1}
	remote, err := newProfileVaultTransport(owner[:])
	if err != nil {
		t.Fatal(err)
	}
	defer remote.Close()
	target := supportPatchScope{scope: scope, generation: 1, reference: remote.Reference()}
	a.config.Server = defaultService
	a.config.ProfileVaultEnabled, a.config.SupportPatches = true, true
	a.profileVault.hasOwner, a.profileVault.owner = true, owner
	a.profileVault.generation, a.profileVault.reference = target.generation, target.reference
	a.gameState = "closed"
	if a.suppressed == nil {
		a.suppressed = make(map[string]bool)
	}
	policyPath := filepath.Join(prior.Root, guestPolicyName)
	if err := os.WriteFile(policyPath, []byte("[Multiplayer]\nShareManifestWithHost = true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	id, err := supportPatchProfileID(scope, prior, owner[:])
	if err != nil {
		t.Fatal(err)
	}
	tag := profileVaultETag(data)
	token := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{8}, 32))
	var gets, claims, acks atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(profileVaultReference, target.reference)
		if r.Header.Get("Authorization") != "Bearer "+base64.RawURLEncoding.EncodeToString(remote.capability[:]) ||
			r.Header.Get(supportPatchProfile) != id {
			t.Error("request did not present the matching owner credential and current profile")
			w.WriteHeader(http.StatusNotFound)
			return
		}
		switch r.Method + " " + r.URL.Path {
		case "GET /api/profile-vault/patches":
			gets.Add(1)
			w.Header().Set(supportPatchProfile, id)
			w.Header().Set("Content-Type", "application/octet-stream")
			w.Header().Set("ETag", tag)
			_, _ = w.Write(data)
		case "POST /api/profile-vault/patches/claim":
			claims.Add(1)
			current, _, err := a.readModManagerPointer(r.Context(), scope)
			if err != nil || current.Profile != filepath.Base(filepath.Dir(prior.Root)) || r.Header.Get("If-Match") != tag {
				t.Error("the desktop attempted to commit before acquiring its final lease")
			}
			if revoked && !grant {
				w.WriteHeader(http.StatusConflict)
				return
			}
			if revoked {
				if err := os.WriteFile(policyPath, []byte("[Multiplayer]\nShareManifestWithHost = false\n"), 0600); err != nil {
					t.Error(err)
				}
			}
			w.Header().Set(supportPatchClaim, token)
			w.WriteHeader(http.StatusNoContent)
		case "POST /api/profile-vault/patches/ack":
			acks.Add(1)
			body, _ := io.ReadAll(io.LimitReader(r.Body, 256))
			if string(body) != `{"outcome":"`+outcome+`"}` || r.Header.Get(supportPatchClaim) != token || r.Header.Get("If-Match") != tag {
				t.Error("the receipt was not scoped to the claim and outcome")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	remote.endpoint, remote.client = server.URL+profileVaultRemotePath, server.Client()
	var receipt *supportPatchReceipt
	a.gameOpen = true
	a.checkSupportPatch(t.Context(), owner[:], target, remote, &receipt)
	a.gameOpen = false
	if gets.Load() != 0 {
		t.Fatal("support polling began while the game was open")
	}
	a.checkSupportPatch(context.Background(), owner[:], target, remote, &receipt)
	if gets.Load() != 1 || claims.Load() != 1 || receipt != nil {
		t.Fatalf("delivery did not finish its expected transitions: gets=%d claims=%d pending=%t", gets.Load(), claims.Load(), receipt != nil)
	}
	if !grant {
		if acks.Load() != 0 {
			t.Fatal("the desktop acknowledged a revoked claim")
		}
	} else if acks.Load() != 1 {
		t.Fatalf("delivery did not acknowledge its lease: %d", acks.Load())
	}
	if revoked {
		current, _, err := a.readModManagerPointer(t.Context(), scope)
		if err != nil || current.Profile != filepath.Base(filepath.Dir(prior.Root)) {
			t.Fatal("revoked authority allowed a profile change", err)
		}
		return
	}
	_, expected := friendDropPatchFixtureZIP(t)
	assertFriendDropPatchInstalled(t, a, prior, expected)
}
