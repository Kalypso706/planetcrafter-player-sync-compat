package service

import (
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"planetcrafter-player-sync/internal/preflight"
)

//go:embed prepare.html prepare.js
var preflightPages embed.FS

const (
	preflightDiskCap     = 512 << 20
	preflightSessionCap  = 32
	preflightGuestCap    = 32
	preflightWriterCap   = 8
	preflightReaderCap   = 32
	preflightPeerCap     = 512
	preflightPeerRate    = 1200
	preflightGlobalRate  = 4800
	preflightCreateRate  = 24
	preflightCreateLimit = 32 << 10
	preflightMedia       = "application/octet-stream"
)

type preflightStats struct {
	Active          int    `json:"active"`
	ReservedBytes   int64  `json:"reserved_bytes"`
	Created         uint64 `json:"created"`
	Published       uint64 `json:"published"`
	Reviewed        uint64 `json:"reviewed"`
	BlobsUploaded   uint64 `json:"blobs_uploaded"`
	BlobsDownloaded uint64 `json:"blobs_downloaded"`
	BytesUploaded   uint64 `json:"bytes_uploaded"`
	BytesDownloaded uint64 `json:"bytes_downloaded"`
	GuestsReady     uint64 `json:"guests_ready"`
	Cancelled       uint64 `json:"cancelled"`
	Expired         uint64 `json:"expired"`
	Rejected        uint64 `json:"rejected"`
	Limited         uint64 `json:"limited"`
	IOFailures      uint64 `json:"io_failures"`
	CleanupFailures uint64 `json:"cleanup_failures"`
}

type preflightStore struct {
	dir        string
	trustProxy bool
	mu         sync.Mutex
	slots      map[string]*preflightSlot
	rates      map[string]rateBucket
	creates    map[string]rateBucket
	global     rateBucket
	stats      preflightStats
	readers    int
	writers    int
}

type preflightSlot struct {
	dir       string
	owner     [sha256.Size]byte
	guest     [sha256.Size]byte
	blobs     map[string]int64
	reserved  int64
	files     map[string]string
	uploading map[string]bool
	ready     map[string]string // One notice per guest, updated idempotently.
	expires   time.Time
	timer     *time.Timer
	inUse     int
	retired   bool
}

// NewPreflightHandler serves the preparation workflow on a dedicated listener.
// Its callers supply a private spool directory used by only one process.
func NewPreflightHandler(stateDir string) (http.Handler, error) {
	return newPreflightHandler(stateDir, false)
}

// NewPreflightProxyHandler trusts X-Real-IP only from a loopback proxy that
// overwrites that header. The listener must be restricted to trusted local users.
func NewPreflightProxyHandler(stateDir string) (http.Handler, error) {
	return newPreflightHandler(stateDir, true)
}

func newPreflightHandler(stateDir string, trustProxy bool) (http.Handler, error) {
	if stateDir == "" {
		return nil, errors.New("preparation spool directory is required")
	}
	dir := filepath.Join(stateDir, "preparation-v1")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("preparation spool must be a private real directory")
	}
	if err := clearPreflightSpool(dir); err != nil {
		return nil, err
	}
	s := &preflightStore{dir: dir, trustProxy: trustProxy}
	m := http.NewServeMux()
	s.register(m)
	m.HandleFunc("GET /api/status", func(w http.ResponseWriter, _ *http.Request) {
		preflightHeaders(w)
		respond(w, http.StatusOK, map[string]preflightStats{"preflight": s.status()})
	})
	return m, nil
}

func clearPreflightSpool(dir string) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.IsDir() || !preflightTempName(entry.Name(), "session-") {
			continue
		}
		session := filepath.Join(dir, entry.Name())
		children, err := os.ReadDir(session)
		if err != nil {
			return err
		}
		for _, child := range children {
			if child.IsDir() || !preflightTempName(child.Name(), "blob-") {
				return errors.New("unexpected file in preparation spool")
			}
			if err := os.Remove(filepath.Join(session, child.Name())); err != nil {
				return err
			}
		}
		if err := os.Remove(session); err != nil {
			return err
		}
	}
	return nil
}

func preflightTempName(name, prefix string) bool {
	serial, ok := strings.CutPrefix(name, prefix)
	if !ok || serial == "" {
		return false
	}
	for _, char := range serial {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func (s *preflightStore) status() preflightStats {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stats
}

func (s *preflightStore) register(m *http.ServeMux) {
	m.HandleFunc("GET "+preflight.LandingPath, servePreflightPage("prepare.html", "text/html; charset=utf-8"))
	m.HandleFunc("GET "+preflight.LandingScript, servePreflightPage("prepare.js", "text/javascript; charset=utf-8"))
	m.HandleFunc(preflight.Path+"/{id}", s.handle)
	m.HandleFunc(preflight.Path+"/{id}/blob/{blob}", s.handle)
	m.HandleFunc(preflight.Path+"/{id}/ready/{ready}", s.handle)
}

func servePreflightPage(name, mediaType string) http.HandlerFunc {
	data, err := preflightPages.ReadFile(name)
	return func(w http.ResponseWriter, r *http.Request) {
		preflightHeaders(w)
		if err != nil || r.URL.RawQuery != "" || r.URL.ForceQuery {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", mediaType)
		_, _ = w.Write(data)
	}
}

func (s *preflightStore) peer(r *http.Request) string {
	socket := packExchangePeer(r.RemoteAddr)
	ip, err := netip.ParseAddr(socket)
	if !s.trustProxy || err != nil || !ip.IsLoopback() {
		return socket
	}
	headers := r.Header.Values("X-Real-IP")
	if len(headers) == 1 {
		forwarded, err := netip.ParseAddr(headers[0])
		if err == nil && forwarded.Zone() == "" {
			return forwarded.Unmap().String()
		}
	}
	return socket
}

func (s *preflightStore) allowLocked(peer string, creating bool, now time.Time) bool {
	if s.rates == nil {
		s.rates = make(map[string]rateBucket)
		s.creates = make(map[string]rateBucket)
	}
	if creating && !preflightRateAllowed(s.creates, peer, now, preflightCreateRate) {
		return false
	}
	return relayAllow(&s.global, now, preflightGlobalRate) &&
		preflightRateAllowed(s.rates, peer, now, preflightPeerRate)
}

func preflightRateAllowed(rates map[string]rateBucket, peer string, now time.Time, limit int) bool {
	for ip, bucket := range rates {
		if now.Sub(bucket.window) >= time.Minute {
			delete(rates, ip)
		}
	}
	bucket, exists := rates[peer]
	if (!exists && len(rates) >= preflightPeerCap) || !relayAllow(&bucket, now, limit) {
		return false
	}
	rates[peer] = bucket
	return true
}

func (s *preflightStore) reject(w http.ResponseWriter, status int) {
	s.mu.Lock()
	s.stats.Rejected++
	if status == http.StatusTooManyRequests || status == http.StatusInsufficientStorage {
		s.stats.Limited++
	}
	s.mu.Unlock()
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "60")
	}
	http.Error(w, http.StatusText(status), status)
}

func preflightHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
}

func (s *preflightStore) handle(w http.ResponseWriter, r *http.Request) {
	preflightHeaders(w)
	id, blob, ready := r.PathValue("id"), r.PathValue("blob"), r.PathValue("ready")
	if !preflight.IsDigest(id) || (blob != "" && !preflight.IsDigest(blob)) ||
		(ready != "" && !preflight.IsDigest(ready)) ||
		r.URL.RawQuery != "" || r.URL.ForceQuery || r.URL.RawPath != "" || len(r.TransferEncoding) != 0 ||
		((r.Method == http.MethodGet || r.Method == http.MethodDelete) && r.ContentLength != 0) {
		s.reject(w, http.StatusBadRequest)
		return
	}
	token, ok := packExchangeDigest(r.Header.Values("Authorization"))
	if !ok {
		s.reject(w, http.StatusNotFound)
		return
	}
	creating := blob == "" && ready == "" && r.Method == http.MethodPost
	s.mu.Lock()
	allowed := s.allowLocked(s.peer(r), creating, time.Now())
	s.mu.Unlock()
	if !allowed {
		s.reject(w, http.StatusTooManyRequests)
		return
	}
	switch {
	case creating:
		s.create(w, r, id, token)
	case ready != "" && r.Method == http.MethodPost:
		s.markReady(w, r, id, ready, token)
	case ready != "" && r.Method == http.MethodGet:
		s.countReady(w, id, ready, token)
	case ready == "" && r.Method == http.MethodPut:
		s.upload(w, r, id, blob, token)
	case ready == "" && r.Method == http.MethodGet:
		s.download(w, id, blob, token)
	case blob == "" && ready == "" && r.Method == http.MethodDelete:
		s.revoke(w, id, token)
	default:
		s.reject(w, http.StatusMethodNotAllowed)
	}
}

func (s *preflightStore) create(w http.ResponseWriter, r *http.Request, id string, owner [sha256.Size]byte) {
	if subtle.ConstantTimeCompare([]byte(id), []byte(hex.EncodeToString(owner[:]))) != 1 {
		s.reject(w, http.StatusNotFound)
		return
	}
	if r.ContentLength < 1 || r.ContentLength > preflightCreateLimit {
		s.reject(w, http.StatusBadRequest)
		return
	}
	var form preflight.CreateRequest
	if err := readJSON(w, r, preflightCreateLimit, &form); err != nil || !preflight.IsDigest(form.GuestDigest) || len(form.Blobs) > preflight.MaxBlobs {
		s.reject(w, http.StatusBadRequest)
		return
	}
	var guest [sha256.Size]byte
	_, _ = hex.Decode(guest[:], []byte(form.GuestDigest))
	if subtle.ConstantTimeCompare(owner[:], guest[:]) == 1 {
		s.reject(w, http.StatusBadRequest)
		return
	}
	var bundleBytes, sealedBytes int64
	for id, size := range form.Blobs {
		if !preflight.IsDigest(id) || size <= preflight.SealOverhead || size > preflight.MaxBlobBytes+preflight.SealOverhead {
			s.reject(w, http.StatusBadRequest)
			return
		}
		sealedBytes += size
		bundleBytes += size - preflight.SealOverhead
	}
	if bundleBytes > preflight.MaxBundleBytes {
		s.reject(w, http.StatusBadRequest)
		return
	}
	reserve := sealedBytes + preflight.MaxManifestBytes + preflight.SealOverhead
	s.mu.Lock()
	_, exists := s.slots[id]
	status := http.StatusCreated
	switch {
	case exists:
		status = http.StatusConflict
	case s.stats.Active >= preflightSessionCap || reserve > preflightDiskCap-s.stats.ReservedBytes ||
		s.writers >= preflightWriterCap:
		status = http.StatusTooManyRequests
	default:
		if s.slots == nil {
			s.slots = make(map[string]*preflightSlot)
		}
		slot := &preflightSlot{owner: owner, guest: guest, blobs: form.Blobs, reserved: reserve,
			files: make(map[string]string), uploading: make(map[string]bool), ready: make(map[string]string)}
		s.slots[id] = slot
		s.stats.Active++
		s.stats.ReservedBytes += reserve
		s.writers++
	}
	slot := s.slots[id]
	s.mu.Unlock()
	if status != http.StatusCreated {
		s.reject(w, status)
		return
	}
	dir, err := os.MkdirTemp(s.dir, "session-")
	s.mu.Lock()
	s.writers--
	if err != nil {
		delete(s.slots, id)
		s.stats.Active--
		s.stats.ReservedBytes -= reserve
		s.stats.IOFailures++
		s.mu.Unlock()
		s.reject(w, http.StatusInsufficientStorage)
		return
	}
	slot.dir = dir
	slot.expires = time.Now().Add(preflight.Lifetime)
	expires := slot.expires
	slot.timer = time.AfterFunc(time.Until(expires), func() {
		s.mu.Lock()
		retired := s.expireLocked(id, slot, time.Now())
		s.mu.Unlock()
		if retired {
			s.clean(slot)
		}
	})
	s.stats.Created++
	s.mu.Unlock()
	respond(w, http.StatusCreated, preflight.Expiration{Expires: expires.Unix()})
}

// authLocked allows only active sessions. A setting-up or expired record cannot
// be used even if a cleanup callback has not yet obtained the lock.
func (s *preflightStore) authLocked(id string, token [sha256.Size]byte, owner bool) *preflightSlot {
	slot := s.slots[id]
	if slot == nil || !time.Now().Before(slot.expires) {
		return nil
	}
	expected := slot.guest
	if owner {
		expected = slot.owner
	}
	if subtle.ConstantTimeCompare(token[:], expected[:]) != 1 {
		return nil
	}
	return slot
}

// Empty blob key identifies the encrypted manifest.
func (s *preflightStore) startUploadLocked(id, blob string, token [sha256.Size]byte, bytes int64) (*preflightSlot, int) {
	slot := s.authLocked(id, token, true)
	if slot == nil {
		return nil, http.StatusNotFound
	}
	if bytes <= preflight.SealOverhead ||
		(blob != "" && bytes != slot.blobs[blob]) ||
		(blob == "" && bytes > preflight.MaxManifestBytes+preflight.SealOverhead) {
		return nil, http.StatusBadRequest
	}
	if slot.files[blob] != "" || slot.uploading[blob] || slot.files[""] != "" {
		return nil, http.StatusConflict
	}
	if blob == "" && len(slot.files) != len(slot.blobs) {
		return nil, http.StatusConflict
	}
	if s.writers >= preflightWriterCap {
		return nil, http.StatusTooManyRequests
	}
	slot.uploading[blob] = true
	slot.inUse++
	s.writers++
	return slot, http.StatusNoContent
}

func (s *preflightStore) upload(w http.ResponseWriter, r *http.Request, id, blob string, token [sha256.Size]byte) {
	if r.Header.Get("Content-Type") != preflightMedia {
		s.reject(w, http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	slot, status := s.startUploadLocked(id, blob, token, r.ContentLength)
	s.mu.Unlock()
	if slot == nil {
		s.reject(w, status)
		return
	}
	// Bound request time independently of a reverse proxy. Some test recorders
	// have no underlying connection and simply do not support a deadline.
	rc := http.NewResponseController(w)
	_ = rc.SetReadDeadline(minTime(time.Now().Add(preflight.BulkTimeout), slot.expires))
	defer rc.SetReadDeadline(time.Time{})
	path, bytes, err := writePreflightBlob(slot.dir, w, r)
	s.mu.Lock()
	delete(slot.uploading, blob)
	s.writers--
	switch {
	case err != nil:
		s.stats.IOFailures++
		status = http.StatusBadRequest
	case slot.retired || !time.Now().Before(slot.expires):
		status = http.StatusNotFound
	default:
		slot.files[blob] = path
		path = ""
		if blob == "" {
			s.stats.Published++
		} else {
			s.stats.BlobsUploaded++
		}
		s.stats.BytesUploaded += uint64(bytes)
	}
	s.mu.Unlock()
	if path != "" {
		s.remove(path)
	}
	s.release(slot)
	if status != http.StatusNoContent {
		s.reject(w, status)
		return
	}
	w.WriteHeader(status)
}

func writePreflightBlob(dir string, w http.ResponseWriter, r *http.Request) (string, int64, error) {
	file, err := os.CreateTemp(dir, "blob-")
	if err != nil {
		return "", 0, err
	}
	bytes, err := io.Copy(file, http.MaxBytesReader(w, r.Body, r.ContentLength))
	closeErr := file.Close()
	if err != nil || bytes != r.ContentLength || closeErr != nil {
		return file.Name(), bytes, errors.New("incomplete preparation upload")
	}
	return file.Name(), bytes, nil
}

func (s *preflightStore) download(w http.ResponseWriter, id, blob string, token [sha256.Size]byte) {
	s.mu.Lock()
	slot := s.authLocked(id, token, false)
	if slot == nil || slot.files[""] == "" || slot.files[blob] == "" {
		s.mu.Unlock()
		s.reject(w, http.StatusNotFound)
		return
	}
	if s.readers >= preflightReaderCap {
		s.mu.Unlock()
		s.reject(w, http.StatusTooManyRequests)
		return
	}
	expires, path := slot.expires, slot.files[blob]
	slot.inUse++
	s.readers++
	s.mu.Unlock()
	bytes, err := readPreflightBlob(w, path, expires)
	s.mu.Lock()
	s.readers--
	if err != nil {
		s.stats.IOFailures++
	} else if blob == "" {
		s.stats.Reviewed++
	} else {
		s.stats.BlobsDownloaded++
	}
	s.stats.BytesDownloaded += uint64(bytes)
	s.mu.Unlock()
	s.release(slot)
}

func readPreflightBlob(w http.ResponseWriter, path string, expires time.Time) (int64, error) {
	file, err := os.Open(path)
	if err != nil {
		http.Error(w, "Preparation data unavailable", http.StatusServiceUnavailable)
		return 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		http.Error(w, "Preparation data unavailable", http.StatusServiceUnavailable)
		return 0, err
	}
	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(minTime(time.Now().Add(preflight.BulkTimeout), expires))
	defer rc.SetWriteDeadline(time.Time{})
	w.Header().Set(preflight.ExpiryHeader, strconv.FormatInt(expires.Unix(), 10))
	w.Header().Set("Content-Type", preflightMedia)
	w.Header().Set("Content-Length", strconv.FormatInt(info.Size(), 10))
	return io.Copy(w, file)
}

func minTime(first, second time.Time) time.Time {
	if first.Before(second) {
		return first
	}
	return second
}

func (s *preflightStore) markReady(w http.ResponseWriter, r *http.Request, id, ready string, token [sha256.Size]byte) {
	var notice preflight.ReadyNotice
	if r.ContentLength < 1 || r.ContentLength > 128 ||
		readJSON(w, r, 128, &notice) != nil || !preflight.IsDigest(notice.Guest) {
		s.reject(w, http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	slot := s.authLocked(id, token, false)
	if slot == nil || slot.files[""] == "" {
		s.mu.Unlock()
		s.reject(w, http.StatusNotFound)
		return
	}
	if _, exists := slot.ready[notice.Guest]; !exists {
		if len(slot.ready) >= preflightGuestCap {
			s.mu.Unlock()
			s.reject(w, http.StatusTooManyRequests)
			return
		}
		s.stats.GuestsReady++
	}
	slot.ready[notice.Guest] = ready
	s.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (s *preflightStore) countReady(w http.ResponseWriter, id, ready string, token [sha256.Size]byte) {
	s.mu.Lock()
	slot := s.authLocked(id, token, true)
	if slot == nil || slot.files[""] == "" {
		s.mu.Unlock()
		s.reject(w, http.StatusNotFound)
		return
	}
	count := 0
	for _, digest := range slot.ready {
		if digest == ready {
			count++
		}
	}
	s.mu.Unlock()
	respond(w, http.StatusOK, preflight.ReadyCount{Count: count})
}

func (s *preflightStore) revoke(w http.ResponseWriter, id string, token [sha256.Size]byte) {
	s.mu.Lock()
	slot := s.authLocked(id, token, true)
	if slot == nil {
		s.mu.Unlock()
		s.reject(w, http.StatusNotFound)
		return
	}
	clean := s.retireLocked(id, slot)
	s.stats.Cancelled++
	s.mu.Unlock()
	if clean {
		s.clean(slot)
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *preflightStore) expireLocked(id string, expected *preflightSlot, now time.Time) bool {
	if s.slots[id] != expected || now.Before(expected.expires) {
		return false
	}
	s.stats.Expired++
	return s.retireLocked(id, expected)
}

func (s *preflightStore) retireLocked(id string, slot *preflightSlot) bool {
	delete(s.slots, id)
	slot.timer.Stop()
	slot.retired = true
	s.stats.Active--
	return slot.inUse == 0
}

func (s *preflightStore) release(slot *preflightSlot) {
	s.mu.Lock()
	slot.inUse--
	clean := slot.retired && slot.inUse == 0
	s.mu.Unlock()
	if clean {
		s.clean(slot)
	}
}

func (s *preflightStore) clean(slot *preflightSlot) {
	entries, err := os.ReadDir(slot.dir)
	ok := err == nil || errors.Is(err, os.ErrNotExist)
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), "blob-") || entry.IsDir() {
			ok = false
			continue
		}
		ok = s.remove(filepath.Join(slot.dir, entry.Name())) && ok
	}
	ok = s.remove(slot.dir) && ok
	s.mu.Lock()
	defer s.mu.Unlock()
	if ok {
		s.stats.ReservedBytes -= slot.reserved
	} else {
		// Retain quota on cleanup failure so orphaned bytes cannot cause
		// unbounded growth. The operator can see the failure in status.
		s.stats.CleanupFailures++
	}
}

func (s *preflightStore) remove(path string) bool {
	err := os.Remove(path)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		return true
	}
	s.mu.Lock()
	s.stats.CleanupFailures++
	s.mu.Unlock()
	return false
}
