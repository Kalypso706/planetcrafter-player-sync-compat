package desktop

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"
)

const guestHistoryLimit = 10

type guestHistoryResult string

const (
	guestHistoryPreparing guestHistoryResult = "Preparing"
	guestHistoryReady     guestHistoryResult = "Ready"
	guestHistoryJoined    guestHistoryResult = "Joined"
	guestHistoryEnded     guestHistoryResult = "Ended"
	guestHistoryFailed    guestHistoryResult = "Failed"
)

const (
	guestHistorySteam = "Steam friend"
	guestHistoryCode  = "Session code"
)

type guestHistoryEntry struct {
	StartedAt time.Time          `json:"started_at"`
	UpdatedAt time.Time          `json:"updated_at"`
	Source    string             `json:"source"`
	Result    guestHistoryResult `json:"result"`
	Mods      int                `json:"mods"`
	Files     []guestCacheRef    `json:"files,omitempty"`
}

type guestHistoryView struct {
	StartedAt   time.Time          `json:"started_at"`
	UpdatedAt   time.Time          `json:"updated_at"`
	Source      string             `json:"source"`
	Result      guestHistoryResult `json:"result"`
	Mods        int                `json:"mods"`
	CachedFiles int                `json:"cached_files"`
	TotalFiles  int                `json:"total_files"`
}

type guestHistoryResponse struct {
	Sessions []guestHistoryView `json:"sessions"`
}

// App.mu protects the recorder. Entries are newest first. Once assigned,
// the Files slice is immutable so the writer and HTTP handler can copy the
// entries and verify the files off-lock.
type guestHistoryRecorder struct {
	entries    []guestHistoryEntry
	generation string
	dirty      bool
	verifying  bool
	retryAt    time.Time
	changed    chan struct{}
}

func guestHistoryEligible(s *guestSession) bool {
	// Preparing from a link does not start an invitation. The ensuing
	// authenticated Steam invitation has its own history entry.
	return s != nil && s.view.Role == "guest" && s.view.Generation != "" && (s.preparation == nil || s.steam != nil)
}

func (a *App) guestHistoryChangedLocked() {
	h := &a.guestHistory
	h.dirty = true
	select {
	case h.changed <- struct{}{}:
	default:
	}
}

func (a *App) guestHistoryStartLocked(s *guestSession, now time.Time) {
	h := &a.guestHistory
	if !guestHistoryEligible(s) || a.guestSession != s || h.generation == s.view.Generation {
		return
	}
	source := guestHistoryCode
	if s.view.SteamInvite {
		source = guestHistorySteam
	}
	h.generation = s.view.Generation
	now = now.UTC()
	entry := guestHistoryEntry{StartedAt: now, UpdatedAt: now, Source: source, Result: guestHistoryPreparing}
	h.entries = slices.Insert(h.entries, 0, entry)
	if len(h.entries) > guestHistoryLimit {
		clear(h.entries[guestHistoryLimit:])
		h.entries = h.entries[:guestHistoryLimit]
		a.counters["Temporary session history entries rotated"]++
	}
	a.counters["Temporary session history attempts recorded"]++
	a.guestHistoryChangedLocked()
}

func (a *App) guestHistoryEntryLocked(s *guestSession) *guestHistoryEntry {
	h := &a.guestHistory
	if !guestHistoryEligible(s) || a.guestSession != s || h.generation != s.view.Generation || len(h.entries) == 0 {
		return nil
	}
	return &h.entries[0]
}

func (a *App) guestHistoryResultLocked(s *guestSession, result guestHistoryResult, now time.Time) {
	entry := a.guestHistoryEntryLocked(s)
	if entry == nil || entry.Result == result {
		return
	}
	switch entry.Result {
	case guestHistoryJoined, guestHistoryEnded, guestHistoryFailed:
		return // History retains the outcome through later disconnection.
	}
	entry.Result, entry.UpdatedAt = result, maxGuestHistoryTime(entry.UpdatedAt, now)
	a.counters["Temporary session history outcome "+string(result)]++
	a.guestHistoryChangedLocked()
}

func maxGuestHistoryTime(previous, current time.Time) time.Time {
	if current.Before(previous) {
		return previous
	}
	return current.UTC()
}

func (a *App) guestHistoryObserveLocked(s *guestSession, now time.Time) {
	if !guestHistoryEligible(s) || a.guestSession != s {
		return
	}
	a.guestHistoryStartLocked(s, now)
	switch s.view.Phase {
	case "ready", "joining":
		a.guestHistoryResultLocked(s, guestHistoryReady, now)
	case "ended":
		a.guestHistoryResultLocked(s, guestHistoryEnded, now)
	case "failed":
		a.guestHistoryResultLocked(s, guestHistoryFailed, now)
	}
}

func (a *App) noteGuestHistoryManifest(s *guestSession, manifest sessionManifest) {
	files := guestCacheReferences(manifest)
	items := steamInviteRequiredPlugins(manifest)
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.sessionScopeLocked(s) {
		a.counters["Temporary session history inventories superseded"]++
		return
	}
	now := time.Now()
	a.guestHistoryStartLocked(s, now)
	if entry := a.guestHistoryEntryLocked(s); entry != nil {
		if entry.Mods != len(items) || !slices.Equal(entry.Files, files) {
			entry.Mods, entry.Files = len(items), files
			entry.UpdatedAt = maxGuestHistoryTime(entry.UpdatedAt, now)
			a.counters["Temporary session history inventories recorded"]++
			a.guestHistoryChangedLocked()
		}
	}
}

// The caller has just processed the authenticated bridge admission. Merely
// receiving a signed readiness receipt never calls this hook.
func (a *App) noteGuestHistoryAdmissionLocked(s *guestSession, now time.Time) {
	if a.currentSteamGuestAdmissionLocked(s, now) {
		a.guestHistoryResultLocked(s, guestHistoryJoined, now)
	}
}

func (a *App) guestHistoryStatus(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	h := &a.guestHistory
	if h.verifying {
		a.counters["Temporary session history checks deferred"]++
		a.mu.Unlock()
		writeError(w, http.StatusTooManyRequests, errors.New("A history check is already running. Try again in a moment."))
		return
	}
	h.verifying = true
	entries := slices.Clone(h.entries)
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		h.verifying = false
		a.mu.Unlock()
	}()

	refs := make([]guestCacheRef, 0)
	for _, entry := range entries {
		refs = append(refs, entry.Files...)
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	verified, err := a.guestCacheVerify(ctx, refs)
	if err != nil {
		a.sessionAudit("history check failed", "warn", "The desktop could not check guest history against the local cache.")
		writeError(w, http.StatusServiceUnavailable, errors.New("Cached mods could not be checked. Try again."))
		return
	}
	response := guestHistoryResponse{Sessions: make([]guestHistoryView, 0, len(entries))}
	for _, entry := range entries {
		cached := 0
		for _, file := range entry.Files {
			if verified[file] {
				cached++
			}
		}
		response.Sessions = append(response.Sessions, guestHistoryView{
			StartedAt: entry.StartedAt, UpdatedAt: entry.UpdatedAt, Source: entry.Source,
			Result: entry.Result, Mods: entry.Mods, CachedFiles: cached, TotalFiles: len(entry.Files),
		})
	}
	a.sessionAudit("history checked", "info", "The desktop checked the recent guest sessions against the local cache.")
	writeJSON(w, http.StatusOK, response)
}
