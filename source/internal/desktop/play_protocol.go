package desktop

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	playWireVersion   = 2
	playHelloInterval = 3 * time.Second
	playDrainTime     = 5 * time.Second
)

type playWire struct {
	Version int             `json:"v"`
	ID      string          `json:"id"`
	Kind    string          `json:"kind"`
	At      int64           `json:"at"`
	Guest   string          `json:"guest"`
	Host    string          `json:"host,omitempty"`
	Mods    []modpackRecord `json:"mods,omitempty"`
}

type playAudit struct {
	event, level, message string
}

var (
	playBadFrame = playAudit{"frame rejected", "warn", "A Play message failed the current friend, session or payload checks."}
	playLostPeer = playAudit{"friend unavailable", "warn", "The matching Steam friend became unavailable during Play."}
	playTransfer = playAudit{"message sent", "info", "Steam confirmed a queued Play message."}
	playCompared = playAudit{"comparison received", "info", "Mutually selected Steam friends exchanged a deployed mod comparison."}
)

func (p *playAttempt) hasPeer(id string) bool {
	for _, peer := range p.friends {
		if peer.ID == id {
			return true
		}
	}
	return false
}

func (p *playAttempt) wantedPeer() string {
	if p.selected != "" && p.hasPeer(p.selected) {
		return p.selected
	}
	if p.selected == "" && len(p.friends) == 1 {
		return p.friends[0].ID
	}
	return ""
}

func (p *playAttempt) setPeer(id string) {
	p.peer = id
	for _, friend := range p.friends {
		if friend.ID == id {
			p.peerName = friend.Name
			return
		}
	}
}

func (p *playAttempt) resetNegotiation() error {
	nonce, err := newFriendID()
	if err != nil {
		return err
	}
	p.stage, p.peer, p.peerName, p.remoteNonce, p.nonce = "", "", "", "", nonce
	p.pending, p.plan, p.offered = nil, nil, false
	p.nextHello = time.Time{}
	return nil
}

func (p *playAttempt) bridge(now time.Time, form friendBridgeForm, reply *playBridgeView) []playAudit {
	var audit []playAudit
	if p.self != "" && (p.self != form.Self || p.session != form.Session) {
		p.end("The Steam account or game session changed.")
		reply.Armed = false
		return []playAudit{{"game changed", "warn", "The Steam account or game session changed during Play."}}
	}
	if p.finished {
		reply.Armed = now.Before(p.drainUntil)
		return nil
	}
	p.self, p.session, p.heartbeat = form.Self, form.Session, now
	p.friends = make([]steamFriend, 0, len(form.Friends))
	for _, peer := range form.Friends {
		if peer.Playing {
			p.friends = append(p.friends, peer)
		}
	}
	// A new roster cannot redirect a negotiated pair. Before the handshake
	// is committed, changes invalidate a tentative automatic choice.
	if p.peer != "" && !p.hasPeer(p.peer) {
		p.end("The selected Steam friend stopped playing or left the available friends list.")
		reply.Armed = false
		return []playAudit{playLostPeer}
	}
	if p.peer != "" && p.selected == "" && len(p.friends) > 1 &&
		(p.stage == "hello" || p.stage == "offer") {
		if err := p.resetNegotiation(); err != nil {
			p.end("Play could not restart the Steam comparison.")
			reply.Armed = false
			return []playAudit{playBadFrame}
		}
		audit = append(audit, playAudit{"choice required", "info", "More than one Steam friend is available for Play."})
	}
	if p.selected != "" && !p.hasPeer(p.selected) {
		p.selected = ""
		audit = append(audit, playLostPeer)
	}
	if p.pending != nil && p.offered && len(form.Ack) == 1 && form.Ack[0] == p.pending.ID {
		p.pending, p.offered = nil, false
		audit = append(audit, playTransfer)
		if p.stage == "complete" {
			p.finish(now)
		}
	}
	if !p.finished && len(form.RX) == 1 {
		if err := p.receive(now, form.RX[0]); err != nil {
			audit = append(audit, playBadFrame)
		} else if p.plan != nil {
			audit = append(audit, playCompared)
		}
	}
	if p.guest && !p.finished && (p.stage == "" || p.stage == "hello") &&
		p.pending == nil && !now.Before(p.nextHello) && p.wantedPeer() != "" {
		p.setPeer(p.wantedPeer())
		if err := p.queue(now, "hello", nil); err != nil {
			p.end("Play could not queue the Steam comparison.")
			reply.Armed = false
			return append(audit, playBadFrame)
		}
		p.nextHello = now.Add(playHelloInterval)
	}
	if p.finished {
		reply.Armed = now.Before(p.drainUntil)
	} else if p.pending != nil {
		p.offered = true
		reply.TX = append(reply.TX, *p.pending)
	}
	return audit
}

func (p *playAttempt) queue(now time.Time, kind string, mods []modpackRecord) error {
	id, err := newFriendID()
	if err != nil {
		return err
	}
	guest, host := p.remoteNonce, p.nonce
	if p.guest {
		guest, host = p.nonce, p.remoteNonce
	}
	wire := playWire{Version: playWireVersion, ID: id, Kind: kind, At: now.Unix(), Guest: guest, Host: host, Mods: mods}
	raw, err := json.Marshal(wire)
	if err != nil || len(raw) > maxFriendWire {
		return errors.New("Play message exceeds the Steam transport limit.")
	}
	p.stage, p.offered = kind, false
	p.pending = &friendPacket{ID: id, Peer: p.peer, Data: base64.StdEncoding.EncodeToString(raw)}
	return nil
}

func decodePlayWire(encoded string, now time.Time) (playWire, error) {
	var msg playWire
	bad := errors.New("invalid Play message")
	if len(encoded) > base64.StdEncoding.EncodedLen(maxFriendWire) || strings.ContainsAny(encoded, "\r\n") {
		return msg, bad
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil || len(raw) > maxFriendWire || !utf8.Valid(raw) {
		return msg, bad
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&msg) != nil || dec.Decode(new(any)) != io.EOF || msg.Version != playWireVersion ||
		!bindingSessionID.MatchString(msg.ID) || !bindingSessionID.MatchString(msg.Guest) ||
		msg.At < now.Add(-time.Minute).Unix() || msg.At > now.Add(time.Minute).Unix() {
		return msg, bad
	}
	if msg.Kind == "hello" {
		if msg.Host != "" || msg.Mods != nil {
			return msg, bad
		}
		return msg, nil
	}
	if !bindingSessionID.MatchString(msg.Host) || msg.Host == msg.Guest {
		return msg, bad
	}
	switch msg.Kind {
	case "offer", "commit", "complete":
		if msg.Mods != nil {
			return msg, bad
		}
	case "host-roster", "guest-roster":
		if validateModpackRecords(msg.Mods) != nil {
			return msg, bad
		}
		check, err := json.Marshal(msg.Mods)
		if err != nil || len(check) > playRosterBytes {
			return msg, bad
		}
		for _, item := range msg.Mods {
			if !shareableFriendID(item.ID) || !safePlayText("", item.Version) {
				return msg, bad
			}
		}
	default:
		return msg, bad
	}
	return msg, nil
}

func (p *playAttempt) receive(now time.Time, frame friendPacket) error {
	rejected := errors.New("Play frame does not match the selected friend and handshake")
	if !p.hasPeer(frame.Peer) {
		return rejected
	}
	msg, err := decodePlayWire(frame.Data, now)
	if err != nil {
		return err
	}
	if p.peer == "" {
		if p.guest || msg.Kind != "hello" || p.stage != "" || p.wantedPeer() != frame.Peer {
			return rejected
		}
		p.setPeer(frame.Peer)
		p.remoteNonce = msg.Guest
		return p.queue(now, "offer", nil)
	}
	if frame.Peer != p.peer {
		return rejected
	}
	if p.guest {
		if msg.Guest != p.nonce {
			return rejected
		}
		if p.stage == "hello" && msg.Kind == "offer" {
			p.remoteNonce = msg.Host
			return p.queue(now, "commit", nil)
		}
		if p.stage == "commit" && msg.Kind == "host-roster" && msg.Host == p.remoteNonce {
			if err := p.queue(now, "guest-roster", p.roster); err != nil {
				return err
			}
			p.compare(msg.Mods)
			return nil
		}
		if p.stage == "guest-roster" && msg.Kind == "complete" && msg.Host == p.remoteNonce {
			p.finish(now)
			return nil
		}
		return rejected
	}
	if msg.Guest != p.remoteNonce || (msg.Kind != "hello" && msg.Host != p.nonce) {
		return rejected
	}
	switch {
	case p.stage == "offer" && msg.Kind == "hello":
		if p.pending == nil {
			return p.queue(now, "offer", nil)
		}
		return nil
	case p.stage == "offer" && msg.Kind == "commit":
		return p.queue(now, "host-roster", p.roster)
	case p.stage == "host-roster" && msg.Kind == "guest-roster":
		if err := p.queue(now, "complete", nil); err != nil {
			return err
		}
		p.compare(msg.Mods)
		return nil
	default:
		return rejected
	}
}

func (p *playAttempt) finish(now time.Time) {
	p.finished = true
	p.drainUntil = now.Add(playDrainTime)
	p.roster, p.friends, p.pending = nil, nil, nil
}

func (p *playAttempt) compare(other []modpackRecord) {
	asItems := func(records []modpackRecord) []packItem {
		items := make([]packItem, len(records))
		for i, row := range records {
			items[i] = packItem{ID: row.ID, Version: row.Version, SHA256: row.SHA256}
		}
		return items
	}
	plan := buildPackPlan(asItems(other), asItems(p.roster), p.env.manager, bindingView{})
	// Only DLL identities and checksums cross Steam, so this comparison
	// reports every difference. The actual host gate uses its own rules.
	for _, entry := range plan.Entries {
		if entry.Status != "installed" {
			plan.Ready = false
		}
	}
	p.plan = &plan
}
