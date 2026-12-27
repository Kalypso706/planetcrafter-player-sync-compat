package desktop

import "time"

const (
	steamProofLifetime = 12 * time.Second
	steamGrantLifetime = 5 * time.Second
	steamProofRetry    = time.Second
	steamProofWait     = 25 * time.Second
)

type steamInviteChallenge struct {
	nonce, game string
	expires     int64
	next        time.Time
}

func validSteamProofFrame(f steamInviteFrame, now time.Time) bool {
	return bindingSessionID.MatchString(f.Epoch) && bindingSessionID.MatchString(f.Nonce) &&
		modpackSHA256Pattern.MatchString(f.Target) && modpackSHA256Pattern.MatchString(f.Manifest) &&
		f.Expires <= now.Add(steamProofLifetime+2*time.Second).Unix()
}

func (i *steamInviteState) clearChallenge() {
	if i.challenge.nonce == "" {
		return
	}
	i.challenge = steamInviteChallenge{}
	i.tx = nil
}

func (a *App) queueSteamProofLocked(s *guestSession, game string, now time.Time) string {
	i := s.steam
	if i.hostEpoch == "" || i.manifest == "" || !now.Before(i.deadline) {
		return ""
	}
	if i.proofGame != game {
		i.proofGame, i.proofWait = game, now.Add(steamProofWait)
	}
	if !now.Before(i.proofWait) {
		a.rejectSteamInviteOfferLocked(s, "Player Sync could not verify the invited Steam world. Check that the host is still in that world and ask for a fresh invitation.")
		return "host proof expired"
	}
	if i.challenge.expires <= now.Unix() {
		if i.challenge.nonce != "" {
			a.counters["Steam invitation host proof expired"]++
		}
		i.clearChallenge()
		nonce, err := newFriendID()
		if err != nil {
			a.counters["Steam invitation host challenge creation failed"]++
			return ""
		}
		i.challenge = steamInviteChallenge{
			nonce: nonce, game: game,
			expires: min(i.deadline.Unix(), s.view.ReadyUntil, now.Add(steamProofLifetime).Unix()),
		}
		a.counters["Steam invitation host proof challenges created"]++
	}
	if i.tx == nil && !now.Before(i.challenge.next) {
		i.tx = steamInvitePacket(i.native.Peer, steamInviteFrame{
			Version: steamInviteFrameVersion, Kind: "challenge", ID: i.native.ID,
			Target: i.target, Epoch: i.hostEpoch, Manifest: i.manifest,
			Nonce: i.challenge.nonce, Expires: i.challenge.expires, RequireShare: i.requiresShare,
		})
		i.challenge.next = now.Add(steamProofRetry)
	}
	s.view.Message = "Checking that the Steam host is still in the invited world."
	return ""
}

func (a *App) applySteamProofLocked(s *guestSession, frame steamInviteFrame, game string, proofReady bool, view *steamInviteBridgeView, now time.Time) string {
	i := s.steam
	if !proofReady || i.grantGame != "" || i.challenge.game != game || i.challenge.expires <= now.Unix() ||
		frame.Nonce != i.challenge.nonce || frame.Target != i.target || frame.Epoch != i.hostEpoch ||
		frame.Manifest != i.manifest || frame.RequireShare != i.requiresShare || frame.Expires > i.challenge.expires {
		return "host proof rejected"
	}
	i.clearChallenge()
	if frame.Kind == "stale" {
		a.rejectSteamInviteOfferLocked(s, "The Steam host world or inventory-sharing requirements changed. Ask for a fresh invitation.")
		return "stale invitation rejected"
	}
	i.grantGame = game
	i.grantUntil = min(frame.Expires, s.view.ReadyUntil, now.Add(steamGrantLifetime).Unix())
	settingsNonce := steamInviteSettingsNonce(s)
	if settingsNonce != "" {
		i.grantUntil = min(i.grantUntil, i.settings.offer.Expires)
	}
	view.Decision = &steamInviteDecision{steamInviteNative: i.native, Action: "resume", ProofExpires: i.grantUntil,
		RequireShare: i.requiresShare, SettingsNonce: settingsNonce}
	s.view.Message = "The Steam host verified the invited world. Waiting for Planet Crafter to join."
	return "host proof accepted"
}

func (a *App) answerSteamProofLocked(host *steamInviteHost, peer string, frame steamInviteFrame, loaded []string, now time.Time) (*friendPacket, string) {
	if frame.Target != host.target || frame.Epoch != host.epoch {
		frame.Kind = "stale"
		return steamInvitePacket(peer, frame), "stale host challenge rejected"
	}
	for _, child := range host.peers {
		i := child.steam
		if i.native.Peer != peer || i.native.ID != frame.ID {
			continue
		}
		if !a.sessionScopeLocked(child) || child.view.Phase != "running" ||
			child.view.ReadyUntil <= now.Unix() || frame.Manifest != i.manifest ||
			!steamInviteMatches(loaded, i.expected) {
			return nil, "host challenge rejected"
		}
		if frame.RequireShare != i.requiresShare {
			return nil, "host challenge sharing requirement rejected"
		}
		if a.steamInvitePresence.context.Enforce != i.requiresShare {
			frame.Kind = "stale"
			a.counters["Steam invitation host sharing policy changed"]++
			return steamInvitePacket(peer, frame), "stale host sharing policy rejected"
		}
		frame.Kind = "proof"
		frame.Expires = min(frame.Expires, child.view.ReadyUntil)
		i.tx = steamInvitePacket(peer, frame)
		i.txProofUntil = frame.Expires
		a.counters["Steam invitation host proof replies queued"]++
		return nil, ""
	}
	return nil, "host challenge rejected"
}
