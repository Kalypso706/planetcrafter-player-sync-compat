package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"
)

const steamSharingWait = 12 * time.Second

var errSteamSharingChanged = errors.New("The Steam host’s inventory-sharing requirements changed. Ask for a fresh invitation.")
var errSteamGuestSharing = errors.New("The game did not confirm this invitation’s temporary inventory sharing. Check Player Sync and use a fresh Steam invitation.")
var errSteamGuestSharingDisabled = errors.New("This host requires inventory sharing. Enable Share mod inventory when joining in F7 Session compatibility, then accept a fresh invitation.")

// A missing or null flag cannot stand in for an explicit false from the bridge.
func (c *steamInviteContext) UnmarshalJSON(raw []byte) error {
	type fields steamInviteContext
	wire := struct {
		*fields
		Enforce *bool `json:"enforce"`
		Share   *bool `json:"share"`
	}{fields: (*fields)(c)}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&wire); err != nil {
		return err
	}
	c.policyKnown = wire.Enforce != nil && wire.Share != nil
	if c.policyKnown {
		c.Enforce, c.Share = *wire.Enforce, *wire.Share
	}
	return nil
}

func steamFramePolicyKnown(raw []byte) bool {
	var wire struct {
		RequireShare *bool `json:"requireShare"`
	}
	return json.Unmarshal(raw, &wire) == nil && wire.RequireShare != nil
}

// Guard the bytes-and-sharing fast path with the same game session that
// accepted the invitation. A stale binding or another process's consent
// cannot authorize reuse.
func (a *App) steamGuestSharingAvailable(s *guestSession, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.sessionScopeLocked(s) {
		return false
	}
	if !s.steam.requiresShare {
		return true
	}
	share, known := a.currentSteamGuestSharingLocked(s, now)
	return known && share
}

func (a *App) currentSteamGuestSharingLocked(s *guestSession, now time.Time) (share, known bool) {
	p := a.steamInvitePresence
	known = a.gameOpen && p.root == a.runtimeRootLocked() && p.session != "" && p.self == s.steam.self &&
		p.session == s.steam.game && p.session == a.bindings.Session && !a.bindings.Stale &&
		!p.polled.IsZero() && now.Sub(p.polled) < steamInvitePollMaxAge
	return known && p.context.Share, known
}

func (a *App) verifySteamHostSharing(s *guestSession) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.sessionScopeLocked(s) {
		return errGuestSessionChanged
	}
	if a.steamInvitePresence.context.Enforce != s.steam.requiresShare {
		a.counters["Steam invitation host sharing policy changed"]++
		return errSteamSharingChanged
	}
	return nil
}

func (a *App) checkSteamGuestSharingLocked(s *guestSession, sharingReady bool, now time.Time) string {
	i := s.steam
	if sharingReady {
		if !i.sharingWait.IsZero() {
			a.counters["Steam invitation sharing verified"]++
			i.sharingWait = time.Time{}
		}
		return ""
	}
	if i.sharingWait.IsZero() {
		i.sharingWait = now
		a.counters["Steam invitation waiting for matching sharing"]++
	}
	if now.Sub(i.sharingWait) < steamSharingWait && i.grantGame == "" {
		s.view.Message = "Waiting for Planet Crafter to report the inventory sharing setting for this invitation."
		return ""
	}
	a.counters["Steam invitation required sharing unavailable"]++
	a.rejectSteamInviteOfferLocked(s, errSteamGuestSharing.Error())
	return "required sharing unavailable"
}
