package service

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/profilevault"
)

const profileVaultFixture = `{"schema":1,"supportAccess":true,"profiles":[]}`

func vaultFixtureOptions(t *testing.T) Options {
	t.Helper()
	return Options{StateDir: t.TempDir(), AdminToken: testToken, ProfileVaultKey: bytes.Repeat([]byte{37}, 32)}
}

func vaultFixture(t *testing.T, opts Options) *Service {
	t.Helper()
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func vaultRequest(method, token, condition, body string) *http.Request {
	r := httptest.NewRequest(method, profileVaultPath, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	if method == http.MethodPut {
		r.Header.Set("Content-Type", profileVaultType)
	}
	if condition == "*" {
		r.Header.Set("If-None-Match", condition)
	} else if condition != "" {
		r.Header.Set("If-Match", condition)
	}
	return r
}

func vaultCall(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func TestProfileVaultEncryptedLifecycleAndSupport(t *testing.T) {
	opts := vaultFixtureOptions(t)
	s := vaultFixture(t, opts)
	h := s.PublicHandler()
	owner := packExchangeTestToken(1)
	other := packExchangeTestToken(2)
	created := vaultCall(h, vaultRequest(http.MethodPut, owner, "*", profileVaultFixture))
	statusCode(t, created, http.StatusCreated)
	tag := created.Header().Get("ETag")
	ref := created.Header().Get(profileVaultRefHeader)
	if tag != profileVaultTag([]byte(profileVaultFixture)) || !profileVaultReference.MatchString(ref) ||
		created.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("create response did not identify the saved version")
	}
	sealed := filepath.Join(opts.StateDir, "profile-vault", ref+profileVaultSuffix)
	disk, err := os.ReadFile(sealed)
	if err != nil || bytes.Contains(disk, []byte(profileVaultFixture)) ||
		bytes.Contains(disk, []byte(owner)) || len(disk) != len(profileVaultFixture)+28 {
		t.Fatal("expected authenticated encrypted record")
	}
	absent := vaultCall(h, vaultRequest(http.MethodGet, other, "", ""))
	statusCode(t, absent, http.StatusNotFound)
	if second := absent.Header().Get(profileVaultRefHeader); second == "" || second == ref {
		t.Fatal("owner capabilities mapped to the same record")
	}
	statusCode(t, vaultCall(h, vaultRequest(http.MethodDelete, other, tag, "")), http.StatusNotFound)
	statusCode(t, vaultCall(h, vaultRequest(http.MethodPut, other, tag, profileVaultFixture)), http.StatusPreconditionFailed)
	supportPath := "/api/triage/profiles/" + ref
	statusCode(t, request(t, h, http.MethodGet, supportPath, "", testToken, ""), http.StatusNotFound)
	statusCode(t, request(t, s.Handler(), http.MethodGet, supportPath, "", owner, ""), http.StatusUnauthorized)
	staff := request(t, s.Handler(), http.MethodGet, supportPath, "", testToken, "")
	statusCode(t, staff, http.StatusOK)
	if staff.Body.String() != profileVaultFixture || staff.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("authorized support lookup did not return the exact record")
	}

	again := vaultFixture(t, opts)
	h = again.PublicHandler()
	got := vaultCall(h, vaultRequest(http.MethodGet, owner, "", ""))
	statusCode(t, got, http.StatusOK)
	if got.Body.String() != profileVaultFixture || got.Header().Get("Content-Type") != profileVaultType ||
		got.Header().Get("ETag") != tag || got.Header().Get(profileVaultRefHeader) != ref {
		t.Fatal("owner did not recover exact bytes after restart")
	}
	updatedRaw := profileVaultFixture + "\n"
	stale := vaultCall(h, vaultRequest(http.MethodPut, owner, "*", updatedRaw))
	statusCode(t, stale, http.StatusPreconditionFailed)
	if stale.Header().Get(profileVaultRefHeader) != ref {
		t.Fatal("precondition failure did not identify the owner")
	}
	update := vaultCall(h, vaultRequest(http.MethodPut, owner, tag, updatedRaw))
	statusCode(t, update, http.StatusOK)
	statusCode(t, vaultCall(h, vaultRequest(http.MethodDelete, owner, tag, "")), http.StatusPreconditionFailed)
	statusCode(t, vaultCall(h, vaultRequest(http.MethodDelete, owner, update.Header().Get("ETag"), "")), http.StatusNoContent)
	statusCode(t, request(t, again.Handler(), http.MethodGet, supportPath, "", testToken, ""), http.StatusNotFound)
	restarted := vaultFixture(t, opts)
	statusCode(t, vaultCall(restarted.PublicHandler(), vaultRequest(http.MethodGet, owner, "", "")), http.StatusNotFound)
	var status struct {
		Vault profileVaultStats `json:"profile_vault"`
	}
	got = request(t, h, http.MethodGet, "/api/status", "", "", "")
	if json.Unmarshal(got.Body.Bytes(), &status) != nil || !status.Vault.Configured || status.Vault.Records != 0 ||
		status.Vault.Updated != 1 || status.Vault.Deleted != 1 || status.Vault.Conflicts != 2 ||
		strings.Contains(got.Body.String(), ref) || strings.Contains(got.Body.String(), owner) {
		t.Fatal("bad vault activity accounting")
	}
}

func TestProfileVaultFailClosedAndValidate(t *testing.T) {
	opts := vaultFixtureOptions(t)
	owner := packExchangeTestToken(1)
	unconfigured := vaultFixture(t, Options{StateDir: opts.StateDir})
	statusCode(t, vaultCall(unconfigured.PublicHandler(), vaultRequest(http.MethodPut, owner, "*", profileVaultFixture)), http.StatusServiceUnavailable)
	if _, err := New(Options{StateDir: opts.StateDir, ProfileVaultKey: []byte{1}}); err == nil {
		t.Fatal("accepted a malformed encryption key")
	}
	h := vaultFixture(t, opts).PublicHandler()
	for _, raw := range []string{
		`{"schema":1,"supportAccess":false,"profiles":[]}`,
		`{"schema":1,"supportAccess":false,"supportAccess":true,"profiles":[]}`,
		`{"schema":1,"profiles":[]}`,
		`{"schema":1,"supportAccess":true,"profiles":[],"inviteCode":"synthetic"}`,
		`{"schema":1,"supportAccess":true,"profiles":null}`,
	} {
		statusCode(t, vaultCall(h, vaultRequest(http.MethodPut, owner, "*", raw)), http.StatusBadRequest)
	}
	statusCode(t, vaultCall(h, vaultRequest(http.MethodPut, owner, "*", strings.Repeat("x", profilevault.MaxBytes+1))), http.StatusRequestEntityTooLarge)
	statusCode(t, vaultCall(h, vaultRequest(http.MethodPut, owner, "", profileVaultFixture)), http.StatusPreconditionFailed)
	wrongType := vaultRequest(http.MethodPut, owner, "*", profileVaultFixture)
	wrongType.Header.Set("Content-Type", "application/octet-stream")
	statusCode(t, vaultCall(h, wrongType), http.StatusUnsupportedMediaType)
	duplicated := vaultRequest(http.MethodPut, owner, "*", profileVaultFixture)
	duplicated.Header.Add("Authorization", "Bearer "+owner)
	statusCode(t, vaultCall(h, duplicated), http.StatusNotFound)
	ambiguous := vaultRequest(http.MethodPut, owner, "*", profileVaultFixture)
	ambiguous.Header.Set("If-Match", profileVaultTag([]byte(profileVaultFixture)))
	statusCode(t, vaultCall(h, ambiguous), http.StatusPreconditionFailed)
	statusCode(t, vaultCall(h, vaultRequest(http.MethodGet, owner, "", "")), http.StatusNotFound)
}

func TestProfileVaultConcurrentCompareAndSwap(t *testing.T) {
	s := vaultFixture(t, vaultFixtureOptions(t))
	h := s.PublicHandler()
	owner := packExchangeTestToken(1)
	check := func(condition string, oneOK, oneConflict int) string {
		t.Helper()
		var group sync.WaitGroup
		responses := make(chan *httptest.ResponseRecorder, 2)
		start := make(chan struct{})
		for _, raw := range []string{profileVaultFixture + " ", profileVaultFixture + "\n"} {
			group.Go(func() {
				<-start
				responses <- vaultCall(h, vaultRequest(http.MethodPut, owner, condition, raw))
			})
		}
		close(start)
		group.Wait()
		first, second := <-responses, <-responses
		if first.Code != oneOK {
			first, second = second, first
		}
		statusCode(t, first, oneOK)
		statusCode(t, second, oneConflict)
		return first.Header().Get("ETag")
	}
	tag := check("*", http.StatusCreated, http.StatusPreconditionFailed)
	// Force both prospective updates to differ from the first saved ETag.
	seed := vaultCall(h, vaultRequest(http.MethodPut, owner, tag, profileVaultFixture))
	statusCode(t, seed, http.StatusOK)
	tag = check(seed.Header().Get("ETag"), http.StatusOK, http.StatusPreconditionFailed)
	got := vaultCall(h, vaultRequest(http.MethodGet, owner, "", ""))
	statusCode(t, got, http.StatusOK)
	if got.Header().Get("ETag") != tag || tag != profileVaultTag(got.Body.Bytes()) {
		t.Fatal("concurrent write lost its compare-and-swap result")
	}
}

func TestProfileVaultCorruptionOwnerBindingAndExpiry(t *testing.T) {
	opts := vaultFixtureOptions(t)
	s := vaultFixture(t, opts)
	h := s.PublicHandler()
	first, second := packExchangeTestToken(1), packExchangeTestToken(2)
	one := vaultCall(h, vaultRequest(http.MethodPut, first, "*", profileVaultFixture))
	two := vaultCall(h, vaultRequest(http.MethodPut, second, "*", profileVaultFixture))
	statusCode(t, one, http.StatusCreated)
	statusCode(t, two, http.StatusCreated)
	wrongKey := opts
	wrongKey.ProfileVaultKey = bytes.Repeat([]byte{38}, 32)
	hWrong := vaultFixture(t, wrongKey).PublicHandler()
	statusCode(t, vaultCall(hWrong, vaultRequest(http.MethodGet, first, "", "")), http.StatusServiceUnavailable)
	statusCode(t, vaultCall(hWrong, vaultRequest(http.MethodPut, first, one.Header().Get("ETag"), profileVaultFixture)), http.StatusServiceUnavailable)
	cipherPath := func(w *httptest.ResponseRecorder) string {
		return filepath.Join(opts.StateDir, "profile-vault", w.Header().Get(profileVaultRefHeader)+profileVaultSuffix)
	}
	raw, err := os.ReadFile(cipherPath(one))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cipherPath(two), raw, 0600); err != nil {
		t.Fatal(err)
	}
	statusCode(t, vaultCall(h, vaultRequest(http.MethodGet, second, "", "")), http.StatusServiceUnavailable)
	statusCode(t, vaultCall(h, vaultRequest(http.MethodGet, first, "", "")), http.StatusOK)
	s.profileVault.expire(time.Now().Add(profileVaultRetention + time.Second))
	statusCode(t, vaultCall(h, vaultRequest(http.MethodGet, first, "", "")), http.StatusNotFound)
	statusCode(t, vaultCall(h, vaultRequest(http.MethodGet, second, "", "")), http.StatusNotFound)
	if stats := s.profileVault.status(); stats.Records != 0 || stats.FailedReads != 1 || stats.Expired != 2 {
		t.Fatal("expiry and corrupt record counters did not match")
	}
	if _, err := os.Stat(cipherPath(one)); !os.IsNotExist(err) {
		t.Fatal("retention did not purge the encrypted file")
	}
}

func TestProfileVaultCapacityAndBackpressure(t *testing.T) {
	s := vaultFixture(t, vaultFixtureOptions(t))
	h := s.PublicHandler()
	owner := packExchangeTestToken(1)
	s.profileVault.bytes = profileVaultStorage - 1
	statusCode(t, vaultCall(h, vaultRequest(http.MethodPut, owner, "*", profileVaultFixture)), http.StatusInsufficientStorage)
	if stats := s.profileVault.status(); stats.Records != 0 || stats.Capacity != 1 {
		t.Fatal("capacity refusal mutated the vault")
	}
	for range profileVaultInflight {
		s.profileVault.inflight <- struct{}{}
	}
	w := vaultCall(h, vaultRequest(http.MethodPut, owner, "*", profileVaultFixture))
	statusCode(t, w, http.StatusTooManyRequests)
	if w.Header().Get("Retry-After") != "60" || s.profileVault.status().Limited != 1 {
		t.Fatal("overload did not signal retry")
	}
}
