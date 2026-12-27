package desktop

import (
	"context"
	"errors"
	"slices"
	"time"

	"planetcrafter-player-sync/internal/presence"
)

const friendDropWatchInterval = time.Second
const friendDropApplyInterval = 5 * time.Second

var errFriendDropPermission = errors.New("The Steam peer has no current verified delivery permission.")
var errFriendDropBusy = errors.New("Another mod delivery is pending.")

type friendDropForm struct {
	Digest   string
	Revision string
}

type friendDropView struct {
	Phase            string         `json:"phase"`
	Message          string         `json:"message"`
	Peer             string         `json:"peer,omitempty"`
	Review           *managerReview `json:"review,omitempty"`
	InstallAvailable bool           `json:"installAvailable"`
	SupportPatch     bool           `json:"supportPatch,omitempty"`
}

// App.mu owns the session and each view change. A published archive is immutable
// and belongs to a single receiver. Transferring and applying run in workers.
type friendDropSession struct {
	self, peer     string
	binding        *presenceBinding
	link           *friendDropLink
	notice         friendDropNotice
	response       chan bool
	ctx            context.Context
	cancel         context.CancelFunc
	scope          profileInventoryScope
	phase, message string
	supportPatch   bool
	review         *managerReview
	archive        []byte
}

func (s *friendDropSession) transferring() bool {
	return s.phase == "opening" || s.phase == "waiting" || s.phase == "sending"
}

func (s *friendDropSession) pending() bool {
	return s.transferring() || s.phase == "received" || s.phase == "queued" || s.phase == "applying"
}

func (s *friendDropSession) finish(phase, message string) {
	s.phase, s.message = phase, message
	s.review, s.archive = nil, nil
	s.cancel()
}

func (a *App) friendDropAuditLocked(key, level, message string) {
	key = "Friend mod delivery " + key
	now := time.Now().UTC()
	a.counters[key]++
	a.record(event{now, level, "Player Sync", message})
	a.workflowCaptureLocked(key, now)
}

func (a *App) friendDropViewLocked(now time.Time) friendDropView {
	s := a.friendDrop
	if s == nil {
		return friendDropView{Phase: "idle"}
	}
	if !a.presenceCurrentLocked(a.presence, now) || a.presence.id != s.self {
		if s.phase == "received" {
			return friendDropView{Phase: "received", Message: "Reconnect the Steam account that received this mod to review it."}
		}
		return friendDropView{Phase: "idle", Message: "Sign in to Steam to use mod delivery."}
	}
	return friendDropView{
		Phase: s.phase, Message: s.message, Peer: s.peer, Review: s.review,
		SupportPatch:     s.supportPatch,
		InstallAvailable: s.phase == "received" && !s.supportPatch && !a.gameOpen && !a.modManagerBlockedLocked(),
	}
}

type friendDropRoster struct {
	self, session, root string
	hasPeer             bool
}

// The authenticated bridge can veto a stale desktop roster. Read it without
// App.mu since the bridge validates its game scope while holding friends.mu.
func (a *App) friendDropRosters(peer string, now time.Time) []friendDropRoster {
	var rosters []friendDropRoster
	a.friends.mu.Lock()
	if c := &a.friends; c.online(now) {
		_, found := c.peer(peer)
		rosters = append(rosters, friendDropRoster{c.self, c.gameSession, c.root, found})
	}
	a.friends.mu.Unlock()
	a.play.mu.Lock()
	if p := a.play.attempt; p != nil && p.ended == "" && !p.heartbeat.IsZero() &&
		now.Sub(p.heartbeat) <= friendHeartbeat {
		found := slices.ContainsFunc(p.friends, func(f steamFriend) bool { return f.ID == peer })
		rosters = append(rosters, friendDropRoster{p.self, p.session, p.root, found})
	}
	a.play.mu.Unlock()
	return rosters
}

func (a *App) friendDropAuthorizedLocked(binding *presenceBinding, peer string, rosters []friendDropRoster, now time.Time, online bool) bool {
	if !a.presenceCurrentLocked(binding, now) || binding.id == peer {
		return false
	}
	if _, found := binding.friends[peer]; !found {
		return false
	}
	for _, roster := range rosters {
		if a.gameOpen && !a.bindings.Stale && roster.session != "" && roster.session == a.bindings.Session &&
			roster.root == a.runtimeRootLocked() && (roster.self != binding.id || !roster.hasPeer) {
			return false
		}
	}
	if !online {
		return true
	}
	if binding.lease == "" || binding.unavailable || now.Sub(binding.lastPulse) >= presence.PeerLifetime {
		return false
	}
	return slices.ContainsFunc(binding.peers, func(entry presencePeerView) bool { return entry.SteamID == peer })
}

func (a *App) startVerifiedFriendDrop(peer string, archive []byte) error {
	if len(archive) == 0 || len(archive) > maxLocalZIPBytes {
		return errFriendDropSize
	}
	now := time.Now()
	rosters := a.friendDropRosters(peer, now)
	a.mu.Lock()
	link := a.verifiedFriendDropLinkLocked(peer)
	if !a.friendDropLinkCurrentLocked(link, rosters, now) || !link.negotiated() {
		a.mu.Unlock()
		return errFriendDropPermission
	}
	s := a.openFriendDropLocked(link, "sending", "Checking a mod ZIP for delivery to the verified Steam peer.")
	a.mu.Unlock()
	if s == nil {
		return errFriendDropBusy
	}
	go a.runFriendDropSend(s, slices.Clone(archive))
	return nil
}

func (a *App) verifiedFriendDropLinkLocked(peer string) *friendDropLink {
	s := a.guestSession
	if s == nil || s.steam == nil {
		return nil
	}
	if host := s.steam.host; host != nil {
		for _, child := range host.peers {
			if child.steam.native.Peer == peer && child.view.Phase == "running" {
				return child.steam.drop
			}
		}
		return nil
	}
	if s.steam.native.Peer == peer {
		return s.steam.drop
	}
	return nil
}

func (a *App) openFriendDropLocked(link *friendDropLink, phase, message string) *friendDropSession {
	binding := a.presence
	if current := a.friendDrop; current != nil && current.pending() {
		if current.self == binding.id || current.phase == "applying" {
			return nil
		}
		current.finish("failed", "Mod delivery ended when the Steam account changed.")
		a.friendDropAuditLocked("revoked", "warn", "The Steam account changed. The prior mod delivery was cleared.")
	}
	ctx, cancel := context.WithCancel(binding.ctx)
	s := &friendDropSession{
		self: binding.id, peer: link.peer, binding: binding, link: link, ctx: ctx, cancel: cancel,
		scope: a.profileInventoryScopeLocked(), phase: phase, message: message, response: make(chan bool, 1),
	}
	a.friendDrop = s
	a.friendDropAuditLocked("started", "info", "Started a private mod delivery over the verified Steam session.")
	return s
}

func (a *App) receiveVerifiedFriendDrop(link *friendDropLink, notice friendDropNotice) {
	now := time.Now()
	rosters := a.friendDropRosters(link.peer, now)
	a.mu.Lock()
	if !notice.valid(now) || notice.Kind != "offer" || !a.friendDropLinkCurrentLocked(link, rosters, now) {
		a.friendDropAuditLocked("offers rejected", "warn", "A mod delivery offer did not match current Steam sharing permission.")
		a.mu.Unlock()
		return
	}
	for id, expiry := range link.seen {
		if expiry <= now.Unix() {
			delete(link.seen, id)
		}
	}
	if _, replayed := link.seen[notice.ID]; replayed || len(link.seen) >= 32 {
		a.friendDropAuditLocked("offers omitted", "warn", "A duplicate or excess mod delivery offer was omitted.")
		a.mu.Unlock()
		return
	}
	link.seen[notice.ID] = notice.Expires
	var s *friendDropSession
	if !notice.Patch || a.config.SupportPatches {
		s = a.openFriendDropLocked(link, "opening", "Receiving a mod ZIP from the verified Steam peer.")
	}
	if s != nil {
		s.notice = notice
	} else {
		a.friendDropAuditLocked("offers declined", "info", "The recipient's delivery or support update settings declined the mod offer.")
	}
	a.mu.Unlock()
	if s != nil {
		go a.runFriendDropReceive(s)
	} else {
		link.queue(friendDropNotice{Kind: "declined", ID: notice.ID, Expires: notice.Expires})
	}
}

func (a *App) watchFriendDropConsent(ctx context.Context, s *friendDropSession) {
	ticker := time.NewTicker(friendDropWatchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			rosters := a.friendDropRosters(s.peer, now)
			a.mu.Lock()
			if a.friendDrop != s || !s.pending() || s.phase == "received" {
				a.mu.Unlock()
				return
			}
			var expired bool
			if s.transferring() {
				expired = !a.friendDropLinkCurrentLocked(s.link, rosters, now)
			} else {
				expired = !a.friendDropAuthorizedLocked(s.binding, s.peer, rosters, now, false) ||
					!a.config.SupportPatches || a.profileInventoryScopeLocked() != s.scope
			}
			if expired {
				s.cancel()
			}
			a.mu.Unlock()
			if expired {
				return
			}
		}
	}
}

func (a *App) runFriendDropSend(s *friendDropSession, archive []byte) {
	watchCtx, stopWatch := context.WithCancel(s.ctx)
	defer stopWatch()
	go a.watchFriendDropConsent(watchCtx, s)
	_, patch, err := inspectFriendDrop(s.ctx, archive)
	if err != nil {
		a.finishFriendDropTransfer(s, err, true)
		return
	}
	id, err := newFriendID()
	if err != nil {
		a.finishFriendDropTransfer(s, errFriendDropConnect, true)
		return
	}
	link := s.link
	notice := friendDropNotice{Kind: "offer", ID: id, Expires: time.Now().Add(friendDropNoticeLife).Unix(), Patch: patch}
	a.mu.Lock()
	if a.friendDrop != s || s.phase != "sending" || s.ctx.Err() != nil {
		a.mu.Unlock()
		a.finishFriendDropTransfer(s, context.Canceled, true)
		return
	}
	s.notice = notice
	s.message = "Waiting for the verified Steam peer to accept the automated delivery."
	a.mu.Unlock()
	if !link.queue(notice) {
		a.finishFriendDropTransfer(s, errFriendDropBusy, true)
		return
	}
	wait, timeout := context.WithDeadline(s.ctx, time.Unix(notice.Expires, 0))
	defer timeout()
	select {
	case allowed := <-s.response:
		if !allowed {
			a.finishFriendDropTransfer(s, errFriendDropRejected, true)
			return
		}
	case <-wait.Done():
		a.finishFriendDropTransfer(s, wait.Err(), true)
		return
	}
	if !link.current(time.Now()) {
		a.finishFriendDropTransfer(s, errFriendDropPermission, true)
		return
	}
	code := link.fileKey(notice.ID, s.self, s.peer)
	err = link.transport.send(s.ctx, code, s.self, s.peer, archive)
	a.finishFriendDropTransfer(s, err, true)
}

func (a *App) runFriendDropReceive(s *friendDropSession) {
	watchCtx, stopWatch := context.WithCancel(s.ctx)
	defer stopWatch()
	go a.watchFriendDropConsent(watchCtx, s)
	link, notice := s.link, s.notice
	code := link.fileKey(notice.ID, s.peer, s.self)
	receive, stopReceive := context.WithTimeout(s.ctx, 3*time.Minute)
	defer stopReceive()
	err := link.transport.receive(receive, code, s.peer, s.self, func() {
		ready, stopReady := context.WithDeadline(receive, time.Unix(notice.Expires, 0))
		defer stopReady()
		select {
		case <-link.ready:
			// The authenticated peer can now receive the ready notice.
		case <-ready.Done():
			stopReceive()
			return
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.friendDrop != s || s.phase != "opening" || s.ctx.Err() != nil ||
			!link.queue(friendDropNotice{Kind: "ready", ID: notice.ID, Expires: notice.Expires}) {
			stopReceive()
			return
		}
		s.phase, s.message = "waiting", "Receiving a mod ZIP from the verified Steam peer."
	}, func(data []byte) error {
		return a.stageFriendDrop(s, data)
	})
	if a.finishFriendDropTransfer(s, err, false) {
		a.runFriendDropPatch(s)
	}
}

func (a *App) stageFriendDrop(s *friendDropSession, data []byte) error {
	review, patch, err := inspectFriendDrop(s.ctx, data)
	now := time.Now()
	rosters := a.friendDropRosters(s.peer, now)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.friendDrop != s || s.phase != "waiting" || s.ctx.Err() != nil ||
		!a.friendDropLinkCurrentLocked(s.link, rosters, now) {
		return errFriendDropPermission
	}
	if err != nil {
		s.message = redact(err.Error())
		return err
	}
	if patch != s.notice.Patch || patch && (!a.config.SupportPatches || a.profileInventoryScopeLocked() != s.scope) {
		err = errors.New("This sharing approval does not cover a signed support update for the current installation.")
		s.message = err.Error()
		return err
	}
	// Hold the checked archive while the wire sends its receipt. Expose the
	// inbox actions when that handshake has finished.
	s.review, s.archive, s.supportPatch = &review, data, patch
	s.message = "Mod ZIP checked. Confirming receipt with your friend."
	a.friendDropAuditLocked("archives received", "info", "A checked mod archive arrived in the private inbox.")
	return nil
}

// Returns true when a confirmed receive should proceed to the patch worker.
func (a *App) finishFriendDropTransfer(s *friendDropSession, err error, sent bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.friendDrop != s {
		return false
	}
	if !sent && s.phase == "waiting" && s.review != nil {
		if err != nil {
			a.friendDropAuditLocked("receipts interrupted", "warn", "The mod arrived but the sender's receipt was interrupted.")
		}
		s.phase, s.message = "received", "Mod ZIP received. Review it in the inbox and install it from your Managed profile."
		if s.supportPatch {
			s.phase, s.message = "queued", "Signed support update received. Player Sync will check and apply it when the game and session are idle."
		}
		return s.supportPatch
	}
	if !s.transferring() {
		return false
	}
	if sent && err == nil {
		s.finish("sent", "Your friend confirmed receipt of the ZIP in Player Sync.")
		a.friendDropAuditLocked("archives sent", "info", "The receiving desktop confirmed that it staged the archive.")
		return false
	}
	message := "Could not complete the verified Steam mod delivery."
	if errors.Is(err, context.Canceled) {
		message = "Mod delivery ended because the sharing permission or Steam session changed."
	} else if err != nil {
		message = redact(err.Error())
	}
	s.finish("failed", message)
	a.friendDropAuditLocked("transfers failed", "warn", "A private mod delivery ended without a verified archive receipt.")
	return false
}
