package desktop

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"io"
	"time"
)

const (
	sessionLifetime      = 2 * time.Hour
	sessionReceiptDomain = "player-sync/guest-session/v2/receipt\n"
	sessionReceiptLimit  = 24 << 10
)

// The encrypted offer fixes these values before the guest signs anything. The
// generation and challenge together bind a receipt to one launch preparation.
type sessionBinding struct {
	ID         string `json:"id"`
	Challenge  string `json:"challenge"`
	Generation string `json:"generation"`
	Manifest   string `json:"manifest"`
	Expires    int64  `json:"expires"`
}

func (b sessionBinding) valid(now time.Time) bool {
	expiry := time.Unix(b.Expires, 0)
	return bindingSessionID.MatchString(b.ID) && bindingSessionID.MatchString(b.Challenge) &&
		bindingSessionID.MatchString(b.Generation) && modpackSHA256Pattern.MatchString(b.Manifest) &&
		expiry.After(now) && expiry.Before(now.Add(sessionLifetime+time.Minute))
}

type sessionPrepared struct {
	RuntimeDigest string            `json:"runtime"`
	UI            map[string]string `json:"ui,omitempty"`
}

func (p sessionPrepared) valid() bool {
	if !modpackSHA256Pattern.MatchString(p.RuntimeDigest) || len(p.UI) > 2 {
		return false
	}
	for id, digest := range p.UI {
		if !approvedPersonalUI(id, digest) {
			return false
		}
	}
	return true
}

type sessionReceipt struct {
	sessionBinding
	sessionPrepared
	Signature []byte `json:"signature,omitempty"`
}

func (r sessionReceipt) signingBytes() []byte {
	r.Signature = nil
	data, _ := json.Marshal(r)
	return append([]byte(sessionReceiptDomain), data...)
}

func signSessionReceipt(b sessionBinding, p sessionPrepared, key ed25519.PrivateKey) (sessionReceipt, error) {
	r := sessionReceipt{sessionBinding: b, sessionPrepared: p}
	if !b.valid(time.Now()) || !p.valid() || len(key) != ed25519.PrivateKeySize {
		return sessionReceipt{}, errSessionReceipt
	}
	r.Signature = ed25519.Sign(key, r.signingBytes())
	return r, nil
}

func verifySessionReceipt(raw []byte, b sessionBinding, key ed25519.PublicKey, now time.Time) (sessionReceipt, error) {
	var r sessionReceipt
	if !decodeSessionJSON(raw, sessionReceiptLimit, &r) || r.sessionBinding != b || !b.valid(now) ||
		len(key) != ed25519.PublicKeySize || !r.sessionPrepared.valid() ||
		!ed25519.Verify(key, r.signingBytes(), r.Signature) {
		return sessionReceipt{}, errSessionReceipt
	}
	return r, nil
}

func decodeSessionJSON(raw []byte, limit int, value any) bool {
	if len(raw) == 0 || len(raw) > limit {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(value) == nil && errors.Is(d.Decode(new(any)), io.EOF)
}

var errSessionReceipt = errors.New("The guest readiness receipt could not be verified")
