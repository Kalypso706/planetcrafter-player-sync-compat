package service

import (
	"encoding/json"
	"log"
	"net/http"
	"sync/atomic"

	"planetcrafter-player-sync/internal/repair"
	"planetcrafter-player-sync/internal/suggestions"
)

type suggestionCatalogue struct {
	// The service mutex protects the verified map and published snapshot.
	verified map[string]suggestions.Offer
	offers   []suggestions.Offer
	requests atomic.Uint64
	failures atomic.Uint64
	rejected atomic.Uint64
	omitted  atomic.Uint64
}

// Recover references from the persisted repair catalogue. Verify once here
// and at normal publication so public reads never verify binary deltas.
func (s *Service) loadSuggestions() {
	s.suggestions.verified = make(map[string]suggestions.Offer)
	seen := make(map[string]bool)
	for _, row := range s.state.Patches {
		if row.Status != "active" {
			continue
		}
		id := row.Patch.ID
		if seen[id] {
			delete(s.suggestions.verified, id)
			s.suggestions.rejected.Add(1)
			log.Printf("event=suggestion_rejected reason=duplicate_patch id=%q", id)
			continue
		}
		seen[id] = true
		if err := repair.Verify(row.Patch, s.options.PublicKey); err != nil {
			s.suggestions.rejected.Add(1)
			log.Printf("event=suggestion_rejected reason=patch_verification id=%q", id)
			continue
		}
		s.rememberPatchSuggestionLocked(row.Patch)
	}
	s.refreshSuggestionsLocked()
}

func (s *Service) rememberPatchSuggestionLocked(patch repair.Patch) {
	offer, err := suggestions.Patch(patch)
	if err != nil {
		s.suggestions.rejected.Add(1)
		log.Printf("event=suggestion_rejected reason=offer_metadata id=%q", patch.ID)
		return
	}
	s.suggestions.verified[patch.ID] = offer
}

func (s *Service) refreshSuggestionsLocked() {
	offers := []suggestions.Offer{suggestions.Viewer()}
	// Prefer recently published repairs when the bounded feed is full.
	for i := len(s.state.Patches) - 1; i >= 0 && len(offers) < suggestions.MaxOffers; i-- {
		row := s.state.Patches[i]
		if offer, ok := s.suggestions.verified[row.Patch.ID]; row.Status == "active" && ok {
			offers = append(offers, offer)
		}
	}
	omitted := uint64(len(s.suggestions.verified) - (len(offers) - 1))
	if previous := s.suggestions.omitted.Swap(omitted); omitted > 0 && previous != omitted {
		log.Printf("event=suggestion_feed_limit omitted=%d", omitted)
	}
	s.suggestions.offers = offers
}

func (s *Service) listSuggestions(w http.ResponseWriter, r *http.Request) {
	s.suggestions.requests.Add(1)
	s.mu.Lock()
	offers := s.suggestions.offers
	s.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if err := json.NewEncoder(w).Encode(offers); err != nil {
		s.suggestions.failures.Add(1)
		log.Print("event=suggestion_feed_failed reason=response_write")
	}
}

func (c *suggestionCatalogue) status() map[string]uint64 {
	return map[string]uint64{
		"requests": c.requests.Load(),
		"failures": c.failures.Load(),
		"rejected": c.rejected.Load(),
		"omitted":  c.omitted.Load(),
	}
}
