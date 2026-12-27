package service

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"planetcrafter-player-sync/internal/repair"
	"planetcrafter-player-sync/internal/suggestions"
)

func getSuggestions(t *testing.T, s *Service) []suggestions.Offer {
	t.Helper()
	w := request(t, s.PublicHandler(), "GET", "/api/suggestions", "", "", "")
	statusCode(t, w, http.StatusOK)
	var offers []suggestions.Offer
	if w.Body.Len() > suggestions.MaxResponseBytes || json.Unmarshal(w.Body.Bytes(), &offers) != nil {
		t.Fatal("invalid suggestion response")
	}
	return offers
}

func TestSuggestionCatalogueSurvivesRestartAndFollowsRevocation(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{StateDir: t.TempDir(), PublicKey: pub, AdminToken: testToken}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if offers := getSuggestions(t, s); !slices.Equal(offers, []suggestions.Offer{suggestions.Viewer()}) {
		t.Fatalf("new service offers %+v", offers)
	}
	statusCode(t, request(t, s.PublicHandler(), "POST", "/api/suggestions", "{}", testToken, ""), http.StatusMethodNotAllowed)
	p, err := repair.Sign(repair.Patch{ID: "fix-npc", Mod: "NPC.dll", Version: "1.0.0", Notes: "Test repair"},
		[]byte("MZ original"), []byte("MZ changed"), priv)
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(publication{Patch: p})
	if err != nil {
		t.Fatal(err)
	}
	statusCode(t, request(t, s.Handler(), "POST", "/api/patches", string(body), testToken, ""), http.StatusCreated)
	reference, err := suggestions.Patch(p)
	if err != nil {
		t.Fatal(err)
	}
	want := []suggestions.Offer{suggestions.Viewer(), reference}
	if offers := getSuggestions(t, s); !slices.Equal(offers, want) {
		t.Fatalf("after publication %+v", offers)
	}
	restarted, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if offers := getSuggestions(t, restarted); !slices.Equal(offers, want) {
		t.Fatalf("after restart %+v", offers)
	}
	statusCode(t, request(t, restarted.Handler(), "POST", "/api/patches/fix-npc/revoke", `{"reason":"Superseded"}`, testToken, ""), http.StatusNoContent)
	if offers := getSuggestions(t, restarted); !slices.Equal(offers, want[:1]) {
		t.Fatalf("after revocation %+v", offers)
	}
	if got := restarted.suggestions.requests.Load(); got != 2 {
		t.Fatalf("suggestion reads = %d, want 2", got)
	}
}

func TestSuggestionCatalogueBoundsAndRejectsBadStoredPatches(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	opts := Options{StateDir: t.TempDir(), PublicKey: pub}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	state := snapshot{}
	for i := range suggestions.MaxOffers {
		id := fmt.Sprintf("fix-%02d", i)
		p, err := repair.Sign(repair.Patch{ID: id, Mod: "NPC.dll", Version: "1.0.0"},
			[]byte("MZ original"), []byte("MZ changed"), priv)
		if err != nil {
			t.Fatal(err)
		}
		state.Patches = append(state.Patches, Listing{Patch: p, Status: "active"})
	}
	forged := state.Patches[0]
	forged.Patch.ID = "forged"
	duplicate := state.Patches[0]
	// Retain one more legitimate entry than the feed can return.
	extra, err := repair.Sign(repair.Patch{ID: "extra", Mod: "NPC.dll", Version: "1.0.0"},
		[]byte("MZ original"), []byte("MZ changed"), priv)
	if err != nil {
		t.Fatal(err)
	}
	state.Patches = append(state.Patches, forged, duplicate, Listing{Patch: extra, Status: "active"})
	if err := s.saveLocked(state, true); err != nil {
		t.Fatal(err)
	}
	restarted, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	offers := getSuggestions(t, restarted)
	if len(offers) != suggestions.MaxOffers || offers[0] != suggestions.Viewer() || offers[1].ID != "extra" {
		t.Fatalf("unexpected bounded feed length %d", len(offers))
	}
	for _, offer := range offers {
		if offer.ID == "forged" || offer.ID == duplicate.Patch.ID {
			t.Fatalf("unverified or ambiguous patch selected: %s", offer.ID)
		}
	}
	if omitted, rejected := restarted.suggestions.omitted.Load(), restarted.suggestions.rejected.Load(); omitted != 1 || rejected != 2 {
		t.Fatalf("omitted = %d, rejected = %d", omitted, rejected)
	}
}
