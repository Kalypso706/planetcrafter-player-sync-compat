package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

func (a *App) friendScope() (string, bindingView, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.runtimeRootLocked(), a.bindings, a.gameOpen
}

// Call with the coordinator locked. A new verified game session supersedes
// the old one even before its first bridge poll. A stopped game retains only
// a mutually approved, established crash relay.
func (a *App) maintainFriends(now time.Time) string {
	root, binding, running := a.friendScope()
	c := &a.friends
	if c.gameSession != "" && c.root == root && binding.Status == "ready" &&
		!binding.Stale && binding.Session != "" && binding.Session != c.gameSession {
		c.reset("The running Planet Crafter session changed.")
		return "game identity changed"
	}
	if !running {
		c.heartbeat = time.Time{}
	}
	return c.maintain(now, root)
}

func validateFriendBridge(form *friendBridgeForm) error {
	if !bindingSessionID.MatchString(form.Session) || !friendSteamID(form.Self) ||
		len(form.Friends) > 128 || len(form.RX) > 1 || len(form.Ack) > 1 {
		return errors.New("Invalid Steam bridge identity or batch size.")
	}
	unique := make(map[string]bool, len(form.Friends))
	for i, friend := range form.Friends {
		if friend.ID == form.Self || !friendSteamID(friend.ID) || unique[friend.ID] || len(friend.Name) > 384 {
			return errors.New("Steam bridge returned an invalid friend roster.")
		}
		unique[friend.ID] = true
		form.Friends[i].Name = friendName(friend.Name)
	}
	for _, ack := range form.Ack {
		if !bindingSessionID.MatchString(ack) {
			return errors.New("Invalid Steam bridge acknowledgement.")
		}
	}
	if len(form.RX) == 1 && form.RX[0].ID != "" {
		return errors.New("Incoming Steam messages require a native peer identity.")
	}
	if d := form.Decision; d != nil && d.Action != "" {
		if !bindingSessionID.MatchString(d.Invite) || (d.Action != "accept" && d.Action != "decline" && d.Action != "end") {
			return errors.New("Invalid in-game Steam Friends decision.")
		}
	}
	return nil
}

func (a *App) handleFriendBridge(w http.ResponseWriter, r *http.Request) {
	var form friendBridgeForm
	if !readJSON(w, r, &form) {
		a.auditFriend("request rejected")
		return
	}
	if err := validateFriendBridge(&form); err != nil {
		a.auditFriend("request rejected")
		writeError(w, http.StatusBadRequest, err)
		return
	}
	now := time.Now()
	c := &a.friends
	c.mu.Lock()
	root, bindings, running := a.friendScope()
	if root == "" || !running || bindings.Session != form.Session || bindings.Stale ||
		bindings.Status != "ready" || now.Sub(time.Unix(bindings.Generated, 0)) > bindingMaxAge {
		c.mu.Unlock()
		a.noteOnce("Steam Friends bridge waiting", "warn", "Waiting for a fresh game session in the selected BepInEx profile.", true)
		writeError(w, http.StatusConflict, errors.New("Wait for Player Sync to see the running game's binding snapshot."))
		return
	}
	response, events := c.bridge(now, root, form)
	c.mu.Unlock()
	a.noteOnce("Steam Friends bridge waiting", "warn", "", false)
	for _, outcome := range events {
		a.auditFriend(outcome)
	}
	writeJSON(w, http.StatusOK, response)
}

func (c *friendCoordinator) bridge(now time.Time, root string, form friendBridgeForm) (friendBridgeView, []string) {
	events := make([]string, 0, 4)
	if change := c.maintain(now, root); change != "" {
		events = append(events, change)
	}
	if c.self != "" && (c.self != form.Self || c.gameSession != form.Session) {
		c.reset("The active Steam account or game session changed.")
		events = append(events, "game identity changed")
	}
	c.root, c.gameSession, c.self = root, form.Session, form.Self
	c.enabled, c.heartbeat = form.Enabled, now
	if !form.Enabled {
		if c.prompt != nil {
			events = append(events, "disabled")
		}
		c.clear("Steam Friends Sync is disabled in ModConfMenu.")
		c.friends = nil
		return friendBridgeView{OK: true, Note: c.note, TX: []friendPacket{}}, events
	}
	c.friends = form.Friends
	if c.prompt != nil {
		if peer, ok := c.peer(c.prompt.Peer); ok {
			c.prompt.Name = peer.Name
		} else {
			c.clear("The other player is no longer in the Steam friend roster.")
			events = append(events, "friend unavailable")
		}
	}
	if len(form.Ack) == 1 && len(c.tx) != 0 && c.tx[0].offered &&
		c.tx[0].packet.ID == form.Ack[0] {
		events = append(events, c.tx[0].wire.Kind+" delivered to Steam")
		c.tx = slices.Delete(c.tx, 0, 1)
	}
	if len(form.RX) == 1 {
		outcome, err := c.receive(now, form.RX[0])
		if err != nil {
			outcome = "peer frame rejected"
		}
		if outcome != "" {
			events = append(events, outcome)
		}
	}
	note := c.note
	if d := form.Decision; d != nil && d.Action != "" {
		if err := c.act(now, *d, nil); err == nil {
			note = c.note
			events = append(events, d.Action+" confirmed locally")
		} else {
			note = err.Error()
		}
	}
	result := friendBridgeView{OK: true, Note: note, TX: []friendPacket{}}
	if c.prompt != nil {
		prompt := *c.prompt
		result.Prompt = &prompt
	}
	for len(c.tx) != 0 {
		frame := &c.tx[0]
		if _, ok := c.peer(frame.packet.Peer); !ok || frame.wire.At < now.Add(-2*time.Minute).Unix() {
			events = append(events, "expired transfer omitted")
			c.tx = slices.Delete(c.tx, 0, 1)
			continue
		}
		frame.offered = true
		result.TX = append(result.TX, frame.packet)
		break
	}
	return result, events
}

func (a *App) auditFriend(outcome string) {
	if outcome == "" {
		return
	}
	level := "info"
	if strings.Contains(outcome, "reject") || strings.Contains(outcome, "failed") ||
		strings.Contains(outcome, "omitted") || outcome == "replay" || outcome == "disconnected" {
		level = "warn"
	}
	a.flag("Steam Friends "+outcome, level, "Steam Friends "+outcome+".")
}

func (a *App) currentFriends() friendView {
	now := time.Now()
	c := &a.friends
	c.mu.Lock()
	outcome := a.maintainFriends(now)
	view := friendView{OK: true, Enabled: c.enabled, Online: c.bridgeFresh(now), Note: c.note,
		Friends: []steamFriend{}, Remote: c.remote, Pack: c.pack, Requested: c.requested, Attachment: c.attachment}
	if view.Online {
		view.Friends = append(view.Friends, c.friends...)
	}
	if c.prompt != nil {
		p := *c.prompt
		view.Prompt = &p
	}
	local := c.local
	c.mu.Unlock()
	a.auditFriend(outcome)
	if len(view.Remote) != 0 && len(local) != 0 {
		ours, err := decodeFriendSnapshot(local)
		theirs, remoteErr := decodeFriendSnapshot(view.Remote)
		if err == nil && remoteErr == nil {
			comparison := compareFriendSnapshots(ours, theirs)
			view.Comparison = &comparison
		}
	}
	return view
}

func (a *App) handleFriendView(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, a.currentFriends())
}

func (a *App) handleFriendAction(w http.ResponseWriter, r *http.Request) {
	var form friendAction
	if !readJSON(w, r, &form) {
		a.auditFriend("action rejected")
		return
	}
	fail := func(err error) {
		a.auditFriend("action rejected")
		writeError(w, http.StatusConflict, err)
	}
	c := &a.friends
	var body json.RawMessage
	var err error
	needsEvidence := form.Action == "share-pack" || form.Action == "preview-attachment" || form.Action == "share-attachment"
	var root, session string
	if needsEvidence {
		c.mu.Lock()
		outcome := a.maintainFriends(time.Now())
		active := c.prompt != nil && c.prompt.Active && c.prompt.Invite == form.Invite && c.online(time.Now())
		root, session = c.root, c.gameSession
		c.mu.Unlock()
		a.auditFriend(outcome)
		if !active {
			fail(errors.New("Both players need to approve a live Steam Friends session before sharing evidence."))
			return
		}
		if form.Action == "share-pack" {
			var code string
			code, err = a.friendPack(root, form.ProfileID, form.Revision)
			if err == nil {
				body, err = json.Marshal(code)
			}
		} else {
			body, err = a.friendAttachment(root, session, form.DraftID, form.AttachmentKind)
		}
		if err != nil {
			fail(err)
			return
		}
		if form.Action == "share-attachment" && form.Digest != friendAttachmentDigest(body) {
			fail(errors.New("The evidence changed. Open its preview again before sending."))
			return
		}
	}
	now := time.Now()
	c.mu.Lock()
	outcome := a.maintainFriends(now)
	switch {
	case needsEvidence && (root != c.root || session != c.gameSession || c.prompt == nil ||
		!c.prompt.Active || c.prompt.Invite != form.Invite || !c.online(now)):
		err = errors.New("The game profile or Steam Friends session changed during review.")
	case form.Action != "preview-attachment":
		err = c.act(now, form, body)
	}
	c.mu.Unlock()
	a.auditFriend(outcome)
	if err != nil {
		fail(err)
		return
	}
	a.auditFriend(form.Action + " confirmed locally")
	if form.Action == "preview-attachment" {
		writeJSON(w, http.StatusOK, struct {
			OK         bool            `json:"ok"`
			Attachment json.RawMessage `json:"attachment"`
			Digest     string          `json:"digest"`
		}{true, body, friendAttachmentDigest(body)})
		return
	}
	writeJSON(w, http.StatusOK, a.currentFriends())
}

func (a *App) watchFriends(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			a.refreshFriendDiagnostics(now)
		}
	}
}

func (a *App) friendDiagnosticsJSON(root, gameSession string, since time.Time) (json.RawMessage, error) {
	snapshot, err := a.captureFriendSnapshot(root, gameSession, since)
	if err != nil {
		return nil, err
	}
	return json.Marshal(snapshot)
}

func (a *App) refreshFriendDiagnostics(now time.Time) {
	c := &a.friends
	c.mu.Lock()
	outcome := a.maintainFriends(now)
	root := c.root
	p := c.prompt
	if p == nil || !p.Active || !c.online(now) || !c.scanPending && (!p.Live || now.Before(c.nextScan)) {
		c.mu.Unlock()
		a.auditFriend(outcome)
		return
	}
	invite, session := p.Invite, c.gameSession
	// Include a short history on the initial exchange. Keeping this window
	// fixed prevents repeated transmission of a changing wall-clock field.
	since := c.started.Add(-5 * time.Minute)
	force, before := c.forceScan, c.local
	c.scanPending, c.forceScan = false, false
	c.nextScan = now.Add(8 * time.Second)
	c.mu.Unlock()
	a.auditFriend(outcome)

	// Automatic updates compare the captured errors first. A full mod
	// inventory scan happens only when sending a changed snapshot.
	if !force && len(before) != 0 {
		prior, err := decodeFriendSnapshot(before)
		if err == nil && slices.Equal(prior.Errors, a.captureFriendErrors(root, session, since)) {
			return
		}
	}
	body, err := a.friendDiagnosticsJSON(root, session, since)
	queued := false
	c.mu.Lock()
	now = time.Now()
	outcome = a.maintainFriends(now)
	if c.prompt == nil || c.prompt.Invite != invite || !c.online(now) || c.root != root ||
		c.gameSession != session {
		c.mu.Unlock()
		a.auditFriend(outcome)
		a.auditFriend("stale diagnostic scan omitted")
		return
	}
	if err == nil && (force || !bytes.Equal(body, c.local)) {
		err = c.queue(now, "snapshot", body)
		if err == nil {
			c.local = body
			queued = true
		}
	}
	if err != nil {
		c.note = "The local diagnostic snapshot could not be queued. Use Send diagnostics to retry."
	}
	c.mu.Unlock()
	if err != nil {
		a.auditFriend("diagnostic scan or queue failed")
	} else if queued {
		a.auditFriend("diagnostics queued")
	}
}
