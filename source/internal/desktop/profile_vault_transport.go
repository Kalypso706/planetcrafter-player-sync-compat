package desktop

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"time"

	"planetcrafter-player-sync/internal/profilevault"
)

const (
	profileVaultRemotePath = "/api/profile-vault"
	profileVaultAuthDomain = "player-sync/vault/v1/auth"
	profileVaultReference  = "X-Profile-Reference"
)

var (
	errProfileVaultAbsent      = errors.New("no saved player profile")
	errProfileVaultConflict    = errors.New("the saved player profile changed")
	errProfileVaultUnavailable = errors.New("the player profile service is unavailable")
	errProfileVaultInvalid     = errors.New("could not verify the player profile")
)

// The coordinator owns a short-lived instance for one serialized operation.
// The server receives a dedicated capability, never the desktop owner key.
type profileVaultTransport struct {
	endpoint   string
	client     *http.Client
	capability [32]byte
	reference  string
	closed     bool
}

func newProfileVaultTransport(owner []byte) (*profileVaultTransport, error) {
	if len(owner) != 32 {
		return nil, errProfileVaultInvalid
	}
	auth, err := hkdf.Key(sha256.New, owner, nil, profileVaultAuthDomain, 32)
	if err != nil {
		return nil, errProfileVaultInvalid
	}
	defer clear(auth)
	reference := sha256.Sum256(auth)
	vault := &profileVaultTransport{
		endpoint: defaultService + profileVaultRemotePath,
		client: &http.Client{
			Timeout: 8 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
		reference: hex.EncodeToString(reference[:]),
	}
	copy(vault.capability[:], auth)
	return vault, nil
}

func (v *profileVaultTransport) Reference() string {
	return v.reference
}

func (v *profileVaultTransport) Close() {
	clear(v.capability[:])
	v.closed = true
}

func (v *profileVaultTransport) Get(ctx context.Context) ([]byte, string, error) {
	resp, err := v.request(ctx, http.MethodGet, nil, "")
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", errProfileVaultUnavailable
	}
	if resp.Header.Get("Content-Type") != "application/json" ||
		resp.Header.Get("Content-Encoding") != "" || resp.ContentLength > profilevault.MaxBytes {
		return nil, "", errProfileVaultInvalid
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, profilevault.MaxBytes+1))
	if err != nil || len(raw) > profilevault.MaxBytes || profilevault.Validate(raw) != nil {
		return nil, "", errProfileVaultInvalid
	}
	tag := profileVaultETag(raw)
	if !profileVaultHeaderMatches(resp.Header, "ETag", tag) {
		return nil, "", errProfileVaultInvalid
	}
	return raw, tag, nil
}

func (v *profileVaultTransport) Put(ctx context.Context, data []byte, etag string) (string, error) {
	if len(data) > profilevault.MaxBytes || profilevault.Validate(data) != nil {
		return "", errProfileVaultInvalid
	}
	resp, err := v.request(ctx, http.MethodPut, data, etag)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	want := http.StatusOK
	if etag == "" {
		want = http.StatusCreated
	}
	if resp.StatusCode != want {
		return "", errProfileVaultUnavailable
	}
	tag := profileVaultETag(data)
	if !profileVaultHeaderMatches(resp.Header, "ETag", tag) {
		return "", errProfileVaultInvalid
	}
	return tag, nil
}

func (v *profileVaultTransport) Delete(ctx context.Context, etag string) error {
	if etag == "" {
		return errProfileVaultInvalid
	}
	resp, err := v.request(ctx, http.MethodDelete, nil, etag)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		return errProfileVaultUnavailable
	}
	return nil
}

func (v *profileVaultTransport) request(ctx context.Context, method string, payload []byte, etag string) (*http.Response, error) {
	if v.closed || (etag != "" && !validProfileVaultETag(etag)) {
		return nil, errProfileVaultInvalid
	}
	req, err := http.NewRequestWithContext(ctx, method, v.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, errProfileVaultUnavailable
	}
	req.Header.Set("Authorization", "Bearer "+base64.RawURLEncoding.EncodeToString(v.capability[:]))
	req.Header.Set("Cache-Control", "no-store")
	req.Header.Set("Accept-Encoding", "identity")
	if method == http.MethodPut {
		req.Header.Set("Content-Type", "application/json")
		if etag == "" {
			req.Header.Set("If-None-Match", "*")
		}
	}
	if etag != "" {
		req.Header.Set("If-Match", etag)
	}
	resp, err := v.client.Do(req)
	if err != nil {
		return nil, errProfileVaultUnavailable
	}
	// The reference distinguishes an empty vault from a proxy or an older
	// deployment's generic 404. Only the former can trigger a new record.
	var failure error
	identified := profileVaultHeaderMatches(resp.Header, profileVaultReference, v.reference)
	switch {
	case identified && resp.StatusCode == http.StatusNotFound && method != http.MethodPut:
		failure = errProfileVaultAbsent
	case identified && resp.StatusCode == http.StatusPreconditionFailed:
		failure = errProfileVaultConflict
	case !identified || resp.StatusCode < 200 || resp.StatusCode >= 300:
		failure = errProfileVaultUnavailable
	}
	if failure != nil {
		resp.Body.Close()
		return nil, failure
	}
	return resp, nil
}

func validProfileVaultETag(tag string) bool {
	if len(tag) != sha256.Size*2+2 || tag[0] != '"' || tag[len(tag)-1] != '"' {
		return false
	}
	for i := 1; i < len(tag)-1; i++ {
		c := tag[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

func profileVaultHeaderMatches(h http.Header, name, expected string) bool {
	values := h.Values(name)
	return len(values) == 1 && values[0] == expected
}

func profileVaultETag(raw []byte) string {
	digest := sha256.Sum256(raw)
	return "\"" + hex.EncodeToString(digest[:]) + "\""
}
