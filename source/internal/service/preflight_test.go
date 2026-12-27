package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/preflight"
)

func preparationDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func preflightTestStatus(t *testing.T, base string) preflightStats {
	t.Helper()
	res, err := http.Get(base + "/api/status")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var body struct {
		Preflight preflightStats `json:"preflight"`
	}
	if err := json.NewDecoder(res.Body).Decode(&body); err != nil {
		t.Fatal(err)
	}
	return body.Preflight
}

func TestPreflightBulkAndConcurrentGuests(t *testing.T) {
	dir := t.TempDir()
	h, err := NewPreflightHandler(dir)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	ctx := t.Context()
	host, first, later := preflight.NewClient(srv.URL), preflight.NewClient(srv.URL), preflight.NewClient(srv.URL)
	manifest := []byte("private manifest")
	blob := bytes.Repeat([]byte("reviewed local package "), 5000)
	small := []byte("another local mod")
	hash, smallHash := preparationDigest(blob), preparationDigest(small)
	link, expires, err := host.Publish(ctx, manifest, map[string][]byte{hash: blob, smallHash: small})
	if err != nil || !expires.After(time.Now()) {
		t.Fatal("could not publish the preparation session", err)
	}
	res, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	page, err := io.ReadAll(res.Body)
	res.Body.Close()
	if err != nil || res.StatusCode != http.StatusOK || bytes.Contains(page, []byte(link)) ||
		res.Header.Get("Referrer-Policy") != "no-referrer" || !strings.Contains(res.Header.Get("Content-Security-Policy"), "default-src 'none'") {
		t.Fatal("the HTTPS landing page must neither read nor return the capability")
	}
	if _, _, err := first.Review(ctx, strings.Replace(link, srv.URL, "https://example.org", 1)); !errors.Is(err, preflight.ErrInvalid) {
		t.Fatal("accepted a link from another origin")
	}
	if err := filepath.WalkDir(dir, func(path string, item os.DirEntry, err error) error {
		if err != nil || item.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if bytes.Contains(raw, manifest) || bytes.Contains(raw, small) || bytes.Contains(raw, blob[:100]) {
			t.Fatal("cleartext persisted to relay spool")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, client := range []*preflight.Client{first, later} {
		review, gotExpiry, err := client.Review(ctx, link)
		if err != nil || !bytes.Equal(manifest, review) || !gotExpiry.Equal(expires) {
			t.Fatal("could not review prepared manifest", err)
		}
		data, err := client.Fetch(ctx, link, []string{hash, hash})
		if err != nil || len(data) != 1 || !bytes.Equal(data[hash], blob) {
			t.Fatal("could not retrieve exact missing data", err)
		}
		for range 2 {
			if err := client.Ready(ctx, link, preparationDigest(manifest)); err != nil {
				t.Fatal(err)
			}
		}
	}
	count, err := host.Count(ctx, link, preparationDigest(manifest))
	if err != nil || count != 2 {
		t.Fatal("readiness is not idempotent by guest", err, count)
	}
	count, err = host.Count(ctx, link, preparationDigest([]byte("different manifest")))
	if err != nil || count != 0 {
		t.Fatal("readiness is not bound to the reviewed digest", err, count)
	}
	stats := preflightTestStatus(t, srv.URL)
	if stats.Published != 1 || stats.Reviewed != 2 || stats.BlobsUploaded != 2 || stats.BlobsDownloaded != 2 || stats.GuestsReady != 2 {
		t.Fatalf("incorrect aggregate preparation counters %+v", stats)
	}
	if err := first.Cancel(ctx, link); !errors.Is(err, preflight.ErrExpired) {
		t.Fatal("guest could revoke the host's session")
	}
	if err := host.Cancel(ctx, link); err != nil {
		t.Fatal(err)
	}
	if _, _, err := later.Review(ctx, link); !errors.Is(err, preflight.ErrExpired) {
		t.Fatal("revoked manifest remained available")
	}
	if stats := preflightTestStatus(t, srv.URL); stats.Active != 0 || stats.Cancelled != 1 || stats.ReservedBytes != 0 {
		t.Fatal("revocation did not reclaim resources")
	}
}

func TestPreflightDisallowsGuestMutationAndPrematureReview(t *testing.T) {
	h, err := NewPreflightHandler(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	owner := bytes.Repeat([]byte{9}, 32)
	guest := bytes.Repeat([]byte{7}, 32)
	unknown := bytes.Repeat([]byte{4}, 32)
	path := preflight.Path + "/" + preparationDigest(owner)
	blob := "/" + strings.Repeat("1", 64)
	wire := bytes.Repeat([]byte{5}, preflight.SealOverhead+100)
	create, _ := json.Marshal(preflight.CreateRequest{
		GuestDigest: preparationDigest(guest),
		Blobs:       map[string]int64{blob[1:]: int64(len(wire))},
	})
	send := func(path, method, media string, token, data []byte, status int) {
		t.Helper()
		req := httptest.NewRequestWithContext(t.Context(), method, path, bytes.NewReader(data))
		req.Header.Set("Authorization", "Bearer "+base64.RawURLEncoding.EncodeToString(token))
		req.Header.Set("Content-Type", media)
		res := httptest.NewRecorder()
		h.ServeHTTP(res, req)
		if res.Code != status {
			t.Errorf("%s got %d, want %d", method, res.Code, status)
		}
	}
	send(path, http.MethodPost, "application/json", guest, create, http.StatusNotFound)
	send(path, http.MethodPost, "application/json", owner, create, http.StatusCreated)
	send(path, http.MethodPut, preflightMedia, owner, wire, http.StatusConflict)
	send(path, http.MethodGet, "", guest, nil, http.StatusNotFound)
	send(path+"/blob"+blob, http.MethodPut, preflightMedia, guest, wire, http.StatusNotFound)
	send(path+"/blob"+blob, http.MethodPut, preflightMedia, owner, wire[:len(wire)-1], http.StatusBadRequest)
	send(path+"/blob"+blob, http.MethodPut, preflightMedia, owner, wire, http.StatusNoContent)
	send(path+"/blob"+blob, http.MethodGet, "", guest, nil, http.StatusNotFound)
	send(path, http.MethodPut, preflightMedia, owner, wire, http.StatusNoContent)
	send(path, http.MethodGet, "", unknown, nil, http.StatusNotFound)
	send(path+"?forbidden=1", http.MethodGet, "", guest, nil, http.StatusBadRequest)
	send(path, http.MethodGet, "", guest, nil, http.StatusOK)
	send(path+"/blob"+blob, http.MethodGet, "", guest, nil, http.StatusOK)
	send(path+"/blob"+blob, http.MethodPut, preflightMedia, owner, wire, http.StatusConflict)
	send(path, http.MethodDelete, "", owner, nil, http.StatusNoContent)
}

func TestPreflightExpiryHoldsQuotaUntilInFlightReaderEnds(t *testing.T) {
	dir := t.TempDir()
	slotDir, err := os.MkdirTemp(dir, "session-")
	if err != nil {
		t.Fatal(err)
	}
	slot := &preflightSlot{dir: slotDir, reserved: 4096, expires: time.Now().Add(-time.Second), inUse: 1,
		timer: time.AfterFunc(time.Hour, func() {})}
	s := &preflightStore{dir: dir, slots: map[string]*preflightSlot{"fixture": slot},
		stats: preflightStats{Active: 1, ReservedBytes: slot.reserved}}
	s.mu.Lock()
	clean := s.expireLocked("fixture", slot, time.Now())
	s.mu.Unlock()
	if clean || s.stats.Expired != 1 || s.stats.ReservedBytes != slot.reserved {
		t.Fatal("in-flight spool lost its reservation")
	}
	s.release(slot)
	if stats := s.status(); stats.ReservedBytes != 0 || stats.Active != 0 {
		t.Fatal("expired preparation spool was not reaped")
	}
	if _, err := os.Stat(slotDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("expired blob directory still exists")
	}
}

func TestPreflightSpoolStartupCleanupAndProxyPeer(t *testing.T) {
	dir := t.TempDir()
	session := filepath.Join(dir, "preparation-v1", "session-1234")
	if err := os.MkdirAll(session, 0700); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(session, "blob-1234")
	keep := filepath.Join(dir, "preparation-v1", "operator-note")
	for _, path := range []string{stale, keep} {
		if err := os.WriteFile(path, []byte("fixture"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := NewPreflightProxyHandler(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale owned ciphertext survived restart")
	}
	if _, err := os.Stat(keep); err != nil {
		t.Fatal("removed unrelated file", err)
	}
	r := httptest.NewRequestWithContext(context.Background(), http.MethodGet, "/", nil)
	r.Header.Set("X-Real-IP", "192.0.2.10")
	r.RemoteAddr = "127.0.0.1:1234"
	s := &preflightStore{trustProxy: true}
	if s.peer(r) != "192.0.2.10" {
		t.Fatal("trusted proxy did not identify actual peer")
	}
	r.RemoteAddr = "192.0.2.11:1234"
	if s.peer(r) != "192.0.2.11" {
		t.Fatal("accepted a non-proxy forwarding header")
	}
}
