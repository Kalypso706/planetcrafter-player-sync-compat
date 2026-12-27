package desktop

import (
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"strings"
	"time"
)

const friendDropNoticeLife = 40 * time.Second

type friendDropNotice struct {
	Kind    string `json:"kind"`
	ID      string `json:"id"`
	Expires int64  `json:"expires"`
	Patch   bool   `json:"patch,omitempty"`
}

func (n friendDropNotice) valid(now time.Time) bool {
	return (n.Kind == "offer" || n.Kind == "ready" || n.Kind == "declined") &&
		bindingSessionID.MatchString(n.ID) && n.Expires > now.Unix() &&
		n.Expires <= now.Add(friendDropNoticeLife+5*time.Second).Unix() &&
		(n.Kind == "offer" || !n.Patch)
}

// The existing authenticated Steam transfer owns this link. Only the
// capability probe uses the service. Idle sessions never poll for deliveries.
// App.mu guards the replay window and all access to owner state.
type friendDropLink struct {
	app        *App
	owner      *guestSession
	transport  friendDropTransport
	self, peer string
	secret     []byte
	ready      chan struct{}
	outgoing   chan friendDropNotice
	seen       map[string]int64
}

// Caller holds App.mu. Reuse the approved Steam invitation to bind the
// capability and file key without revealing another code to either player.
func newFriendDropLink(a *App, s *guestSession, transport friendDropTransport, code, manifest string) *friendDropLink {
	raw, ok := strings.CutPrefix(code, sessionCodePrefix)
	canonical, err := canonicalPackInvite(raw)
	i := s.steam
	if !ok || err != nil || i == nil || !bindingSessionID.MatchString(i.native.ID) ||
		!bindingSessionID.MatchString(i.hostEpoch) || !modpackSHA256Pattern.MatchString(manifest) ||
		!friendSteamID(i.self) || !friendSteamID(i.native.Peer) || i.self == i.native.Peer {
		return nil
	}
	host, guest := i.self, i.native.Peer
	if s.view.Role == "guest" {
		host, guest = guest, host
	}
	domain := strings.Join([]string{
		"player-sync/verified-friend-delivery/v1", i.native.ID, host, guest, i.hostEpoch, manifest,
	}, "\x00")
	secret, err := hkdf.Key(sha256.New, []byte(canonical), nil, domain, 32)
	if err != nil {
		return nil
	}
	return &friendDropLink{
		app: a, owner: s, transport: transport, self: i.self, peer: i.native.Peer,
		secret: secret, ready: make(chan struct{}), outgoing: make(chan friendDropNotice, 2),
		seen: make(map[string]int64),
	}
}

func (l *friendDropLink) fileKey(id, sender, receiver string) string {
	domain := strings.Join([]string{"player-sync/verified-friend-delivery/v1/file", id, sender, receiver}, "\x00")
	secret, err := hkdf.Key(sha256.New, l.secret, nil, domain, 13)
	if err != nil {
		return ""
	}
	return base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(secret)[:packInviteLength]
}

// Advertise capabilities once through the already scoped signaling service.
// Adding a field to the existing SDP exchange would break older desktops,
// which deliberately reject unknown fields. Never send a new wire frame to an
// old peer that cannot understand it.
func (l *friendDropLink) negotiate(parent context.Context) {
	ctx, cancel := context.WithTimeout(parent, 16*time.Second)
	defer cancel()
	domain := "player-sync/verified-friend-delivery/v1/capability/"
	own, err := deriveExchangeKeys(l.secret, domain+l.self+"/")
	if err != nil {
		return
	}
	peer, err := deriveExchangeKeys(l.secret, domain+l.peer+"/")
	if err != nil {
		return
	}
	const version = "1"
	h := l.transport.exchange
	if _, err := h.publish(ctx, own, version); err != nil {
		l.transport.endSignal(own)
		l.app.flag("Friend mod delivery capability unavailable", "info", "The invitation continued without automatic mod delivery.")
		return
	}
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		raw, err := h.claimPayload(ctx, peer, 1)
		if err == nil && string(raw) == version {
			close(l.ready)
			l.app.flag("Friend mod delivery capability confirmed", "info", "The verified Steam peer supports automatic mod delivery.")
			return
		}
		if err != nil && !errors.Is(err, errPackExchangeGone) {
			break
		}
		select {
		case <-ctx.Done():
			l.transport.endSignal(own)
			return
		case <-ticker.C:
		}
	}
	l.transport.endSignal(own)
	l.app.flag("Friend mod delivery capability unavailable", "info", "The invitation continued without automatic mod delivery.")
}

func (l *friendDropLink) negotiated() bool {
	select {
	case <-l.ready:
		return true
	default:
		return false
	}
}

func (l *friendDropLink) current(now time.Time) bool {
	a := l.app
	rosters := a.friendDropRosters(l.peer, now)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.friendDropLinkCurrentLocked(l, rosters, now)
}

func (a *App) friendDropLinkCurrentLocked(l *friendDropLink, rosters []friendDropRoster, now time.Time) bool {
	if l == nil || a.presence == nil || a.presence.id != l.self ||
		!a.friendDropAuthorizedLocked(a.presence, l.peer, rosters, now, false) {
		return false
	}
	s := l.owner
	i := s.steam
	p := a.steamInvitePresence
	if i == nil || i.drop != l || !a.sessionScopeLocked(s) || !a.gameOpen || a.bindings.Stale ||
		p.root != a.runtimeRootLocked() || p.self != l.self ||
		p.session == "" || p.session != i.game || p.session != a.bindings.Session ||
		p.polled.IsZero() || now.Sub(p.polled) >= steamInvitePollMaxAge ||
		!p.context.policyKnown || !p.context.Share ||
		s.view.Phase != "running" || s.view.ReadyUntil <= now.Unix() {
		return false
	}
	if s.view.Role == "host" {
		// The other endpoint independently requires authoritative admission
		// before accepting an offer or responding to this host's notice.
		return i.hostAnswerClaimed && i.lastProofUntil != 0 && p.context.Enforce == i.requiresShare &&
			i.hostEpoch == p.context.Epoch && p.context.Phase == "hosting" && p.context.Target == i.target
	}
	return s.view.Role == "guest" && i.grantGame == p.session && i.resumed && i.admitted != "" &&
		s.view.Admission == "connected" && p.context.Phase == "connected" &&
		p.context.Admitted == i.native.ID && p.context.Epoch == i.admitted
}

func (l *friendDropLink) queue(notice friendDropNotice) bool {
	select {
	case l.outgoing <- notice:
		return true
	default:
		return false
	}
}

func (l *friendDropLink) accept(notice friendDropNotice) {
	if !notice.valid(time.Now()) {
		return
	}
	if notice.Kind == "offer" {
		l.app.receiveVerifiedFriendDrop(l, notice)
		return
	}
	a := l.app
	a.mu.Lock()
	defer a.mu.Unlock()
	if s := a.friendDrop; s != nil && s.link == l && s.phase == "sending" && s.notice.ID == notice.ID {
		select {
		case s.response <- notice.Kind == "ready":
		default:
		}
	}
}
