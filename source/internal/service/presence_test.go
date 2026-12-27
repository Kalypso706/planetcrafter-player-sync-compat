package service

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/presence"
)

const (
	presenceTestHost     = "76561198000000001"
	presenceTestGuest    = "76561198000000002"
	presenceTestStranger = "76561198000000003"
)

type presenceFixture struct {
	t       *testing.T
	handler http.Handler
	store   *presenceStore
	offset  atomic.Int64
}

func newPresenceFixture(t *testing.T) *presenceFixture {
	f := &presenceFixture{t: t}
	f.store = &presenceStore{
		now:    func() time.Time { return time.Now().Add(time.Duration(f.offset.Load())) },
		leases: make(map[[sha256.Size]byte]*presenceLease),
		index:  make(map[string]map[*presenceLease]struct{}),
		rates:  make(map[string]rateBucket), creates: make(map[string]rateBucket),
	}
	f.handler = f.store.handler(http.NotFoundHandler())
	t.Cleanup(func() {
		f.store.mu.Lock()
		defer f.store.mu.Unlock()
		for key, lease := range f.store.leases {
			f.store.dropLocked(key, lease)
		}
	})
	return f
}

func (f *presenceFixture) post(path, lease string, body any, code int) *httptest.ResponseRecorder {
	f.t.Helper()
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			f.t.Fatal(err)
		}
	}
	rr := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, presence.Path+path, bytes.NewReader(raw))
	req.Header.Set("Content-Type", "application/json")
	if lease != "" {
		req.Header.Set("Authorization", "Bearer "+lease)
	}
	f.handler.ServeHTTP(rr, req)
	if rr.Code != code {
		f.t.Fatalf("%s got status %d, want %d", path, rr.Code, code)
	}
	if rr.Header().Get("Cache-Control") != "no-store" {
		f.t.Fatal("presence response is cacheable")
	}
	return rr
}

func (f *presenceFixture) pulse(lease, state string, tags ...string) presence.PulseResponse {
	f.t.Helper()
	rr := f.post("/pulse", lease, presence.PulseRequest{Tags: tags, State: state}, http.StatusOK)
	var reply presence.PulseResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &reply); err != nil {
		f.t.Fatalf("malformed reply: %v", err)
	}
	if lease == "" && !presence.ValidToken(reply.Lease) {
		f.t.Fatal("no valid lease on registration")
	}
	if lease != "" && reply.Lease != "" {
		f.t.Fatal("renewal leaked a lease")
	}
	return reply
}

func (f *presenceFixture) status() presenceStats {
	f.t.Helper()
	rr := httptest.NewRecorder()
	f.handler.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, presence.Path+"/status", nil))
	var reply struct {
		Presence presenceStats `json:"presence"`
	}
	if rr.Code != http.StatusOK || json.Unmarshal(rr.Body.Bytes(), &reply) != nil {
		f.t.Fatal("aggregate presence status unavailable")
	}
	return reply.Presence
}

func TestPresenceReturnsOnlyReciprocalTags(t *testing.T) {
	f := newPresenceFixture(t)
	hostTag := presence.Tag(presenceTestHost, presenceTestGuest)
	guestTag := presence.Tag(presenceTestGuest, presenceTestHost)
	strangerTag := presence.Tag(presenceTestHost, presenceTestStranger)
	host := f.pulse("", "hosting", hostTag, strangerTag)
	if len(host.Peers) != 0 {
		t.Fatal("a one-way tag appeared")
	}
	stranger := f.pulse("", "idle", hostTag)
	if len(stranger.Peers) != 0 {
		t.Fatal("same-side tags matched")
	}
	f.post("/logout", stranger.Lease, nil, http.StatusNoContent)
	guest := f.pulse("", "ready", guestTag)
	if len(guest.Peers) != 1 || guest.Peers[0].Tag != guestTag || guest.Peers[0].State != "hosting" {
		t.Fatal("guest received an incorrect match")
	}
	renewed := f.pulse(host.Lease, "hosting", hostTag, strangerTag)
	if len(renewed.Peers) != 1 || renewed.Peers[0].Tag != hostTag || renewed.Peers[0].State != "ready" {
		t.Fatal("renewal should return the caller's tag for the reciprocal peer")
	}
	f.post("/logout", guest.Lease, nil, http.StatusNoContent)
	if result := f.pulse(host.Lease, "hosting", hostTag); len(result.Peers) != 0 {
		t.Fatal("logout left a tag in the index")
	}
	stats := f.status()
	if stats.Active != 1 || stats.Tags != 1 || stats.Created != 3 || stats.Renewed != 2 || stats.Matches != 2 || stats.SignedOut != 2 {
		t.Fatalf("unexpected counters: %+v", stats)
	}
}

func TestPresenceRejectsInvalidAndExpiredLeases(t *testing.T) {
	f := newPresenceFixture(t)
	tag := presence.Tag(presenceTestHost, presenceTestGuest)
	record := f.pulse("", "hosting", tag)
	f.post("/pulse", relayToken(), presence.PulseRequest{State: "idle"}, http.StatusUnauthorized)
	f.post("/pulse", record.Lease, presence.PulseRequest{State: "idle", Tags: []string{tag, tag}}, http.StatusBadRequest)
	f.post("/pulse", record.Lease, presence.PulseRequest{State: "idle", Tags: []string{"not-a-tag"}}, http.StatusBadRequest)
	f.offset.Store(int64(presence.PeerLifetime + time.Second))
	f.post("/pulse", record.Lease, presence.PulseRequest{State: "idle"}, http.StatusUnauthorized)
	stats := f.status()
	if stats.Active != 0 || stats.Tags != 0 || stats.Expired != 1 || stats.Rejected != 4 || stats.Unknown != 2 {
		t.Fatalf("unexpected counters: %+v", stats)
	}
}

func TestPresenceCapsNewLeasesPerSource(t *testing.T) {
	f := newPresenceFixture(t)
	for range presenceSourceLimit {
		f.pulse("", "idle")
	}
	f.post("/pulse", "", presence.PulseRequest{State: "idle"}, http.StatusTooManyRequests)
	stats := f.status()
	if stats.Active != presenceSourceLimit || stats.Limited != 1 {
		t.Fatalf("unexpected counters: %+v", stats)
	}
}
