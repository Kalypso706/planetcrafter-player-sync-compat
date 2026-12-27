package desktop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

const (
	repairPeerPoll      = 2 * time.Second
	repairPeerReplyPoll = 3 * time.Second
	repairPeerHeartbeat = 8 * time.Second
	repairPeerSilence   = 4 * repairPeerHeartbeat
)

type repairPeerTransport struct {
	exchange packExchangeHTTP
	relay    friendRelayHTTP
}

func officialRepairPeerTransport() repairPeerTransport {
	return repairPeerTransport{exchange: officialPackExchange(), relay: officialFriendRelay()}
}

type repairPeerHandshake struct {
	Protocol  string           `json:"protocol"`
	Challenge string           `json:"challenge"`
	Catalog   string           `json:"catalog"`
	Role      string           `json:"role"`
	Reader    friendRelayGrant `json:"reader"`
}

type repairPeerPair struct {
	challenge        string
	sender, receiver *friendRelay
	published        *packExchangeKeys
}

type repairPeerFrame struct {
	Protocol   string               `json:"protocol"`
	Challenge  string               `json:"challenge"`
	Catalog    string               `json:"catalog"`
	Role       string               `json:"role"`
	Ready      bool                 `json:"ready"`
	Epoch      uint64               `json:"epoch,omitempty"`
	EpochToken string               `json:"epochToken,omitempty"`
	Gate       string               `json:"gate,omitempty"`
	Request    *repairPeerOperation `json:"request,omitempty"`
	Result     *repairPeerResult    `json:"result,omitempty"`
}

func decodeRepairPeer(raw []byte, target any) bool {
	if len(raw) == 0 || len(raw) > repairPeerWireLimit {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	return decoder.Decode(target) == nil && errors.Is(decoder.Decode(new(any)), io.EOF)
}

func (h repairPeerTransport) sendHandshake(ctx context.Context, keys packExchangeKeys,
	session *repairPeerSession, pair repairPeerPair) error {
	raw, err := json.Marshal(repairPeerHandshake{Protocol: repairPeerProtocol, Challenge: pair.challenge,
		Catalog: session.catalog.Digest, Role: session.role, Reader: pair.sender.grant})
	if err != nil {
		return err
	}
	_, err = h.exchange.publish(ctx, keys, string(raw))
	return err
}

func (h repairPeerTransport) receiveHandshake(ctx context.Context, keys packExchangeKeys, role,
	catalog string) (string, *friendRelay, error) {
	raw, err := h.exchange.claimPayload(ctx, keys, repairPeerWireLimit)
	if err != nil {
		return "", nil, err
	}
	var offer repairPeerHandshake
	if !decodeRepairPeer(raw, &offer) || offer.Protocol != repairPeerProtocol || offer.Role != role ||
		offer.Catalog != catalog || !validSupportChallenge(offer.Challenge) {
		return "", nil, errPackExchangeData
	}
	receiver, err := h.relay.connect(offer.Reader, time.Now())
	if err != nil {
		return "", nil, errPackExchangeData
	}
	return offer.Challenge, receiver, nil
}

func repairPeerNetworkReason(ctx context.Context, err error) string {
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return "expired"
	case errors.Is(ctx.Err(), context.Canceled):
		return "disconnected"
	case errors.Is(err, errPackExchangeGone):
		return "invite-unavailable"
	case errors.Is(err, errPackExchangeData):
		return "invalid-data"
	default:
		return "unavailable"
	}
}

func (a *App) establishRepairPeer(ctx context.Context, h repairPeerTransport, s *repairPeerSession,
	code, display string) (repairPeerPair, error) {
	var pair repairPeerPair
	offer, err := deriveExchangeKeys([]byte(code), repairPeerDomain+"offer/")
	if err != nil {
		return pair, err
	}
	reply, err := deriveExchangeKeys([]byte(code), repairPeerDomain+"reply/")
	if err != nil {
		return pair, err
	}
	if s.role == "host" {
		pair.challenge, err = newFriendID()
	} else {
		pair.challenge, pair.receiver, err = h.receiveHandshake(ctx, offer, "host", s.catalog.Digest)
	}
	if err != nil {
		return pair, err
	}
	pair.sender, err = h.relay.reserve(ctx)
	if err != nil {
		return pair, err
	}
	if s.role == "helper" {
		pair.published = &reply
		return pair, h.sendHandshake(ctx, reply, s, pair)
	}
	pair.published = &offer
	if err := h.sendHandshake(ctx, offer, s, pair); err != nil {
		return pair, err
	}
	a.mu.Lock()
	_, current := a.repairPeerCurrentLocked(s, time.Now())
	if current {
		s.code = display
		a.countRepairPeerLocked("offer available")
	}
	a.mu.Unlock()
	if !current {
		return pair, context.Canceled
	}
	ticker := time.NewTicker(repairPeerReplyPoll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return pair, ctx.Err()
		case <-ticker.C:
		}
		a.mu.Lock()
		_, current := a.repairPeerCurrentLocked(s, time.Now())
		a.mu.Unlock()
		if !current {
			return pair, context.Canceled
		}
		challenge, receiver, err := h.receiveHandshake(ctx, reply, "helper", s.catalog.Digest)
		if errors.Is(err, errPackExchangeGone) {
			continue
		}
		if err != nil {
			return pair, err
		}
		if receiver.grant.Read == pair.sender.grant.Read {
			return pair, errPackExchangeData
		}
		pair.receiver = receiver
		if challenge != pair.challenge {
			return pair, errPackExchangeData
		}
		return pair, nil
	}
}

func (a *App) promptRepairPeer(s *repairPeerSession, pair repairPeerPair, expire time.Time) bool {
	proof, err := newFriendID()
	if err != nil {
		return false
	}
	host, helper := pair.sender, pair.receiver
	if s.role == "helper" {
		host, helper = helper, host
	}
	phrase := repairPeerPhrase(pair.challenge, host.grant, helper.grant)
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	_, ok := a.repairPeerCurrentLocked(s, now)
	if !ok || !now.Before(expire) {
		return false
	}
	s.code, s.phase, s.phrase, s.proof = "", "verify", phrase, proof
	s.expires, s.transportExpires = earlierRepairPeerTime(s.expires, expire), expire
	a.countRepairPeerLocked("verification required")
	return true
}

func repairPeerPhrase(challenge string, host, helper friendRelayGrant) string {
	// The displayed comparison binds both directional grants to this pair.
	// Its transcript contains only protocol fixed ASCII or base64url values.
	sum := sha256.Sum256([]byte(repairPeerDomain + "phrase/" + challenge + "/" +
		host.Read + "/" + host.Key + "/" + helper.Read + "/" + helper.Key))
	code := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(sum[:10])
	return code[:4] + "-" + code[4:8] + "-" + code[8:12] + "-" + code[12:]
}

func earlierRepairPeerTime(first, second time.Time) time.Time {
	if first.Before(second) {
		return first
	}
	return second
}

func (a *App) runRepairPeer(ctx context.Context, h repairPeerTransport, s *repairPeerSession, code, display string) {
	pairCtx, cancelPair := context.WithTimeout(ctx, repairPeerPairTTL)
	pair, err := a.establishRepairPeer(pairCtx, h, s, code, display)
	reason := repairPeerNetworkReason(pairCtx, err)
	cancelPair()
	if err == nil {
		expire := time.Unix(min(pair.sender.grant.Expires, pair.receiver.grant.Expires), 0)
		if deadline, ok := ctx.Deadline(); ok {
			expire = earlierRepairPeerTime(expire, deadline)
		}
		if a.promptRepairPeer(s, pair, expire) {
			active, cancelActive := context.WithDeadline(ctx, expire)
			reason = a.exchangeRepairPeerFrames(active, s, pair)
			cancelActive()
		}
	}
	a.mu.Lock()
	a.endRepairPeerLocked(s, reason)
	a.mu.Unlock()
	// Remove local authority and cancel queued game actions before using the
	// worker-owned credentials for bounded, best-effort relay cleanup.
	for _, slot := range []*friendRelay{pair.sender, pair.receiver} {
		if slot != nil {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
			err := slot.revoke(cleanup)
			cancel()
			if err != nil && !errors.Is(err, errFriendRelayExpired) {
				a.observeRepairPeer("relay cleanup deferred")
			}
		}
	}
	if pair.published != nil {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		err := h.exchange.cancel(cleanup, *pair.published)
		cancel()
		if err != nil && !errors.Is(err, errPackExchangeGone) {
			a.observeRepairPeer("pairing cleanup deferred")
		}
	}
	a.mu.Lock()
	if a.repairPeer.session == s {
		a.repairPeer.busy = false
	}
	a.mu.Unlock()
}

func (a *App) exchangeRepairPeerFrames(ctx context.Context, s *repairPeerSession, pair repairPeerPair) string {
	timer := time.NewTimer(0)
	defer timer.Stop()
	lastPeer := time.Now()
	var recent []byte
	var lastSent time.Time
	var failures int
	for {
		select {
		case <-ctx.Done():
			return repairPeerNetworkReason(ctx, ctx.Err())
		case <-timer.C:
		}
		frame, ok := a.captureRepairPeerFrameAt(s, pair.challenge, time.Now)
		if !ok {
			return "disconnected"
		}
		out, ok := a.encodeRepairPeerFrame(frame)
		if !ok {
			return "disconnected"
		}
		var sendErr error
		if !bytes.Equal(recent, out) || time.Since(lastSent) >= repairPeerHeartbeat {
			var sent bool
			sent, sendErr = a.publishRepairPeerFrame(ctx, s, pair.sender, frame, out)
			if sent {
				recent, lastSent = out, time.Now()
			}
		}
		raw, readErr := pair.receiver.receive(ctx)
		if errors.Is(sendErr, errFriendRelayExpired) || errors.Is(readErr, errFriendRelayExpired) {
			return "disconnected"
		}
		if sendErr != nil || readErr != nil {
			failures++
			a.observeRepairPeer("transport failure")
			if failures >= 3 {
				return "unavailable"
			}
		} else {
			failures = 0
		}
		if len(raw) != 0 {
			var frame repairPeerFrame
			if !decodeRepairPeer(raw, &frame) || !frame.valid(s, pair.challenge) {
				a.observeRepairPeer("frame rejected")
				return "invalid-data"
			}
			lastPeer = time.Now()
			a.acceptRepairPeerFrameAt(s, frame, time.Now)
		}
		if time.Since(lastPeer) >= repairPeerSilence {
			return "disconnected"
		}
		timer.Reset(repairPeerPoll << failures)
	}
}

func (a *App) publishRepairPeerFrame(ctx context.Context, s *repairPeerSession, sender *friendRelay,
	frame repairPeerFrame, raw []byte) (bool, error) {
	a.mu.Lock()
	now := time.Now()
	_, current := a.repairPeerCurrentLocked(s, now)
	if !current || frame.Epoch != s.epoch || frame.EpochToken != s.epochToken || frame.Ready != s.confirmed ||
		frame.Gate != "" && frame.Gate != s.phase ||
		frame.Request != nil && (s.phase != "paired" || s.request == nil ||
			frame.Request != &s.request.repairPeerOperation || now.Unix() >= s.request.ExpiresAt) ||
		frame.Result != nil && frame.Result != s.result {
		a.mu.Unlock()
		return false, nil
	}
	send, cancel := context.WithCancel(ctx)
	s.cancelPublish = cancel
	a.mu.Unlock()
	err := sender.publish(send, raw)
	abandoned := send.Err() != nil
	cancel()
	a.mu.Lock()
	s.cancelPublish = nil // A session has only one publishing worker.
	a.mu.Unlock()
	if abandoned {
		return false, nil
	}
	return err == nil, err
}

// A Steam poll can publish newer presence while the relay waits for App.mu.
// Sample the proof clock under that lock on both receive and send. The transport
// heartbeat time remains an independent measure of the last received frame.
func (a *App) captureRepairPeerFrameAt(s *repairPeerSession, challenge string, clock func() time.Time) (repairPeerFrame, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := clock()
	_, ok := a.repairPeerCurrentLocked(s, now)
	if !ok {
		return repairPeerFrame{}, false
	}
	a.refreshRepairPeerRequestLocked(s, now)
	frame := repairPeerFrame{Protocol: repairPeerProtocol, Challenge: challenge,
		Catalog: s.catalog.Digest, Role: s.role, Ready: s.confirmed, Epoch: s.epoch, EpochToken: s.epochToken}
	if s.role == "host" && s.epoch != 0 {
		frame.Gate = s.phase
		if s.phase == "paired" || repairPeerInterrupted(s.result) {
			frame.Result = s.result
		}
	} else if s.role == "helper" && s.phase == "paired" && s.request != nil && now.Unix() < s.request.ExpiresAt {
		frame.Request = &s.request.repairPeerOperation
	}
	return frame, true
}

func (a *App) encodeRepairPeerFrame(frame repairPeerFrame) ([]byte, bool) {
	raw, err := json.Marshal(frame)
	if err != nil || len(raw) > repairPeerWireLimit {
		a.observeRepairPeer("frame omitted")
		return nil, false
	}
	return raw, true
}

func (frame repairPeerFrame) valid(session *repairPeerSession, challenge string) bool {
	if frame.Protocol != repairPeerProtocol || frame.Challenge != challenge || frame.Catalog != session.catalog.Digest ||
		frame.Epoch > repairPeerMaxID || frame.Epoch == 0 && frame.EpochToken != "" ||
		frame.Epoch != 0 && !validSupportChallenge(frame.EpochToken) ||
		!frame.Ready && (frame.Request != nil || frame.Result != nil || frame.Epoch != 0 || frame.Gate != "") {
		return false
	}
	if session.role == "host" {
		return frame.Role == "helper" && frame.Gate == "" && frame.Result == nil &&
			(frame.Request == nil || frame.Epoch != 0 && frame.Request.valid(session.catalog))
	}
	if frame.Role != "host" || frame.Request != nil {
		return false
	}
	switch frame.Gate {
	case "":
		return frame.Epoch == 0 && frame.Result == nil
	case "paired", "resuming", "suspended":
		return frame.Epoch != 0 && (frame.Result == nil ||
			frame.Result.valid(session.catalog) && (frame.Gate == "paired" || repairPeerInterrupted(frame.Result)))
	default:
		return false
	}
}

func (result repairPeerResult) valid(catalog *liverepair.Catalog) bool {
	op := repairPeerOperation{ID: result.ID, Repair: result.Repair, Revision: result.Revision, Operation: result.Operation,
		ExpiresAt: 1}
	if !op.valid(catalog) {
		return false
	}
	switch result.Outcome {
	case "shared":
		return op.Operation == "inspect" && result.validInspection(catalog, op)
	case "applied", "unconfirmed":
		if !op.changesGame() {
			return false
		}
	case "declined", "expired", "stale", "unavailable", "failed", "revoked":
	default:
		return false
	}
	return result.Scope == "" && len(result.Builds) == 0 && len(result.Decisions) == 0
}

func (result repairPeerResult) validInspection(catalog *liverepair.Catalog, op repairPeerOperation) bool {
	rule, ok := op.rule(catalog)
	if !ok || result.Scope != repairPeerDisclosure || len(result.Builds) > len(rule.Requires) || len(result.Decisions) > 1 {
		return false
	}
	for i, build := range result.Builds {
		if !slices.Contains(rule.Requires, build) || slices.Contains(result.Builds[:i], build) {
			return false
		}
	}
	for _, row := range result.Decisions {
		if row.ID != op.Repair || row.Revision != op.Revision || catalog.ValidateDecision(row) != nil {
			return false
		}
	}
	return true
}

func (a *App) acceptRepairPeerFrameAt(s *repairPeerSession, frame repairPeerFrame, clock func() time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := clock()
	_, ok := a.repairPeerCurrentLocked(s, now)
	if !ok {
		return
	}
	if s.peerConfirmed && !frame.Ready {
		a.endRepairPeerLocked(s, "invalid-data")
		return
	}
	s.peerConfirmed = frame.Ready
	a.pairRepairPeerLocked(s, now)
	if !s.confirmed || !s.peerConfirmed || s.phase == "verify" {
		if frame.Request != nil || frame.Result != nil {
			a.countRepairPeerLocked("frame before verification")
		}
		return
	}
	if s.role == "host" {
		if frame.Epoch != s.epoch || frame.EpochToken != s.epochToken || s.epoch == 0 || s.phase == "suspended" {
			if frame.Request != nil || frame.Epoch != 0 && frame.Epoch != s.epoch {
				a.countRepairPeerLocked("request outside ready epoch")
			}
			return
		}
		if s.phase == "resuming" {
			if frame.Request == nil {
				a.confirmRepairPeerEpochLocked(s, now)
			} else {
				a.countRepairPeerLocked("request before epoch acknowledgement")
			}
			return
		}
		if s.phase == "paired" && frame.Request != nil {
			a.refreshRepairPeerRequestLocked(s, now)
			a.acceptRepairPeerRequestLocked(s, *frame.Request, now)
		}
		return
	}
	if !a.acceptRepairPeerGateLocked(s, frame, now) {
		return
	}
	a.refreshRepairPeerRequestLocked(s, now)
	if out := frame.Result; out != nil && s.request != nil {
		if !repairPeerResultMatches(out, s.request.repairPeerOperation) {
			a.countRepairPeerLocked("unmatched result")
			return
		}
		s.request, s.result = nil, out
		a.countRepairPeerLocked("result received")
	}
}

func repairPeerResultMatches(result *repairPeerResult, op repairPeerOperation) bool {
	return result.ID == op.ID && result.Operation == op.Operation && result.Repair == op.Repair &&
		result.Revision == op.Revision
}

func (a *App) acceptRepairPeerGateLocked(s *repairPeerSession, frame repairPeerFrame, now time.Time) bool {
	if frame.Epoch < s.epoch || frame.Epoch == 0 {
		if frame.Epoch != 0 || frame.Result != nil {
			a.countRepairPeerLocked("stale host epoch omitted")
		}
		return false
	}
	if frame.Epoch > s.epoch {
		if frame.Gate != "suspended" && frame.Gate != "resuming" {
			a.countRepairPeerLocked("host announced an unacknowledged epoch")
			a.endRepairPeerLocked(s, "invalid-data")
			return false
		}
		s.stopPublish()
		var interrupted *repairPeerResult
		if result := frame.Result; repairPeerInterrupted(result) {
			if s.request != nil && repairPeerResultMatches(result, s.request.repairPeerOperation) ||
				s.result != nil && result.ID == s.result.ID && result.Operation == s.result.Operation &&
					result.Repair == s.result.Repair && result.Revision == s.result.Revision {
				interrupted = result
			}
		}
		if s.request != nil {
			a.countRepairPeerLocked("helper requests cleared for loading")
		}
		s.epoch, s.epochToken, s.phase, s.request, s.result = frame.Epoch, frame.EpochToken, frame.Gate, nil, interrupted
		return false
	}
	if frame.EpochToken != s.epochToken {
		a.countRepairPeerLocked("stale host epoch token omitted")
		return false
	}
	if frame.Gate == "paired" && s.phase == "resuming" {
		a.confirmRepairPeerEpochLocked(s, now)
	}
	return frame.Gate == "paired" && s.phase == "paired"
}

func (a *App) acceptRepairPeerRequestLocked(s *repairPeerSession, op repairPeerOperation, now time.Time) {
	id := repairPeerID(op.ID)
	if id <= s.lastID {
		a.countRepairPeerLocked("duplicate request omitted")
		return
	}
	s.lastID = id
	if s.request != nil {
		a.countRepairPeerLocked("overlapping request omitted")
		return
	}
	s.request = &repairPeerRequest{repairPeerOperation: op, State: "waiting"}
	s.result = nil
	if op.ExpiresAt <= now.Unix() || op.ExpiresAt > min(s.expires.Unix()+2, now.Add(repairPeerRequestTTL+2*time.Second).Unix()) {
		a.finishRepairPeerRequestLocked(s, "expired")
		return
	}
	proof, err := newFriendID()
	if err != nil {
		a.countRepairPeerLocked("local request token unavailable")
		a.finishRepairPeerRequestLocked(s, "unavailable")
		return
	}
	s.request.Proof = proof
	a.countRepairPeerLocked("request received")
}
