package service

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
)

const (
	supportPatchPath          = "/api/profile-vault/patches"
	supportPatchProfileHeader = "X-Player-Sync-Profile"
	supportPatchClaimHeader   = "X-Player-Sync-Claim"
	supportPatchMedia         = "application/octet-stream"
	supportPatchCount         = 128
	supportPatchStoreBytes    = 128 << 20
	supportPatchLifetime      = 7 * 24 * time.Hour
	supportPatchStatusTTL     = 24 * time.Hour
	supportPatchLease         = 30 * time.Second
)

type supportPatchView struct {
	State     string    `json:"state"`
	ETag      string    `json:"etag"`
	Profile   string    `json:"profile"`
	Plugin    string    `json:"plugin"`
	ExpiresAt time.Time `json:"expires_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type supportPatchJob struct {
	supportPatchView
	previousHash string
	payload      []byte
	claim        [sha256.Size]byte
	claimUntil   time.Time
	result       string
}

type supportPatchStats struct {
	Jobs         int    `json:"jobs"`
	Pending      int    `json:"pending"`
	Bytes        int    `json:"bytes"`
	Queued       uint64 `json:"queued"`
	Downloaded   uint64 `json:"downloaded"`
	Claimed      uint64 `json:"claimed"`
	Applied      uint64 `json:"applied"`
	Blocked      uint64 `json:"blocked"`
	Retried      uint64 `json:"retried"`
	Revoked      uint64 `json:"revoked"`
	Expired      uint64 `json:"expired"`
	Rejected     uint64 `json:"rejected"`
	Limited      uint64 `json:"limited"`
	Duplicate    uint64 `json:"duplicate"`
	FailedWrites uint64 `json:"failed_writes"`
}

// Queue entries are bounded and process-local. Payloads are immutable once
// published. Network reads and writes never hold the queue lock.
type supportPatchQueue struct {
	mu     sync.Mutex
	jobs   map[string]*supportPatchJob
	slots  chan struct{}
	stats  supportPatchStats
}

func newSupportPatchQueue() supportPatchQueue {
	return supportPatchQueue{jobs: make(map[string]*supportPatchJob), slots: make(chan struct{}, 4)}
}

func (q *supportPatchQueue) status(now time.Time) supportPatchStats {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(now)
	stats := q.stats
	stats.Jobs = len(q.jobs)
	for _, job := range q.jobs {
		if job.payload != nil {
			stats.Pending++
		}
	}
	return stats
}

func (q *supportPatchQueue) pruneLocked(now time.Time) {
	for ref, job := range q.jobs {
		if job.payload != nil && !job.ExpiresAt.After(now) {
			q.finishLocked(job, "expired", now)
			q.stats.Expired++
		}
		if job.payload == nil && !job.UpdatedAt.Add(supportPatchStatusTTL).After(now) {
			delete(q.jobs, ref)
		}
	}
}

func (q *supportPatchQueue) finishLocked(job *supportPatchJob, state string, now time.Time) {
	q.stats.Bytes -= len(job.payload)
	job.payload = nil
	job.State, job.UpdatedAt = state, now
}

func (q *supportPatchQueue) reject(w http.ResponseWriter, code int) {
	q.mu.Lock()
	if code == http.StatusTooManyRequests || code == http.StatusInsufficientStorage {
		q.stats.Limited++
	} else {
		q.stats.Rejected++
	}
	q.mu.Unlock()
	if code == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "60")
	}
	http.Error(w, http.StatusText(code), code)
}

type supportPatchHandler func(http.ResponseWriter, *http.Request, string)

func (s *Service) supportPatchOwner(next supportPatchHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		digest, ok := packExchangeDigest(r.Header.Values("Authorization"))
		if !ok {
			s.supportQueue.reject(w, http.StatusNotFound)
			return
		}
		ref := hex.EncodeToString(digest[:])
		w.Header().Set(profileVaultRefHeader, ref)
		s.serveSupportPatch(w, r, ref, next)
	}
}

func (s *Service) supportPatchMaintainer(next supportPatchHandler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ref := r.PathValue("opaqueRef")
		if !profileVaultReference.MatchString(ref) {
			s.supportQueue.reject(w, http.StatusNotFound)
			return
		}
		s.serveSupportPatch(w, r, ref, next)
	}
}

func (s *Service) serveSupportPatch(w http.ResponseWriter, r *http.Request, ref string, next supportPatchHandler) {
	vault, q := s.profileVault, &s.supportQueue
	if vault.aead == nil {
		q.reject(w, http.StatusServiceUnavailable)
		return
	}
	if r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" {
		q.reject(w, http.StatusBadRequest)
		return
	}
	if !vault.allow(r.RemoteAddr, time.Now()) {
		q.reject(w, http.StatusTooManyRequests)
		return
	}
	select {
	case q.slots <- struct{}{}:
		defer func() { <-q.slots }()
	default:
		q.reject(w, http.StatusTooManyRequests)
		return
	}
	vault.mu.Lock()
	record, found := vault.records[ref]
	vault.mu.Unlock()
	if !found || !record.written.Add(profileVaultRetention).After(time.Now()) {
		q.reject(w, http.StatusNotFound)
		return
	}
	next(w, r, ref)
}

func supportPatchProfile(r *http.Request, required bool) (string, bool) {
	headers := r.Header.Values(supportPatchProfileHeader)
	if len(headers) == 0 && !required {
		return "", true
	}
	if len(headers) == 1 && profileVaultReference.MatchString(headers[0]) {
		return headers[0], true
	}
	return "", false
}

func supportPatchEmptyBody(r *http.Request) bool {
	return r.ContentLength == 0 && len(r.TransferEncoding) == 0
}

func (s *Service) enqueueSupportPatch(w http.ResponseWriter, r *http.Request, ref string) {
	q := &s.supportQueue
	profile, ok := supportPatchProfile(r, true)
	if !ok {
		q.reject(w, http.StatusBadRequest)
		return
	}
	condition, ok := profileVaultCondition(r, false)
	if !ok {
		q.reject(w, http.StatusPreconditionFailed)
		return
	}
	if r.Header.Get("Content-Type") != supportPatchMedia {
		q.reject(w, http.StatusUnsupportedMediaType)
		return
	}
	if r.ContentLength > livemodule.MaxFriendPatchBytes {
		q.reject(w, http.StatusRequestEntityTooLarge)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, livemodule.MaxFriendPatchBytes))
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		q.reject(w, http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil {
		q.reject(w, http.StatusBadRequest)
		return
	}
	now := time.Now()
	patch, signed, err := livemodule.OpenFriendPatch(raw, now)
	if errors.Is(err, livemodule.ErrUnavailable) {
		q.reject(w, http.StatusServiceUnavailable)
		return
	}
	if err != nil || !signed {
		q.reject(w, http.StatusUnprocessableEntity)
		return
	}
	clear(patch.ZIP)
	tag := profileVaultTag(raw)
	expires := time.Unix(patch.Expires, 0)
	if limit := now.Add(supportPatchLifetime); expires.After(limit) {
		expires = limit
	}
	job := supportPatchJob{
		supportPatchView: supportPatchView{
			State: "queued", ETag: tag, Profile: profile, Plugin: patch.PluginID, ExpiresAt: expires, UpdatedAt: now,
		},
		previousHash: patch.PreviousSHA256, payload: raw,
	}
	view, status := s.enqueueVerifiedSupportPatch(ref, condition, job, now)
	if status != http.StatusCreated && status != http.StatusOK {
		q.reject(w, status)
		return
	}
	if status == http.StatusCreated {
		log.Print("event=support_patch_queue outcome=queued")
	}
	w.Header().Set("ETag", view.ETag)
	respond(w, status, view)
}

func supportPatchMatchesSnapshot(raw []byte, job supportPatchJob) bool {
	var snapshot struct {
		SupportAccess bool `json:"supportAccess"`
		Profiles      []struct {
			ID      string `json:"id"`
			Manager string `json:"manager"`
			Mods    []struct {
				ID        string `json:"id"`
				Hash      string `json:"sha256"`
				Installed int    `json:"installed"`
				Package   bool   `json:"package"`
			} `json:"mods"`
		} `json:"profiles"`
	}
	if json.Unmarshal(raw, &snapshot) != nil || !snapshot.SupportAccess {
		return false
	}
	for _, profile := range snapshot.Profiles {
		if profile.ID != job.Profile || profile.Manager != "managed" {
			continue
		}
		for _, mod := range profile.Mods {
			if !mod.Package && mod.Installed == 2 && strings.EqualFold(mod.ID, job.Plugin) && mod.Hash == job.previousHash {
				return true
			}
		}
	}
	return false
}

func (s *Service) checkSupportPatchSnapshot(ref, condition string, job supportPatchJob, now time.Time) int {
	raw, status := s.profileVault.read(ref, false, now)
	if status != http.StatusOK {
		return status
	}
	defer clear(raw)
	if condition != "" && profileVaultTag(raw) != condition {
		return http.StatusPreconditionFailed
	}
	if !supportPatchMatchesSnapshot(raw, job) {
		return http.StatusConflict
	}
	return http.StatusOK
}

func (s *Service) enqueueVerifiedSupportPatch(ref, condition string, job supportPatchJob, now time.Time) (supportPatchView, int) {
	if status := s.checkSupportPatchSnapshot(ref, condition, job, now); status != http.StatusOK {
		return supportPatchView{}, status
	}
	q := &s.supportQueue
	q.mu.Lock()
	defer q.mu.Unlock()
	q.pruneLocked(now)
	prior := q.jobs[ref]
	if prior != nil && prior.ETag == job.ETag && prior.Profile == job.Profile {
		q.stats.Duplicate++
		return prior.supportPatchView, http.StatusOK
	}
	if prior != nil && prior.payload != nil {
		return supportPatchView{}, http.StatusConflict
	}
	if prior == nil && len(q.jobs) >= supportPatchCount || q.stats.Bytes+len(job.payload) > supportPatchStoreBytes {
		return supportPatchView{}, http.StatusInsufficientStorage
	}
	q.jobs[ref] = &job
	q.stats.Queued++
	q.stats.Bytes += len(job.payload)
	return job.supportPatchView, http.StatusCreated
}

func (s *Service) fetchSupportPatch(w http.ResponseWriter, r *http.Request, ref string) {
	q := &s.supportQueue
	profile, ok := supportPatchProfile(r, false)
	if !ok || !supportPatchEmptyBody(r) || r.Method != http.MethodGet {
		q.reject(w, http.StatusBadRequest)
		return
	}
	now := time.Now()
	q.mu.Lock()
	q.pruneLocked(now)
	job := q.jobs[ref]
	if job == nil || job.payload == nil || job.claimUntil.After(now) || profile != "" && profile != job.Profile {
		q.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	data, tag, target := job.payload, job.ETag, job.Profile
	q.stats.Downloaded++
	q.mu.Unlock()
	w.Header().Set("Content-Type", supportPatchMedia)
	w.Header().Set("ETag", tag)
	w.Header().Set(supportPatchProfileHeader, target)
	if _, err := w.Write(data); err != nil {
		q.mu.Lock()
		q.stats.FailedWrites++
		q.mu.Unlock()
	}
}

func (s *Service) statusSupportPatch(w http.ResponseWriter, r *http.Request, ref string) {
	q := &s.supportQueue
	if !supportPatchEmptyBody(r) {
		q.reject(w, http.StatusBadRequest)
		return
	}
	now := time.Now()
	q.mu.Lock()
	q.pruneLocked(now)
	job := q.jobs[ref]
	if job == nil {
		q.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	view := job.supportPatchView
	if view.State == "claimed" && !job.claimUntil.After(now) {
		view.State = "queued"
	}
	q.mu.Unlock()
	w.Header().Set("ETag", view.ETag)
	respond(w, http.StatusOK, view)
}

func (s *Service) revokeSupportPatch(w http.ResponseWriter, r *http.Request, ref string) {
	q := &s.supportQueue
	tag, ok := profileVaultCondition(r, false)
	if !ok || !supportPatchEmptyBody(r) {
		q.reject(w, http.StatusPreconditionFailed)
		return
	}
	now := time.Now()
	q.mu.Lock()
	q.pruneLocked(now)
	job := q.jobs[ref]
	switch {
	case job == nil || job.ETag != tag:
		q.mu.Unlock()
		q.reject(w, http.StatusPreconditionFailed)
		return
	case job.State == "revoked":
		q.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	case job.payload == nil || job.claimUntil.After(now):
		q.mu.Unlock()
		q.reject(w, http.StatusConflict)
		return
	}
	q.finishLocked(job, "revoked", now)
	q.stats.Revoked++
	q.mu.Unlock()
	log.Print("event=support_patch_queue outcome=revoked")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) claimSupportPatch(w http.ResponseWriter, r *http.Request, ref string) {
	q := &s.supportQueue
	tag, matched := profileVaultCondition(r, false)
	profile, identified := supportPatchProfile(r, true)
	if !matched || !identified || !supportPatchEmptyBody(r) {
		q.reject(w, http.StatusPreconditionFailed)
		return
	}
	now := time.Now()
	q.mu.Lock()
	q.pruneLocked(now)
	job := q.jobs[ref]
	if job == nil || job.ETag != tag || job.Profile != profile || job.payload == nil || job.claimUntil.After(now) {
		q.mu.Unlock()
		q.reject(w, http.StatusConflict)
		return
	}
	candidate := *job
	q.mu.Unlock()
	if status := s.checkSupportPatchSnapshot(ref, "", candidate, now); status != http.StatusOK {
		if status == http.StatusConflict {
			blocked := false
			q.mu.Lock()
			if q.jobs[ref] == job && job.payload != nil && !job.claimUntil.After(now) {
				q.finishLocked(job, "blocked", now)
				q.stats.Blocked++
				blocked = true
			}
			q.mu.Unlock()
			if blocked {
				log.Print("event=support_patch_queue outcome=base_changed")
			}
		}
		q.reject(w, status)
		return
	}
	var token [32]byte
	if _, err := rand.Read(token[:]); err != nil {
		q.reject(w, http.StatusServiceUnavailable)
		return
	}
	defer clear(token[:])
	now = time.Now()
	q.mu.Lock()
	q.pruneLocked(now)
	if q.jobs[ref] != job || job.payload == nil || job.claimUntil.After(now) {
		q.mu.Unlock()
		q.reject(w, http.StatusConflict)
		return
	}
	job.State, job.UpdatedAt = "claimed", now
	job.claim, job.claimUntil = sha256.Sum256(token[:]), now.Add(supportPatchLease)
	job.result = ""
	q.stats.Claimed++
	q.mu.Unlock()
	log.Print("event=support_patch_queue outcome=claimed")
	w.Header().Set(supportPatchClaimHeader, base64.RawURLEncoding.EncodeToString(token[:]))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) ackSupportPatch(w http.ResponseWriter, r *http.Request, ref string) {
	q := &s.supportQueue
	tag, ok := profileVaultCondition(r, false)
	claim := r.Header.Values(supportPatchClaimHeader)
	if !ok || len(claim) != 1 {
		q.reject(w, http.StatusPreconditionFailed)
		return
	}
	digest, ok := packExchangeDigest([]string{"Bearer " + claim[0]})
	if !ok {
		q.reject(w, http.StatusBadRequest)
		return
	}
	var ack struct {
		Outcome string `json:"outcome"`
	}
	if readJSON(w, r, 256, &ack) != nil || ack.Outcome != "applied" && ack.Outcome != "blocked" && ack.Outcome != "retry" {
		q.reject(w, http.StatusBadRequest)
		return
	}
	now := time.Now()
	q.mu.Lock()
	q.pruneLocked(now)
	job := q.jobs[ref]
	if job == nil || job.ETag != tag || job.claim != digest || job.State == "revoked" ||
		job.result != "" && job.result != ack.Outcome || job.result == "" && job.payload == nil {
		q.mu.Unlock()
		q.reject(w, http.StatusConflict)
		return
	}
	if job.result != "" {
		q.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		return
	}
	job.result = ack.Outcome
	switch ack.Outcome {
	case "applied":
		q.finishLocked(job, "applied", now)
		q.stats.Applied++
	case "blocked":
		q.finishLocked(job, "blocked", now)
		q.stats.Blocked++
	case "retry":
		job.State, job.UpdatedAt = "queued", now
		job.claimUntil = time.Time{}
		q.stats.Retried++
	}
	q.mu.Unlock()
	log.Printf("event=support_patch_queue outcome=%s", ack.Outcome)
	w.WriteHeader(http.StatusNoContent)
}
