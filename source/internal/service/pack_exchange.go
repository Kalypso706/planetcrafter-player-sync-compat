package service

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	packExchangePath      = "/api/pack-exchange"
	packExchangeType      = "application/octet-stream"
	packExchangeTTL       = 10 * time.Minute
	packExchangeLiveCap   = 128
	packExchangeRecordCap = 512
	packExchangeReaders   = 8
	packExchangePerHost   = 60
	packExchangePerMinute = 240
	packExchangeMinBody   = 29
	packExchangeMaxBody   = (48 << 10) + 28
	packExchangeRateCap   = 512
)

type packExchangeStore struct {
	mu     sync.Mutex
	slots  map[[sha256.Size]byte]*packExchangeSlot
	rates  map[string]rateBucket
	global rateBucket
	stats  packExchangeStats
	reads  int
}

type packExchangeSlot struct {
	expires time.Time
	payload []byte
	timer   *time.Timer
}

type packExchangeStats struct {
	Active       int    `json:"active"`
	Created      uint64 `json:"created"`
	Claimed      uint64 `json:"claimed"`
	Cancelled    uint64 `json:"cancelled"`
	Expired      uint64 `json:"expired"`
	Rejected     uint64 `json:"rejected"`
	Limited      uint64 `json:"limited"`
	FailedWrites uint64 `json:"failed_writes"`
}

type packExchangeCreated struct {
	Expires int64 `json:"expires"`
}

func (s *packExchangeStore) register(m *http.ServeMux) {
	m.HandleFunc(packExchangePath, s.handle)
}

func (s *packExchangeStore) status() packExchangeStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func packExchangeDigest(values []string) ([sha256.Size]byte, bool) {
	var digest [sha256.Size]byte
	if len(values) != 1 {
		return digest, false
	}
	token, ok := strings.CutPrefix(values[0], "Bearer ")
	if !ok || len(token) != base64.RawURLEncoding.EncodedLen(32) {
		return digest, false
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) != 32 {
		return digest, false
	}
	return sha256.Sum256(raw), true
}

func packExchangePeer(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return ""
	}
	return addr.WithZone("").Unmap().String()
}

func (s *packExchangeStore) allow(remote string, now time.Time) bool {
	// This follows the socket peer, as report intake does. Requests through
	// a reverse proxy share its quota. Forwarding headers carry no authority.
	host := packExchangePeer(remote)
	s.mu.Lock()
	defer s.mu.Unlock()
	for peer, bucket := range s.rates {
		if now.Sub(bucket.window) >= time.Minute {
			delete(s.rates, peer)
		}
	}
	bucket, exists := s.rates[host]
	if (!exists && len(s.rates) >= packExchangeRateCap) ||
		!relayAllow(&bucket, now, packExchangePerHost) ||
		!relayAllow(&s.global, now, packExchangePerMinute) {
		return false
	}
	if s.rates == nil {
		s.rates = make(map[string]rateBucket)
	}
	s.rates[host] = bucket
	return true
}

func (s *packExchangeStore) reject(w http.ResponseWriter, status int) {
	s.mu.Lock()
	s.stats.Rejected++
	if status == http.StatusTooManyRequests {
		s.stats.Limited++
	}
	s.mu.Unlock()
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "60")
	}
	http.Error(w, http.StatusText(status), status)
}

func (s *packExchangeStore) handle(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allow(r.RemoteAddr, time.Now()) {
		s.reject(w, http.StatusTooManyRequests)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		s.reject(w, http.StatusBadRequest)
		return
	}
	key, valid := packExchangeDigest(r.Header.Values("Authorization"))
	if !valid {
		s.reject(w, http.StatusNotFound)
		return
	}
	switch r.Method {
	case http.MethodPut:
		s.put(w, r, key)
	case http.MethodPost, http.MethodDelete:
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			s.reject(w, http.StatusBadRequest)
			return
		}
		s.consume(w, key, r.Method == http.MethodDelete)
	default:
		w.Header().Set("Allow", "PUT, POST, DELETE")
		s.reject(w, http.StatusMethodNotAllowed)
	}
}

// lookupLocked also handles requests that reach an expired record before its
// timer runs. A consumed record keeps its digest until expiry to prevent replay.
func (s *packExchangeStore) lookupLocked(key [sha256.Size]byte, now time.Time) *packExchangeSlot {
	slot := s.slots[key]
	if slot != nil && !now.Before(slot.expires) {
		delete(s.slots, key)
		slot.timer.Stop()
		if slot.payload != nil {
			slot.payload = nil
			s.stats.Active--
			s.stats.Expired++
		}
		return nil
	}
	return slot
}

func (s *packExchangeStore) createStatusLocked(key [sha256.Size]byte, now time.Time) int {
	switch {
	case s.lookupLocked(key, now) != nil:
		return http.StatusConflict
	case s.stats.Active >= packExchangeLiveCap || len(s.slots) >= packExchangeRecordCap:
		return http.StatusTooManyRequests
	default:
		return http.StatusCreated
	}
}

func (s *packExchangeStore) put(w http.ResponseWriter, r *http.Request, key [sha256.Size]byte) {
	if r.Header.Get("Content-Type") != packExchangeType || r.ContentLength < packExchangeMinBody ||
		r.ContentLength > packExchangeMaxBody || len(r.TransferEncoding) != 0 {
		s.reject(w, http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	status := s.createStatusLocked(key, time.Now())
	if status == http.StatusCreated {
		if s.reads >= packExchangeReaders {
			status = http.StatusTooManyRequests
		} else {
			s.reads++
		}
	}
	s.mu.Unlock()
	if status != http.StatusCreated {
		s.reject(w, status)
		return
	}

	payload, err := io.ReadAll(http.MaxBytesReader(w, r.Body, packExchangeMaxBody))
	s.mu.Lock()
	s.reads--
	if err != nil || int64(len(payload)) != r.ContentLength {
		s.mu.Unlock()
		s.reject(w, http.StatusBadRequest)
		return
	}
	now := time.Now()
	status = s.createStatusLocked(key, now)
	if status != http.StatusCreated {
		s.mu.Unlock()
		s.reject(w, status)
		return
	}
	if s.slots == nil {
		s.slots = make(map[[sha256.Size]byte]*packExchangeSlot)
	}
	slot := &packExchangeSlot{expires: now.Add(packExchangeTTL), payload: payload}
	s.slots[key] = slot
	s.stats.Active++
	s.stats.Created++
	slot.timer = time.AfterFunc(time.Until(slot.expires), func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.lookupLocked(key, time.Now())
	})
	expires := slot.expires.Unix()
	s.mu.Unlock()

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(packExchangeCreated{Expires: expires}); err != nil {
		s.mu.Lock()
		s.stats.FailedWrites++
		s.mu.Unlock()
	}
}

func (s *packExchangeStore) consume(w http.ResponseWriter, key [sha256.Size]byte, cancel bool) {
	s.mu.Lock()
	slot := s.lookupLocked(key, time.Now())
	if slot == nil || slot.payload == nil {
		s.mu.Unlock()
		s.reject(w, http.StatusNotFound)
		return
	}
	payload := slot.payload
	slot.payload = nil
	s.stats.Active--
	if cancel {
		s.stats.Cancelled++
	} else {
		s.stats.Claimed++
	}
	s.mu.Unlock()
	if cancel {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.Header().Set("Content-Type", packExchangeType)
	w.Header().Set("Content-Length", strconv.Itoa(len(payload)))
	if n, err := w.Write(payload); err != nil || n != len(payload) {
		s.mu.Lock()
		s.stats.FailedWrites++
		s.mu.Unlock()
	}
}
