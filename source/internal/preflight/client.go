package preflight

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const capabilityBytes = 32

var (
	ErrInvalid = errors.New("the preparation link or package list is invalid")
	ErrExpired = errors.New("the preparation session is unavailable or expired")
	ErrBusy    = errors.New("the preparation service is busy. Retry shortly")
	ErrService = errors.New("the preparation service could not complete the request")
	ErrData    = errors.New("the preparation session data could not be verified")
)

type Client struct {
	base   string
	client *http.Client
	bulk   *http.Client
	mu     sync.Mutex
	owners map[string]ownerAccess
	guest  string
}

type ownerAccess struct {
	bearer  string
	expires time.Time
}

type sessionAccess struct {
	id     string
	guest  string
	cipher cipher.AEAD
	secret []byte
}

// NewClient accepts the configured HTTPS origin. Plain HTTP is supported only
// on literal loopback addresses for a private test service.
func NewClient(base string) *Client {
	return &Client{
		base:   normalizedOrigin(base),
		client: &http.Client{Timeout: 15 * time.Second, CheckRedirect: noRedirect},
		bulk:   &http.Client{Timeout: BulkTimeout, CheckRedirect: noRedirect},
		owners: make(map[string]ownerAccess),
		guest:  randomHex(),
	}
}

func noRedirect(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }

func normalizedOrigin(value string) string {
	u, err := url.Parse(value)
	if err != nil || u.Host == "" || u.Opaque != "" || u.User != nil ||
		u.RawQuery != "" || u.ForceQuery || u.Fragment != "" || u.RawPath != "" ||
		(u.Path != "" && u.Path != "/") {
		return ""
	}
	host := net.ParseIP(u.Hostname())
	if u.Scheme != "https" && !(u.Scheme == "http" && host != nil && host.IsLoopback()) {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func randomBytes() []byte {
	value := make([]byte, capabilityBytes)
	rand.Read(value)
	return value
}

func randomHex() string { return hex.EncodeToString(randomBytes()) }

func digest(value []byte) string {
	data := sha256.Sum256(value)
	return hex.EncodeToString(data[:])
}

func bearer(value []byte) string { return base64.RawURLEncoding.EncodeToString(value) }

func parseToken(text string) ([]byte, bool) {
	if len(text) != base64.RawURLEncoding.EncodedLen(capabilityBytes) {
		return nil, false
	}
	value, err := base64.RawURLEncoding.Strict().DecodeString(text)
	return value, err == nil && len(value) == capabilityBytes
}

func purposeKey(secret []byte, purpose string) []byte {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("PlayerSync preparation v1/" + purpose))
	return mac.Sum(nil)
}

func newAccess(id string, secret []byte) sessionAccess {
	// Purpose-separated keys keep the HTTP bearer independent of the
	// encryption key. AES-GCM handles nonce generation.
	block, _ := aes.NewCipher(purposeKey(secret, "ciphertext"))
	aead, _ := cipher.NewGCMWithRandomNonce(block)
	return sessionAccess{id: id, guest: bearer(purposeKey(secret, "guest bearer")), cipher: aead, secret: secret}
}

func (c *Client) access(link string) (sessionAccess, error) {
	token, ok := strings.CutPrefix(strings.TrimSpace(link), c.base+LandingPath+"#")
	if c.base == "" || !ok || len(token) != 64+base64.RawURLEncoding.EncodedLen(capabilityBytes) || !IsDigest(token[:64]) {
		return sessionAccess{}, ErrInvalid
	}
	secret, ok := parseToken(token[64:])
	if !ok {
		return sessionAccess{}, ErrInvalid
	}
	return newAccess(token[:64], secret), nil
}

func (s sessionAccess) manifestPath() string       { return Path + "/" + s.id }
func (s sessionAccess) readyPath(dh string) string { return s.manifestPath() + "/ready/" + dh }

func (s sessionAccess) blobHandle(hash string) string {
	return hex.EncodeToString(purposeKey(s.secret, "blob/"+hash))
}

func (s sessionAccess) blobPath(hash string) string {
	return s.manifestPath() + "/blob/" + s.blobHandle(hash)
}

func (s sessionAccess) seal(route string, data []byte) []byte {
	return s.cipher.Seal(nil, nil, data, []byte(route))
}

func (s sessionAccess) open(route string, data []byte) ([]byte, error) {
	plain, err := s.cipher.Open(nil, nil, data, []byte(route))
	if err != nil {
		return nil, ErrData
	}
	return plain, nil
}

func (c *Client) request(ctx context.Context, method, route, token, media string, body []byte, status int) (*http.Response, error) {
	if c.base == "" {
		return nil, ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+route, bytes.NewReader(body))
	if err != nil {
		return nil, ErrInvalid
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Cache-Control", "no-store")
	if media != "" {
		req.Header.Set("Content-Type", media)
	}
	client := c.client
	if strings.Contains(route, "/blob/") {
		client = c.bulk
	}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrService // Avoid URLs containing session handles in UI or logs.
	}
	if resp.StatusCode == status {
		return resp, nil
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound, http.StatusGone:
		return nil, ErrExpired
	case http.StatusTooManyRequests, http.StatusServiceUnavailable, http.StatusInsufficientStorage:
		return nil, ErrBusy
	case http.StatusBadRequest:
		return nil, ErrInvalid
	default:
		return nil, fmt.Errorf("%w (%d)", ErrService, resp.StatusCode)
	}
}

func readBounded(resp *http.Response, limit int64) ([]byte, error) {
	defer resp.Body.Close()
	if resp.ContentLength > limit {
		return nil, ErrData
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, ErrData
	}
	return data, nil
}

func (c *Client) put(ctx context.Context, route, owner string, data []byte) error {
	resp, err := c.request(ctx, http.MethodPut, route, owner, "application/octet-stream", data, http.StatusNoContent)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func (c *Client) remember(id, token string, expiry time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for key, value := range c.owners {
		if !now.Before(value.expires) {
			delete(c.owners, key)
		}
	}
	c.owners[id] = ownerAccess{bearer: token, expires: expiry}
}

func (c *Client) owner(id string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	entry := c.owners[id]
	if !time.Now().Before(entry.expires) {
		delete(c.owners, id)
		return "", ErrExpired
	}
	return entry.bearer, nil
}

// Publish commits a manifest only after all authorized bulk blobs are uploaded.
// The caller reviews distribution rights before including a blob.
func (c *Client) Publish(ctx context.Context, manifest []byte, approved map[string][]byte) (string, time.Time, error) {
	if len(manifest) == 0 || len(manifest) > MaxManifestBytes || len(approved) > MaxBlobs {
		return "", time.Time{}, ErrInvalid
	}
	owner := randomBytes()
	session := newAccess(digest(owner), randomBytes())
	token := bearer(owner)
	guest, _ := parseToken(session.guest)
	form := CreateRequest{GuestDigest: digest(guest), Blobs: make(map[string]int64, len(approved))}
	keys := make([]string, 0, len(approved))
	var length int64
	for hash, data := range approved {
		if len(data) == 0 || len(data) > MaxBlobBytes || digest(data) != hash {
			return "", time.Time{}, ErrInvalid
		}
		length += int64(len(data))
		if length > MaxBundleBytes {
			return "", time.Time{}, ErrInvalid
		}
		keys = append(keys, hash)
		form.Blobs[session.blobHandle(hash)] = int64(len(data)) + SealOverhead
	}
	body, _ := json.Marshal(form)
	route := session.manifestPath()
	resp, err := c.request(ctx, http.MethodPost, route, token, "application/json", body, http.StatusCreated)
	if err != nil {
		return "", time.Time{}, err
	}
	committed := false
	defer func() {
		if !committed {
			abort, cancel := context.WithTimeout(context.WithoutCancel(ctx), 4*time.Second)
			defer cancel()
			_ = c.revoke(abort, route, token)
		}
	}()
	data, err := readBounded(resp, 128)
	var expires Expiration
	if err != nil || json.Unmarshal(data, &expires) != nil {
		return "", time.Time{}, ErrData
	}
	expiry := time.Unix(expires.Expires, 0)
	if !validExpiry(expiry) {
		return "", time.Time{}, ErrData
	}
	err = transfer(ctx, keys, func(ctx context.Context, hash string) error {
		blob := session.blobPath(hash)
		return c.put(ctx, blob, token, session.seal(blob, approved[hash]))
	})
	if err != nil {
		return "", time.Time{}, err
	}
	if err := c.put(ctx, route, token, session.seal(route, manifest)); err != nil {
		return "", time.Time{}, err
	}
	c.remember(session.id, token, expiry)
	committed = true
	return c.base + LandingPath + "#" + session.id + bearer(session.secret), expiry, nil
}

func validExpiry(expiry time.Time) bool {
	remaining := time.Until(expiry)
	return remaining > 0 && remaining <= Lifetime+5*time.Second
}

func (c *Client) Review(ctx context.Context, link string) ([]byte, time.Time, error) {
	session, err := c.access(link)
	if err != nil {
		return nil, time.Time{}, err
	}
	route := session.manifestPath()
	resp, err := c.request(ctx, http.MethodGet, route, session.guest, "", nil, http.StatusOK)
	if err != nil {
		return nil, time.Time{}, err
	}
	seconds, parseErr := strconv.ParseInt(resp.Header.Get(ExpiryHeader), 10, 64)
	expiry := time.Unix(seconds, 0)
	data, err := readBounded(resp, MaxManifestBytes+SealOverhead)
	if err != nil || parseErr != nil || !validExpiry(expiry) {
		return nil, time.Time{}, ErrData
	}
	plain, err := session.open(route, data)
	return plain, expiry, err
}

func (c *Client) Fetch(ctx context.Context, link string, missing []string) (map[string][]byte, error) {
	session, err := c.access(link)
	if err != nil {
		return nil, err
	}
	if len(missing) > MaxBlobs {
		return nil, ErrInvalid
	}
	keys := make([]string, 0, len(missing))
	seen := make(map[string]bool)
	for _, hash := range missing {
		if !IsDigest(hash) {
			return nil, ErrInvalid
		}
		if !seen[hash] {
			seen[hash] = true
			keys = append(keys, hash)
		}
	}
	var mu sync.Mutex
	var sum int64
	result := make(map[string][]byte, len(keys))
	err = transfer(ctx, keys, func(ctx context.Context, hash string) error {
		route := session.blobPath(hash)
		resp, err := c.request(ctx, http.MethodGet, route, session.guest, "", nil, http.StatusOK)
		if err != nil {
			return err
		}
		data, err := readBounded(resp, MaxBlobBytes+SealOverhead)
		if err != nil {
			return err
		}
		plain, err := session.open(route, data)
		if err != nil || len(plain) == 0 || digest(plain) != hash {
			return ErrData
		}
		mu.Lock()
		defer mu.Unlock()
		sum += int64(len(plain))
		if sum > MaxBundleBytes {
			return ErrData
		}
		result[hash] = plain
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// Concurrent requests keep transfer time bounded by throughput without opening
// an unbounded number of requests or buffering every ciphertext before upload.
func transfer(ctx context.Context, keys []string, run func(context.Context, string) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var once sync.Once
	var failed error
	jobs := make(chan string)
	for range min(4, len(keys)) {
		wg.Go(func() {
			for key := range jobs {
				if ctx.Err() != nil {
					return
				}
				if err := run(ctx, key); err != nil {
					once.Do(func() { failed = err; cancel() })
					return
				}
			}
		})
	}
dispatch:
	for _, key := range keys {
		select {
		case <-ctx.Done():
			break dispatch
		case jobs <- key:
		}
	}
	close(jobs)
	wg.Wait()
	if failed != nil {
		return failed
	}
	return ctx.Err()
}

// Ready and Count use opaque session-scoped handles instead of exposing the
// manifest digest to the public relay. Notices never authorize a game join.
func (c *Client) Ready(ctx context.Context, link, manifestDigest string) error {
	session, err := c.access(link)
	if err != nil || !IsDigest(manifestDigest) {
		return ErrInvalid
	}
	route := session.readyPath(session.blobHandle(manifestDigest))
	body, _ := json.Marshal(ReadyNotice{Guest: hex.EncodeToString(purposeKey(session.secret, "ready/"+c.guest))})
	resp, err := c.request(ctx, http.MethodPost, route, session.guest, "application/json", body, http.StatusNoContent)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func (c *Client) Count(ctx context.Context, link, manifestDigest string) (int, error) {
	session, err := c.access(link)
	if err != nil || !IsDigest(manifestDigest) {
		return 0, ErrInvalid
	}
	owner, err := c.owner(session.id)
	if err != nil {
		return 0, err
	}
	route := session.readyPath(session.blobHandle(manifestDigest))
	resp, err := c.request(ctx, http.MethodGet, route, owner, "", nil, http.StatusOK)
	if err != nil {
		return 0, err
	}
	data, err := readBounded(resp, 128)
	var count ReadyCount
	if err != nil || json.Unmarshal(data, &count) != nil || count.Count < 0 || count.Count > 32 {
		return 0, ErrData
	}
	return count.Count, nil
}

func (c *Client) revoke(ctx context.Context, route, owner string) error {
	resp, err := c.request(ctx, http.MethodDelete, route, owner, "", nil, http.StatusNoContent)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func (c *Client) Cancel(ctx context.Context, link string) error {
	session, err := c.access(link)
	if err != nil {
		return err
	}
	owner, err := c.owner(session.id)
	if err != nil {
		return err
	}
	err = c.revoke(ctx, session.manifestPath(), owner)
	if err == nil || errors.Is(err, ErrExpired) {
		c.mu.Lock()
		delete(c.owners, session.id)
		c.mu.Unlock()
	}
	return err
}
