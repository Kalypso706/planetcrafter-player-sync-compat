package desktop

import "time"

const (
	steamGuestRetiredLimit     = 16
	steamGuestReplyNoticeAfter = 12 * time.Second
	steamGuestReplyNotice      = "Steam invitation received. Waiting for the host to reply. Keep the game open. If an earlier request is still waiting, the host can cancel that request in Session details."
	steamGuestSuperseded       = "Planet Crafter connected to a multiplayer world. Player Sync ended the pending Steam invitation and left the game open."
)

type steamGuestTicket struct {
	id      string
	expires time.Time
}

// The previous private stage remains owned by the session until the runtime
// watcher can clean it or a fresh ticket adopts it at the current game's menu.
func (a *App) retireSteamGuestRuntimeLocked(s *guestSession, message, counter string, now time.Time) {
	i := s.steam
	admitted := i.admitted != "" && s.view.Admission != "disconnected"
	a.retireBindingLocked(i.grantGame)
	s.view.Phase, s.view.Admission, s.view.Message = "ended", "", message
	s.view.ReadyUntil = 0
	s.view.RetryPending = false
	s.retryTicket, s.retryMessage = "", ""
	s.launchUntil = time.Time{}
	i.runtimeRetired = true
	i.grantGame, i.grantUntil, i.admitted = "", 0, ""
	i.forget()
	s.cancel()
	a.counters[counter]++
	a.record(event{now.UTC(), "info", "Player Sync", message})
	if admitted {
		a.auditSteamGuestOutcomeLocked("guest disconnected", "info", now)
	}
}

func (a *App) auditSteamGuestOutcomeLocked(code, level string, now time.Time) {
	name := "Temporary session " + code
	a.counters[name]++
	a.record(event{now.UTC(), level, "Player Sync", "Steam invitation " + code + "."})
	a.workflowCaptureLocked(name, now)
}

// A manual client or host start may cancel its pending native ticket before
// a world becomes visible. Acknowledge that retirement before host routing or
// a delayed offer can advance this session.
func (a *App) cancelSteamGuestTicketLocked(s *guestSession, f steamInviteBridgeForm, now time.Time) bool {
	i := s.steam
	if i == nil || s.view.Role != "guest" || !steamInviteCurrentPhase(s.view.Phase) ||
		!a.sessionScopeLocked(s) || !a.currentSteamGameEvidenceLocked(now) ||
		i.originalGame != f.Session || i.self != f.Self || i.resumed ||
		len(f.Cancelled) != 1 || f.Cancelled[0] != i.native.ID {
		return false
	}
	a.rejectSteamInviteOfferLocked(s, "The Steam invitation was cancelled in the game.")
	return true
}

// An invitation held at the main menu cannot take over a world entered in
// the meantime. Keep the current game with its runtime owner.
func (a *App) supersedeSteamGuestAtWorldLocked(s *guestSession, f steamInviteBridgeForm, now time.Time) (*steamInviteDecision, string) {
	i, p := s.steam, f.Context
	if i == nil || s.view.Role != "guest" || !a.sessionScopeLocked(s) || !i.observedMenu ||
		p.Admitted != "" ||
		!a.currentSteamGameEvidenceLocked(now) || i.self != f.Self || i.originalGame != f.Session ||
		!bindingSessionID.MatchString(i.native.ID) || i.native.Connect == "" ||
		f.Pending != nil && *f.Pending != i.native || len(f.Applied) != 0 ||
		i.resumed || i.grantGame != "" || i.grantUntil != 0 || i.admitted != "" || i.proofGame != "" ||
		i.challenge.nonce != "" || i.grantRetries != 0 || s.view.Admission != "" {
		return nil, ""
	}
	switch s.view.Phase {
	case "waiting", "preparing", "reviewing", "syncing", "joining", "ready":
	default:
		return nil, ""
	}
	connected := p.Phase == "connected" && p.World == "other" && bindingSessionID.MatchString(p.Epoch)
	baseWorld := s.preparation == nil && !s.stage.launched && a.runtimeRoot == ""
	if !connected || !baseWorld {
		return nil, ""
	}
	var cancel *steamInviteDecision
	if f.Pending != nil {
		cancel = &steamInviteDecision{steamInviteNative: *f.Pending, Action: "cancel"}
	}
	s.view.RetryPending = false
	s.retryTicket, s.retryMessage = "", ""
	a.rejectSteamInviteOfferLocked(s, steamGuestSuperseded)
	a.counters["Steam guest invitations superseded by connected world"]++
	a.record(event{now.UTC(), "info", "Player Sync", steamGuestSuperseded})
	a.workflowCaptureLocked("Steam guest invitations superseded by connected world", now)
	return cancel, "guest invitation superseded by connected world"
}

// A menu report must belong to the process that consumed the earlier grant.
// Loading, reconnecting and a different game's reports never end an active
// guest to make room for a newer ticket.
func (a *App) finishSteamGuestAtMenuLocked(s *guestSession, f steamInviteBridgeForm, now time.Time) {
	i := s.steam
	if s.view.Phase != "running" || !i.resumed || f.Context.Phase != "menu" ||
		i.grantGame != f.Session || i.self != f.Self {
		return
	}
	if i.admitted != "" {
		if s.view.Admission != "disconnected" {
			a.auditSteamGuestOutcomeLocked("guest disconnected", "info", now)
		}
		s.view.Phase, s.view.Admission = "ended", "disconnected"
		s.view.ReturnedToMenu = a.sessionScopeLocked(s)
		s.view.Message = "Planet Crafter left the invited world. Accept a fresh invitation from Steam to reconnect."
		a.counters["Steam guests returned to menu after disconnect"]++
	} else {
		if !i.joinObserved && (i.nativeJoinAt.IsZero() || now.Sub(i.nativeJoinAt) < 15*time.Second) {
			return
		}
		s.view.Phase, s.view.Admission = "failed", "unconfirmed"
		s.view.Message = steamInviteMenuFailure
		i.failedAtMenu = true
		a.counters["Steam guests returned to menu without joining"]++
		a.auditSteamGuestOutcomeLocked("game returned to menu without joining", "warn", now)
	}
	s.view.ReadyUntil = 0
	i.forget()
	s.cancel()
}

func (a *App) deferSteamGuestRetryLocked(s *guestSession, ticket string) string {
	if s == nil || s.retryTicket == ticket {
		return ""
	}
	s.retryTicket, s.retryMessage = ticket, s.view.Message
	s.view.RetryPending = true
	a.reconcileGuestPackageRecoveryLocked()
	s.view.Message = "A new Steam invitation is waiting while Player Sync finishes the previous attempt."
	a.counters["Steam guest retries deferred"]++
	return "retry waiting for previous attempt"
}

func (a *App) startSteamGuestRetryLocked(previous *guestSession, f steamInviteBridgeForm, now time.Time) (*guestSession, *steamInviteDecision, string) {
	pending := *f.Pending
	cancel := &steamInviteDecision{steamInviteNative: pending, Action: "cancel"}
	if a.hostLaunchActiveLocked() {
		return nil, nil, ""
	}
	var retained sessionStage
	var prepared *guestPreparationRuntime
	var retired []steamGuestTicket
	if previous != nil {
		if previous.steam != nil && previous.view.Role == "guest" {
			if pending.ID == previous.steam.native.ID {
				return nil, cancel, ""
			}
			if cleanup, expired := steamInviteSettingsCleanupPending(previous, f, now); cleanup {
				if expired {
					previous.view.RetryPending = false
					previous.retryTicket, previous.retryMessage = "", ""
					previous.view.Message = "Player Sync could not verify restoration of the previous invitation’s temporary settings. Close Planet Crafter before accepting a fresh invitation."
					return nil, cancel, "Steam guest retry rejected while previous settings remain unverified"
				}
				return nil, nil, a.deferSteamGuestRetryLocked(previous, pending.ID)
			}
			for _, old := range previous.steam.retiredTickets {
				if !now.Before(old.expires) {
					continue
				}
				if pending.ID == old.id {
					return nil, cancel, "retired guest ticket rejected"
				}
				retired = append(retired, old)
			}
			expires := previous.steam.receivedAt.Add(steamInviteLifetime)
			if previous.steam.native.ID != "" && now.Before(expires) {
				if len(retired) >= steamGuestRetiredLimit {
					return nil, nil, a.deferSteamGuestRetryLocked(previous, pending.ID)
				}
				retired = append(retired, steamGuestTicket{previous.steam.native.ID, expires})
			}
			if previous.steam.resumed && f.Context.Phase != "menu" {
				return nil, nil, a.deferSteamGuestRetryLocked(previous, pending.ID)
			}
		}
		if !previous.workerDone || previous.revalidating || previous.cleaning || now.Before(previous.launchUntil) {
			return nil, nil, a.deferSteamGuestRetryLocked(previous, pending.ID)
		}
		if a.runtimeRoot != "" {
			if previous.view.Role != "guest" || previous.root != a.config.Root ||
				previous.manager != selectedManager(a.config, previous.root) || f.Context.Phase != "menu" {
				return nil, nil, a.deferSteamGuestRetryLocked(previous, pending.ID)
			}
			if previous.steam == nil {
				p := previous.preparation
				if p == nil || !p.menuVerified || p.game != f.Session || p.self != f.Self ||
					!a.sessionScopeLocked(previous) || previous.view.Phase != "running" {
					return nil, cancel, "prepared guest identity rejected"
				}
			} else {
				i := previous.steam
				if i.self != f.Self {
					return nil, cancel, "identity rejected"
				}
				if i.game != f.Session && (!i.runtimeRetired || len(f.Loaded) == 0) {
					return nil, nil, a.deferSteamGuestRetryLocked(previous, pending.ID)
				}
			}
			switch {
			case previous.retainedStage.Root == a.runtimeRoot && previous.stage.Root == "":
				retained = previous.retainedStage
			case previous.stage.Root == a.runtimeRoot && previous.retainedStage.Root == "":
				retained = previous.stage
			default:
				// Cleanup retains ownership until an unused candidate is
				// removed. Never orphan either private stage during retry.
				return nil, nil, a.deferSteamGuestRetryLocked(previous, pending.ID)
			}
			if p := previous.preparation; p != nil && retained.launched &&
				p.game == f.Session && p.self == f.Self {
				prepared = p
			}
		} else if previous.stage.Root != "" || previous.retainedStage.Root != "" {
			return nil, nil, a.deferSteamGuestRetryLocked(previous, pending.ID)
		}
	} else if a.runtimeRoot != "" {
		return nil, nil, ""
	}
	if a.steamSuggestionDeploymentBlockedLocked("Steam guest invitations", now) != nil {
		return nil, nil, steamSuggestionsDeferred
	}
	next, err := a.allocateSteamInviteLocked("guest", "waiting", "Checking the Steam invitation with the host.", now)
	if err != nil {
		return nil, cancel, "request rejected"
	}
	next.steam.native, next.steam.self, next.steam.originalGame = pending, f.Self, f.Session
	next.steam.target, next.steam.receivedAt = syncDigest([]byte(pending.Connect)), now
	next.steam.retiredTickets = retired
	if prepared != nil {
		next.stage = retained
		next.preparation, next.shareManifest = prepared, previous.shareManifest
	} else {
		next.retainedStage = retained
	}
	if previous != nil {
		previous.cancel()
	}
	if retained.Root != "" {
		previous.stage, previous.retainedStage = sessionStage{}, sessionStage{}
		if prepared != nil {
			a.counters["Prepared guest runtime adopted"]++
			return next, nil, "prepared guest runtime adopted"
		}
		a.counters["Steam guest retry retained running stage"]++
	}
	if previous != nil && previous.steam != nil && previous.view.Role == "guest" {
		a.counters["Steam guest retry fresh tickets accepted"]++
		return next, nil, "guest retry received"
	}
	return next, nil, "received"
}

// Discard the expired grant and obtain a new nonce only when the bridge
// explicitly proves the original permission was never used. Never replay a
// previously issued decision or extend the invitation/receipt deadlines.
func (a *App) retryUnconsumedSteamGrantLocked(s *guestSession, f steamInviteBridgeForm, matchingPending bool, now time.Time) bool {
	i := s.steam
	if i.grantRetries != 0 || len(f.Applied) != 0 || len(f.Cancelled) != 0 ||
		!now.Before(i.deadline) || s.view.ReadyUntil <= now.Unix() {
		return false
	}
	if !matchingPending {
		return false
	}
	i.grantGame, i.grantUntil = "", 0
	i.grantRetries++
	i.clearChallenge()
	a.counters["Steam unconsumed grants retried"]++
	return true
}
