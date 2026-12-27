package service

import (
	"crypto/sha256"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"planetcrafter-player-sync/internal/presence"
)

const (
	presenceBodyLimit    = 40 << 10
	presenceLeaseLimit   = 128
	presenceSourceLimit  = 16
	presenceRequestRate  = 240
	presenceNewLeaseRate = 24
	presenceGlobalRate   = 1600
)

type presenceLease struct {
	source  string
	tags    []string
	state   string
	updated time.Time
	expires time.Time
	timer   *time.Timer
}

type presenceStats struct {
	Active    int    `json:"active"`
	Tags      int    `json:"tags"`
	Created   uint64 `json:"created"`
	Renewed   uint64 `json:"renewed"`
	Matches   uint64 `json:"matches"`
	SignedOut uint64 `json:"signed_out"`
	Expired   uint64 `json:"expired"`
	Rejected  uint64 `json:"rejected"`
	Unknown   uint64 `json:"unknown_lease"`
	Limited   uint64 `json:"limited"`
	Unmatched uint64 `json:"unmatched"`
}

type presenceStore struct {
	proxy   preflightStore
	now     func() time.Time
	mu      sync.Mutex
	leases  map[[sha256.Size]byte]*presenceLease
	index   map[string]map[*presenceLease]struct{}
	rates   map[string]rateBucket
	creates map[string]rateBucket
	global  rateBucket
	stats   presenceStats
}

// NewPresenceHandler adds advisory presence to the standalone preparation
// listener. A lease updates a transient record and grants no game, profile or
// transfer permissions. Keep the aggregate status route on loopback.
func NewPresenceHandler(next http.Handler, trustProxy bool) http.Handler {
	s := &presenceStore{
		proxy: preflightStore{trustProxy: trustProxy}, now: time.Now,
		leases: make(map[[sha256.Size]byte]*presenceLease),
		index:  make(map[string]map[*presenceLease]struct{}),
		rates:  make(map[string]rateBucket), creates: make(map[string]rateBucket),
	}
	return s.handler(next)
}

func (s *presenceStore) handler(next http.Handler) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("POST "+presence.Path+"/pulse", s.guard(s.pulse))
	m.HandleFunc("POST "+presence.Path+"/logout", s.guard(s.logout))
	m.HandleFunc("GET "+presence.Path+"/status", s.status)
	m.Handle(presence.Path+"/", http.NotFoundHandler())
	m.Handle("/", next)
	return m
}

func (s *presenceStore) guard(handle http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		preflightHeaders(w)
		if r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" {
			s.reject(w, http.StatusBadRequest)
			return
		}
		now := s.now()
		s.mu.Lock()
		allowed := relayAllow(&s.global, now, presenceGlobalRate) &&
			preflightRateAllowed(s.rates, s.proxy.peer(r), now, presenceRequestRate)
		s.mu.Unlock()
		if !allowed {
			s.reject(w, http.StatusTooManyRequests)
			return
		}
		handle(w, r)
	}
}

func (s *presenceStore) reject(w http.ResponseWriter, status int) {
	s.mu.Lock()
	s.stats.Rejected++
	switch status {
	case http.StatusTooManyRequests:
		s.stats.Limited++
	case http.StatusUnauthorized:
		s.stats.Unknown++
	}
	s.mu.Unlock()
	http.Error(w, http.StatusText(status), status)
}

func presenceBearer(r *http.Request) (token string, valid bool) {
	headers := r.Header.Values("Authorization")
	if len(headers) == 0 {
		return "", true
	}
	if len(headers) == 1 {
		if token, ok := strings.CutPrefix(headers[0], "Bearer "); ok && presence.ValidToken(token) {
			return token, true
		}
	}
	return "", false
}

func (s *presenceStore) pulse(w http.ResponseWriter, r *http.Request) {
	token, valid := presenceBearer(r)
	if !valid {
		s.reject(w, http.StatusUnauthorized)
		return
	}
	var input presence.PulseRequest
	if readJSON(w, r, presenceBodyLimit, &input) != nil ||
		!presence.ValidState(input.State) || len(input.Tags) > presence.MaxTags {
		s.reject(w, http.StatusBadRequest)
		return
	}
	slices.Sort(input.Tags)
	for i, tag := range input.Tags {
		if !presence.ValidTag(tag) || (i > 0 && input.Tags[i-1] == tag) {
			s.reject(w, http.StatusBadRequest)
			return
		}
	}

	now := s.now()
	s.mu.Lock()
	s.sweepLocked(now)
	var lease *presenceLease
	result := presence.PulseResponse{Peers: []presence.Peer{}}
	if token == "" {
		source := s.proxy.peer(r)
		if !s.canCreateLocked(source, now) {
			s.mu.Unlock()
			s.reject(w, http.StatusTooManyRequests)
			return
		}
		result.Lease = relayToken()
		token = result.Lease
		lease = &presenceLease{source: source}
		s.leases[sha256.Sum256([]byte(token))] = lease
		s.stats.Created++
	} else {
		lease = s.leases[sha256.Sum256([]byte(token))]
		if lease == nil {
			s.mu.Unlock()
			s.reject(w, http.StatusUnauthorized)
			return
		}
		s.removeTagsLocked(lease)
		s.stats.Renewed++
	}
	s.setLeaseLocked(sha256.Sum256([]byte(token)), lease, input, now)
	for _, tag := range lease.tags {
		complement := presence.Complement(tag)
		var peer *presenceLease
		for candidate := range s.index[complement] {
			if candidate != lease &&
				(peer == nil || candidate.updated.After(peer.updated) ||
					(candidate.updated.Equal(peer.updated) && candidate.state < peer.state)) {
				peer = candidate
			}
		}
		if peer != nil {
			result.Peers = append(result.Peers, presence.Peer{Tag: tag, State: peer.state})
		}
	}
	s.stats.Matches += uint64(len(result.Peers))
	s.stats.Unmatched += uint64(len(lease.tags) - len(result.Peers))
	s.mu.Unlock()
	respond(w, http.StatusOK, result)
}

func (s *presenceStore) canCreateLocked(source string, now time.Time) bool {
	if len(s.leases) >= presenceLeaseLimit ||
		!preflightRateAllowed(s.creates, source, now, presenceNewLeaseRate) {
		return false
	}
	count := 0
	for _, lease := range s.leases {
		if lease.source == source {
			count++
		}
	}
	return count < presenceSourceLimit
}

func (s *presenceStore) setLeaseLocked(key [sha256.Size]byte, lease *presenceLease, input presence.PulseRequest, now time.Time) {
	lease.tags, lease.state = input.Tags, input.State
	lease.updated = now
	lease.expires = now.Add(presence.PeerLifetime)
	for _, tag := range lease.tags {
		records := s.index[tag]
		if records == nil {
			records = make(map[*presenceLease]struct{})
			s.index[tag] = records
		}
		records[lease] = struct{}{}
	}
	if lease.timer != nil {
		lease.timer.Stop()
	}
	lease.timer = time.AfterFunc(presence.PeerLifetime, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.leases[key] == lease && !s.now().Before(lease.expires) {
			s.dropLocked(key, lease)
			s.stats.Expired++
		}
	})
}

func (s *presenceStore) removeTagsLocked(lease *presenceLease) {
	for _, tag := range lease.tags {
		records := s.index[tag]
		delete(records, lease)
		if len(records) == 0 {
			delete(s.index, tag)
		}
	}
}

func (s *presenceStore) dropLocked(key [sha256.Size]byte, lease *presenceLease) {
	s.removeTagsLocked(lease)
	lease.timer.Stop()
	delete(s.leases, key)
}

func (s *presenceStore) sweepLocked(now time.Time) {
	for key, lease := range s.leases {
		if !now.Before(lease.expires) {
			s.dropLocked(key, lease)
			s.stats.Expired++
		}
	}
}

func (s *presenceStore) logout(w http.ResponseWriter, r *http.Request) {
	token, valid := presenceBearer(r)
	if !valid || token == "" {
		s.reject(w, http.StatusUnauthorized)
		return
	}
	if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		s.reject(w, http.StatusBadRequest)
		return
	}
	key := sha256.Sum256([]byte(token))
	s.mu.Lock()
	s.sweepLocked(s.now())
	if lease := s.leases[key]; lease != nil {
		s.dropLocked(key, lease)
		s.stats.SignedOut++
	}
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *presenceStore) status(w http.ResponseWriter, r *http.Request) {
	preflightHeaders(w)
	if r.Header.Get("X-Real-IP") != "" || r.URL.RawQuery != "" || r.URL.ForceQuery {
		http.NotFound(w, r)
		return
	}
	s.mu.Lock()
	s.sweepLocked(s.now())
	stats := s.stats
	stats.Active, stats.Tags = len(s.leases), len(s.index)
	s.mu.Unlock()
	respond(w, http.StatusOK, map[string]presenceStats{"presence": stats})
}
