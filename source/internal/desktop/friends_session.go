package desktop

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	maxFriendWire   = 64 << 10
	friendHeartbeat = 12 * time.Second
	friendPending   = time.Minute
	friendDuration  = 30 * time.Minute
	friendReplayAge = 5 * time.Minute
)

type steamFriend struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Playing bool   `json:"playing"`
}

type friendPrompt struct {
	Invite     string `json:"invite"`
	Peer       string `json:"peer"`
	Name       string `json:"name"`
	Active     bool   `json:"active"`
	Outgoing   bool   `json:"outgoing"`
	Live       bool   `json:"live"`
	Relay      bool   `json:"relay"`
	RelayReady bool   `json:"relay_ready"`
	Expires    int64  `json:"expires"`
}

type friendWire struct {
	V      int             `json:"v"`
	ID     string          `json:"id"`
	Invite string          `json:"invite"`
	Kind   string          `json:"kind"`
	At     int64           `json:"at"`
	Live   bool            `json:"live"`
	Relay  bool            `json:"relay"`
	Body   json.RawMessage `json:"body,omitempty"`
}

type friendPacket struct {
	ID   string `json:"id,omitempty"`
	Peer string `json:"peer"`
	Data string `json:"data"`
}

type friendQueued struct {
	wire    friendWire
	packet  friendPacket
	offered bool
}

type friendAction struct {
	Invite         string `json:"invite"`
	Action         string `json:"action"`
	Peer           string `json:"peer"`
	Live           bool   `json:"live"`
	Relay          bool   `json:"relay"`
	ProfileID      string `json:"profile_id"`
	Revision       string `json:"revision"`
	DraftID        string `json:"draft_id"`
	AttachmentKind string `json:"attachment_kind"`
	Digest         string `json:"digest"`
}

type friendBridgeForm struct {
	Session  string         `json:"session"`
	Self     string         `json:"self"`
	Enabled  bool           `json:"enabled"`
	Friends  []steamFriend  `json:"friends"`
	RX       []friendPacket `json:"rx"`
	Ack      []string       `json:"ack"`
	Decision *friendAction  `json:"decision"`
}

type friendView struct {
	OK         bool              `json:"ok"`
	Enabled    bool              `json:"enabled"`
	Online     bool              `json:"online"`
	Friends    []steamFriend     `json:"friends"`
	Prompt     *friendPrompt     `json:"prompt,omitempty"`
	Remote     json.RawMessage   `json:"remote,omitempty"`
	Comparison *friendComparison `json:"comparison,omitempty"`
	Pack       string            `json:"pack,omitempty"`
	Requested  bool              `json:"requested_diagnostics"`
	Attachment json.RawMessage   `json:"attachment,omitempty"`
	Note       string            `json:"note"`
}

type friendBridgeView struct {
	OK     bool           `json:"ok"`
	Prompt *friendPrompt  `json:"prompt,omitempty"`
	TX     []friendPacket `json:"tx"`
	Note   string         `json:"note"`
}

// All fields are protected by mu. No filesystem or network operations run
// under this mutex. The authenticated native bridge supplies peer identity.
type friendCoordinator struct {
	mu          sync.Mutex
	root        string
	gameSession string
	self        string
	enabled     bool
	heartbeat   time.Time
	friends     []steamFriend
	prompt      *friendPrompt
	started     time.Time
	note        string
	tx          []friendQueued
	seen        map[string]time.Time
	remote      json.RawMessage
	local       json.RawMessage
	pack        string
	requested   bool
	attachment  json.RawMessage
	scanPending bool
	forceScan   bool
	nextScan    time.Time
	relayState  friendRelayState
}

func friendSteamID(id string) bool {
	u, err := strconv.ParseUint(id, 10, 64)
	return err == nil && len(id) >= 17 && u != 0 && strconv.FormatUint(u, 10) == id
}

func friendName(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) && !unicode.Is(unicode.Cf, r) {
			return r
		}
		return -1
	}, name))
	if name == "" {
		return "Steam friend"
	}
	return name
}

func (c *friendCoordinator) online(now time.Time) bool {
	return c.enabled && c.bridgeFresh(now)
}

func (c *friendCoordinator) bridgeFresh(now time.Time) bool {
	return !c.heartbeat.IsZero() && now.Sub(c.heartbeat) <= friendHeartbeat
}

func (c *friendCoordinator) peer(id string) (steamFriend, bool) {
	for _, value := range c.friends {
		if value.ID == id {
			return value, true
		}
	}
	return steamFriend{}, false
}

func (c *friendCoordinator) clear(note string) {
	c.releaseRelay()
	c.prompt = nil
	c.started = time.Time{}
	c.tx = nil
	c.remote, c.local, c.attachment = nil, nil, nil
	c.pack, c.note = "", note
	c.requested, c.scanPending, c.forceScan = false, false, false
	c.nextScan = time.Time{}
}

func (c *friendCoordinator) reset(note string) {
	c.clear(note)
	c.friends = nil
	c.root, c.gameSession, c.self = "", "", ""
	c.enabled = false
	c.heartbeat = time.Time{}
}

func (c *friendCoordinator) maintain(now time.Time, root string) string {
	for key, since := range c.seen {
		if now.Sub(since) > friendReplayAge {
			delete(c.seen, key)
		}
	}
	if c.root != "" && c.root != root {
		hadSession := c.prompt != nil
		c.reset("The selected BepInEx profile changed.")
		if hadSession {
			return "profile changed"
		}
	}
	if c.prompt == nil {
		// A decline or end frame can be sent on a live bridge after local
		// data is cleared. Drop it when that bridge no longer exists.
		if !c.online(now) {
			c.tx = nil
		}
		return ""
	}
	if now.Unix() >= c.prompt.Expires {
		c.clear("The Steam Friends session expired.")
		return "expired"
	}
	if !c.online(now) && (!c.prompt.Active || !c.prompt.RelayReady) {
		c.clear("The Steam bridge disconnected.")
		return "disconnected"
	}
	return ""
}

func (c *friendCoordinator) queue(now time.Time, kind string, body json.RawMessage) error {
	if c.prompt == nil || len(c.tx) >= 8 {
		return errors.New("The Steam Friends send queue is unavailable. Try again after the pending transfer.")
	}
	id, err := newFriendID()
	if err != nil {
		return err
	}
	prompt := c.prompt
	wire := friendWire{V: 1, ID: id, Invite: prompt.Invite, Kind: kind, At: now.Unix(), Body: body}
	if kind == "invite" || kind == "accept" {
		wire.Live, wire.Relay = prompt.Live, prompt.Relay
	}
	data, err := json.Marshal(wire)
	if err != nil || len(data) > maxFriendWire {
		return errors.New("Friend message exceeds the Steam transport size limit.")
	}
	c.tx = append(c.tx, friendQueued{wire: wire, packet: friendPacket{ID: id, Peer: prompt.Peer, Data: base64.StdEncoding.EncodeToString(data)}})
	return nil
}

func newFriendID() (string, error) {
	var id [16]byte
	_, err := rand.Read(id[:])
	return hex.EncodeToString(id[:]), err
}

func (c *friendCoordinator) activate(now time.Time) {
	c.prompt.Active, c.prompt.Expires = true, now.Add(friendDuration).Unix()
	c.started, c.scanPending, c.forceScan = now, true, true
	c.note = "The Steam Friends session is connected."
}

func (c *friendCoordinator) terminal(now time.Time, kind, note string) error {
	// Control messages must take precedence over any diagnostic queued for
	// this session. Retain only the explicit terminal frame.
	c.tx = nil
	err := c.queue(now, kind, nil)
	tx := c.tx
	c.clear(note)
	c.tx = tx
	return err
}

func (c *friendCoordinator) act(now time.Time, form friendAction, body json.RawMessage) error {
	if form.Action == "request" {
		if c.prompt != nil || !c.online(now) {
			return errors.New("Wait for Steam to connect or end the current session.")
		}
		peer, ok := c.peer(form.Peer)
		if !ok {
			return errors.New("Pick a friend from the current Steam roster.")
		}
		id, err := newFriendID()
		if err != nil {
			return err
		}
		c.prompt = &friendPrompt{Invite: id, Peer: peer.ID, Name: peer.Name, Outgoing: true,
			Live: form.Live, Relay: form.Relay, Expires: now.Add(friendPending).Unix()}
		if err := c.queue(now, "invite", nil); err != nil {
			c.clear("The invitation could not be queued.")
			return err
		}
		c.note = "Waiting for your friend to accept."
		return nil
	}
	if c.prompt == nil || form.Invite != c.prompt.Invite {
		return errors.New("The selected Steam Friends session is no longer available.")
	}
	if form.Action == "end" {
		if c.online(now) {
			return c.terminal(now, "end", "You ended the Steam Friends session.")
		}
		c.clear("You ended the Steam Friends session.")
		return nil
	}
	if !c.online(now) {
		return errors.New("This action needs an active Steam bridge.")
	}
	switch form.Action {
	case "accept", "decline":
		p := c.prompt
		if p.Outgoing || p.Active {
			return errors.New("The incoming invitation has already been resolved.")
		}
		if form.Action == "decline" {
			return c.terminal(now, "decline", "You declined the Steam Friends invitation.")
		}
		p.Live, p.Relay = p.Live && form.Live, p.Relay && form.Relay
		if err := c.queue(now, "accept", nil); err != nil {
			return err
		}
		c.activate(now)
	case "refresh", "share-pack", "request-diagnostics", "share-attachment":
		if !c.prompt.Active {
			return errors.New("Both friends need to approve the session before sharing data.")
		}
		switch form.Action {
		case "refresh":
			c.scanPending, c.forceScan, c.requested = true, true, false
		case "share-pack":
			return c.queue(now, "pack", body)
		case "request-diagnostics":
			return c.queue(now, "request-diagnostics", nil)
		default:
			return c.queue(now, "attachment", body)
		}
	default:
		return errors.New("Unknown Steam Friends action.")
	}
	return nil
}

func decodeFriendWire(data string, now time.Time) (friendWire, error) {
	var f friendWire
	if len(data) > base64.StdEncoding.EncodedLen(maxFriendWire) || strings.ContainsAny(data, "\r\n") {
		return f, errors.New("Friend message exceeds the Steam transport size limit.")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(data)
	if err != nil || len(raw) > maxFriendWire || !utf8.Valid(raw) {
		return f, errors.New("Invalid friend message encoding.")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&f) != nil || d.Decode(new(any)) != io.EOF ||
		f.V != 1 || !bindingSessionID.MatchString(f.ID) || !bindingSessionID.MatchString(f.Invite) ||
		f.At < now.Add(-2*time.Minute).Unix() || f.At > now.Add(time.Minute).Unix() {
		return f, errors.New("Invalid or expired Steam Friends message.")
	}
	if f.Kind != "invite" && f.Kind != "accept" && (f.Live || f.Relay) {
		return f, errors.New("Unexpected permissions in Steam Friends message.")
	}
	switch f.Kind {
	case "invite", "accept", "decline", "end", "request-diagnostics":
		if len(f.Body) != 0 {
			return f, errors.New("Unexpected data in Steam Friends control message.")
		}
	case "snapshot", "pack", "relay", "attachment":
		if len(f.Body) == 0 {
			return f, errors.New("Steam Friends data message is empty.")
		}
	default:
		return f, errors.New("Unknown Steam Friends message type.")
	}
	return f, nil
}

func decodeFriendPack(body json.RawMessage) (string, error) {
	var code string
	if json.Unmarshal(body, &code) != nil || strings.TrimSpace(code) != code {
		return "", errors.New("Invalid Steam Friends ModPack message.")
	}
	if _, err := decodePackCode(code); err != nil {
		return "", errors.New("Invalid Steam Friends ModPack code.")
	}
	return code, nil
}

func (c *friendCoordinator) receive(now time.Time, source friendPacket) (string, error) {
	peer, ok := c.peer(source.Peer)
	if !ok {
		return "", errors.New("Message sender is outside the current Steam friend roster.")
	}
	f, err := decodeFriendWire(source.Data, now)
	if err != nil {
		return "", err
	}
	key := peer.ID + f.ID
	if _, exists := c.seen[key]; exists {
		return "replay", nil
	}
	if len(c.seen) >= 512 {
		return "", errors.New("Steam Friends replay cache is full. Wait before sending more requests.")
	}
	if c.seen == nil {
		c.seen = make(map[string]time.Time)
	}
	c.seen[key] = now
	if f.Kind == "invite" {
		if c.prompt != nil {
			return "", errors.New("A Steam Friends session is already in progress.")
		}
		c.prompt = &friendPrompt{Invite: f.Invite, Peer: peer.ID, Name: peer.Name, Live: f.Live, Relay: f.Relay,
			Expires: now.Add(friendPending).Unix()}
		c.note = "A Steam friend requested a support session."
		return "invitation received", nil
	}
	p := c.prompt
	if p == nil || p.Invite != f.Invite || p.Peer != peer.ID {
		return "", errors.New("Message is outside the current Steam Friends session.")
	}
	switch f.Kind {
	case "accept":
		if p.Active || !p.Outgoing || (f.Live && !p.Live) || (f.Relay && !p.Relay) {
			return "", errors.New("Unexpected Steam Friends acceptance.")
		}
		p.Live, p.Relay = f.Live, f.Relay
		c.activate(now)
		return "session accepted", nil
	case "decline", "end":
		c.clear("Your friend closed the Steam Friends session.")
		return "session closed by friend", nil
	}
	if !p.Active {
		return "", errors.New("Friend data requires an accepted session.")
	}
	switch f.Kind {
	case "snapshot":
		value, err := validateFriendDiagnostics(f.Body)
		if err != nil {
			return "", err
		}
		c.remote = value
	case "pack":
		value, err := decodeFriendPack(f.Body)
		if err != nil {
			return "", err
		}
		c.pack = value
	case "request-diagnostics":
		c.requested = true
	case "attachment":
		value, err := validateFriendAttachment(f.Body)
		if err != nil {
			return "", err
		}
		c.attachment = value
	case "relay":
		if !p.Relay {
			return "", errors.New("Both players need to approve crash relay.")
		}
		if err := c.receiveRelay(now, f.Body); err != nil {
			return "", err
		}
	}
	return f.Kind + " received", nil
}
