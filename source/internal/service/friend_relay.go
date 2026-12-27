package service

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	friendRelayPath = "/api/friend-relay"
	friendRelayTTL  = 10 * time.Minute
	friendRelayCap  = 128
	// AES-GCM with random nonce adds 28 bytes to the diagnostic payload.
	maxRelayEnvelope = (64 << 10) + 28
	relaySequence    = "Player-Sync-Sequence"
)

type friendRelayStore struct {
	mu       sync.Mutex
	readers  map[[sha256.Size]byte]*friendRelaySlot
	writers  map[[sha256.Size]byte]*friendRelaySlot
	reserves rateBucket
	stats    friendRelayStats
}

type friendRelayStats struct {
	Mailboxes int    `json:"mailboxes"`
	Reserved  uint64 `json:"reserved"`
	Stored    uint64 `json:"stored"`
	Read      uint64 `json:"read"`
	Deleted   uint64 `json:"deleted"`
	Expired   uint64 `json:"expired"`
	Rejected  uint64 `json:"rejected"`
	Limited   uint64 `json:"limited"`
}

type friendRelaySlot struct {
	reader, writer [sha256.Size]byte
	expires        time.Time
	timer          *time.Timer
	rate           rateBucket
	uploading      bool
	sequence       uint64
	payload        []byte
}

type relayReservation struct {
	Read    string `json:"read"`
	Write   string `json:"write"`
	Expires int64  `json:"expires"`
}

func (s *friendRelayStore) register(m *http.ServeMux) {
	m.HandleFunc("POST "+friendRelayPath, s.reserve)
	m.HandleFunc("PUT "+friendRelayPath, s.publish)
	m.HandleFunc("GET "+friendRelayPath, s.receive)
	m.HandleFunc("DELETE "+friendRelayPath, s.revoke)
}

func (s *friendRelayStore) status() friendRelayStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	stats := s.stats
	stats.Mailboxes = len(s.readers)
	return stats
}

func relayAllow(bucket *rateBucket, now time.Time, count int) bool {
	if now.Sub(bucket.window) >= time.Minute {
		*bucket = rateBucket{window: now}
	}
	if bucket.count >= count {
		return false
	}
	bucket.count++
	return true
}

func relayToken() string {
	var key [32]byte
	rand.Read(key[:])
	return base64.RawURLEncoding.EncodeToString(key[:])
}

func (s *friendRelayStore) reserve(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" || r.ContentLength != 0 {
		s.reject(w, http.StatusBadRequest)
		return
	}
	now := time.Now()
	s.mu.Lock()
	if len(s.readers) >= friendRelayCap || !relayAllow(&s.reserves, now, 24) {
		s.mu.Unlock()
		s.reject(w, http.StatusTooManyRequests)
		return
	}
	if s.readers == nil {
		s.readers = make(map[[sha256.Size]byte]*friendRelaySlot)
		s.writers = make(map[[sha256.Size]byte]*friendRelaySlot)
	}
	read, write := relayToken(), relayToken()
	slot := &friendRelaySlot{reader: sha256.Sum256([]byte(read)), writer: sha256.Sum256([]byte(write)),
		expires: now.Add(friendRelayTTL)}
	s.readers[slot.reader] = slot
	s.writers[slot.writer] = slot
	s.stats.Reserved++
	reader := slot.reader
	slot.timer = time.AfterFunc(time.Until(slot.expires), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if current := s.readers[reader]; current != nil && !time.Now().Before(current.expires) {
			s.remove(current, true)
		}
	})
	s.mu.Unlock()
	respond(w, http.StatusCreated, relayReservation{Read: read, Write: write, Expires: slot.expires.Unix()})
}

// Called under s.mu. The capability is sent in an Authorization header so
// HTTP logs and referrers need only record the shared path.
func (s *friendRelayStore) lookup(r *http.Request, write, either bool) *friendRelaySlot {
	header := r.Header.Get("Authorization")
	token, ok := strings.CutPrefix(header, "Bearer ")
	if !ok || len(token) != base64.RawURLEncoding.EncodedLen(32) || r.URL.RawQuery != "" {
		return nil
	}
	bytes, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(bytes) != 32 {
		return nil
	}
	digest := sha256.Sum256([]byte(token))
	slot := s.readers[digest]
	if write || (either && slot == nil) {
		slot = s.writers[digest]
	}
	if slot != nil && !time.Now().Before(slot.expires) {
		s.remove(slot, true)
		return nil
	}
	return slot
}

func (s *friendRelayStore) remove(slot *friendRelaySlot, expired bool) {
	delete(s.readers, slot.reader)
	delete(s.writers, slot.writer)
	slot.timer.Stop()
	slot.payload = nil
	if expired {
		s.stats.Expired++
	} else {
		s.stats.Deleted++
	}
}

func (s *friendRelayStore) reject(w http.ResponseWriter, status int) {
	s.mu.Lock()
	s.stats.Rejected++
	if status == http.StatusTooManyRequests {
		s.stats.Limited++
	}
	s.mu.Unlock()
	http.Error(w, http.StatusText(status), status)
}

func (s *friendRelayStore) publish(w http.ResponseWriter, r *http.Request) {
	sequence, err := strconv.ParseUint(r.Header.Get(relaySequence), 10, 64)
	if err != nil || sequence == 0 || r.Header.Get("Content-Type") != "application/octet-stream" ||
		r.ContentLength > maxRelayEnvelope {
		s.reject(w, http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	slot := s.lookup(r, true, false)
	switch {
	case slot == nil:
		s.mu.Unlock()
		s.reject(w, http.StatusNotFound)
		return
	case slot.uploading || !relayAllow(&slot.rate, time.Now(), 90):
		s.mu.Unlock()
		s.reject(w, http.StatusTooManyRequests)
		return
	case sequence <= slot.sequence:
		s.mu.Unlock()
		s.reject(w, http.StatusConflict)
		return
	}
	slot.uploading = true
	s.mu.Unlock()
	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRelayEnvelope))
	s.mu.Lock()
	slot.uploading = false
	if err != nil || len(payload) <= 28 {
		s.mu.Unlock()
		s.reject(w, http.StatusBadRequest)
		return
	}
	if s.lookup(r, true, false) != slot {
		s.mu.Unlock()
		s.reject(w, http.StatusNotFound)
		return
	}
	slot.sequence, slot.payload = sequence, payload
	s.stats.Stored++
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *friendRelayStore) receive(w http.ResponseWriter, r *http.Request) {
	var after uint64
	if raw := r.Header.Get(relaySequence); raw != "" {
		var err error
		after, err = strconv.ParseUint(raw, 10, 64)
		if err != nil {
			s.reject(w, http.StatusBadRequest)
			return
		}
	}
	s.mu.Lock()
	slot := s.lookup(r, false, false)
	if slot == nil {
		s.mu.Unlock()
		s.reject(w, http.StatusNotFound)
		return
	}
	if !relayAllow(&slot.rate, time.Now(), 90) {
		s.mu.Unlock()
		s.reject(w, http.StatusTooManyRequests)
		return
	}
	sequence, payload := slot.sequence, slot.payload
	if sequence > after {
		s.stats.Read++
	}
	s.mu.Unlock()
	if sequence <= after {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set(relaySequence, strconv.FormatUint(sequence, 10))
	w.Header().Set("Content-Type", "application/octet-stream")
	_, _ = w.Write(payload)
}

func (s *friendRelayStore) revoke(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	if slot := s.lookup(r, false, true); slot != nil {
		s.remove(slot, false)
	}
	s.mu.Unlock()
	// Deletion is idempotent and doesn't reveal whether a mailbox existed.
	w.WriteHeader(http.StatusNoContent)
}
