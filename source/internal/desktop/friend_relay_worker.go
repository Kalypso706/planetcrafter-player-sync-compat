package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"time"
)

type friendRelaySession struct {
	ctx       context.Context
	cancel    context.CancelFunc
	local     *friendRelay
	sent      bool
	nextSetup time.Time
	uploaded  bool
}

// State changes are protected by friendCoordinator.mu. The worker owns
// HTTP requests and the sender and receiver sequence numbers.
type friendRelayState struct {
	current     *friendRelaySession
	remote      *friendRelay
	revocations []*friendRelay
	skipped     int
}

func (s *friendRelayState) discard(relay *friendRelay) {
	if relay == nil {
		return
	}
	if len(s.revocations) >= 8 {
		s.skipped++
		return
	}
	s.revocations = append(s.revocations, relay)
}

func (c *friendCoordinator) releaseRelay() {
	s := &c.relayState
	if s.current != nil {
		s.current.cancel()
		s.discard(s.current.local)
		s.current = nil
	}
	s.discard(s.remote)
	s.remote = nil
	if c.prompt != nil {
		c.prompt.RelayReady = false
	}
}

func (c *friendCoordinator) receiveRelay(now time.Time, body json.RawMessage) error {
	if c.prompt == nil || !c.prompt.Active || !c.prompt.Relay {
		return errors.New("Both players need to approve crash relay.")
	}
	if c.relayState.remote != nil {
		return errors.New("The friend already supplied a crash relay mailbox.")
	}
	var grant friendRelayGrant
	if !relayReadJSON(bytes.NewReader(body), &grant) {
		return errors.New("Invalid crash relay grant.")
	}
	peer, err := officialFriendRelay().connect(grant, now)
	if err != nil {
		return err
	}
	c.relayState.remote = peer
	return nil
}

func (a *App) watchFriendRelay(ctx context.Context) {
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			a.friends.mu.Lock()
			a.friends.releaseRelay()
			a.friends.mu.Unlock()
			final, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
			a.revokeFriendRelays(final)
			cancel()
			return
		case <-tick.C:
			a.revokeFriendRelays(ctx)
			a.pollFriendRelay(ctx)
		}
	}
}

func (a *App) revokeFriendRelays(ctx context.Context) {
	c := &a.friends
	c.mu.Lock()
	pending := c.relayState.revocations
	skipped := c.relayState.skipped
	c.relayState.revocations = nil
	c.relayState.skipped = 0
	c.mu.Unlock()
	if skipped > 0 {
		a.flag("Friend relay revocations omitted", "warn", "The relay closure queue is full. Its remaining mailboxes will expire automatically.")
	}
	for _, slot := range pending {
		if err := slot.revoke(ctx); err != nil && !errors.Is(err, errFriendRelayExpired) {
			a.flag("Friend relay revocation failures", "warn", "A relay mailbox could not be closed. It will expire automatically.")
		} else {
			a.flag("Friend relay mailboxes closed", "info", "Closed an encrypted crash relay mailbox.")
		}
	}
}

func (a *App) pollFriendRelay(ctx context.Context) {
	a.mu.Lock()
	selected := a.config.settings
	a.mu.Unlock()
	c := &a.friends
	c.mu.Lock()
	now := time.Now()
	p := c.prompt
	if p == nil || !p.Active || !p.Relay || p.Expires <= now.Unix() || selected.Root != c.root || selected.Server != defaultService {
		c.releaseRelay()
		c.mu.Unlock()
		return
	}
	s := &c.relayState
	deadline := c.started.Add(friendRelayTTL)
	if !now.Before(deadline) {
		p.Relay = false
		c.releaseRelay()
		c.note = "The ten-minute crash relay window expired."
		c.mu.Unlock()
		a.flag("Friend relay windows expired", "info", "The approved crash relay window expired.")
		return
	}
	if s.current == nil {
		session, cancel := context.WithDeadline(ctx, deadline)
		s.current = &friendRelaySession{ctx: session, cancel: cancel}
	}
	current := s.current
	local, peer := current.local, s.remote
	online := c.online(now)
	if local == nil && online && !now.Before(current.nextSetup) {
		current.nextSetup = now.Add(15 * time.Second)
		c.mu.Unlock()
		a.prepareFriendRelay(current)
		return
	}
	if local == nil || local.grant.Expires <= now.Unix() {
		if local != nil {
			p.RelayReady = false
			c.note = "The crash relay window expired."
		}
		c.mu.Unlock()
		return
	}
	if !current.sent && online {
		body, err := json.Marshal(local.grant)
		current.sent = err == nil && c.queue(now, "relay", body) == nil
	}
	awaitingSend := false
	for _, queued := range c.tx {
		if queued.wire.Kind == "relay" {
			awaitingSend = true
			break
		}
	}
	p.RelayReady = peer != nil && peer.grant.Expires > now.Unix() && current.sent && !awaitingSend
	if !p.RelayReady {
		c.mu.Unlock()
		return
	}
	root, game, since := c.root, c.gameSession, c.started
	publish := !online && !current.uploaded
	c.mu.Unlock()
	if publish {
		a.sendCrashRelay(current, root, game, since)
	}
	data, err := peer.receive(current.ctx)
	if err != nil {
		if errors.Is(err, errFriendRelayExpired) {
			c.mu.Lock()
			if c.relayState.current == current {
				c.prompt.RelayReady = false
				c.relayState.remote = nil
			}
			c.mu.Unlock()
		}
		a.relayWorkerNotice(current, "The encrypted crash relay could not be read.", true)
		return
	}
	if len(data) == 0 {
		return
	}
	decoded, err := validateFriendDiagnostics(data)
	if err != nil {
		a.relayWorkerNotice(current, "The encrypted crash relay contained invalid diagnostics.", true)
		return
	}
	a.mu.Lock()
	currentSettings := a.config.settings
	a.mu.Unlock()
	c.mu.Lock()
	accepted := c.relayState.current == current && current.ctx.Err() == nil &&
		currentSettings.Root == root && currentSettings.Server == defaultService
	if accepted {
		c.remote = decoded
		c.note = "Received your friend’s crash diagnostics through the encrypted relay."
	}
	c.mu.Unlock()
	if accepted {
		a.flag("Friend relay snapshots received", "info", "Received an encrypted crash diagnostic report.")
	}
}

func (a *App) prepareFriendRelay(current *friendRelaySession) {
	slot, err := officialFriendRelay().reserve(current.ctx)
	if err != nil {
		a.relayWorkerNotice(current, "The HTTPS crash relay is unavailable. Steam sharing can continue.", true)
		return
	}
	c := &a.friends
	c.mu.Lock()
	if c.relayState.current != current || current.ctx.Err() != nil {
		c.relayState.discard(slot)
		c.mu.Unlock()
		return
	}
	current.local = slot
	c.mu.Unlock()
	a.flag("Friend relay mailboxes reserved", "info", "Reserved a short-lived encrypted crash relay mailbox.")
}

func (a *App) sendCrashRelay(current *friendRelaySession, root, game string, since time.Time) {
	data, err := a.friendDiagnosticsJSON(root, game, since)
	if err == nil {
		// Apply the same policy and limits as direct Steam diagnostics.
		data, err = validateFriendDiagnostics(data)
	}
	a.mu.Lock()
	selected := a.config.settings
	a.mu.Unlock()
	if current.ctx.Err() != nil || selected.Root != root || selected.Server != defaultService {
		return
	}
	if err != nil {
		a.relayWorkerNotice(current, "The final crash diagnostics are unavailable.", true)
		return
	}
	if err := current.local.publish(current.ctx, data); err != nil {
		a.relayWorkerNotice(current, "The encrypted crash snapshot could not be sent.", true)
		return
	}
	current.uploaded = true
	a.relayWorkerNotice(current, "Sent approved crash diagnostics through the encrypted relay.", false)
}

func (a *App) relayWorkerNotice(current *friendRelaySession, note string, failed bool) {
	c := &a.friends
	c.mu.Lock()
	changed := c.relayState.current == current && current.ctx.Err() == nil && c.note != note
	if changed {
		c.note = note
	}
	c.mu.Unlock()
	if changed && failed {
		a.flag("Friend relay operations failed", "warn", note)
	} else if changed {
		a.flag("Friend relay snapshots sent", "info", note)
	}
}
