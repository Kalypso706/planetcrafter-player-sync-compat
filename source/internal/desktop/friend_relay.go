package desktop

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
)

const (
	friendRelayPath     = "/api/friend-relay"
	friendRelayTTL      = 10 * time.Minute
	friendRelayMax      = 64 << 10
	friendRelayOverhead = 28
	friendRelaySequence = "Player-Sync-Sequence"
)

var (
	errFriendRelayUnavailable = errors.New("the HTTPS crash relay is unavailable")
	errFriendRelayExpired     = errors.New("the HTTPS crash relay mailbox expired or was closed")
)

// The write capability stays on the sender. A peer receives only a read
// capability, expiry and data encryption key through Steam.
type friendRelayGrant struct {
	Read    string `json:"read"`
	Key     string `json:"key"`
	Expires int64  `json:"expires"`
}

type friendRelayReply struct {
	Read    string `json:"read"`
	Write   string `json:"write"`
	Expires int64  `json:"expires"`
}

type friendRelayHTTP struct {
	base   string
	client *http.Client
}

type friendRelay struct {
	http     friendRelayHTTP
	grant    friendRelayGrant
	write    string
	aead     cipher.AEAD
	sequence uint64
}

func officialFriendRelay() friendRelayHTTP {
	return friendRelayHTTP{base: defaultService, client: &http.Client{
		Timeout: 3 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func relayDecodeKey(encoded string) ([]byte, error) {
	if len(encoded) != base64.RawURLEncoding.EncodedLen(32) {
		return nil, errFriendRelayUnavailable
	}
	key, err := base64.RawURLEncoding.Strict().DecodeString(encoded)
	if err != nil || len(key) != 32 {
		return nil, errFriendRelayUnavailable
	}
	return key, nil
}

func (h friendRelayHTTP) connect(grant friendRelayGrant, now time.Time) (*friendRelay, error) {
	if _, err := relayDecodeKey(grant.Read); err != nil {
		return nil, err
	}
	expires := time.Unix(grant.Expires, 0)
	if !expires.After(now) || expires.Sub(now) > friendRelayTTL+5*time.Second {
		return nil, errFriendRelayExpired
	}
	key, err := relayDecodeKey(grant.Key)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, errFriendRelayUnavailable
	}
	seal, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, errFriendRelayUnavailable
	}
	return &friendRelay{http: h, grant: grant, aead: seal}, nil
}

func (h friendRelayHTTP) request(ctx context.Context, method, credential string, sequence uint64, body []byte) (*http.Response, error) {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+friendRelayPath, reader)
	if err != nil {
		return nil, errFriendRelayUnavailable
	}
	if credential != "" {
		req.Header.Set("Authorization", "Bearer "+credential)
	}
	if sequence > 0 {
		req.Header.Set(friendRelaySequence, strconv.FormatUint(sequence, 10))
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, errFriendRelayUnavailable
	}
	if resp.StatusCode == http.StatusNotFound {
		resp.Body.Close()
		return nil, errFriendRelayExpired
	}
	return resp, nil
}

func (h friendRelayHTTP) reserve(ctx context.Context) (*friendRelay, error) {
	resp, err := h.request(ctx, http.MethodPost, "", 0, nil)
	if err != nil {
		// A missing endpoint during reservation means the service has no relay.
		return nil, errFriendRelayUnavailable
	}
	defer resp.Body.Close()
	var reply friendRelayReply
	if resp.StatusCode != http.StatusCreated || !relayReadJSON(resp.Body, &reply) {
		return nil, errFriendRelayUnavailable
	}
	if _, err := relayDecodeKey(reply.Write); err != nil || reply.Read == reply.Write {
		return nil, errFriendRelayUnavailable
	}
	var key [32]byte
	rand.Read(key[:])
	grant := friendRelayGrant{Read: reply.Read, Key: base64.RawURLEncoding.EncodeToString(key[:]), Expires: reply.Expires}
	slot, err := h.connect(grant, time.Now())
	if err != nil {
		return nil, err
	}
	slot.write = reply.Write
	return slot, nil
}

func relayReadJSON(r io.Reader, target any) bool {
	raw, err := io.ReadAll(io.LimitReader(r, 513))
	if err != nil || len(raw) > 512 {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(target) == nil && d.Decode(new(any)) == io.EOF
}

func (r *friendRelay) aad(sequence uint64) []byte {
	return []byte("player-sync-friend-relay-v1:" + r.grant.Read + ":" + strconv.FormatUint(sequence, 10))
}

func (r *friendRelay) publish(ctx context.Context, diagnostic []byte) error {
	if r.write == "" || len(diagnostic) == 0 || len(diagnostic) > friendRelayMax {
		return errFriendRelayUnavailable
	}
	if !time.Now().Before(time.Unix(r.grant.Expires, 0)) {
		return errFriendRelayExpired
	}
	r.sequence++
	sealed := r.aead.Seal(nil, nil, diagnostic, r.aad(r.sequence))
	resp, err := r.http.request(ctx, http.MethodPut, r.write, r.sequence, sealed)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errFriendRelayUnavailable
	}
	return nil
}

func (r *friendRelay) receive(ctx context.Context) ([]byte, error) {
	if !time.Now().Before(time.Unix(r.grant.Expires, 0)) {
		return nil, errFriendRelayExpired
	}
	resp, err := r.http.request(ctx, http.MethodGet, r.grant.Read, r.sequence, nil)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNoContent {
		return nil, nil
	}
	seq, err := strconv.ParseUint(resp.Header.Get(friendRelaySequence), 10, 64)
	if resp.StatusCode != http.StatusOK || err != nil || seq <= r.sequence ||
		resp.Header.Get("Content-Type") != "application/octet-stream" {
		return nil, errFriendRelayUnavailable
	}
	limit := friendRelayMax + friendRelayOverhead
	ciphertext, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit+1)))
	if err != nil || len(ciphertext) > limit {
		return nil, errFriendRelayUnavailable
	}
	plain, err := r.aead.Open(nil, nil, ciphertext, r.aad(seq))
	if err != nil {
		return nil, errFriendRelayUnavailable
	}
	r.sequence = seq
	return plain, nil
}

func (r *friendRelay) revoke(ctx context.Context) error {
	credential := r.write
	if credential == "" {
		credential = r.grant.Read
	}
	resp, err := r.http.request(ctx, http.MethodDelete, credential, 0, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errFriendRelayUnavailable
	}
	return nil
}
