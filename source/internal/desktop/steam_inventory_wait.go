package desktop

import (
	"fmt"
	"time"
)

type steamInventoryWait struct {
	since         time.Time
	game          string
	missingReport bool
}

// Check only a guest that has already approved its files and reached the menu.
// The initial clean guest is expected to differ and must still be offered sync.
func (a *App) checkSteamInventoryLocked(s *guestSession, now time.Time) string {
	i := s.steam
	w := &i.inventoryWait
	unknown := len(i.loaded) == 0 || len(i.expected) == 0
	if w.since.IsZero() || w.game != i.game || w.missingReport != unknown {
		*w = steamInventoryWait{now, i.game, unknown}
		a.counters["Steam inventory waits at guest menu"]++
	}
	reason := "loaded plugin mismatch"
	message := "The guest’s loaded plugins differ from the approved session."
	if unknown {
		reason = "inventory unavailable"
		message = "The game bridge has not reported a complete plugin inventory."
	} else {
		seen := make(map[string]bool, len(i.loaded))
		missing, extra := len(i.expected), 0
		for _, hash := range i.loaded {
			if seen[hash] {
				continue
			}
			seen[hash] = true
			if i.expected[hash] {
				missing--
			} else {
				extra++
			}
		}
		message = fmt.Sprintf("Loaded plugins differ from the approved session. Missing builds %d, unexpected builds %d. A different version can count as both.", missing, extra)
	}
	if now.Sub(w.since) < 12*time.Second {
		s.view.Message = message + " Rechecking before joining."
		return ""
	}
	a.rejectSteamInviteOfferLocked(s, message+" Close the guest game, check the selected profile and request a fresh Steam invitation.")
	s.view.Phase = "failed"
	a.counters["Steam guest blocked by "+reason]++
	return "join rejected before handoff, " + reason
}
