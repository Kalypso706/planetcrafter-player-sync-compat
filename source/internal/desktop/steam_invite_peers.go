package desktop

import (
	"context"
	"errors"
	"slices"
	"time"
)

const (
	steamHostPeerLimit    = 4
	steamHostRetiredLimit = steamHostPeerLimit * 4
)

// A host listener owns one game world. Each guest owns an independent
// request, approval, offer, transfer and receipt.
type steamInviteHost struct {
	epoch        string
	target       string
	paused       bool
	peers        []*guestSession
	nextTX       int
	retired      []steamRetiredRequest
	replacements map[string]steamRetiredRequest
	preparation  *steamHostPreparation
}

type steamRetiredRequest struct {
	peer, id string
	expires  time.Time
}

type steamHostPeerView struct {
	Generation string `json:"generation"`
	Peer       string `json:"peer"`
	Phase      string `json:"phase"`
	Message    string `json:"message,omitempty"`
}

// Caller holds a.mu. A fresh positive world observation is required to open
// the listener. Opening it does not inspect files or contact a relay.
func (a *App) ensureSteamHostLocked(p steamInvitePresence, now time.Time) (*guestSession, error) {
	if p.context.Phase != "hosting" || p.context.Epoch == "" || p.context.Target == "" ||
		!friendSteamID(p.self) || a.steamInviteBridgeStatusLocked(now) != "ready" {
		return nil, errors.New("Player Sync could not verify the current host world")
	}
	current := a.guestSession
	if current != nil && current.steam != nil && current.steam.host != nil &&
		p.root == current.root && p.session == current.steam.originalGame &&
		p.context.Epoch == current.steam.host.epoch && p.context.Target == current.steam.host.target &&
		p.self == current.steam.self {
		if current.steam.host.paused {
			return nil, errors.New("Steam invitations were paused for this world")
		}
		if a.sessionScopeLocked(current) && current.view.Phase == "steamWaiting" {
			return current, nil
		}
	}
	s, err := a.newSteamInviteLocked("host", "steamWaiting",
		"Your world is ready for guests.", now)
	if err != nil {
		return nil, err
	}
	s.cancel()
	s.ctx, s.cancel = context.WithCancel(a.sessionParent)
	s.steam.self, s.steam.originalGame = p.self, p.session
	s.steam.host = &steamInviteHost{epoch: p.context.Epoch, target: p.context.Target}
	s.view.Expires = 0
	a.counters["Steam host listeners armed"]++
	a.record(event{now.UTC(), "info", "Player Sync", "Steam invitations are ready for the current host world."})
	return s, nil
}

// Caller holds a.mu. Use the newest authenticated report from this exact
// listening world. The join code is never part of the host's desktop status.
func (a *App) preflightHostConnectLocked(root string, now time.Time) (code, epoch string, err error) {
	p, s := a.steamInvitePresence, a.guestSession
	if s == nil || s.steam == nil || s.steam.host == nil ||
		s.view.Phase != "steamWaiting" || s.steam.host.paused || !a.sessionScopeLocked(s) ||
		p.root != root || s.root != root || p.session != s.steam.originalGame || p.self != s.steam.self ||
		p.context.Phase != "hosting" || p.context.Epoch != s.steam.host.epoch ||
		p.context.Target != s.steam.host.target || p.context.Connect == "" ||
		a.steamInviteBridgeStatusLocked(now) != "ready" {
		return "", "", errors.New("Open the host world and wait for its Player Sync bridge before inviting guests.")
	}
	return p.context.Connect, p.context.Epoch, nil
}

func (a *App) expireSteamHostPresenceLocked(now time.Time) {
	s := a.guestSession
	if s == nil || s.steam == nil || s.steam.host == nil || s.view.Phase != "steamWaiting" {
		return
	}
	p := a.steamInvitePresence
	host := s.steam.host
	if !a.sessionScopeLocked(s) || !a.gameOpen || a.runtimeRoot != "" ||
		p.root != s.root || now.Sub(p.polled) >= steamInvitePollMaxAge ||
		a.bindings.Stale || a.bindings.Session != s.steam.originalGame ||
		p.session != s.steam.originalGame || p.self != s.steam.self ||
		p.context.Epoch != host.epoch ||
		(p.context.Phase != "loading" && p.context.Phase != "hosting") ||
		(p.context.Phase == "hosting" && p.context.Target != host.target) {
		a.stopSteamHostLocked(s, "The active host world or invitation bridge changed.", now, false)
		return
	}
	a.pruneSteamHostPeersLocked(host, now)
}

func (a *App) stopSteamHostLocked(s *guestSession, message string, now time.Time, pause bool) {
	s.steam.host.paused = pause
	a.retireSteamHostPreparationLocked(s.steam.host)
	s.view.Phase, s.view.Message = "ended", message
	s.view.ReadyUntil = 0
	for _, child := range s.steam.host.peers {
		if steamInviteCurrentPhase(child.view.Phase) {
			a.stopSteamHostPeerLocked(child, message, now)
		}
	}
	s.cancel()
	a.counters["Steam host listeners disarmed"]++
	a.record(event{now.UTC(), "info", "Player Sync", message})
}

func (a *App) stopSteamHostPeerLocked(child *guestSession, message string, now time.Time) {
	child.view.Phase, child.view.Message = "ended", message
	child.view.ReadyUntil = 0
	child.steam.forget()
	child.cancel()
	a.counters["Steam host requests ended"]++
	a.record(event{now.UTC(), "info", "Player Sync", message})
}

func (a *App) pruneSteamHostPeersLocked(host *steamInviteHost, now time.Time) {
	host.retired = slices.DeleteFunc(host.retired, func(r steamRetiredRequest) bool {
		return !now.Before(r.expires)
	})
	for peer, replacement := range host.replacements {
		if !now.Before(replacement.expires) {
			delete(host.replacements, peer)
			a.counters["Steam host replacement tickets expired"]++
		}
	}
	peers := host.peers[:0]
	for _, child := range host.peers {
		expired := child.ctx.Err() != nil ||
			(child.view.Phase != "running" && !now.Before(child.steam.deadline))
		if expired && steamInviteCurrentPhase(child.view.Phase) {
			a.stopSteamHostPeerLocked(child, "The guest’s Steam invitation expired.", now)
		}
		// Keep a completed request until its hello expires. A retry in
		// flight must never reopen a declined or completed request.
		if child.workerDone && !steamInviteCurrentPhase(child.view.Phase) &&
			!now.Before(child.steam.helloExpires) {
			if child.steam.hostUnavailable && child.steam.tx != nil {
				a.counters["Steam host preparation failure replies expired"]++
			}
			continue
		}
		peers = append(peers, child)
	}
	clear(host.peers[len(peers):])
	host.peers = peers
}

func (a *App) pollSteamHostLocked(h packExchangeHTTP, s *guestSession, f steamInviteBridgeForm, view steamInviteBridgeView, now time.Time) (steamInviteBridgeView, string) {
	host := s.steam.host
	view.HostActive = true
	event := ""
	var response *friendPacket
	if f.Pending != nil {
		view.Decision = &steamInviteDecision{steamInviteNative: *f.Pending, Action: "cancel"}
		event = "request rejected"
	}
	for _, child := range host.peers {
		if steamInviteCurrentPhase(child.view.Phase) {
			child.steam.loaded, child.steam.game, child.steam.heartbeat = f.Loaded, f.Session, now
		}
		if child.steam.tx == nil {
			continue
		}
		acknowledged := len(f.Ack) == 1 && f.Ack[0] == child.steam.tx.ID
		failureExpired := child.steam.hostUnavailable && child.steam.deadline.Unix() <= now.Unix()
		if acknowledged || failureExpired || (child.steam.txProofUntil != 0 && child.steam.txProofUntil <= now.Unix()) {
			if child.steam.hostUnavailable {
				if acknowledged {
					a.counters["Steam host preparation failure replies acknowledged"]++
				} else {
					a.counters["Steam host preparation failure replies expired"]++
				}
			}
			child.steam.tx = nil
			child.steam.txProofUntil = 0
		}
	}
	nativePrepare := false
	if len(f.RX) == 1 {
		reply, handled := a.steamHostPrepareRequestLocked(s, f.RX[0], f.Loaded, now)
		nativePrepare = handled
		if reply != nil {
			view.TX = append(view.TX, *reply)
			return view, event
		}
	}
	if len(f.RX) == 1 && !nativePrepare {
		frame, ok := decodeSteamInviteFrame(f.RX[0], now)
		if !ok && frame.Version > 0 && frame.Version != steamInviteFrameVersion {
			a.counters["Steam invitation peer versions rejected"]++
			if s.view.Message != steamInviteUpgrade {
				s.view.Message = steamInviteUpgrade
				event = "peer upgrade required"
			}
		} else if !ok {
			event = "frame rejected"
		} else if frame.Kind == "challenge" {
			response, event = a.answerSteamProofLocked(host, f.RX[0].Peer, frame, f.Loaded, now)
		} else if frame.Kind != "hello" {
			event = "frame rejected"
		} else if frame.Target != host.target {
			frame.Kind, frame.Target = "stale", ""
			response = steamInvitePacket(f.RX[0].Peer, frame)
			event = "stale invitation rejected"
		} else {
			outcome := a.receiveSteamHostPeerLocked(h, s, f.RX[0].Peer, frame, f.Loaded, now)
			if outcome == steamSuggestionsDeferred {
				view.SuggestionsDeferred = true
			} else if outcome != "" {
				event = outcome
			}
		}
	}
	// The game accepts one packet per poll. Advance even if a packet
	// failed to send so that one guest cannot starve another.
	for n := len(host.peers); n > 0; n-- {
		index := host.nextTX % len(host.peers)
		host.nextTX = (index + 1) % len(host.peers)
		if tx := host.peers[index].steam.tx; tx != nil {
			invite := host.peers[index].steam
			if (invite.offer != nil || invite.txProofUntil != 0) &&
				a.steamInvitePresence.context.Enforce != invite.requiresShare {
				invite.offer, invite.tx, invite.txProofUntil = nil, nil, 0
				a.counters["Steam invitation host sharing policy changed"]++
				if event == "" {
					event = "stale host sharing policy rejected"
				}
				continue
			}
			invite.lastProofUntil = max(invite.lastProofUntil, invite.txProofUntil)
			view.TX = append(view.TX, *tx)
			break
		}
	}
	if len(view.TX) == 0 && response != nil {
		view.TX = append(view.TX, *response)
	}
	return view, event
}

func (a *App) steamHostUnclaimedOfferLocked(child *guestSession, now time.Time) bool {
	i, presence := child.steam, a.steamInvitePresence
	if i == nil || i.parent == nil || i.parent.steam == nil || i.parent.steam.host == nil ||
		child.view.Role != "host" || child.view.Phase != "waiting" || child.workerDone ||
		i.hostAnswerClaimed || child.view.ReadyUntil != 0 || i.txProofUntil != 0 || i.lastProofUntil != 0 ||
		!a.sessionScopeLocked(child) || !a.sessionScopeLocked(i.parent) ||
		i.parent.view.Phase != "steamWaiting" || !now.Before(i.deadline) ||
		!friendSteamID(i.native.Peer) || !bindingSessionID.MatchString(i.native.ID) {
		return false
	}
	host, frame := i.parent.steam.host, i.offer
	return frame != nil && frame.Kind == "offer" && frame.ID == i.native.ID &&
		frame.Target == i.target && frame.Epoch == i.hostEpoch && frame.Manifest == i.manifest &&
		frame.RequireShare == i.requiresShare && frame.Expires > now.Unix() &&
		!host.paused && i.target == host.target && i.hostEpoch == host.epoch &&
		presence.root == child.root && presence.session == i.originalGame && presence.self == i.self &&
		presence.context.World == "hosting" && presence.context.Phase == "hosting" &&
		presence.context.Target == host.target && presence.context.Epoch == host.epoch &&
		presence.context.Enforce == i.requiresShare && a.steamInviteBridgeStatusLocked(now) == "ready"
}

// Both accepting the relay answer and retiring the waiting peer take App.mu.
// The winning operation owns the handoff until this worker finishes.
func (a *App) claimSteamHostAnswerLocked(ctx context.Context, child *guestSession, now time.Time) error {
	if ctx.Err() != nil || !a.steamHostUnclaimedOfferLocked(child, now) {
		a.counters["Steam host answers rejected after scope change"]++
		a.record(event{now.UTC(), "warn", "Player Sync", "The Steam offer changed before it could start transferring files."})
		return errGuestSessionChanged
	}
	child.steam.hostAnswerClaimed = true
	child.steam.offer, child.steam.tx = nil, nil
	a.counters["Steam host answers claimed"]++
	a.record(event{now.UTC(), "info", "Player Sync", "The host accepted the Steam guest’s reply and reserved its transfer."})
	return nil
}

func (a *App) receiveSteamHostPeerLocked(h packExchangeHTTP, parent *guestSession, peer string, frame steamInviteFrame, loaded []string, now time.Time) string {
	host := parent.steam.host
	if !friendSteamID(peer) || peer == parent.steam.self ||
		!bindingSessionID.MatchString(frame.ID) || frame.Kind != "hello" ||
		frame.Target != host.target || frame.Expires <= now.Unix() ||
		!a.sessionScopeLocked(parent) || parent.view.Phase != "steamWaiting" || host.paused {
		return "peer authorization rejected"
	}
	known := slices.ContainsFunc(host.peers, func(child *guestSession) bool {
		return child.steam.native.Peer == peer && child.steam.native.ID == frame.ID
	})
	if !known && a.steamSuggestionDeploymentBlockedLocked("Steam host requests", now) != nil {
		return steamSuggestionsDeferred
	}
	for _, old := range host.retired {
		if old.peer == peer && old.id == frame.ID {
			a.counters["Steam retired host requests replayed"]++
			return "retired host request rejected"
		}
	}
	expiry := time.Unix(frame.Expires, 0)
	replacement, replacing := host.replacements[peer]
	if replacing && (frame.ID != replacement.id || !expiry.Equal(replacement.expires)) {
		if frame.ID == replacement.id || !expiry.After(replacement.expires) {
			a.counters["Steam older host replacement tickets rejected"]++
			return "older host replacement ticket rejected"
		}
		if len(host.retired) >= steamHostRetiredLimit {
			a.counters["Steam host retired request limit reached"]++
			return "host retired request limit reached"
		}
		host.retired = append(host.retired, replacement)
		host.replacements[peer] = steamRetiredRequest{peer, frame.ID, expiry}
		a.counters["Steam host replacement tickets renewed"]++
		a.record(event{now.UTC(), "info", "Player Sync", "A newer Steam ticket superseded the pending retry."})
	}
	retire := -1
	for index, child := range host.peers {
		if child.steam.native.Peer != peer {
			continue
		}
		if child.steam.native.ID == frame.ID {
			if !expiry.Equal(child.steam.helloExpires) {
				a.counters["Steam altered host tickets rejected"]++
				return "altered host ticket rejected"
			}
			if child.steam.offer != nil && child.steam.tx == nil {
				child.steam.tx = steamInvitePacket(peer, *child.steam.offer)
			}
			if child.steam.hostUnavailable && child.steam.target == frame.Target {
				a.queueSteamHostUnavailableLocked(child, now)
			}
			return ""
		}
		if expiry.Before(child.steam.helloExpires) {
			a.counters["Steam older host tickets rejected"]++
			return "older host ticket rejected"
		}
		if steamInviteCurrentPhase(child.view.Phase) || !child.workerDone ||
			child.steam.lastProofUntil > now.Unix() {
			if !replacing && expiry.After(child.steam.helloExpires) && a.steamHostUnclaimedOfferLocked(child, now) {
				if len(host.retired) >= steamHostRetiredLimit {
					a.counters["Steam host retired request limit reached"]++
					return "host retired request limit reached"
				}
				if host.replacements == nil {
					host.replacements = make(map[string]steamRetiredRequest)
				}
				host.replacements[peer] = steamRetiredRequest{peer, frame.ID, expiry}
				host.retired = append(host.retired, steamRetiredRequest{peer, child.steam.native.ID, child.steam.helloExpires})
				a.stopSteamHostPeerLocked(child, "A fresh Steam ticket replaced the unanswered offer.", now)
				a.counters["Steam unanswered host offers superseded"]++
				return "unanswered host offer superseded"
			}
			return "peer already pending"
		}
		if !replacing && len(host.retired) >= steamHostRetiredLimit {
			a.counters["Steam host retired request limit reached"]++
			return "host retired request limit reached"
		}
		retire = index
	}
	if retire < 0 && len(host.peers) >= steamHostPeerLimit {
		return "host peer limit reached"
	}
	generation, err := newFriendID()
	if err != nil {
		return "request rejected"
	}
	if retire >= 0 {
		old := host.peers[retire].steam
		if !replacing {
			host.retired = append(host.retired, steamRetiredRequest{peer, old.native.ID, old.helloExpires})
		}
		host.peers = slices.Delete(host.peers, retire, retire+1)
		a.counters["Steam host requests retired for fresh tickets"]++
	}
	if replacing {
		delete(host.replacements, peer)
	}
	deadline := minTime(now.Add(steamInviteLifetime), expiry)
	ctx, cancel := context.WithTimeout(parent.ctx, sessionLifetime)
	child := &guestSession{
		root: parent.root, manager: parent.manager, owner: parent.owner,
		ctx: ctx, cancel: cancel, workerDone: true,
		steam: &steamInviteState{
			parent: parent, native: steamInviteNative{ID: frame.ID, Peer: peer},
			target: host.target, hostEpoch: host.epoch,
			self: parent.steam.self, originalGame: parent.steam.originalGame,
			game: parent.steam.originalGame, heartbeat: now, loaded: loaded,
			deadline: deadline, helloExpires: expiry,
		},
		view: guestSessionView{
			OK: true, Role: "host", Phase: "steamConfirm", Generation: generation, SteamInvite: true,
			Expires: deadline.Unix(),
		},
	}
	host.peers = append(host.peers, child)
	if err := a.startSteamHostOfferLocked(h, child, now); err != nil {
		a.stopSteamHostPeerLocked(child, err.Error(), now)
		if replacing {
			a.counters["Steam host replacement tickets authorization rejected"]++
		}
		return "peer authorization rejected"
	}
	if replacing {
		a.counters["Steam host replacement tickets authorized"]++
	}
	return "peer authorized"
}

// A terminal host request can still answer the same, authenticated hello.
// Keep the original deadline and send no local diagnostic details.
func (a *App) queueSteamHostUnavailableLocked(child *guestSession, now time.Time) {
	i := child.steam
	if i.tx != nil || child.view.Phase != "failed" || i.deadline.Unix() <= now.Unix() {
		return
	}
	i.tx = steamInvitePacket(i.native.Peer, steamInviteFrame{
		Version: steamInviteFrameVersion, Kind: "unavailable", ID: i.native.ID,
		Expires: i.deadline.Unix(), Target: i.target,
	})
	if i.tx == nil {
		a.counters["Steam host preparation failure replies dropped"]++
		return
	}
	a.counters["Steam host preparation failure replies queued"]++
}

func (a *App) hostSteamViewLocked(parent *guestSession) guestSessionView {
	view := parent.view
	view.ParentGeneration = parent.view.Generation
	if !steamInviteCurrentPhase(view.Phase) {
		return view
	}
	best := -1
	var peers []steamHostPeerView
	for _, child := range parent.steam.host.peers {
		phase := child.view.Phase
		if phase == "ended" {
			continue
		}
		rank := 0
		switch phase {
		case "steamConfirm":
			rank = 3
		case "preparing", "waiting":
			rank = 2
		case "running":
			rank = 1
		}
		if rank > best {
			view, best = child.view, rank
		}
		peers = append(peers, steamHostPeerView{child.view.Generation, child.steam.native.Peer, phase, child.view.Message})
	}
	view.ParentGeneration = parent.view.Generation
	view.Peers = peers
	return view
}
