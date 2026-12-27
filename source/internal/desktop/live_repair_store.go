package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

// One worker owns the database for the lifetime of the monitor. Runtime scans
// and HTTP readers hand off immutable receipts or copy cached display state.
func (a *App) watchLiveRepairStore(ctx context.Context) {
	s := &a.liveRepairs
	if s.catalog == nil || s.wake == nil {
		return
	}
	retry := time.NewTicker(3 * time.Second)
	defer retry.Stop()
	var store *liverepair.Store
	defer func() {
		if store != nil {
			_ = store.Close()
		}
		a.mu.Lock()
		a.counters["Live repair pending receipts on shutdown"] += uint64(len(s.pending))
		a.mu.Unlock()
	}()
	nextRetry := time.Time{}
	for ctx.Err() == nil {
		if store == nil && !time.Now().Before(nextRetry) {
			var err error
			if err = os.MkdirAll(a.dir, 0700); err == nil {
				store, err = liverepair.Open(filepath.Join(a.dir, "live-repairs.db"))
			}
			if err != nil {
				a.liveRepairStoreStatus(err)
				nextRetry = time.Now().Add(3 * time.Second)
			} else if !a.refreshLiveRepairHistory(store) {
				_ = store.Close()
				store = nil
				nextRetry = time.Now().Add(3 * time.Second)
			}
		}
		if store != nil && !a.flushLiveRepairReceipts(ctx, store) {
			_ = store.Close()
			store = nil
			nextRetry = time.Now().Add(3 * time.Second)
		}
		select {
		case <-ctx.Done():
			return
		case <-retry.C:
		case <-s.wake:
		}
	}
}

func (a *App) flushLiveRepairReceipts(ctx context.Context, store *liverepair.Store) bool {
	s := &a.liveRepairs
	changed, written := false, false
	for i := 0; i < liveRepairQueue && ctx.Err() == nil; i++ {
		a.mu.Lock()
		if len(s.pending) == 0 {
			a.mu.Unlock()
			break
		}
		receipt := s.pending[0]
		a.mu.Unlock()

		// Queue entries were accepted against fresh, current bindings when
		// sampled. Keep them in the audit even after that binding closes.
		applied, err := store.Apply(s.catalog, receipt)
		if err != nil && !errors.Is(err, liverepair.ErrStale) && !errors.Is(err, liverepair.ErrInvalid) &&
			!errors.Is(err, liverepair.ErrSchema) && !errors.Is(err, liverepair.ErrCatalog) {
			a.liveRepairStoreStatus(err)
			return false
		}

		a.mu.Lock()
		// Only this worker removes queue entries. Producers may replace the
		// last entry when full and never modify the in-flight head.
		copy(s.pending, s.pending[1:])
		clear(s.pending[len(s.pending)-1:])
		s.pending = s.pending[:len(s.pending)-1]
		switch {
		case applied.Replay || errors.Is(err, liverepair.ErrStale):
			a.counters["Live repair database replays suppressed"]++
			// Do not invalidate a newer, already accepted bridge heartbeat.
			if s.current.Session == receipt.Session && s.current.Sequence == receipt.Sequence {
				a.clearLiveRepairObservationLocked("stale")
			}
		case err != nil:
			a.counters["Live repair database receipts rejected"]++
			if s.current.Session == receipt.Session && s.current.Sequence == receipt.Sequence {
				a.clearLiveRepairObservationLocked("failed")
			}
		case applied.Recorded:
			a.counters["Live repair decisions recorded"]++
			changed = true
			written = true
		default:
			a.counters["Live repair database heartbeats coalesced"]++
			written = true
		}
		a.counters["Live repair snapshot sequence gaps"] += applied.Gap
		pending := len(s.pending) > 0
		a.mu.Unlock()
		if !pending {
			break
		}
		if i == liveRepairQueue-1 {
			select {
			case s.wake <- struct{}{}:
			default:
			}
		}
	}
	if changed {
		return a.refreshLiveRepairHistory(store)
	}
	return !written || a.refreshLiveRepairTotals(store)
}

func (a *App) refreshLiveRepairHistory(store *liverepair.Store) bool {
	records, err := store.Recent(liveRepairHistory)
	if err != nil {
		a.liveRepairStoreStatus(err)
		return false
	}
	history := make([]liveRepairHistoryRow, 0, len(records))
	for _, record := range records {
		row := liveRepairHistoryRow{
			At:        time.Unix(record.At, 0).UTC(),
			Role:      record.Role,
			Summary:   record.Summary,
			Gap:       record.Gap,
			Decisions: liveRepairRows(a.liveRepairs.catalog, record.Decisions, false),
			Incidents: record.Incidents,
			Dropped:   record.Dropped,
		}
		if row.Incidents == nil {
			row.Incidents = []liverepair.Incident{}
		}
		history = append(history, row)
	}
	totals, err := store.Stats()
	if err != nil {
		a.liveRepairStoreStatus(err)
		return false
	}
	a.mu.Lock()
	a.liveRepairs.history = history
	a.liveRepairs.totals = &totals
	a.liveRepairs.database = "ready"
	a.counters["Live repair database reads completed"]++
	a.mu.Unlock()
	return true
}

func (a *App) refreshLiveRepairTotals(store *liverepair.Store) bool {
	totals, err := store.Stats()
	if err != nil {
		a.liveRepairStoreStatus(err)
		return false
	}
	a.mu.Lock()
	a.liveRepairs.totals = &totals
	a.counters["Live repair database reads completed"]++
	a.mu.Unlock()
	return true
}

func (a *App) liveRepairStoreStatus(err error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.counters["Live repair database failures"]++
	status := "unavailable"
	if errors.Is(err, liverepair.ErrBusy) {
		status = "busy"
	}
	if a.liveRepairs.database != status {
		a.record(event{time.Now().UTC(), "warn", "Player Sync", "Live repair history could not be saved or read. Pending receipts remain limited."})
	}
	a.liveRepairs.database = status
}
