package desktop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"strings"
	"time"

	"github.com/pion/webrtc/v4"
)

const (
	steamDepartureAttribute      = "a=x-playersync-steam-departure:1"
	steamDepartureFrame     byte = 8
	steamDepartureAck       byte = 9
	steamDepartureWait           = 2 * time.Second
)

// Signal an optional capability inside the authenticated SDP offer and answer.
// Pion accepts unknown media attributes. The strict signaling JSON and the
// independent Friend Delivery v1 capability keep their existing shapes.
func advertiseSteamDeparture(desc webrtc.SessionDescription) webrtc.SessionDescription {
	if !strings.HasSuffix(desc.SDP, "\n") {
		desc.SDP += "\r\n"
	}
	desc.SDP += steamDepartureAttribute + "\r\n"
	return desc
}

func supportsSteamDeparture(desc webrtc.SessionDescription) bool {
	for line := range strings.SplitSeq(desc.SDP, "\n") {
		if strings.TrimSuffix(line, "\r") == steamDepartureAttribute {
			return true
		}
	}
	return false
}

func auditSteamDepartureCapability(audit func(string), negotiated bool) {
	if negotiated {
		sessionWireAudit(audit, "guest departure capability negotiated")
		return
	}
	sessionWireAudit(audit, "guest departure capability unavailable")
}

// The authenticated, ordered transfer already accepted a signed readiness
// receipt. Reusing its digest ties both frames to that exact transfer.
func matchesSteamDeparture(frame, receiptAck []byte, kind byte) bool {
	return len(frame) == 1+sha256.Size && frame[0] == kind &&
		len(receiptAck) == 1+sha256.Size && bytes.Equal(frame[1:], receiptAck[1:])
}

func announceSteamDeparture(parent context.Context, wire *directWire, receiptAck []byte, audit func(string)) {
	// Cancellation has already ended the guest session. Only the worker's
	// open transport lives through this brief exchange.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(parent), steamDepartureWait)
	defer cancel()
	if err := wire.send(ctx, append([]byte{steamDepartureFrame}, receiptAck[1:]...)); err != nil {
		sessionWireAudit(audit, "guest departure send failed")
		return
	}
	sessionWireAudit(audit, "guest departure sent")
	for ctx.Err() == nil {
		frame, err := wire.receive(ctx)
		switch {
		case err != nil && ctx.Err() == context.DeadlineExceeded:
			continue
		case err != nil:
			sessionWireAudit(audit, "guest departure link closed before acknowledgment")
			return
		case matchesSteamDeparture(frame, receiptAck, steamDepartureAck):
			sessionWireAudit(audit, "guest departure acknowledged")
			return
		case bytes.Equal(frame, receiptAck), bytes.Equal(frame, []byte{sessionHeartbeatFrame}):
			// An ordinary frame may have been queued before the notice.
		default:
			sessionWireAudit(audit, "guest departure frame omitted while awaiting acknowledgment")
		}
	}
	sessionWireAudit(audit, "guest departure acknowledgment timed out")
}

func acknowledgeSteamDeparture(parent context.Context, wire *directWire, receiptAck []byte, audit func(string)) {
	ctx, cancel := context.WithTimeout(parent, steamDepartureWait)
	defer cancel()
	if err := wire.send(ctx, append([]byte{steamDepartureAck}, receiptAck[1:]...)); err != nil {
		sessionWireAudit(audit, "guest departure acknowledgment send failed")
		return
	}
	sessionWireAudit(audit, "guest departure acknowledgment sent")
	// Allow the guest to receive the acknowledgment before closing our peer.
	for ctx.Err() == nil {
		frame, err := wire.receive(ctx)
		if err != nil {
			break
		}
		if matchesSteamDeparture(frame, receiptAck, steamDepartureFrame) {
			sessionWireAudit(audit, "guest departure replay omitted")
		} else if !bytes.Equal(frame, []byte{sessionHeartbeatFrame}) {
			sessionWireAudit(audit, "guest departure frame omitted after acknowledgment")
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		sessionWireAudit(audit, "guest departure transport close timed out")
	}
}

// Caller holds App.mu. The maintenance worker calls this only after verifying
// the receipt and matching its digest on the authenticated peer connection.
func (a *App) acceptSteamGuestDepartureLocked(s *guestSession, now time.Time) bool {
	i := s.steam
	if i == nil || i.parent == nil || i.parent != a.guestSession || i.parent.steam == nil ||
		i.parent.steam.host == nil || !a.steamHostPeerBoundLocked(s, now) || !a.sessionScopeLocked(i.parent) ||
		s.view.Phase != "running" || s.workerDone ||
		s.view.ReadyUntil <= now.Unix() || !i.hostAnswerClaimed || i.lastProofUntil == 0 {
		return false
	}
	parent := i.parent.steam
	host := parent.host
	if i.parent.view.Phase != "steamWaiting" || host.paused ||
		i.self != parent.self || i.originalGame != parent.originalGame ||
		i.target != host.target || i.hostEpoch != host.epoch {
		return false
	}
	s.view.Phase, s.view.Message = "ended", "The Steam guest returned to the main menu."
	s.view.ReadyUntil = 0
	return true
}
