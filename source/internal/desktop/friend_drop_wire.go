package desktop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"time"

	"github.com/pion/webrtc/v4"
)

const (
	friendDropDomain      = "player-sync/friend-drop/v1/"
	friendDropSignalLimit = 24 << 10
	friendDropChunk       = 16 << 10
	friendDropPoll        = 4 * time.Second
	friendDropReceiptWait = 5 * time.Second
	friendDropMagic       = "PSD1"
	friendDropHeaderSize  = len(friendDropMagic) + 4 + sha256.Size
)

var (
	errFriendDropCode     = errors.New("Enter a valid sharing code and choose the Steam friend who enabled it.")
	errFriendDropExpired  = errors.New("This sharing code is unavailable. Ask your friend to start a new transfer.")
	errFriendDropConnect  = errors.New("The desktops could not connect directly. Keep both open and try with a new sharing code.")
	errFriendDropData     = errors.New("The received file did not match its transfer details.")
	errFriendDropSize     = errors.New("Choose one mod ZIP up to 32 MiB.")
	errFriendDropRejected = errors.New("The recipient could not stage this mod ZIP.")
	errFriendDropReceipt  = errors.New("The mod ZIP is in the inbox. The sender's receipt confirmation was interrupted.")
)

type friendDropTransport struct {
	exchange  packExchangeHTTP
	localOnly bool
}

func newFriendDropCode() string {
	return newPackInvite()
}

func validFriendDropCode(code string) bool {
	_, err := canonicalPackInvite(code)
	return err == nil
}

func friendDropSignalKeys(code, sender, receiver, direction string) (packExchangeKeys, error) {
	canonical, err := canonicalPackInvite(code)
	if err != nil || !friendSteamID(sender) || !friendSteamID(receiver) || sender == receiver {
		return packExchangeKeys{}, errFriendDropCode
	}
	// A code authorizes one sender and recipient. Public Steam IDs alone
	// do not grant signal access. This domain is exclusive to mod delivery.
	return deriveExchangeKeys([]byte(canonical), friendDropDomain+sender+"/"+receiver+"/"+direction+"/")
}

func (t friendDropTransport) publishSignal(ctx context.Context, key packExchangeKeys, desc webrtc.SessionDescription) (int64, error) {
	payload, err := json.Marshal(desc)
	if err != nil || len(payload) > friendDropSignalLimit {
		return 0, errFriendDropConnect
	}
	return t.exchange.publish(ctx, key, string(payload))
}

func (t friendDropTransport) claimSignal(ctx context.Context, key packExchangeKeys, kind webrtc.SDPType) (webrtc.SessionDescription, error) {
	var desc webrtc.SessionDescription
	raw, err := t.exchange.claimPayload(ctx, key, friendDropSignalLimit)
	if err != nil {
		return desc, err
	}
	if json.Unmarshal(raw, &desc) != nil || desc.Type != kind || desc.SDP == "" {
		return desc, errFriendDropConnect
	}
	return desc, nil
}

func (t friendDropTransport) endSignal(key packExchangeKeys) {
	// A canceled parent request must still revoke an unclaimed signal.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = t.exchange.cancel(ctx, key)
}

func (t friendDropTransport) receive(ctx context.Context, code, sender, receiver string, ready func(), accept func([]byte) error) error {
	offerKey, err := friendDropSignalKeys(code, sender, receiver, "offer")
	if err != nil {
		return err
	}
	answerKey, err := friendDropSignalKeys(code, sender, receiver, "answer")
	if err != nil {
		return err
	}
	if accept == nil {
		return errFriendDropRejected
	}
	ctx, cancel := context.WithTimeout(ctx, packExchangeTTL)
	defer cancel()

	pc, dc, err := directPeer(t.localOnly)
	if err != nil {
		return errFriendDropConnect
	}
	defer pc.Close()
	wire := bindDirect(dc)
	offer, err := directSDP(ctx, pc, nil)
	if err != nil {
		return friendDropContextError(ctx, errFriendDropConnect)
	}
	expiry, err := t.publishSignal(ctx, offerKey, offer)
	if err != nil {
		// A response can be interrupted after the service stores a signal.
		t.endSignal(offerKey)
		return friendDropContextError(ctx, err)
	}
	defer t.endSignal(offerKey)
	if ready != nil {
		ready()
	}
	transferCtx, expire := context.WithDeadline(ctx, time.Unix(expiry, 0))
	defer expire()

	poll := friendDropPoll
	if t.localOnly {
		poll = 20 * time.Millisecond
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		answer, err := t.claimSignal(transferCtx, answerKey, webrtc.SDPTypeAnswer)
		if err == nil {
			if pc.SetRemoteDescription(answer) != nil || wire.wait(transferCtx) != nil {
				return friendDropContextError(transferCtx, errFriendDropConnect)
			}
			return receiveFriendDropFile(transferCtx, wire, accept)
		}
		if !errors.Is(err, errPackExchangeGone) {
			return friendDropContextError(transferCtx, err)
		}
		select {
		case <-transferCtx.Done():
			return friendDropContextError(ctx, errFriendDropExpired)
		case <-tick.C:
		}
	}
}

func (t friendDropTransport) send(ctx context.Context, code, sender, receiver string, data []byte) error {
	if len(data) == 0 || len(data) > maxLocalZIPBytes {
		return errFriendDropSize
	}
	offerKey, err := friendDropSignalKeys(code, sender, receiver, "offer")
	if err != nil {
		return err
	}
	answerKey, err := friendDropSignalKeys(code, sender, receiver, "answer")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()

	offer, err := t.claimSignal(ctx, offerKey, webrtc.SDPTypeOffer)
	if errors.Is(err, errPackExchangeGone) {
		return friendDropContextError(ctx, errFriendDropExpired)
	}
	if err != nil {
		return friendDropContextError(ctx, err)
	}
	pc, dc, err := directPeer(t.localOnly)
	if err != nil {
		return errFriendDropConnect
	}
	defer pc.Close()
	wire := bindDirect(dc)
	answer, err := directSDP(ctx, pc, &offer)
	if err != nil {
		return friendDropContextError(ctx, errFriendDropConnect)
	}
	if _, err := t.publishSignal(ctx, answerKey, answer); err != nil {
		t.endSignal(answerKey)
		return friendDropContextError(ctx, err)
	}
	defer t.endSignal(answerKey)
	if wire.wait(ctx) != nil {
		return friendDropContextError(ctx, errFriendDropConnect)
	}
	return sendFriendDropFile(ctx, wire, data)
}

func friendDropContextError(ctx context.Context, fallback error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return fallback
}

func sendFriendDropFile(ctx context.Context, wire *directWire, data []byte) error {
	digest := sha256.Sum256(data)
	header := make([]byte, 0, friendDropHeaderSize)
	header = append(header, friendDropMagic...)
	header = binary.BigEndian.AppendUint32(header, uint32(len(data)))
	header = append(header, digest[:]...)
	if wire.send(ctx, header) != nil {
		return friendDropContextError(ctx, errFriendDropConnect)
	}
	for len(data) > 0 {
		n := min(len(data), friendDropChunk)
		if wire.send(ctx, data[:n]) != nil {
			return friendDropContextError(ctx, errFriendDropConnect)
		}
		data = data[n:]
	}
	if wire.send(ctx, []byte{0}) != nil {
		return friendDropContextError(ctx, errFriendDropConnect)
	}
	result, err := wire.receive(ctx)
	if err != nil {
		return friendDropContextError(ctx, errFriendDropConnect)
	}
	if len(result) != 1+sha256.Size || (result[0] != 0 && result[0] != 1) || !bytes.Equal(result[1:], digest[:]) {
		return errFriendDropData
	}
	if wire.send(ctx, []byte{2}) == nil {
		// Give the recipient time to read the acknowledgment before closing SCTP.
		timer := time.NewTimer(friendDropReceiptWait)
		defer timer.Stop()
		select {
		case <-wire.closed:
		case <-timer.C:
		case <-ctx.Done():
		}
	}
	if result[0] == 0 {
		return errFriendDropRejected
	}
	return nil
}

func receiveFriendDropFile(ctx context.Context, wire *directWire, accept func([]byte) error) error {
	header, err := wire.receive(ctx)
	if err != nil {
		return friendDropContextError(ctx, errFriendDropConnect)
	}
	if len(header) != friendDropHeaderSize || string(header[:len(friendDropMagic)]) != friendDropMagic {
		return errFriendDropData
	}
	size := int(binary.BigEndian.Uint32(header[len(friendDropMagic):]))
	if size <= 0 || size > maxLocalZIPBytes {
		return errFriendDropSize
	}
	data := make([]byte, size)
	for offset := 0; offset < size; {
		frame, err := wire.receive(ctx)
		if err != nil {
			return friendDropContextError(ctx, errFriendDropConnect)
		}
		if len(frame) != min(friendDropChunk, size-offset) {
			return errFriendDropData
		}
		offset += copy(data[offset:], frame)
	}
	end, err := wire.receive(ctx)
	if err != nil {
		return friendDropContextError(ctx, errFriendDropConnect)
	}
	digest := sha256.Sum256(data)
	if len(end) != 1 || end[0] != 0 || !bytes.Equal(header[friendDropHeaderSize-sha256.Size:], digest[:]) {
		return errFriendDropData
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	stagingErr := accept(data)
	status := byte(1)
	if stagingErr != nil {
		status = 0
	}
	if wire.send(ctx, append([]byte{status}, digest[:]...)) == nil {
		confirmCtx, cancel := context.WithTimeout(ctx, friendDropReceiptWait)
		defer cancel()
		ack, err := wire.receive(confirmCtx)
		if err == nil && len(ack) == 1 && ack[0] == 2 {
			return stagingErr
		}
	}
	if stagingErr != nil {
		return stagingErr
	}
	return errFriendDropReceipt
}
