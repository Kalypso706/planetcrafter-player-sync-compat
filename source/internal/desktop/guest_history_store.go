package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"runtime"
	"slices"
	"time"
)

const (
	guestHistoryDir     = "guest-history"
	guestHistoryFile    = "recent.json"
	guestHistoryVersion = 1
	guestHistoryMaxSize = 384 << 10
)

type guestHistoryDocument struct {
	Version int                 `json:"version"`
	Entries []guestHistoryEntry `json:"entries"`
}

var errGuestHistoryRecord = errors.New("invalid guest history index")

func decodeGuestHistory(data []byte) ([]guestHistoryEntry, error) {
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var document guestHistoryDocument
	if err := decoder.Decode(&document); err != nil || document.Version != guestHistoryVersion ||
		len(document.Entries) > guestHistoryLimit {
		return nil, errGuestHistoryRecord
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return nil, errGuestHistoryRecord
	}
	for _, entry := range document.Entries {
		if !validGuestHistoryEntry(entry) {
			return nil, errGuestHistoryRecord
		}
	}
	return document.Entries, nil
}

func validGuestHistoryEntry(entry guestHistoryEntry) bool {
	if entry.StartedAt.IsZero() || entry.UpdatedAt.Before(entry.StartedAt) ||
		(entry.Source != guestHistorySteam && entry.Source != guestHistoryCode) ||
		entry.Mods < 0 || entry.Mods > sessionMaxFiles || len(entry.Files) > entry.Mods {
		return false
	}
	switch entry.Result {
	case guestHistoryPreparing, guestHistoryReady, guestHistoryEnded, guestHistoryFailed:
	case guestHistoryJoined:
		if entry.Source != guestHistorySteam {
			return false
		}
	default:
		return false
	}
	var previous string
	var total int64
	for _, file := range entry.Files {
		if !file.valid() || file.Digest <= previous || file.Size > sessionMaxBytes-total {
			return false
		}
		previous = file.Digest
		total += file.Size
	}
	return true
}

func (a *App) readGuestHistory(ctx context.Context) ([]guestHistoryEntry, error) {
	dir, err := a.privateSessionDir(guestHistoryDir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	info, err := dir.Lstat(guestHistoryFile)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) ||
		(runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, errGuestHistoryRecord
	}
	data, err := sessionSourceFileWithIdentity(ctx, dir, nil, guestHistoryFile, guestHistoryMaxSize, info)
	if err != nil {
		return nil, err
	}
	return decodeGuestHistory(data)
}

func (a *App) saveGuestHistory(entries []guestHistoryEntry) error {
	if len(entries) > guestHistoryLimit {
		return errGuestHistoryRecord
	}
	for _, entry := range entries {
		if !validGuestHistoryEntry(entry) {
			return errGuestHistoryRecord
		}
	}
	raw, err := json.Marshal(guestHistoryDocument{Version: guestHistoryVersion, Entries: entries})
	if err != nil || len(raw) > guestHistoryMaxSize {
		return errGuestHistoryRecord
	}
	dir, err := a.privateSessionDir(guestHistoryDir, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	info, err := dir.Lstat(guestHistoryFile)
	if !errors.Is(err, fs.ErrNotExist) {
		if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) ||
			(runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
			return errGuestHistoryRecord
		}
	}
	// This is an index of already verified cache keys. The same private
	// atomic replace used for cache entries preserves the prior index on failure.
	return putSessionBlob(dir, guestHistoryFile, raw)
}

func (a *App) runGuestHistory(ctx context.Context) {
	a.mu.Lock()
	h := &a.guestHistory
	if h.changed != nil {
		a.mu.Unlock()
		return
	}
	changed := make(chan struct{}, 1)
	h.changed = changed
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		h.changed = nil
		a.mu.Unlock()
	}()
	entries, loadErr := a.readGuestHistory(ctx)
	if ctx.Err() != nil {
		return
	}
	now := time.Now()
	if loadErr != nil {
		a.sessionAudit("history index unavailable", "warn", "The saved guest history could not be read. This run will keep new entries in memory.")
	}
	a.mu.Lock()
	a.restoreGuestHistoryLocked(entries, now)
	a.mu.Unlock()

	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		a.flushGuestHistory(loadErr == nil)
		select {
		case <-ctx.Done():
			a.flushGuestHistory(loadErr == nil)
			return
		case <-changed:
		case <-ticker.C:
		}
	}
}

func (a *App) restoreGuestHistoryLocked(entries []guestHistoryEntry, now time.Time) {
	h := &a.guestHistory
	var interrupted uint64
	for i := range entries {
		if entries[i].Result == guestHistoryPreparing || entries[i].Result == guestHistoryReady {
			entries[i].Result = guestHistoryEnded
			entries[i].UpdatedAt = maxGuestHistoryTime(entries[i].UpdatedAt, now)
			interrupted++
		}
	}
	h.entries = append(h.entries, entries...)
	if len(h.entries) > guestHistoryLimit {
		a.counters["Temporary session history entries rotated"] += uint64(len(h.entries) - guestHistoryLimit)
		clear(h.entries[guestHistoryLimit:])
		h.entries = h.entries[:guestHistoryLimit]
	}
	a.counters["Temporary session history entries recovered"] += interrupted
	h.dirty = h.dirty || interrupted > 0
}

func (a *App) flushGuestHistory(persist bool) {
	a.mu.Lock()
	h := &a.guestHistory
	now := time.Now()
	a.guestHistoryObserveLocked(a.guestSession, now)
	if !persist || !h.dirty || now.Before(h.retryAt) {
		a.mu.Unlock()
		return
	}
	entries := slices.Clone(h.entries)
	h.dirty = false
	a.mu.Unlock()
	if err := a.saveGuestHistory(entries); err != nil {
		a.mu.Lock()
		h.dirty = true
		h.retryAt = time.Now().Add(30 * time.Second)
		a.mu.Unlock()
		a.sessionAudit("history write failed", "warn", "Recent guest sessions could not be saved. The desktop will retry.")
		return
	}
	a.mu.Lock()
	a.counters["Temporary session history index writes"]++
	a.mu.Unlock()
}
