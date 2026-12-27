package service

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"planetcrafter-player-sync/internal/profilevault"
)

const (
	profileVaultPath      = "/api/profile-vault"
	profileVaultType      = "application/json"
	profileVaultRefHeader = "X-Profile-Reference"
	profileVaultRetention = 180 * 24 * time.Hour
	profileVaultCount     = 4096
	profileVaultStorage   = 256 << 20
	profileVaultInflight  = 8
	profileVaultSuffix    = ".sealed"
	profileVaultPending   = ".pending-"
	profileVaultAAD       = "planetcrafter-player-sync/profile-vault/v1/"
)

var (
	profileVaultReference = regexp.MustCompile(`^[0-9a-f]{64}$`)
	profileVaultETag      = regexp.MustCompile(`^"[0-9a-f]{64}"$`)
	errProfileVaultRecord = errors.New("could not verify profile record")
)

type profileVaultRecord struct {
	bytes   int64
	written time.Time
}

type profileVaultStats struct {
	Configured          bool   `json:"configured"`
	Records             int    `json:"records"`
	Reads               uint64 `json:"reads"`
	Created             uint64 `json:"created"`
	Updated             uint64 `json:"updated"`
	Deleted             uint64 `json:"deleted"`
	Expired             uint64 `json:"expired"`
	SupportReads        uint64 `json:"support_reads"`
	SupportMisses       uint64 `json:"support_misses"`
	Rejected            uint64 `json:"rejected"`
	Limited             uint64 `json:"limited"`
	Conflicts           uint64 `json:"conflicts"`
	Capacity            uint64 `json:"capacity"`
	FailedReads         uint64 `json:"failed_reads"`
	FailedWrites        uint64 `json:"failed_writes"`
	HistoryEvents       uint64 `json:"history_events"`
	HistoryEvicted      uint64 `json:"history_evicted"`
	HistoryReads        uint64 `json:"history_reads"`
	HistorySupportReads uint64 `json:"history_support_reads"`
}

type profileVaultStore struct {
	path     string
	aead     cipher.AEAD
	inflight chan struct{}

	mu      sync.Mutex
	records map[string]profileVaultRecord
	bytes   int64
	stats   profileVaultStats
	rates   map[string]rateBucket
	global  rateBucket
}

func newProfileVaultStore(stateDir string, key []byte) (*profileVaultStore, error) {
	v := &profileVaultStore{}
	if len(key) == 0 {
		return v, nil
	}
	if len(key) != 32 {
		return nil, errors.New("profile vault requires a 32-byte key")
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	v.aead, err = cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return nil, err
	}
	v.path = filepath.Join(stateDir, "profile-vault")
	v.inflight = make(chan struct{}, profileVaultInflight)
	v.records = make(map[string]profileVaultRecord)
	v.rates = make(map[string]rateBucket)
	if err := os.Mkdir(v.path, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, errors.New("could not create private profile storage")
	}
	info, err := os.Lstat(v.path)
	if err != nil || !info.IsDir() {
		return nil, errors.New("invalid private profile storage directory")
	}
	root, err := os.OpenRoot(v.path)
	if err != nil {
		return nil, errors.New("could not open private profile storage")
	}
	defer root.Close()
	index, err := root.Open(".")
	if err != nil {
		return nil, errors.New("could not open private profile index")
	}
	entries, err := index.ReadDir(profileVaultCount + profileVaultInflight + 1)
	index.Close()
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > profileVaultCount+profileVaultInflight {
		return nil, errors.New("private profile index exceeds its limits")
	}
	now := time.Now()
	for _, entry := range entries {
		ref, ok := strings.CutSuffix(entry.Name(), profileVaultSuffix)
		if !ok || !profileVaultReference.MatchString(ref) {
			if strings.HasPrefix(entry.Name(), profileVaultPending) && entry.Type().IsRegular() {
				if err := root.Remove(entry.Name()); err != nil {
					v.stats.FailedWrites++
				}
			}
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || !v.validSize(info.Size()) {
			return nil, errors.New("invalid entry in private profile storage")
		}
		if !info.ModTime().Add(profileVaultRetention).After(now) {
			if err := root.Remove(entry.Name()); err == nil {
				v.stats.Expired++
				continue
			}
			v.stats.FailedWrites++
		}
		v.records[ref] = profileVaultRecord{bytes: info.Size(), written: info.ModTime()}
		v.bytes += info.Size()
	}
	if v.bytes > profileVaultStorage || len(v.records) > profileVaultCount {
		return nil, errors.New("private profile storage exceeds its limits")
	}
	return v, nil
}

func (v *profileVaultStore) validSize(size int64) bool {
	return size > int64(v.aead.Overhead()) &&
		size <= int64(profilevault.MaxBytes+profilevault.MaxHistoryBytes+profileVaultRecordPrefix+v.aead.Overhead())
}

func (v *profileVaultStore) status() profileVaultStats {
	v.mu.Lock()
	defer v.mu.Unlock()
	stats := v.stats
	stats.Configured = v.aead != nil
	stats.Records = len(v.records)
	return stats
}

func (v *profileVaultStore) reject(w http.ResponseWriter, status int) {
	v.mu.Lock()
	v.stats.Rejected++
	switch status {
	case http.StatusTooManyRequests:
		v.stats.Limited++
	case http.StatusPreconditionFailed:
		v.stats.Conflicts++
	}
	v.mu.Unlock()
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "60")
	}
	http.Error(w, http.StatusText(status), status)
}

func (v *profileVaultStore) allow(remote string, now time.Time) bool {
	peer := packExchangePeer(remote)
	v.mu.Lock()
	defer v.mu.Unlock()
	for key, bucket := range v.rates {
		if now.Sub(bucket.window) >= time.Minute {
			delete(v.rates, key)
		}
	}
	bucket, exists := v.rates[peer]
	if !exists && len(v.rates) >= 512 || !relayAllow(&v.global, now, 1200) || !relayAllow(&bucket, now, 600) {
		return false
	}
	v.rates[peer] = bucket
	return true
}

func (v *profileVaultStore) handle(w http.ResponseWriter, r *http.Request) {
	if v.aead == nil {
		v.reject(w, http.StatusServiceUnavailable)
		return
	}
	digest, valid := packExchangeDigest(r.Header.Values("Authorization"))
	if !valid {
		v.reject(w, http.StatusNotFound)
		return
	}
	ref := hex.EncodeToString(digest[:])
	w.Header().Set(profileVaultRefHeader, ref)
	if r.URL.RawQuery != "" || r.URL.ForceQuery {
		v.reject(w, http.StatusBadRequest)
		return
	}
	select {
	case v.inflight <- struct{}{}:
		defer func() { <-v.inflight }()
	default:
		v.reject(w, http.StatusTooManyRequests)
		return
	}
	if !v.allow(r.RemoteAddr, time.Now()) {
		v.reject(w, http.StatusTooManyRequests)
		return
	}
	switch r.Method {
	case http.MethodGet, http.MethodDelete:
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
			v.reject(w, http.StatusBadRequest)
			return
		}
		if r.Method == http.MethodGet {
			v.get(w, ref, false)
		} else {
			v.delete(w, r, ref)
		}
	case http.MethodPut:
		v.put(w, r, ref)
	default:
		w.Header().Set("Allow", "GET, PUT, DELETE")
		v.reject(w, http.StatusMethodNotAllowed)
	}
}

func profileVaultTag(raw []byte) string {
	sum := sha256.Sum256(raw)
	return `"` + hex.EncodeToString(sum[:]) + `"`
}

func profileVaultCondition(r *http.Request, allowCreate bool) (string, bool) {
	match, create := r.Header.Values("If-Match"), r.Header.Values("If-None-Match")
	if allowCreate && len(match) == 0 && len(create) == 1 && create[0] == "*" {
		return "*", true
	}
	if len(create) != 0 || len(match) != 1 || !profileVaultETag.MatchString(match[0]) {
		return "", false
	}
	return match[0], true
}

func (v *profileVaultStore) get(w http.ResponseWriter, ref string, support bool) {
	raw, status := v.read(ref, support, time.Now())
	if status != http.StatusOK {
		v.reject(w, status)
		return
	}
	defer clear(raw)
	if support {
		log.Print("event=profile_vault_support_read outcome=authorized")
	}
	w.Header().Set("Content-Type", profileVaultType)
	w.Header().Set("ETag", profileVaultTag(raw))
	if _, err := w.Write(raw); err != nil {
		v.mu.Lock()
		v.stats.FailedWrites++
		v.mu.Unlock()
	}
}

func (v *profileVaultStore) support(w http.ResponseWriter, r *http.Request) {
	if v.aead == nil {
		v.reject(w, http.StatusServiceUnavailable)
		return
	}
	ref := r.PathValue("opaqueRef")
	if !profileVaultReference.MatchString(ref) || r.URL.RawQuery != "" || r.URL.ForceQuery ||
		r.ContentLength != 0 || len(r.TransferEncoding) != 0 {
		v.reject(w, http.StatusNotFound)
		return
	}
	select {
	case v.inflight <- struct{}{}:
		defer func() { <-v.inflight }()
	default:
		v.reject(w, http.StatusTooManyRequests)
		return
	}
	v.get(w, ref, true)
}

func (v *profileVaultStore) read(ref string, support bool, now time.Time) ([]byte, int) {
	record, status := v.readRecord(ref, support, false, now)
	return record.snapshot, status
}

func (v *profileVaultStore) readRecord(ref string, support, history bool, now time.Time) (openedVaultRecord, int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	prior, found := v.records[ref]
	if !found || !prior.written.Add(profileVaultRetention).After(now) {
		if support {
			v.stats.SupportMisses++
		}
		return openedVaultRecord{}, http.StatusNotFound
	}
	root, err := os.OpenRoot(v.path)
	if err != nil {
		v.stats.FailedReads++
		return openedVaultRecord{}, http.StatusServiceUnavailable
	}
	defer root.Close()
	record, err := v.openRecord(root, ref, prior)
	if err != nil {
		v.stats.FailedReads++
		return openedVaultRecord{}, http.StatusServiceUnavailable
	}
	switch {
	case support && history:
		v.stats.HistorySupportReads++
	case history:
		v.stats.HistoryReads++
	case support:
		v.stats.SupportReads++
	default:
		v.stats.Reads++
	}
	return record, http.StatusOK
}

func (v *profileVaultStore) put(w http.ResponseWriter, r *http.Request, ref string) {
	condition, ok := profileVaultCondition(r, true)
	if !ok {
		v.reject(w, http.StatusPreconditionFailed)
		return
	}
	if r.Header.Get("Content-Type") != profileVaultType {
		v.reject(w, http.StatusUnsupportedMediaType)
		return
	}
	if r.ContentLength > profilevault.MaxBytes {
		v.reject(w, http.StatusRequestEntityTooLarge)
		return
	}
	raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, profilevault.MaxBytes))
	defer clear(raw)
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		v.reject(w, http.StatusRequestEntityTooLarge)
		return
	}
	if err != nil || profilevault.Validate(raw) != nil {
		v.reject(w, http.StatusBadRequest)
		return
	}
	status := v.mutate(ref, condition, raw, time.Now())
	if status != http.StatusOK && status != http.StatusCreated {
		v.reject(w, status)
		return
	}
	w.Header().Set("ETag", profileVaultTag(raw))
	w.WriteHeader(status)
}

func (v *profileVaultStore) delete(w http.ResponseWriter, r *http.Request, ref string) {
	condition, ok := profileVaultCondition(r, false)
	if !ok {
		v.reject(w, http.StatusPreconditionFailed)
		return
	}
	if status := v.mutate(ref, condition, nil, time.Now()); status != http.StatusNoContent {
		v.reject(w, status)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// All record changes and capacity accounting share this transaction boundary.
// Request body reads and responses run outside the lock.
func (v *profileVaultStore) mutate(ref, condition string, raw []byte, now time.Time) int {
	v.mu.Lock()
	defer v.mu.Unlock()
	root, err := os.OpenRoot(v.path)
	if err != nil {
		v.stats.FailedWrites++
		return http.StatusInsufficientStorage
	}
	defer root.Close()
	prior, found := v.records[ref]
	if found && !prior.written.Add(profileVaultRetention).After(now) {
		if err := v.remove(root, ref, prior); err != nil {
			v.stats.FailedWrites++
			return http.StatusInsufficientStorage
		}
		v.stats.Expired++
		found = false
		prior = profileVaultRecord{}
	}
	var history profilevault.History
	var added, previouslyDiscarded uint64
	switch {
	case found && condition != "*":
		current, err := v.openRecord(root, ref, prior)
		if err != nil {
			v.stats.FailedReads++
			return http.StatusServiceUnavailable
		}
		defer clear(current.snapshot)
		if profileVaultTag(current.snapshot) != condition {
			return http.StatusPreconditionFailed
		}
		if raw != nil {
			history = current.history
			previouslyDiscarded = history.Discarded
			added, err = history.Append(current.snapshot, raw, now)
			if err != nil {
				v.stats.FailedReads++
				return http.StatusServiceUnavailable
			}
		}
	case !found && raw == nil:
		return http.StatusNotFound
	case found || condition != "*":
		return http.StatusPreconditionFailed
	}
	if raw == nil {
		if err := v.remove(root, ref, prior); err != nil {
			v.stats.FailedWrites++
			return http.StatusInsufficientStorage
		}
		v.stats.Deleted++
		return http.StatusNoContent
	}
	plaintext, err := encodeVaultRecord(raw, &history)
	if err != nil {
		v.stats.FailedWrites++
		return http.StatusInsufficientStorage
	}
	defer clear(plaintext)
	size := int64(len(plaintext) + v.aead.Overhead())
	if !found && len(v.records) >= profileVaultCount || v.bytes-prior.bytes+size > profileVaultStorage {
		v.stats.Capacity++
		return http.StatusInsufficientStorage
	}
	if err := v.save(root, ref, plaintext); err != nil {
		v.stats.FailedWrites++
		return http.StatusInsufficientStorage
	}
	v.records[ref] = profileVaultRecord{bytes: size, written: now}
	v.bytes += size - prior.bytes
	v.stats.HistoryEvents += added
	v.stats.HistoryEvicted += history.Discarded - previouslyDiscarded
	if found {
		v.stats.Updated++
		return http.StatusOK
	}
	v.stats.Created++
	return http.StatusCreated
}

func (v *profileVaultStore) openRecord(root *os.Root, ref string, row profileVaultRecord) (openedVaultRecord, error) {
	name := ref + profileVaultSuffix
	before, err := root.Lstat(name)
	if err != nil || !before.Mode().IsRegular() || before.Size() != row.bytes || !v.validSize(before.Size()) {
		return openedVaultRecord{}, errProfileVaultRecord
	}
	file, err := root.Open(name)
	if err != nil {
		return openedVaultRecord{}, errProfileVaultRecord
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil || !os.SameFile(before, current) || current.Size() != row.bytes {
		return openedVaultRecord{}, errProfileVaultRecord
	}
	envelope, err := io.ReadAll(io.LimitReader(file, row.bytes+1))
	if err != nil || int64(len(envelope)) != row.bytes {
		return openedVaultRecord{}, errProfileVaultRecord
	}
	plaintext, err := v.aead.Open(nil, nil, envelope, []byte(profileVaultAAD+ref))
	if err != nil {
		clear(plaintext)
		return openedVaultRecord{}, errProfileVaultRecord
	}
	record, err := decodeVaultRecord(plaintext)
	if err != nil {
		clear(plaintext)
	}
	return record, err
}

func (v *profileVaultStore) save(root *os.Root, ref string, raw []byte) error {
	envelope := v.aead.Seal(nil, nil, raw, []byte(profileVaultAAD+ref))
	tmp := profileVaultPending + rand.Text()
	file, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	defer file.Close()
	if _, err := file.Write(envelope); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return root.Rename(tmp, ref+profileVaultSuffix)
}

func (v *profileVaultStore) remove(root *os.Root, ref string, row profileVaultRecord) error {
	if err := root.Remove(ref + profileVaultSuffix); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	delete(v.records, ref)
	v.bytes -= row.bytes
	return nil
}

func (v *profileVaultStore) expire(now time.Time) {
	if v.aead == nil {
		return
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	var root *os.Root
	for ref, row := range v.records {
		if row.written.Add(profileVaultRetention).After(now) {
			continue
		}
		if root == nil {
			var err error
			root, err = os.OpenRoot(v.path)
			if err != nil {
				v.stats.FailedWrites++
				return
			}
			defer root.Close()
		}
		if err := v.remove(root, ref, row); err != nil {
			v.stats.FailedWrites++
		} else {
			v.stats.Expired++
		}
	}
}
