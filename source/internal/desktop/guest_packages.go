package desktop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const guestPackageRecoveryTimeout = 3 * time.Minute

type guestPackageRecoveryRow struct {
	guestPackageRequirement
	Status           string `json:"status"`
	LocalArchiveOnly bool   `json:"localArchiveOnly,omitempty"`
}

type guestPackageRecoveryView struct {
	Phase string                    `json:"phase"`
	Rows  []guestPackageRecoveryRow `json:"rows"`
}

type guestPackageRecovery struct {
	view guestPackageRecoveryView
	job  *guestPackageJob
}

type guestPackageZIP struct {
	id   string
	data []byte
}

type guestPackageJob struct {
	ctx    context.Context
	cancel context.CancelFunc
	upload chan guestPackageZIP
}

func newGuestPackageRecovery(requirements []guestPackageRequirement) *guestPackageRecovery {
	r := &guestPackageRecovery{view: guestPackageRecoveryView{Phase: "idle"}}
	for _, req := range requirements {
		status := "needed"
		if req.ArchiveSize <= 0 {
			status = "manual"
		}
		r.view.Rows = append(r.view.Rows, guestPackageRecoveryRow{
			guestPackageRequirement: req,
			Status:                  status,
			LocalArchiveOnly:        req.ArchiveSize > 0 && req.NexusID == "",
		})
	}
	return r
}

func (a *App) guestPackageRecoveryScopeLocked(s *guestSession) bool {
	return s != nil && s.packages != nil && s == a.guestSession &&
		s.view.SteamInvite && s.view.Role == "guest" && s.view.Phase == "failed" && !s.view.RetryPending &&
		s.root == a.config.Root && s.manager == selectedManager(a.config, s.root)
}

func (a *App) guestPackageRecoveryViewLocked(s *guestSession) *guestPackageRecoveryView {
	if !a.guestPackageRecoveryScopeLocked(s) {
		return nil
	}
	view := s.packages.view
	view.Rows = slices.Clone(view.Rows)
	return &view
}

func (a *App) guestPackageRecoveryActiveLocked() bool {
	s := a.guestSession
	return a.guestPackageRecoveryScopeLocked(s) && s.packages.job != nil
}

func (a *App) replaceGuestSessionLocked(next *guestSession) {
	previous := a.guestSession
	now := time.Now()
	if previous != next {
		a.guestHistoryObserveLocked(previous, now)
		a.guestHistoryResultLocked(previous, guestHistoryEnded, now)
	}
	a.guestSession = next
	a.guestHistoryStartLocked(next, now)
	if previous != nil && previous != next {
		a.clearGuestPackageRecoveryLocked(previous)
	}
}

func (a *App) reconcileGuestPackageRecoveryLocked() {
	if s := a.guestSession; s != nil && !a.guestPackageRecoveryScopeLocked(s) {
		a.clearGuestPackageRecoveryLocked(s)
	}
}

func (a *App) clearGuestPackageRecoveryLocked(s *guestSession) {
	if s.packages == nil {
		return
	}
	if s.packages.job != nil {
		s.packages.job.cancel()
		a.counters["Temporary session package acquisition superseded"]++
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Package acquisition stopped because the invitation or installation changed."})
	}
	s.packages = nil
}

func guestPackageCanAcquire(row guestPackageRecoveryRow) bool {
	return row.ArchiveSize > 0 && row.Status != "verified" && row.Status != "manifest-mismatch"
}

func (a *App) postGuestPackages(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Action     string `json:"action"`
		Generation string `json:"generation"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	switch form.Action {
	case "start":
		a.queueGuestPackages(w, form.Generation, guestPackageZIP{}, true)
	case "cancel":
		a.mu.Lock()
		s := a.guestSession
		if !a.guestPackageRecoveryScopeLocked(s) || s.view.Generation != form.Generation || s.packages.job == nil {
			a.mu.Unlock()
			writeError(w, http.StatusConflict, errGuestSessionChanged)
			return
		}
		s.packages.job.cancel()
		s.packages.job = nil
		s.packages.view.Phase = "cancelled"
		view := a.guestSessionViewLocked(false)
		a.mu.Unlock()
		a.sessionAudit("package acquisition cancelled", "info", "The player cancelled guest package acquisition.")
		writeJSON(w, http.StatusOK, view)
	default:
		writeError(w, http.StatusBadRequest, errors.New("choose a supported package action"))
	}
}

func (a *App) postGuestPackageZIP(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Content-Type") != "application/zip" {
		writeError(w, http.StatusUnsupportedMediaType, errors.New("select the matching mod ZIP"))
		return
	}
	id, generation := r.Header.Get("X-Package-ID"), r.Header.Get("X-Session-Generation")
	a.mu.Lock()
	s := a.guestSession
	var expectedSize int64
	if a.guestPackageRecoveryScopeLocked(s) && s.view.Generation == generation {
		for _, row := range s.packages.view.Rows {
			if row.ID == id && guestPackageCanAcquire(row) {
				expectedSize = row.ArchiveSize
				break
			}
		}
	}
	a.mu.Unlock()
	if expectedSize == 0 {
		writeError(w, http.StatusConflict, errGuestSessionChanged)
		return
	}
	if r.ContentLength >= 0 && r.ContentLength != expectedSize {
		a.rejectGuestPackageZIP(w)
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, expectedSize))
	if err != nil || int64(len(data)) != expectedSize {
		a.rejectGuestPackageZIP(w)
		return
	}
	a.queueGuestPackages(w, generation, guestPackageZIP{id: id, data: data}, false)
}

func (a *App) rejectGuestPackageZIP(w http.ResponseWriter) {
	a.sessionAudit("package archive rejected", "warn", "The selected guest ZIP differs from the reviewed package.")
	writeError(w, http.StatusUnprocessableEntity, errors.New("the selected ZIP does not match the expected archive size"))
}

func (a *App) queueGuestPackages(w http.ResponseWriter, generation string, input guestPackageZIP, download bool) {
	a.mu.Lock()
	s := a.guestSession
	if !a.guestPackageRecoveryScopeLocked(s) || s.view.Generation != generation ||
		a.sessionParent == nil || a.sessionParent.Err() != nil {
		a.mu.Unlock()
		writeError(w, http.StatusConflict, errGuestSessionChanged)
		return
	}
	recovery := s.packages
	index := slices.IndexFunc(recovery.view.Rows, func(row guestPackageRecoveryRow) bool {
		return guestPackageCanAcquire(row) && (input.id == "" || input.id == row.ID)
	})
	if index < 0 {
		a.mu.Unlock()
		writeError(w, http.StatusConflict, errors.New("no reviewed archive is needed for this invitation"))
		return
	}
	job := recovery.job
	start := job == nil
	if start {
		ctx, cancel := context.WithTimeout(a.sessionParent, guestPackageRecoveryTimeout)
		job = &guestPackageJob{ctx: ctx, cancel: cancel, upload: make(chan guestPackageZIP, 1)}
		recovery.job = job
		recovery.view.Phase = "checking"
	} else if download {
		a.mu.Unlock()
		writeError(w, http.StatusConflict, errors.New("Player Sync is already checking the guest packages"))
		return
	}
	if input.id != "" {
		select {
		case job.upload <- input:
		default:
			a.mu.Unlock()
			writeError(w, http.StatusConflict, errors.New("wait for Player Sync to check the previously selected ZIP"))
			return
		}
	}
	view := a.guestSessionViewLocked(false)
	a.mu.Unlock()
	if start {
		a.sessionAudit("package acquisition started", "info", "Started checking reviewed archives for the guest.")
		go a.runGuestPackages(s, job, download)
	}
	writeJSON(w, http.StatusAccepted, view)
}

func (a *App) guestPackagesPending(s *guestSession, job *guestPackageJob, phase string) []guestPackageRequirement {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.guestPackageRecoveryScopeLocked(s) || s.packages.job != job {
		job.cancel()
		return nil
	}
	if phase != "" {
		s.packages.view.Phase = phase
	}
	var pending []guestPackageRequirement
	for _, row := range s.packages.view.Rows {
		if guestPackageCanAcquire(row) {
			pending = append(pending, row.guestPackageRequirement)
		}
	}
	return pending
}

func (a *App) finishGuestPackages(s *guestSession, job *guestPackageJob) {
	a.mu.Lock()
	if !a.guestPackageRecoveryScopeLocked(s) || s.packages.job != job {
		a.mu.Unlock()
		return
	}
	s.packages.job = nil
	allVerified := !slices.ContainsFunc(s.packages.view.Rows, func(row guestPackageRecoveryRow) bool {
		return row.Status != "verified"
	})
	phase, message := "review", "Some guest packages still need a verified local installation."
	if allVerified {
		phase, message = "ready", "The required archives are verified. A fresh invitation can use these packages."
	} else if errors.Is(job.ctx.Err(), context.DeadlineExceeded) {
		phase, message = "timeout", "The search for the remaining guest archives timed out."
	}
	s.packages.view.Phase = phase
	a.mu.Unlock()
	a.sessionAudit("package acquisition "+phase, "info", message)
}

func (a *App) verifyAcquiredGuestPackage(s *guestSession, job *guestPackageJob, req guestPackageRequirement, data []byte, source string) {
	if job.ctx.Err() != nil {
		return
	}
	if int64(len(data)) != req.ArchiveSize || syncDigest(data) != req.ArchiveSHA256 {
		a.sessionAudit("package archive rejected", "warn", "The selected guest ZIP differs from the reviewed package.")
		a.setGuestPackageStatus(s, job, req.ID, "archive-mismatch")
		return
	}
	if err := a.cacheGuestPackageArchive(job.ctx, req, data); err != nil {
		if job.ctx.Err() == nil {
			status := "archive-rejected"
			if errors.Is(err, errGuestPublisherManifest) {
				status = "manifest-mismatch"
			}
			a.setGuestPackageStatus(s, job, req.ID, status)
			a.sessionAudit("package verification failed", "warn", "Player Sync could not verify or save the matching guest archive.")
		}
		return
	}
	a.setGuestPackageStatus(s, job, req.ID, "verified")
	a.sessionAudit("package archive verified", "info", "Verified and cached a guest package from "+source+".")
}

func (a *App) setGuestPackageStatus(s *guestSession, job *guestPackageJob, id, status string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.guestPackageRecoveryScopeLocked(s) || s.packages.job != job {
		return
	}
	for i := range s.packages.view.Rows {
		if s.packages.view.Rows[i].ID == id {
			s.packages.view.Rows[i].Status = status
			return
		}
	}
}

func (a *App) runGuestPackages(s *guestSession, job *guestPackageJob, download bool) {
	defer job.cancel()
	defer a.finishGuestPackages(s, job)
	ctx := job.ctx
	sources := normalDependencies().withObservations(a)
	seen := make(map[guestPackageDownloadFile]bool)
	scan := func(phase string) bool {
		pending := a.guestPackagesPending(s, job, phase)
		found := scanGuestPackageDownloads(ctx, sources.downloads, pending, seen)
		for _, req := range pending {
			if data := found[req.ID]; data != nil {
				a.verifyAcquiredGuestPackage(s, job, req, data, "Downloads")
			}
		}
		return len(a.guestPackagesPending(s, job, "")) != 0
	}
	if !scan("checking") {
		return
	}
	if download && !a.sessionLocalOnly && sources.nexusKey != "" {
		attempt, cancel := context.WithTimeout(ctx, 35*time.Second)
		for _, req := range a.guestPackagesPending(s, job, "") {
			if req.NexusID == "" {
				continue
			}
			data, err := downloadGuestPublisherArchive(attempt, sources, req)
			if err != nil {
				if ctx.Err() == nil {
					a.sessionAudit("package download unavailable", "info", "Nexus did not provide a verified download. Use the publisher page or choose a ZIP.")
				}
				continue
			}
			a.verifyAcquiredGuestPackage(s, job, req, data, "Nexus Mods")
		}
		cancel()
	}
	if len(a.guestPackagesPending(s, job, "")) != 0 && ctx.Err() == nil {
		a.sessionAudit("package archive handoff", "info", "Waiting for matching ZIPs in Downloads or from the file picker.")
	}
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for len(a.guestPackagesPending(s, job, "waiting")) > 0 {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			scan("")
		case input := <-job.upload:
			for _, req := range a.guestPackagesPending(s, job, "checking") {
				if req.ID == input.id {
					a.verifyAcquiredGuestPackage(s, job, req, input.data, "a selected ZIP")
					break
				}
			}
		}
	}
}

func downloadGuestPublisherArchive(ctx context.Context, sources dependencySources, req guestPackageRequirement) ([]byte, error) {
	if req.NexusID == "" {
		return nil, errors.New("this package requires a matching local ZIP")
	}
	_, archives := preparationNexus(ctx, sources, req.NexusID, req.Version)
	for _, archive := range archives {
		if archive.size != req.ArchiveSize {
			continue
		}
		archive.sha256 = req.ArchiveSHA256
		data, err := downloadPreparationArchive(ctx, sources, "@nexus", archive)
		if err == nil {
			return data, nil
		}
	}
	return nil, fmt.Errorf("no authorized Nexus download matched %s %s", req.Name, req.Version)
}

type guestPackageDownloadFile struct {
	name     string
	size     int64
	modified time.Time
}

func scanGuestPackageDownloads(ctx context.Context, directory string, pending []guestPackageRequirement, seen map[guestPackageDownloadFile]bool) map[string][]byte {
	result := make(map[string][]byte)
	if directory == "" || len(pending) == 0 {
		return result
	}
	dir, err := openVortexAbsoluteDirectory(directory)
	if err != nil {
		return result
	}
	defer dir.Close()
	d, err := dir.Open(".")
	if err != nil {
		return result
	}
	defer d.Close()
	budget := int64(64 << 20)
	for remaining := 4096; remaining > 0 && ctx.Err() == nil && budget > 0; remaining -= 128 {
		entries, err := d.ReadDir(128)
		if err != nil && !errors.Is(err, io.EOF) {
			break
		}
		for _, entry := range entries {
			if ctx.Err() != nil || len(result) == len(pending) {
				return result
			}
			if !strings.EqualFold(filepath.Ext(entry.Name()), ".zip") {
				continue
			}
			info, err := dir.Lstat(entry.Name())
			if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > budget {
				continue
			}
			key := guestPackageDownloadFile{entry.Name(), info.Size(), info.ModTime()}
			if seen[key] || !slices.ContainsFunc(pending, func(req guestPackageRequirement) bool {
				return req.ArchiveSize == key.size && result[req.ID] == nil
			}) {
				continue
			}
			if len(seen) >= 4096 {
				return result
			}
			budget -= key.size
			data, err := readGuestPackageArchive(ctx, dir, key.name, key.size)
			if err != nil {
				continue
			}
			seen[key] = true
			digest := syncDigest(data)
			for _, req := range pending {
				if digest == req.ArchiveSHA256 {
					result[req.ID] = data
					break
				}
			}
		}
		if len(entries) == 0 || errors.Is(err, io.EOF) {
			break
		}
	}
	return result
}
