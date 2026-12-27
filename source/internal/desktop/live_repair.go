package desktop

import (
	"errors"
	"net/http"
	"os"
	"reflect"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

const (
	liveRepairSnapshot = "live-repairs.json"
	liveRepairMaxAge   = 30 * time.Second
	liveRepairHistory  = 12
	liveRepairQueue    = 16
)

type liveRepairDesktop struct {
	// The catalog and wake channel are assigned at startup, then immutable.
	catalog *liverepair.Catalog
	wake    chan struct{}

	// All observation, queue and worker summary fields are guarded by App.mu.
	scope    uint64
	root     string
	binding  string
	status   string
	current  liverepair.Receipt
	latest   liverepair.Receipt // High-water mark even when current proof is lost.
	pending  []liverepair.Receipt
	database string
	history  []liveRepairHistoryRow
	totals   *liverepair.Totals
}

type liveRepairLabel struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
	Title    string `json:"title"`
}

type liveRepairRow struct {
	liveRepairLabel
	State         string `json:"state"`
	Reason        string `json:"reason"`
	Checks        uint64 `json:"checks"`
	Interventions uint64 `json:"interventions"`
	Errors        uint64 `json:"errors"`
	CanWithdraw   bool   `json:"canWithdraw"`
	CanRestore    bool   `json:"canRestore"`
}

type liveRepairHistoryRow struct {
	At        time.Time             `json:"at"`
	Role      string                `json:"role"`
	Summary   bool                  `json:"summary,omitempty"`
	Gap       uint64                `json:"gap,omitempty"`
	Decisions []liveRepairRow       `json:"decisions"`
	Incidents []liverepair.Incident `json:"incidents"`
	Dropped   uint64                `json:"dropped"`
}

type liveRepairView struct {
	Status          string                     `json:"status"`
	Database        string                     `json:"database"`
	Role            string                     `json:"role,omitempty"`
	CatalogRevision int                        `json:"catalogRevision"`
	CatalogSHA256   string                     `json:"catalogSha256,omitempty"`
	Catalog         []liveRepairLabel          `json:"catalog"`
	Verified        bool                       `json:"verified"`
	BridgeReady     bool                       `json:"bridgeReady"`
	ObservedAt      *time.Time                 `json:"observedAt,omitempty"`
	ReceiptSequence uint64                     `json:"receiptSequence,omitempty"`
	Generation      uint64                     `json:"generation,omitempty"`
	ControlID       string                     `json:"controlId,omitempty"`
	Current         []liveRepairRow            `json:"current"`
	Incidents       []liverepair.Incident      `json:"incidents"`
	Dropped         uint64                     `json:"dropped"`
	History         []liveRepairHistoryRow     `json:"history"`
	Totals          *liverepair.Totals         `json:"totals,omitempty"`
	Plans           map[string][]liveRepairRow `json:"plans,omitempty"`
	PlansVerified   bool                       `json:"plansVerified"`
	RepairOperation *repairCommandStatus       `json:"repair_operation,omitempty"`
}

func newLiveRepairDesktop() liveRepairDesktop {
	catalog, err := liverepair.Load()
	state := liveRepairDesktop{
		catalog: catalog,
		wake:    make(chan struct{}, 1),
		status:  "waiting",
		history: []liveRepairHistoryRow{},
		pending: make([]liverepair.Receipt, 0, liveRepairQueue),
	}
	if err != nil {
		state.status, state.database = "unsupported", "unavailable"
	} else {
		state.database = "starting"
	}
	return state
}

func readLiveRepairSnapshot(root *os.Root, catalog *liverepair.Catalog) (liverepair.Receipt, error) {
	if catalog == nil {
		return liverepair.Receipt{}, liverepair.ErrCatalog
	}
	data, err := readProfileDocument(root, liveRepairSnapshot, liverepair.ReceiptLimit)
	if err != nil {
		return liverepair.Receipt{}, err
	}
	return catalog.DecodeReceipt(data)
}

// Caller holds App.mu. In-flight reads from the previous installation are
// invalid even if a later switch restores its path.
func (a *App) invalidateLiveRepairScopeLocked() {
	s := &a.liveRepairs
	s.scope++
	a.clearLiveRepairObservationLocked("waiting")
	s.root, s.binding, s.latest = "", "", liverepair.Receipt{}
}

// Retain the high-water mark across missing or invalid files in the same
// binding so that an earlier authenticated snapshot cannot restore authority.
func (a *App) clearLiveRepairObservationLocked(status string) {
	s := &a.liveRepairs
	if s.current.Session != "" {
		a.counters["Live repair scopes cleared"]++
	}
	s.current = liverepair.Receipt{}
	if s.catalog != nil {
		s.status = status
	}
	a.resetRepairChannelLocked()
	a.resetRepairPeerLocked()
}

func liveRepairTimestampFresh(at int64, now time.Time) bool {
	if at <= 0 {
		return false
	}
	generated := time.Unix(at, 0)
	return !generated.After(now.Add(5*time.Second)) && now.Sub(generated) <= liveRepairMaxAge
}

func (a *App) observeLiveRepairLocked(root string, scope uint64, receipt liverepair.Receipt, err error, now time.Time) {
	s := &a.liveRepairs
	if s.scope != scope || root != a.runtimeRootLocked() {
		a.counters["Live repair inspections superseded"]++
		return
	}
	if root == "" || !a.gameOpen || a.gameState == "closed" {
		if s.root != "" || s.binding != "" {
			a.invalidateLiveRepairScopeLocked()
		}
		return
	}
	if a.gameState != "running" {
		a.clearLiveRepairObservationLocked("stale")
		return
	}
	binding := bindingAge(a.bindings, now)
	if binding.Status != "ready" || binding.Session == "" || a.bindingRetiredLocked(binding.Session) {
		a.clearLiveRepairObservationLocked("waiting")
		return
	}
	if s.root != root || s.binding != binding.Session {
		a.clearLiveRepairObservationLocked("waiting")
		s.root, s.binding, s.latest = root, binding.Session, liverepair.Receipt{}
	}
	a.counters["Live repair snapshot inspections"]++
	switch {
	case errors.Is(err, os.ErrNotExist):
		a.counters["Live repair snapshots missing"]++
		a.clearLiveRepairObservationLocked("waiting")
		return
	case errors.Is(err, liverepair.ErrSchema) || errors.Is(err, liverepair.ErrCatalog):
		a.counters["Live repair snapshots incompatible"]++
		a.clearLiveRepairObservationLocked("unsupported")
		return
	case err != nil:
		a.counters["Live repair snapshots rejected"]++
		a.clearLiveRepairObservationLocked("failed")
		return
	case receipt.Session != binding.Session:
		a.counters["Live repair snapshots outside current binding"]++
		a.clearLiveRepairObservationLocked("stale")
		return
	case !liveRepairTimestampFresh(receipt.At, now):
		a.counters["Live repair snapshots stale"]++
		a.clearLiveRepairObservationLocked("stale")
		return
	}
	if previous := s.latest; previous.Session == receipt.Session {
		if receipt.Sequence == previous.Sequence && reflect.DeepEqual(receipt, previous) {
			return
		}
		changedScope := receipt.Role != previous.Role || receipt.Verified != previous.Verified ||
			receipt.GameModule != previous.GameModule || !reflect.DeepEqual(receipt.Kit, previous.Kit)
		if receipt.Sequence <= previous.Sequence || receipt.Generation < previous.Generation ||
			receipt.At < previous.At || changedScope && receipt.Generation == previous.Generation {
			a.counters["Live repair snapshots out of order"]++
			a.clearLiveRepairObservationLocked("stale")
			return
		}
		if receipt.Generation != previous.Generation {
			a.clearLiveRepairObservationLocked("waiting")
		}
	}
	s.latest = receipt
	s.current = receipt
	s.status = "active"
	a.counters["Live repair snapshots accepted"]++
	if len(s.pending) == liveRepairQueue {
		// Leave the first observed error and earlier decisions queued. Keep the
		// newest cumulative counters when persistence is temporarily slow.
		s.pending[len(s.pending)-1] = receipt
		a.counters["Live repair pending snapshots coalesced"]++
	} else {
		s.pending = append(s.pending, receipt)
	}
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// liveRepairScopeLocked is also used by the command broker. A snapshot
// status alone grants no command authority.
func (a *App) liveRepairScopeLocked() (liverepair.Receipt, string) {
	return a.liveRepairScopeAtLocked(time.Now())
}

func (a *App) liveRepairScopeAtLocked(now time.Time) (liverepair.Receipt, string) {
	s := &a.liveRepairs
	receipt, root := s.current, a.runtimeRootLocked()
	binding := bindingAge(a.bindings, now)
	if !a.gameOpen || a.gameState != "running" || root == "" || root != s.root ||
		binding.Status != "ready" || binding.Stale || receipt.Session == "" ||
		binding.Session != receipt.Session || s.binding != receipt.Session || a.bindingRetiredLocked(receipt.Session) ||
		!liveRepairTimestampFresh(receipt.At, now) {
		return liverepair.Receipt{}, ""
	}
	return receipt, root
}

func (a *App) currentHostRepairReceiptLocked(now time.Time) (liverepair.Receipt, bool) {
	receipt, root := a.liveRepairScopeAtLocked(now)
	if _, ok := a.captureRepairHostProofLocked(now, receipt, root); !ok {
		return liverepair.Receipt{}, false
	}
	return receipt, true
}

// The invitation listener intentionally stays disabled in temporary profiles.
// For the repair channel a temporary host also needs a live, explicitly
// host-scoped launch authorization for the very same staged root.
func (a *App) verifiedRepairHostRuntimeLocked(now time.Time, root string) bool {
	if root == "" || root != a.runtimeRootLocked() ||
		!a.currentSteamGameEvidenceLocked(now) || !a.steamInvitePresence.hasInventory {
		return false
	}
	if a.runtimeRoot == "" {
		return a.steamInviteBridgeStatusLocked(now) == "ready"
	}
	s := a.guestSession
	return s != nil && s.ctx != nil && a.sessionScopeLocked(s) &&
		s.view.Role == "host" && s.view.Phase == "running" && bindingSessionID.MatchString(s.view.Generation) &&
		s.root == s.launch.configuredRoot && s.stage.launched &&
		s.stage.Root == root && s.launch.runtimeRoot == root
}

func liveRepairLabels(catalog *liverepair.Catalog) []liveRepairLabel {
	labels := []liveRepairLabel{}
	if catalog != nil {
		for _, rule := range catalog.Repairs {
			if !rule.Revoked {
				labels = append(labels, liveRepairLabel{rule.ID, rule.Revision, rule.Title})
			}
		}
	}
	return labels
}

func liveRepairRows(catalog *liverepair.Catalog, decisions []liverepair.Decision, controls bool) []liveRepairRow {
	rows := make([]liveRepairRow, 0, len(decisions))
	if catalog == nil {
		return rows
	}
	for _, decision := range decisions {
		rule, ok := catalog.Lookup(decision.ID)
		if !ok {
			continue
		}
		rows = append(rows, liveRepairRow{
			liveRepairLabel: liveRepairLabel{decision.ID, decision.Revision, rule.Title},
			State:           decision.State,
			Reason:          decision.Reason,
			Checks:          decision.Checks,
			Interventions:   decision.Interventions,
			Errors:          decision.Errors,
			CanWithdraw:     controls && (decision.State == "armed" || decision.State == "intervened"),
			CanRestore:      controls && decision.State == "withdrawn" && decision.Reason == "operator-disabled",
		})
	}
	return rows
}

func (a *App) liveRepairViewLocked(now time.Time, history bool) liveRepairView {
	s := &a.liveRepairs
	v := liveRepairView{
		Status: s.status, Database: s.database, Catalog: liveRepairLabels(s.catalog),
		Current: []liveRepairRow{}, Incidents: []liverepair.Incident{}, History: []liveRepairHistoryRow{},
	}
	if v.Status == "" {
		v.Status = "waiting"
	}
	if v.Database == "" {
		v.Database = "starting"
	}
	if s.catalog != nil {
		v.CatalogRevision = s.catalog.Revision
	}
	if history {
		v.Totals = s.totals
		if len(s.history) > 0 {
			v.History = s.history
		}
	}
	if receipt, root := a.liveRepairScopeAtLocked(now); root != "" {
		v.Status = "active"
		observed := time.Unix(receipt.At, 0).UTC()
		v.ObservedAt = &observed
		v.Role, v.Verified = receipt.Role, receipt.Verified
		v.BridgeReady = a.repairChannelReadyLocked()
		controls := v.BridgeReady && receipt.Verified &&
			(receipt.Role == "host" || receipt.Role == "solo" || receipt.Role == "guest")
		v.Current = liveRepairRows(s.catalog, receipt.Decisions, controls)
		if len(receipt.Incidents) > 0 {
			v.Incidents = receipt.Incidents
		}
		v.Dropped = receipt.Dropped
		if controls {
			v.ReceiptSequence, v.Generation, v.CatalogSHA256 = receipt.Sequence, receipt.Generation, receipt.CatalogSHA256
			v.ControlID = a.repairChannelControlIDLocked()
		}
	} else if v.Status == "active" {
		v.Status = "stale"
	}
	v.RepairOperation = a.repairChannelStatusLocked()
	return v
}

func (a *App) getLiveRepairs(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	v := a.liveRepairViewLocked(time.Now(), true)
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, v)
}
