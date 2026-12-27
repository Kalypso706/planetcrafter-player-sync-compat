package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"time"
)

type supportFrame struct {
	Protocol  string              `json:"protocol"`
	Challenge string              `json:"challenge"`
	Setup     *supportSummary     `json:"setup,omitempty"`
	Revision  uint64              `json:"revision,omitempty"`
	Suggest   *supportInstruction `json:"suggest,omitempty"`
	Result    *supportResult      `json:"result,omitempty"`
}

var supportVersion = regexp.MustCompile(`^[0-9]{1,4}\.[0-9]{1,4}\.[0-9]{1,4}$`)

func (f supportFrame) valid(role string, challenge string) bool {
	if f.Protocol != supportProtocol || f.Challenge != challenge {
		return false
	}
	if role == "player" {
		return f.Setup == nil && f.Result == nil && f.Revision == 0 && (f.Suggest == nil ||
			f.Suggest.ID > 0 && f.Suggest.ID < 1<<53 && f.Suggest.Revision > 0 && validSupportStep(f.Suggest.Step))
	}
	if f.Suggest != nil || f.Revision == 0 || f.Setup == nil || !supportVersion.MatchString(f.Setup.Version) ||
		!namedManager(f.Setup.Manager) || f.Setup.ProfileCount < 0 || f.Setup.ProfileCount > maxPackProfiles ||
		f.Setup.CompatibilityIssues < 0 || f.Setup.CompatibilityIssues > modpackMaxEntries ||
		(f.Setup.PlayRole != "" && f.Setup.PlayRole != "host" && f.Setup.PlayRole != "guest") {
		return false
	}
	return f.Result == nil || f.Result.ID > 0 && f.Result.ID < 1<<53 &&
		(f.Result.Outcome == "reviewed" || f.Result.Outcome == "declined" || f.Result.Outcome == "expired")
}

func supportHandshakeReason(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "expired"
	case errors.Is(err, errPackExchangeGone):
		return "invite-unavailable"
	case errors.Is(err, errPackExchangeData):
		return "invalid-data"
	default:
		return "unavailable"
	}
}

func (a *App) runSupport(ctx context.Context, h supportTransport, s *supportSession, code string) {
	var sender, receiver *friendRelay
	var published *packExchangeKeys
	reason := func() string {
		offer, err := deriveExchangeKeys([]byte(code), supportDomain+"offer/")
		if err != nil {
			return supportHandshakeReason(err)
		}
		reply, err := deriveExchangeKeys([]byte(code), supportDomain+"reply/")
		if err != nil {
			return supportHandshakeReason(err)
		}
		code = ""
		pair, cancel := context.WithTimeout(ctx, supportPairTTL)
		defer cancel()
		var challenge string
		if s.role == "player" {
			challenge, err = newFriendID()
		} else {
			challenge, receiver, err = h.receiveHandshake(pair, offer)
		}
		if err != nil {
			return supportHandshakeReason(err)
		}
		sender, err = h.relay.reserve(pair)
		if err != nil {
			return supportHandshakeReason(err)
		}
		if s.role == "player" {
			published = &offer
			if err = h.sendHandshake(pair, offer, challenge, sender); err != nil {
				return supportHandshakeReason(err)
			}
			a.updateSupportPair(s, "waiting", "", time.Time{})
			tick := time.NewTicker(supportReplyPoll)
			defer tick.Stop()
			var replyChallenge string
			for {
				select {
				case <-pair.Done():
					return supportHandshakeReason(pair.Err())
				case <-tick.C:
				}
				replyChallenge, receiver, err = h.receiveHandshake(pair, reply)
				if !errors.Is(err, errPackExchangeGone) {
					break
				}
			}
			if err != nil {
				return supportHandshakeReason(err)
			}
			if replyChallenge != challenge || receiver.grant.Read == sender.grant.Read {
				receiver = nil
				return "invalid-data"
			}
		} else {
			published = &reply
			if err = h.sendHandshake(pair, reply, challenge, sender); err != nil {
				return supportHandshakeReason(err)
			}
		}
		expires := time.Unix(min(sender.grant.Expires, receiver.grant.Expires), 0)
		if maxExpiry, ok := ctx.Deadline(); ok && maxExpiry.Before(expires) {
			expires = maxExpiry
		}
		if s.role == "player" {
			a.updateSupportPair(s, "confirm", supportPhrase(challenge, sender, receiver), expires)
		} else {
			a.updateSupportPair(s, "waiting", supportPhrase(challenge, receiver, sender), expires)
		}
		cancel()
		active, cancelActive := context.WithDeadline(ctx, expires)
		defer cancelActive()
		return a.exchangeSupportFrames(active, s, challenge, sender, receiver)
	}()
	a.finishSupport(s, reason)
	// Stop clears local authority first. Relay revocation is best effort with a
	// bounded deadline and uses capabilities owned by this worker only.
	for _, slot := range []*friendRelay{sender, receiver} {
		if slot == nil {
			continue
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		if err := slot.revoke(cleanup); err != nil && !errors.Is(err, errFriendRelayExpired) {
			a.supportAudit("relay revocation delayed")
		}
		cancel()
	}
	if published != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		if err := h.exchange.cancel(cleanup, *published); err != nil && !errors.Is(err, errPackExchangeGone) {
			a.supportAudit("invite revocation delayed")
		}
		cancel()
	}
}

func (a *App) updateSupportPair(s *supportSession, phase, phrase string, expires time.Time) {
	a.support.mu.Lock()
	if a.support.session != s || s.phase == "ended" {
		a.support.mu.Unlock()
		return
	}
	s.phase, s.phrase = phase, phrase
	if !expires.IsZero() {
		s.expires = expires
	}
	a.support.mu.Unlock()
	a.supportAudit("pairing " + phase)
}

func (a *App) exchangeSupportFrames(ctx context.Context, s *supportSession, challenge string, sender, receiver *friendRelay) string {
	tick := time.NewTimer(supportPoll)
	defer tick.Stop()
	var last []byte
	var lastSent, lastPeer time.Time
	var failures int
	for {
		select {
		case <-ctx.Done():
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return "expired"
			}
			return "closed"
		case <-tick.C:
		}
		out, phase := a.outgoingSupport(s, challenge)
		if phase == "ended" {
			return "closed"
		}
		if phase == "active" && lastPeer.IsZero() {
			lastPeer = time.Now()
		}
		// The first player status also acknowledges pairing. Before confirmation
		// the player only checks for revocation and drops unsolicited payloads.
		var sendErr error
		if out != nil && (!bytes.Equal(out, last) || time.Since(lastSent) >= supportHeartbeat) {
			sendErr = sender.publish(ctx, out)
			if sendErr == nil {
				last, lastSent = out, time.Now()
			}
		}
		raw, readErr := receiver.receive(ctx)
		if errors.Is(sendErr, errFriendRelayExpired) || errors.Is(readErr, errFriendRelayExpired) {
			return "disconnected"
		}
		if sendErr != nil || readErr != nil {
			failures++
			a.supportAudit("relay step failed")
			if failures >= 3 {
				return "unavailable"
			}
		} else {
			failures = 0
		}
		if len(raw) != 0 && s.role == "player" && phase != "active" {
			a.supportAudit("frame before consent")
		} else if len(raw) != 0 {
			var frame supportFrame
			if !decodeSupport(raw, &frame) || !frame.valid(s.role, challenge) {
				return "invalid-data"
			}
			lastPeer = time.Now()
			a.acceptSupportFrame(s, frame, time.Now())
		}
		if !lastPeer.IsZero() && time.Since(lastPeer) >= supportSilence {
			return "disconnected"
		}
		tick.Reset(supportPoll << failures)
	}
}

func (a *App) outgoingSupport(s *supportSession, challenge string) ([]byte, string) {
	var setup supportSummary
	var root, libraryRevision string
	a.support.mu.Lock()
	collect := a.support.session == s && s.role == "player" && s.phase == "active"
	a.support.mu.Unlock()
	if collect {
		var err error
		setup, root, libraryRevision, err = a.currentSupportSetup()
		if err != nil {
			a.supportAudit("profile summary unavailable")
		}
	}
	a.support.mu.Lock()
	if a.support.session != s || s.phase == "ended" {
		a.support.mu.Unlock()
		return nil, "ended"
	}
	phase := s.phase
	// Confirmation may arrive while an earlier tick is acquiring the lock.
	// Wait for a tick with a complete, post-confirmation snapshot.
	if phase != "active" || s.role == "player" && !collect {
		a.support.mu.Unlock()
		return nil, "waiting"
	}
	if s.role == "player" && (s.revision == 0 || s.setup != setup || s.root != root || s.libraryRevision != libraryRevision) {
		s.revision++
		s.setup, s.root, s.libraryRevision = setup, root, libraryRevision
	}
	expired := s.proposal != nil && (s.proposal.Expires <= time.Now().Unix() || s.role == "player" && s.proposal.Revision != s.revision)
	if expired {
		s.result = &supportResult{ID: s.proposal.ID, Outcome: "expired"}
		s.proposal = nil
	}
	frame := supportFrame{Protocol: supportProtocol, Challenge: challenge}
	if s.role == "player" {
		frame.Setup, frame.Revision, frame.Result = &setup, s.revision, s.result
	} else {
		frame.Suggest = s.proposal
	}
	a.support.mu.Unlock()
	if expired {
		a.supportAudit("proposal expired")
	}
	raw, err := json.Marshal(frame)
	if err != nil {
		a.supportAudit("frame omitted")
		return nil, phase
	}
	return raw, phase
}

func (a *App) acceptSupportFrame(s *supportSession, frame supportFrame, now time.Time) {
	a.support.mu.Lock()
	if a.support.session != s || s.phase == "ended" || !now.Before(s.expires) {
		a.support.mu.Unlock()
		return
	}
	event := ""
	if s.role == "player" {
		proposal := frame.Suggest
		if s.phase == "active" && proposal != nil && proposal.ID > s.lastID {
			s.lastID = proposal.ID
			if s.proposal == nil && proposal.Revision == s.revision && proposal.Expires > now.Unix() &&
				proposal.Expires <= min(s.expires.Unix()+2, now.Add(supportStepTTL+2*time.Second).Unix()) {
				s.proposal = proposal
				event = "proposal received"
			} else if s.proposal == nil {
				s.result = &supportResult{ID: proposal.ID, Outcome: "expired"}
				event = "proposal stale"
			} else {
				event = "proposal overlapping"
			}
		}
	} else if frame.Revision >= s.revision {
		if s.phase != "active" {
			s.phase, s.phrase = "active", ""
			event = "peer confirmed"
		}
		s.peer, s.revision = frame.Setup, frame.Revision
		if s.proposal != nil && frame.Result != nil && frame.Result.ID == s.proposal.ID {
			s.proposal, s.result = nil, frame.Result
			event = "proposal acknowledged"
		}
	} else {
		event = "status stale"
	}
	a.support.mu.Unlock()
	if event != "" {
		a.supportAudit(event)
	}
}
