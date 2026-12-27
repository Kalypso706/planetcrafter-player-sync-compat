package service

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"planetcrafter-player-sync/internal/registry"
	"planetcrafter-player-sync/internal/repair"
)

const (
	maxReportBytes = 3 << 20
	maxImageBytes  = 2 << 20
	maxPatchBytes  = 20 << 20
	maxStateBytes  = 96 << 20
	maxClients     = 128
)

//go:embed index.html catalogue.js triage.html triage.js style.css
var pages embed.FS

type Options struct {
	StateDir    string
	AdminToken  string
	PublicKey   ed25519.PublicKey
	GitHubToken string
	HTTPClient  *http.Client
	AdminSHA256 []byte
	BehindProxy bool
	PublicHost  string
	ReportTTL   time.Duration
	Assistant   AssistantOptions
	// The dedicated 256-bit key activates private server profile storage.
	ProfileVaultKey []byte
}

type ReportInput struct {
	Kind       string `json:"kind"`
	Mod        string `json:"mod"`
	Summary    string `json:"summary"`
	Log        string `json:"log"`
	Screenshot string `json:"screenshot"`
}

type Report struct {
	ReportInput
	ID          string       `json:"id"`
	ReceivedAt  time.Time    `json:"received_at"`
	Status      string       `json:"status"`
	Submissions []submission `json:"submissions,omitempty"`
}

type Listing struct {
	Patch    repair.Patch `json:"patch"`
	Status   string       `json:"status"`
	Reason   string       `json:"reason"`
	Upstream string       `json:"upstream,omitempty"`
	MergedAt *time.Time   `json:"merged_at,omitempty"`
	Delivery string       `json:"delivery,omitempty"`
}

type snapshot struct {
	Reports []Report           `json:"reports"`
	Patches []Listing          `json:"patches"`
	Addons  []registry.Listing `json:"addons,omitempty"`
}

type Service struct {
	options             Options
	client              *http.Client
	state               snapshot
	mu                  sync.Mutex
	changed             chan struct{}
	rateMu              sync.Mutex
	rates               map[string]rateBucket
	intake              chan struct{}
	streams             atomic.Int64
	accepted            atomic.Uint64
	rejected            atomic.Uint64
	failedWrites        atomic.Uint64
	assistant           *assistantService
	published           atomic.Uint64
	revoked             atomic.Uint64
	githubChecks        atomic.Uint64
	githubErrors        atomic.Uint64
	registryChecks      atomic.Uint64
	registryErrors      atomic.Uint64
	registryTransitions atomic.Uint64
	registryLastSuccess atomic.Int64
	reportQueueFull     uint64
	reportRetries       uint64
	friendRelay         friendRelayStore
	packExchange        packExchangeStore
	profileVault        *profileVaultStore
	supportQueue        supportPatchQueue
	suggestions         suggestionCatalogue
}

type rateBucket struct {
	window time.Time
	count  int
}

func New(opts Options) (*Service, error) {
	if opts.StateDir == "" {
		return nil, errors.New("state directory is required")
	}
	if opts.AdminToken != "" && len(opts.AdminToken) < 24 {
		return nil, errors.New("admin token must contain at least 24 characters")
	}
	if len(opts.AdminSHA256) != 0 && len(opts.AdminSHA256) != sha256.Size {
		return nil, errors.New("admin token SHA-256 digest must contain 32 bytes")
	}
	if opts.AdminToken != "" && len(opts.AdminSHA256) != 0 {
		return nil, errors.New("configure one admin credential")
	}
	if opts.ReportTTL <= 0 {
		opts.ReportTTL = 14 * 24 * time.Hour
	}
	if err := os.MkdirAll(opts.StateDir, 0700); err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 10 * time.Second}
	if opts.HTTPClient != nil {
		client.Transport = opts.HTTPClient.Transport
	}
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	vault, err := newProfileVaultStore(opts.StateDir, opts.ProfileVaultKey)
	if err != nil {
		return nil, err
	}
	opts.ProfileVaultKey = nil
	s := &Service{options: opts, client: client, changed: make(chan struct{}),
		rates: make(map[string]rateBucket), intake: make(chan struct{}, 4), profileVault: vault,
		supportQueue: newSupportPatchQueue()}
	s.assistant, err = newAssistantService(opts.Assistant)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(s.statePath())
	if errors.Is(err, os.ErrNotExist) {
		s.loadSuggestions()
		return s, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || info.Size() > maxStateBytes {
		return nil, errors.New("could not read service state within size limit")
	}
	if err := json.NewDecoder(file).Decode(&s.state); err != nil {
		return nil, fmt.Errorf("decode service state: %w", err)
	}
	if len(opts.PublicKey) != 0 {
		for _, row := range s.state.Addons {
			if err := registry.Verify(row.Addon, opts.PublicKey); err != nil {
				return nil, fmt.Errorf("stored add-on %s %s did not verify: %w", row.Addon.ID, row.Addon.Version, err)
			}
		}
	}
	s.loadSuggestions()
	return s, nil
}

func (s *Service) statePath() string { return filepath.Join(s.options.StateDir, "catalogue.json") }

// saveLocked commits the whole snapshot before advertising any changes.
func (s *Service) saveLocked(next snapshot, catalogueChanged bool) error {
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	if len(raw) > maxStateBytes {
		return errors.New("service state reached its storage limit")
	}
	f, err := os.CreateTemp(s.options.StateDir, ".catalogue-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if _, err := f.Write(raw); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), s.statePath()); err != nil {
		return err
	}
	s.state = next
	if catalogueChanged {
		close(s.changed)
		s.changed = make(chan struct{})
	}
	return nil
}

func (s *Service) writeFailed(w http.ResponseWriter, operation string, err error) {
	s.failedWrites.Add(1)
	log.Printf("event=persistence_failed operation=%s error=%v", operation, err)
	http.Error(w, "Could not save change", http.StatusInsufficientStorage)
}

func (s *Service) Handler() http.Handler {
	return s.handler(true, false)
}

func (s *Service) PublicHandler() http.Handler {
	return s.handler(false, s.options.BehindProxy)
}

func (s *Service) handler(maintainer, behindProxy bool) http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /{$}", s.page("index.html", "text/html; charset=utf-8"))
	m.HandleFunc("GET /catalogue.js", s.page("catalogue.js", "text/javascript; charset=utf-8"))
	m.HandleFunc("GET /style.css", s.page("style.css", "text/css; charset=utf-8"))
	m.HandleFunc("GET /api/status", s.status)
	m.HandleFunc("POST /api/reports", s.receive)
	m.HandleFunc("GET /api/patches", s.catalogue)
	m.HandleFunc("GET /api/suggestions", s.listSuggestions)
	m.HandleFunc("GET /api/addons", s.addons)
	m.HandleFunc("GET /api/events", s.events)
	s.friendRelay.register(m)
	s.packExchange.register(m)
	m.HandleFunc(profileVaultPath, s.profileVault.handle)
	m.HandleFunc("GET "+supportPatchPath, s.supportPatchOwner(s.fetchSupportPatch))
	m.HandleFunc("POST "+supportPatchPath+"/claim", s.supportPatchOwner(s.claimSupportPatch))
	m.HandleFunc("POST "+supportPatchPath+"/ack", s.supportPatchOwner(s.ackSupportPatch))
	m.HandleFunc("GET /api/profile-vault/history", s.profileVault.ownerHistory)
	if maintainer {
		if s.assistant != nil {
			m.HandleFunc("POST /api/assistant", s.assistant.handle)
		}
		m.HandleFunc("POST /api/patches", s.admin(s.publish))
		m.HandleFunc("POST /api/patches/{id}/revoke", s.admin(s.manualRevoke))
		m.HandleFunc("GET /api/triage", s.admin(s.listReports))
		m.HandleFunc("PATCH /api/triage/{id}", s.admin(s.updateReport))
		m.HandleFunc("DELETE /api/triage/{id}", s.admin(s.deleteReport))
		m.HandleFunc("GET /api/triage/profiles/{opaqueRef}", s.admin(s.profileVault.support))
		m.HandleFunc("POST /api/triage/profiles/{opaqueRef}/patches", s.admin(s.supportPatchMaintainer(s.enqueueSupportPatch)))
		m.HandleFunc("GET /api/triage/profiles/{opaqueRef}/patches", s.admin(s.supportPatchMaintainer(s.statusSupportPatch)))
		m.HandleFunc("DELETE /api/triage/profiles/{opaqueRef}/patches", s.admin(s.supportPatchMaintainer(s.revokeSupportPatch)))
		m.HandleFunc("GET /api/triage/profiles/{ref}/history", s.admin(s.profileVault.supportHistory))
		m.HandleFunc("GET /triage", s.page("triage.html", "text/html; charset=utf-8"))
		m.HandleFunc("GET /triage.js", s.page("triage.js", "text/javascript; charset=utf-8"))
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src data:; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		if origin := r.Header.Get("Origin"); origin != "" {
			u, err := url.Parse(origin)
			scheme := "http"
			host := r.Host
			if r.TLS != nil || behindProxy {
				scheme = "https"
			}
			if behindProxy && s.options.PublicHost != "" {
				host = s.options.PublicHost
			}
			if err != nil || u.Host != host || u.Scheme != scheme || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
				http.Error(w, "Origin denied", http.StatusForbidden)
				return
			}
		}
		m.ServeHTTP(w, r)
	})
}

func (s *Service) page(file, mediaType string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		content, err := pages.ReadFile(file)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", mediaType)
		_, _ = w.Write(content)
	}
}

func (s *Service) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, bearer := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		digest := sha256.Sum256([]byte(token))
		plainOK := s.options.AdminToken != "" && subtle.ConstantTimeCompare([]byte(token), []byte(s.options.AdminToken)) == 1
		hashOK := subtle.ConstantTimeCompare(digest[:], s.options.AdminSHA256) == 1
		if !bearer || (!plainOK && !hashOK) {
			http.Error(w, "Maintainer token required", http.StatusUnauthorized)
			return
		}
		next(w, r)
	}
}

func respond(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

func readJSON(w http.ResponseWriter, r *http.Request, limit int64, value any) error {
	if strings.TrimSpace(strings.SplitN(r.Header.Get("Content-Type"), ";", 2)[0]) != "application/json" {
		return errors.New("application/json is required")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	dec.DisallowUnknownFields()
	if err := dec.Decode(value); err != nil {
		return errors.New("invalid or oversized JSON")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return errors.New("exactly one JSON value is required")
	}
	return nil
}

var (
	homes      = regexp.MustCompile(`(?i)([a-z]:[\\/]Users[\\/]|/home/|/Users/)[^\\/\r\n]+`)
	email      = regexp.MustCompile(`(?i)[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}`)
	credential = regexp.MustCompile(`(?im)(authorization[^\r\n]*|(?:password|token|api[-_ ]?key)[ \t]*[:=][^\r\n]*)`)
)

func redact(value string) string {
	value = homes.ReplaceAllString(value, "${1}<user>")
	value = email.ReplaceAllString(value, "<email>")
	return credential.ReplaceAllString(value, "<redacted>")
}

func validateReport(input *ReportInput) error {
	switch input.Kind {
	case "bug", "repair":
	default:
		return errors.New("kind must be bug or repair")
	}
	input.Summary = redact(strings.TrimSpace(input.Summary))
	input.Mod = redact(strings.TrimSpace(input.Mod))
	input.Log = redact(input.Log)
	if input.Summary == "" || len(input.Summary) > 4096 || len(input.Mod) > 256 || len(input.Log) > 64<<10 {
		return errors.New("summary is required and report fields have size limits")
	}
	if input.Screenshot != "" {
		if len(input.Screenshot) > base64.StdEncoding.EncodedLen(maxImageBytes) {
			return errors.New("screenshot exceeds 2 MiB")
		}
		raw, err := base64.StdEncoding.DecodeString(input.Screenshot)
		if err != nil || len(raw) > maxImageBytes {
			return errors.New("screenshot must be a base64 PNG within 2 MiB")
		}
		info, err := png.DecodeConfig(bytes.NewReader(raw))
		if err != nil || info.Width < 1 || info.Height < 1 || info.Width > 3840 || info.Height > 2160 {
			return errors.New("screenshot must be a PNG up to 3840 by 2160")
		}
		image, err := png.Decode(bytes.NewReader(raw))
		if err != nil {
			return errors.New("screenshot contains an incomplete PNG")
		}
		var clean bytes.Buffer
		if err := png.Encode(&clean, image); err != nil || clean.Len() > maxImageBytes {
			return errors.New("screenshot exceeds 2 MiB after sanitizing")
		}
		input.Screenshot = base64.StdEncoding.EncodeToString(clean.Bytes())
	}
	return nil
}

func (s *Service) receive(w http.ResponseWriter, r *http.Request) {
	if !s.allowReport(r.RemoteAddr, time.Now()) {
		s.rejected.Add(1)
		w.Header().Set("Retry-After", "60")
		http.Error(w, "Report rate limit reached", http.StatusTooManyRequests)
		return
	}
	select {
	case s.intake <- struct{}{}:
		defer func() { <-s.intake }()
	default:
		s.rejected.Add(1)
		http.Error(w, "Report processor busy", http.StatusServiceUnavailable)
		return
	}
	var input ReportInput
	err := readJSON(w, r, maxReportBytes, &input)
	var scope string
	if err == nil {
		scope, err = receiptScope(r.Header.Get("Idempotency-Key"), input)
	}
	if err == nil {
		err = validateReport(&input)
	}
	if err != nil {
		s.rejected.Add(1)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	id, err := s.acceptReport(input, scope, time.Now().UTC())
	if errors.Is(err, errReportQueueFull) {
		s.rejected.Add(1)
		w.Header().Set("Retry-After", reportFullRetryAfter)
		http.Error(w, "Report queue is full", http.StatusServiceUnavailable)
		return
	}
	if err != nil {
		s.writeFailed(w, "receive", err)
		return
	}
	respond(w, http.StatusCreated, map[string]string{"id": id})
}

func (s *Service) allowReport(remote string, now time.Time) bool {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	for key, item := range s.rates {
		if now.Sub(item.window) >= time.Minute {
			delete(s.rates, key)
		}
	}
	bucket, exists := s.rates[host]
	if !exists {
		if len(s.rates) >= 1024 {
			return false
		}
		bucket.window = now
	}
	if bucket.count >= 20 {
		return false
	}
	bucket.count++
	s.rates[host] = bucket
	return true
}

func (s *Service) expireReports(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	var expired int
	next.Reports, expired = pruneReports(s.state.Reports, now.Add(-s.options.ReportTTL))
	if expired == 0 {
		return
	}
	if err := s.saveLocked(next, false); err != nil {
		s.failedWrites.Add(1)
		log.Printf("event=persistence_failed operation=expire_reports error=%v", err)
		return
	}
	log.Printf("event=reports_expired submissions=%d", expired)
}

func (s *Service) catalogue(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	items := append([]Listing{}, s.state.Patches...)
	s.mu.Unlock()
	for i := range items {
		items[i].Delivery = "manual-only"
	}
	respond(w, http.StatusOK, items)
}

func (s *Service) status(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	total := len(s.state.Patches)
	reports := s.reportQueueStatusLocked()
	activeAddons, revokedAddons := 0, 0
	for _, row := range s.state.Addons {
		if row.Status == "active" {
			activeAddons++
		} else {
			revokedAddons++
		}
	}
	s.mu.Unlock()
	respond(w, http.StatusOK, map[string]any{
		"service": "PlanetCrafter Player Sync", "patches": total, "subscribers": s.streams.Load(),
		"reports_accepted": s.accepted.Load(), "reports_rejected": s.rejected.Load(), "write_failures": s.failedWrites.Load(),
		"report_queue": reports,
		"published":    s.published.Load(), "revoked": s.revoked.Load(),
		"github_checks": s.githubChecks.Load(), "github_errors": s.githubErrors.Load(),
		"addons_active": activeAddons, "addons_revoked": revokedAddons,
		"registry_checks": s.registryChecks.Load(), "registry_errors": s.registryErrors.Load(),
		"registry_transitions": s.registryTransitions.Load(), "registry_last_success_unix": s.registryLastSuccess.Load(),
		"friend_relay":  s.friendRelay.status(),
		"pack_exchange": s.packExchange.status(),
		"profile_vault": s.profileVault.status(),
		"support_patches": s.supportQueue.status(time.Now()),
		"assistant":     s.assistant.status(),
		"suggestions":   s.suggestions.status(),
	})
}

func (s *Service) events(w http.ResponseWriter, r *http.Request) {
	defer s.streams.Add(-1)
	if s.streams.Add(1) > maxClients {
		http.Error(w, "Too many subscribers", http.StatusServiceUnavailable)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	write := func(message string) error {
		rc := http.NewResponseController(w)
		_ = rc.SetWriteDeadline(time.Now().Add(5 * time.Second))
		if _, err := io.WriteString(w, message); err != nil {
			return err
		}
		return rc.Flush()
	}
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		s.mu.Lock()
		changed := s.changed
		s.mu.Unlock()
		if err := write("event: catalogue\ndata: changed\n\n"); err != nil {
			return
		}
		waiting := true
		for waiting {
			select {
			case <-r.Context().Done():
				return
			case <-changed:
				waiting = false
			case <-heartbeat.C:
				if err := write(": heartbeat\n\n"); err != nil {
					return
				}
			}
		}
	}
}

func (s *Service) listReports(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	items, _ := pruneReports(s.state.Reports, time.Now().Add(-s.options.ReportTTL))
	s.mu.Unlock()
	respond(w, http.StatusOK, groupedReports(items))
}

func (s *Service) updateReport(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Status string `json:"status"`
	}
	if err := readJSON(w, r, 1024, &input); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	switch input.Status {
	case "new", "triaged", "in-progress", "resolved":
		s.modifyReport(w, r.PathValue("id"), input.Status)
	default:
		http.Error(w, "Unknown report status", http.StatusBadRequest)
	}
}

func (s *Service) deleteReport(w http.ResponseWriter, r *http.Request) {
	s.modifyReport(w, r.PathValue("id"), "")
}

func (s *Service) modifyReport(w http.ResponseWriter, id, status string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, row := range s.state.Reports {
		if row.ID != id {
			continue
		}
		next := s.state
		next.Reports = append([]Report(nil), next.Reports...)
		if status == "" {
			next.Reports = append(next.Reports[:i], next.Reports[i+1:]...)
		} else {
			group := reportGroup(row.ReportInput)
			for j, candidate := range next.Reports {
				if reportGroup(candidate.ReportInput) == group {
					next.Reports[j].Status = status
				}
			}
		}
		if err := s.saveLocked(next, false); err != nil {
			s.writeFailed(w, "triage", err)
			return
		}
		log.Printf("event=report_triage status=%q deleted=%t", status, status == "")
		w.WriteHeader(http.StatusNoContent)
		return
	}
	http.Error(w, "Report not found", http.StatusNotFound)
}
