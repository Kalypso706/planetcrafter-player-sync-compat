package desktop

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/pion/webrtc/v4"
)

const (
	sessionCodePrefix             = "S2-"
	sessionOfferDomain            = "player-sync/guest-session/v2/offer/"
	sessionAnswerDomain           = "player-sync/guest-session/v2/answer/"
	sessionWireVersion            = 2
	sessionReceiptFrame      byte = 4
	sessionAcceptedFrame     byte = 5
	sessionHeartbeatFrame    byte = 6
	sessionFriendDropFrame   byte = 7
	sessionHeartbeatInterval      = 5 * time.Second
	sessionHeartbeatTimeout       = 24 * time.Second
)

var errSessionLink = errors.New("The temporary session connection ended. Create or join a new session to continue")
var errSessionData = errors.New("The temporary session transfer did not match the approved mod list")

type sessionHostHooks struct {
	LocalOnly       bool
	Offered         func(time.Time)
	AnswerClaimed   func(context.Context) error
	Validate        func(context.Context) error
	Ready           func(sessionReceipt)
	Audit           func(string)
	Delivery        *friendDropLink
	AcceptDeparture func(time.Time) bool
}

type sessionGuestHooks struct {
	LocalOnly           bool
	Review              func(context.Context, sessionManifest) ([]string, error)
	Prepare             func(context.Context, sessionManifest, map[string][]byte) (sessionPrepared, error)
	Validate            func(context.Context) error
	Ready               func(sessionReceipt)
	Audit               func(string)
	Delivery            *friendDropLink
	ReturnedToMenu      func() bool
	departureNegotiated bool
}

type sessionOfferSignal struct {
	Version  int
	Binding  sessionBinding
	Manifest sessionManifest
	Reply    string
	JoinBy   int64
	SDP      webrtc.SessionDescription
}

type sessionAnswerSignal struct {
	Version   int
	Binding   sessionBinding
	PublicKey ed25519.PublicKey
	SDP       webrtc.SessionDescription
}

func sessionSignalKeys(code, domain string) (packExchangeKeys, error) {
	code = strings.TrimSpace(code)
	if domain == sessionOfferDomain {
		body, ok := strings.CutPrefix(strings.ToUpper(code), sessionCodePrefix)
		if !ok {
			return packExchangeKeys{}, errPackInviteInvalid
		}
		code = body
	}
	canonical, err := canonicalPackInvite(code)
	if err != nil {
		return packExchangeKeys{}, err
	}
	return deriveExchangeKeys([]byte(canonical), domain)
}

func publishSessionSignal(ctx context.Context, h packExchangeHTTP, key packExchangeKeys, value any) (time.Time, error) {
	data, err := json.Marshal(value)
	if err != nil || len(data) > modpackMaxCode {
		return time.Time{}, errors.New("The approved session mod list is too large for a pairing code")
	}
	expires, err := h.publish(ctx, key, string(data))
	return time.Unix(expires, 0), err
}

func claimSessionSignal(ctx context.Context, h packExchangeHTTP, key packExchangeKeys, value any) error {
	data, err := h.claimPayload(ctx, key, modpackMaxCode)
	if err != nil {
		return err
	}
	if !decodeSessionJSON(data, modpackMaxCode, value) {
		return errSessionData
	}
	return nil
}

func cancelSessionSignal(ctx context.Context, h packExchangeHTTP, key packExchangeKeys, audit func(string)) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := h.cancel(ctx, key); err != nil && !errors.Is(err, errPackExchangeGone) {
		sessionWireAudit(audit, "signal cleanup delayed")
	}
}

func sessionWireAudit(audit func(string), event string) {
	if audit != nil {
		audit(event)
	}
}

func makeSessionBinding(digest string) (sessionBinding, error) {
	var b sessionBinding
	for _, dst := range []*string{&b.ID, &b.Challenge, &b.Generation} {
		value, err := newFriendID()
		if err != nil {
			return sessionBinding{}, err
		}
		*dst = value
	}
	b.Manifest = digest
	b.Expires = time.Now().Add(sessionLifetime).Unix()
	return b, nil
}

func sessionOffer(ctx context.Context, h packExchangeHTTP, invite string, manifest sessionManifest, files map[string][]byte, hooks sessionHostHooks) error {
	digest, err := sessionManifestDigest(manifest)
	if err != nil {
		return err
	}
	if err := validateSessionConfigCoverage(manifest); err != nil {
		sessionWireAudit(hooks.Audit, "host gameplay settings missing")
		return err
	}
	binding, err := makeSessionBinding(digest)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithDeadline(ctx, time.Unix(binding.Expires, 0))
	defer cancel()
	key, err := sessionSignalKeys(invite, sessionOfferDomain)
	if err != nil {
		return err
	}
	reply := newPackInvite()
	answerKey, err := sessionSignalKeys(reply, sessionAnswerDomain)
	if err != nil {
		return err
	}
	pc, dc, err := directPeer(hooks.LocalOnly)
	if err != nil {
		return errSessionLink
	}
	defer pc.Close()
	wire := bindDirect(dc)
	sdp, err := directSDP(ctx, pc, nil)
	if err != nil {
		return errSessionLink
	}
	if hooks.AcceptDeparture != nil {
		sdp = advertiseSteamDeparture(sdp)
	}
	expires, err := publishSessionSignal(ctx, h, key, sessionOfferSignal{
		Version: sessionWireVersion, Binding: binding, Manifest: manifest, Reply: reply,
		JoinBy: time.Now().Add(packExchangeTTL).Unix(), SDP: sdp,
	})
	if err != nil {
		return err
	}
	pending := true
	defer func() {
		if pending {
			cancelSessionSignal(ctx, h, key, hooks.Audit)
			cancelSessionSignal(ctx, h, answerKey, hooks.Audit)
		}
	}()
	if hooks.Offered != nil {
		hooks.Offered(expires)
	}
	answer, err := awaitSessionAnswer(ctx, h, answerKey, expires, hooks.LocalOnly)
	if err != nil {
		return err
	}
	pending = false
	if answer.Version != sessionWireVersion || answer.Binding != binding ||
		len(answer.PublicKey) != ed25519.PublicKeySize || answer.SDP.Type != webrtc.SDPTypeAnswer ||
		len(answer.SDP.SDP) > 24576 {
		sessionWireAudit(hooks.Audit, "answer rejected")
		return errSessionData
	}
	if hooks.AnswerClaimed != nil {
		if err := hooks.AnswerClaimed(ctx); err != nil {
			pending = true
			return err
		}
	}
	if err := pc.SetRemoteDescription(answer.SDP); err != nil {
		sessionWireAudit(hooks.Audit, "answer rejected")
		return errSessionData
	}
	if hooks.AcceptDeparture != nil {
		negotiated := supportsSteamDeparture(answer.SDP)
		auditSteamDepartureCapability(hooks.Audit, negotiated)
		if !negotiated {
			hooks.AcceptDeparture = nil
		}
	}
	return serveTemporarySession(ctx, wire, manifest, files, binding, answer.PublicKey, hooks)
}

func serveTemporarySession(ctx context.Context, wire *directWire, manifest sessionManifest, files map[string][]byte, binding sessionBinding, key ed25519.PublicKey, hooks sessionHostHooks) error {
	if err := sendSessionFiles(ctx, wire, manifest, files); err != nil {
		return err
	}
	sessionWireAudit(hooks.Audit, "requested files sent")
	raw, err := waitSessionReceipt(ctx, wire)
	if err != nil {
		return err
	}
	receipt, err := verifySessionReceipt(raw, binding, key, time.Now())
	if err != nil {
		sessionWireAudit(hooks.Audit, "receipt rejected")
		return err
	}
	if hooks.Validate != nil {
		if err := hooks.Validate(ctx); err != nil {
			return err
		}
	}
	ack := sessionReceiptAcceptance(raw)
	if err := wire.send(ctx, ack); err != nil {
		return errSessionLink
	}
	if hooks.Ready != nil {
		hooks.Ready(receipt)
	}
	sessionWireAudit(hooks.Audit, "receipt accepted")
	return maintainSession(ctx, wire, hooks.Validate, hooks.Audit, raw, ack, sessionMaintenanceHooks{
		delivery: hooks.Delivery, acceptDeparture: hooks.AcceptDeparture,
	})
}

func awaitSessionAnswer(ctx context.Context, h packExchangeHTTP, key packExchangeKeys, expires time.Time, localOnly bool) (sessionAnswerSignal, error) {
	ctx, cancel := context.WithDeadline(ctx, expires)
	defer cancel()
	delay := 3 * time.Second
	if localOnly {
		delay = 50 * time.Millisecond
	}
	tick := time.NewTicker(delay)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return sessionAnswerSignal{}, errPackExchangeGone
		case <-tick.C:
		}
		var answer sessionAnswerSignal
		err := claimSessionSignal(ctx, h, key, &answer)
		if !errors.Is(err, errPackExchangeGone) {
			return answer, err
		}
	}
}

func sessionJoin(ctx context.Context, h packExchangeHTTP, invite string, hooks sessionGuestHooks) error {
	key, err := sessionSignalKeys(invite, sessionOfferDomain)
	if err != nil {
		return err
	}
	var offer sessionOfferSignal
	if err := claimSessionSignal(ctx, h, key, &offer); err != nil {
		return err
	}
	digest, err := sessionManifestDigest(offer.Manifest)
	joinBy := time.Unix(offer.JoinBy, 0)
	now := time.Now()
	if err != nil || offer.Version != sessionWireVersion || !offer.Binding.valid(now) ||
		!joinBy.After(now) || joinBy.After(now.Add(packExchangeTTL+time.Minute)) ||
		offer.Binding.Manifest != digest || offer.SDP.Type != webrtc.SDPTypeOffer || len(offer.SDP.SDP) > 24576 ||
		hooks.Review == nil || hooks.Prepare == nil {
		sessionWireAudit(hooks.Audit, "offer rejected")
		return errSessionData
	}
	if err := validateSessionConfigCoverage(offer.Manifest); err != nil {
		sessionWireAudit(hooks.Audit, "guest offer missing host gameplay settings")
		return err
	}
	ctx, cancel := context.WithDeadline(ctx, time.Unix(offer.Binding.Expires, 0))
	defer cancel()
	signaling, stopSignaling := context.WithDeadline(ctx, joinBy)
	defer stopSignaling()
	missing, err := hooks.Review(signaling, offer.Manifest)
	if err != nil {
		return err
	}
	if !validSessionRequests(offer.Manifest, missing) {
		return errSessionData
	}
	key, err = sessionSignalKeys(offer.Reply, sessionAnswerDomain)
	if err != nil {
		return err
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	defer clear(private)
	pc, dc, err := directPeer(hooks.LocalOnly)
	if err != nil {
		return errSessionLink
	}
	defer pc.Close()
	wire := bindDirect(dc)
	desc, err := directSDP(signaling, pc, &offer.SDP)
	if err != nil {
		return errSessionLink
	}
	hooks.departureNegotiated = hooks.ReturnedToMenu != nil && supportsSteamDeparture(offer.SDP)
	if hooks.departureNegotiated {
		desc = advertiseSteamDeparture(desc)
	}
	if _, err := publishSessionSignal(signaling, h, key, sessionAnswerSignal{
		Version: sessionWireVersion, Binding: offer.Binding, PublicKey: public, SDP: desc,
	}); err != nil {
		return err
	}
	if hooks.ReturnedToMenu != nil {
		auditSteamDepartureCapability(hooks.Audit, hooks.departureNegotiated)
	}
	defer cancelSessionSignal(ctx, h, key, hooks.Audit)
	stopSignaling()
	return receiveTemporarySession(ctx, wire, offer.Manifest, missing, offer.Binding, private, hooks)
}

func receiveTemporarySession(ctx context.Context, wire *directWire, manifest sessionManifest, missing []string, binding sessionBinding, private ed25519.PrivateKey, hooks sessionGuestHooks) error {
	files, err := fetchSessionFiles(ctx, wire, manifest, missing)
	if err != nil {
		return err
	}
	sessionWireAudit(hooks.Audit, "requested files verified")
	preparation, stopPreparation := context.WithTimeout(ctx, 2*time.Minute)
	prepared, err := hooks.Prepare(preparation, manifest, files)
	if err == nil {
		err = preparation.Err()
	}
	stopPreparation()
	if err != nil {
		return err
	}
	receipt, err := signSessionReceipt(binding, prepared, private)
	if err != nil {
		return err
	}
	clear(private)
	raw, err := json.Marshal(receipt)
	if err != nil || len(raw) > sessionReceiptLimit {
		return errSessionReceipt
	}
	if err := sendSessionReceipt(ctx, wire, raw); err != nil {
		return err
	}
	if hooks.Ready != nil {
		hooks.Ready(receipt)
	}
	sessionWireAudit(hooks.Audit, "receipt confirmed")
	return maintainSession(ctx, wire, hooks.Validate, hooks.Audit, nil, sessionReceiptAcceptance(raw), sessionMaintenanceHooks{
		delivery: hooks.Delivery, returnedToMenu: hooks.ReturnedToMenu, departureNegotiated: hooks.departureNegotiated,
	})
}

func sessionReceiptAcceptance(raw []byte) []byte {
	digest := sha256.Sum256(raw)
	return append([]byte{sessionAcceptedFrame}, digest[:]...)
}

func waitSessionReceipt(ctx context.Context, wire *directWire) ([]byte, error) {
	// The guest might still be copying and hashing a full deployment.
	wait, cancel := context.WithTimeout(ctx, 2*time.Minute+10*time.Second)
	defer cancel()
	select {
	case <-wait.Done():
		return nil, errSessionLink
	case <-wire.closed:
		return nil, errSessionLink
	case frame := <-wire.frames:
		if len(frame) <= 1 || frame[0] != sessionReceiptFrame {
			return nil, errSessionReceipt
		}
		return frame[1:], nil
	}
}

func sendSessionReceipt(ctx context.Context, wire *directWire, raw []byte) error {
	frame := append([]byte{sessionReceiptFrame}, raw...)
	ack := sessionReceiptAcceptance(raw)
	for range 3 {
		if err := wire.send(ctx, frame); err != nil {
			return errSessionLink
		}
		wait, cancel := context.WithTimeout(ctx, 6*time.Second)
		result, err := wire.receive(wait)
		waitErr := wait.Err()
		cancel()
		if errors.Is(waitErr, context.DeadlineExceeded) && ctx.Err() == nil {
			continue
		}
		if err != nil {
			return errSessionLink
		}
		if !bytes.Equal(result, ack) {
			return errSessionReceipt
		}
		return nil
	}
	return errSessionLink
}

type sessionMaintenanceHooks struct {
	delivery            *friendDropLink
	acceptDeparture     func(time.Time) bool
	returnedToMenu      func() bool
	departureNegotiated bool
}

func maintainSession(ctx context.Context, wire *directWire, validate func(context.Context) error, audit func(string), receipt, ack []byte, hooks sessionMaintenanceHooks) error {
	heartbeat := time.NewTicker(sessionHeartbeatInterval)
	defer heartbeat.Stop()
	deadline := time.NewTimer(sessionHeartbeatTimeout)
	defer deadline.Stop()
	alive, cancel := context.WithCancel(ctx)
	defer cancel()
	drop := hooks.delivery
	var notices <-chan friendDropNotice
	if drop != nil {
		notices = drop.outgoing
		go drop.negotiate(alive)
	}
	var validation <-chan error
	if validate != nil {
		result := make(chan error, 1)
		done := make(chan struct{})
		go func() {
			defer close(done)
			checks := time.NewTicker(2 * sessionHeartbeatInterval)
			defer checks.Stop()
			for {
				select {
				case <-alive.Done():
					return
				case <-checks.C:
					if err := validate(alive); err != nil {
						result <- err
						return
					}
				}
			}
		}()
		defer func() {
			cancel()
			<-done
		}()
		validation = result
	}
	if hooks.returnedToMenu != nil {
		defer func() {
			if !errors.Is(ctx.Err(), context.Canceled) || !hooks.returnedToMenu() {
				return
			}
			if !hooks.departureNegotiated {
				sessionWireAudit(audit, "guest departure omitted for legacy peer")
				return
			}
			announceSteamDeparture(ctx, wire, ack, audit)
		}()
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wire.closed:
			return errSessionLink
		case <-deadline.C:
			sessionWireAudit(audit, "peer heartbeat timed out")
			return errSessionLink
		case err := <-validation:
			sessionWireAudit(audit, "readiness invalidated")
			return err
		case <-heartbeat.C:
			if err := wire.send(ctx, []byte{sessionHeartbeatFrame}); err != nil {
				return errSessionLink
			}
		case notice := <-notices:
			if !drop.current(time.Now()) || !drop.negotiated() || !notice.valid(time.Now()) {
				continue
			}
			raw, err := json.Marshal(notice)
			if err == nil {
				attempt, stop := context.WithTimeout(ctx, time.Second)
				err = wire.send(attempt, append([]byte{sessionFriendDropFrame}, raw...))
				stop()
			}
			if err != nil {
				sessionWireAudit(audit, "mod delivery notice deferred")
			}
		case frame := <-wire.frames:
			switch {
			case bytes.Equal(frame, []byte{sessionHeartbeatFrame}):
				deadline.Reset(sessionHeartbeatTimeout)
			case receipt != nil && len(frame) > 1 && frame[0] == sessionReceiptFrame && bytes.Equal(frame[1:], receipt):
				if err := wire.send(ctx, ack); err != nil {
					return errSessionLink
				}
			case receipt == nil && bytes.Equal(frame, ack):
				// A retry can receive a second copy of the same acceptance.
			case hooks.acceptDeparture != nil && len(frame) != 0 && frame[0] == steamDepartureFrame:
				if !matchesSteamDeparture(frame, ack, steamDepartureFrame) {
					sessionWireAudit(audit, "guest departure receipt rejected")
					continue
				}
				select {
				case err := <-validation:
					sessionWireAudit(audit, "readiness invalidated")
					return err
				default:
				}
				if !hooks.acceptDeparture(time.Now()) {
					sessionWireAudit(audit, "guest departure state rejected")
					continue
				}
				sessionWireAudit(audit, "guest departure accepted")
				acknowledgeSteamDeparture(ctx, wire, ack, audit)
				return nil
			case drop != nil && len(frame) > 1 && frame[0] == sessionFriendDropFrame:
				var notice friendDropNotice
				if !decodeSessionJSON(frame[1:], 256, &notice) || !notice.valid(time.Now()) {
					sessionWireAudit(audit, "invalid mod delivery notice omitted")
					continue
				}
				drop.accept(notice)
			default:
				sessionWireAudit(audit, "unexpected session frame")
				return errSessionData
			}
		}
	}
}
