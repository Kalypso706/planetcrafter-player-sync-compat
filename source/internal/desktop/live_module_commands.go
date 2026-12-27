package desktop

import (
	"encoding/base64"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
	"planetcrafter-player-sync/internal/liverepair"
)

const liveModuleVersion = 1

var (
	liveModuleID     = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,47}$`)
	liveModuleTarget = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

func validLiveModuleID(id string) bool {
	return id != liveRecipeID && liveModuleID.MatchString(id)
}

type liveModuleActive struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
	Digest   string `json:"digest"`
	Target   string `json:"target,omitempty"`
}

type liveModuleRevocation struct {
	ID       string `json:"id"`
	Revision int    `json:"revision"`
}

func validLiveModulePoll(version int, active []liveModuleActive) bool {
	if version == 0 {
		return len(active) == 0
	}
	if version != liveModuleVersion || len(active) > liveModuleMaxIDs {
		return false
	}
	seen := make(map[string]bool, len(active))
	for _, row := range active {
		if !validLiveModuleID(row.ID) || seen[row.ID] || row.Revision <= 0 || row.Revision > 1<<31-1 ||
			!modpackSHA256Pattern.MatchString(row.Digest) ||
			(row.Target != "" && !liveModuleTarget.MatchString(row.Target)) {
			return false
		}
		seen[row.ID] = true
	}
	return true
}

func liveModuleActivationProblem(m livemodule.Module, book liveModuleBook, active map[string]liveModuleActive) string {
	if _, replacing := active[m.ID]; !replacing && len(active) >= liveModuleMaxIDs {
		return "limit"
	}
	unknown := false
	for id, row := range active {
		if id == m.ID {
			continue
		}
		target := row.Target
		if known := book.entries[id].latest; known.digest == row.Digest && known.module.Revision == row.Revision {
			target = known.module.Target
		}
		if strings.EqualFold(target, m.Target) {
			return "target-owned"
		}
		unknown = unknown || target == ""
	}
	if unknown {
		return "target-unverified"
	}
	return ""
}

func (a *App) moduleRevocationsLocked() []liveModuleRevocation {
	var rows []liveModuleRevocation
	for _, id := range a.liveModules.orderedIDs() {
		if cutoff := a.liveModules.entries[id].floor(); cutoff > 0 {
			rows = append(rows, liveModuleRevocation{ID: id, Revision: cutoff})
		}
	}
	return rows
}

func (a *App) isCompiledRepairIDLocked(id string) bool {
	if id == liveRecipeID {
		return true
	}
	if a.liveRepairs.catalog == nil {
		return false
	}
	_, compiled := a.liveRepairs.catalog.Lookup(id)
	return compiled
}

func liveModuleMatchesKit(m livemodule.Module, receipt liverepair.Receipt) bool {
	if m.Revoked || !receipt.Verified || !repairScope(receipt).valid() {
		return false
	}
	for _, build := range receipt.Kit {
		if strings.EqualFold(build.GUID, m.Target) && build.Version == m.Version && strings.EqualFold(build.SHA256, m.SHA256) {
			return true
		}
	}
	return false
}

type liveModuleRowView struct {
	ID             string `json:"id"`
	Revision       int    `json:"revision,omitempty"`
	Expires        int64  `json:"expires,omitempty"`
	Target         string `json:"target,omitempty"`
	Version        string `json:"version,omitempty"`
	SHA256         string `json:"sha256,omitempty"`
	ModuleSHA256   string `json:"moduleSha256,omitempty"`
	Digest         string `json:"digest,omitempty"`
	Entry          string `json:"entry,omitempty"`
	Summary        string `json:"summary,omitempty"`
	RevokedThrough int    `json:"revokedThrough,omitempty"`
	Staged         bool   `json:"staged"`
	ActiveRevision int    `json:"activeRevision,omitempty"`
	ActiveDigest   string `json:"activeDigest,omitempty"`
	CanActivate    bool   `json:"canActivate"`
	CanWithdraw    bool   `json:"canWithdraw"`
	Status         string `json:"status"`
}

type liveModuleView struct {
	Status    string               `json:"status"`
	Modules   []liveModuleRowView  `json:"modules"`
	ControlID string               `json:"controlId,omitempty"`
	Operation *repairCommandStatus `json:"operation,omitempty"`
}

func (a *App) liveModuleViewLocked(now time.Time) liveModuleView {
	b, book := &a.repairChannel, a.liveModules
	r, root := a.liveRepairScopeAtLocked(now)
	ready := root != "" && a.repairChannelReadyLocked() && b.moduleVersion == liveModuleVersion
	view := liveModuleView{Status: "ready", Modules: make([]liveModuleRowView, 0, len(book.entries))}
	switch {
	case book.blocked:
		view.Status = "unavailable"
	case !book.ready:
		view.Status = "checking"
	case !ready:
		view.Status = "bridge-unavailable"
	}
	ids := book.orderedIDs()
	if ready {
		view.ControlID = b.controlID
		if op := a.repairChannelStatusLocked(); op != nil && op.ModuleDigest != "" {
			view.Operation = op
		}
		for id := range b.activeModules {
			if _, exists := book.entries[id]; !exists {
				ids = append(ids, id)
			}
		}
		slices.Sort(ids)
	}
	for _, id := range ids {
		if a.isCompiledRepairIDLocked(id) {
			continue
		}
		row := book.entries[id]
		m := row.latest.module
		item := liveModuleRowView{
			ID: id, Revision: m.Revision, Expires: m.Expires, Target: m.Target, Version: m.Version,
			SHA256: m.SHA256, ModuleSHA256: m.ModuleSHA256, Digest: row.latest.digest,
			Entry: m.Entry, Summary: m.Summary, RevokedThrough: row.floor(),
			Staged: a.liveModuleStagedLocked(a.runtimeRootLocked(), m.ModuleSHA256, now),
		}
		if ready {
			active := b.activeModules[id]
			item.ActiveRevision, item.ActiveDigest = active.Revision, active.Digest
		}
		ownership := liveModuleActivationProblem(m, book, b.activeModules)
		item.CanActivate = ready && b.pending == nil && item.Staged && !book.blocked && book.writingID != id &&
			row.offer(now) && m.Revision > item.ActiveRevision && liveModuleMatchesKit(m, r) && ownership == ""
		item.CanWithdraw = ready && b.pending == nil && item.ActiveRevision > row.floor()
		switch {
		case item.ActiveRevision > 0 && item.ActiveRevision <= row.floor():
			item.Status = "revocation-pending"
		case item.ActiveRevision > 0 && m.Revision <= item.ActiveRevision:
			item.Status = "active"
		case m.Revoked:
			item.Status = "revoked"
		case !row.offer(now):
			item.Status = "expired"
		case !item.Staged:
			item.Status = "not-staged"
		case !ready:
			item.Status = "bridge-unavailable"
		case !liveModuleMatchesKit(m, r):
			item.Status = "target-mismatch"
		case ownership != "":
			item.Status = ownership
		default:
			item.Status = "available"
		}
		view.Modules = append(view.Modules, item)
	}
	return view
}

func (a *App) getLiveModules(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.liveModuleViewLocked(time.Now())
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, view)
}

type liveModuleOperationForm struct {
	ID        string `json:"id"`
	Operation string `json:"operation"`
	Revision  int    `json:"revision"`
	Digest    string `json:"digest"`
	ControlID string `json:"controlId"`
	Consent   bool   `json:"consent"`
}

func (a *App) postLiveModuleOperation(w http.ResponseWriter, req *http.Request) {
	req.Body = http.MaxBytesReader(w, req.Body, 2048)
	var form liveModuleOperationForm
	if !readJSON(w, req, &form) {
		return
	}
	if !form.Consent || !bindingSessionID.MatchString(form.ControlID) || !validLiveModuleID(form.ID) ||
		!modpackSHA256Pattern.MatchString(form.Digest) || form.Revision <= 0 || form.Revision > 1<<31-1 ||
		(form.Operation != "activate" && form.Operation != "withdraw") {
		writeError(w, http.StatusBadRequest, errors.New("Review and confirm a signed module operation for this game."))
		return
	}
	var checkedRoot, checkedDLL string
	if form.Operation == "activate" {
		a.mu.Lock()
		offer := a.liveModules.entries[form.ID].latest
		checkedRoot = a.runtimeRootLocked()
		if offer.digest == form.Digest {
			checkedDLL = offer.module.ModuleSHA256
		}
		a.mu.Unlock()
		if checkedDLL == "" || !verifyStagedLiveModule(checkedRoot, checkedDLL) || req.Context().Err() != nil {
			a.flag("Signed module activation staging refused", "warn", "The selected runtime did not contain the exact signed module DLL.")
			writeError(w, http.StatusConflict, errors.New("The exact signed module DLL is missing or changed in the current profile."))
			return
		}
	}
	a.mu.Lock()
	now := time.Now()
	status, err := a.queueLiveModuleLocked(now, form, checkedRoot, checkedDLL)
	if err != nil {
		a.counters["Signed module commands blocked"]++
	}
	a.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, status)
}

func verifyStagedLiveModule(root, digest string) bool {
	dir, err := openLiveModuleFolder(root, false)
	if err != nil {
		return false
	}
	defer dir.Close()
	_, err = readLiveModuleDLL(dir, digest)
	return err == nil
}

func (a *App) queueLiveModuleLocked(now time.Time, form liveModuleOperationForm, checkedRoot, checkedDLL string) (repairCommandStatus, error) {
	b := &a.repairChannel
	receipt, root := a.liveRepairScopeAtLocked(now)
	a.refreshRepairChannelLocked(now, receipt, root)
	if b.controlID == "" || b.controlID != form.ControlID || b.moduleVersion != liveModuleVersion ||
		now.Sub(b.polled) >= repairPollAge || root == "" || b.root != root || !receipt.Verified || b.scope != repairScope(receipt) ||
		a.isCompiledRepairIDLocked(form.ID) {
		return repairCommandStatus{}, errors.New("Waiting for a verified signed-module bridge in this game.")
	}
	if b.pending != nil {
		return repairCommandStatus{}, errors.New("Finish the pending repair request in ModConfMenu first.")
	}
	book := a.liveModules
	row, active := book.entries[form.ID], b.activeModules[form.ID]
	p := &repairOperationLease{
		moduleDigest: form.Digest, priorModule: active, expires: now.Add(repairIntentLifetime),
		status: repairCommandStatus{Operation: form.Operation, RepairID: form.ID, Revision: form.Revision,
			State: "awaiting-game", Origin: "local", ModuleDigest: form.Digest},
	}
	if form.Operation == "activate" {
		m := row.latest.module
		if !book.ready || book.blocked || book.writingID == form.ID || !row.offer(now) ||
			form.Digest != row.latest.digest || form.Revision != m.Revision || form.Revision <= active.Revision ||
			checkedRoot != root || checkedDLL != m.ModuleSHA256 || !liveModuleMatchesKit(m, receipt) {
			return repairCommandStatus{}, errors.New("The signed module, target build or profile changed. Review it again.")
		}
		if liveModuleActivationProblem(m, book, b.activeModules) != "" {
			return repairCommandStatus{}, errors.New("The active module limit or target ownership prevents this activation.")
		}
		p.module = &m
		p.moduleEnvelope = base64.StdEncoding.EncodeToString(row.latest.envelope)
		p.expires = minRepairTime(p.expires, time.Unix(m.Expires, 0))
		a.counters["Signed module activation files reverified"]++
	} else if form.Operation != "withdraw" || form.Revision <= row.floor() ||
		active.Revision != form.Revision || active.Digest != form.Digest {
		return repairCommandStatus{}, errors.New("The active signed module changed or has been revoked.")
	}

	id, err := newFriendID()
	if err != nil {
		return repairCommandStatus{}, errors.New("A repair request ID is unavailable.")
	}
	p.status.ID, b.pending = id, p
	a.counters["Signed module commands queued"]++
	return p.status, nil
}

func (a *App) liveModuleGrantAllowedLocked(now time.Time, p *repairOperationLease, receipt liverepair.Receipt) bool {
	b, book := &a.repairChannel, a.liveModules
	id := p.status.RepairID
	row, active := book.entries[id], b.activeModules[id]
	if b.moduleVersion != liveModuleVersion || p.status.Origin != "local" || a.isCompiledRepairIDLocked(id) || active != p.priorModule {
		return false
	}
	switch p.status.Operation {
	case "activate":
		return p.module != nil && book.ready && !book.blocked && book.writingID != id && row.offer(now) &&
			row.latest.digest == p.moduleDigest && row.latest.module.Revision == p.status.Revision &&
			p.status.Revision > active.Revision && liveModuleMatchesKit(*p.module, receipt) &&
			liveModuleActivationProblem(*p.module, book, b.activeModules) == ""
	case "withdraw":
		return active.Revision == p.status.Revision && active.Digest == p.moduleDigest && active.Revision > row.floor()
	default:
		return false
	}
}

func liveModuleResultMatches(b *repairChannelBroker, p *repairOperationLease) bool {
	if b.moduleVersion != liveModuleVersion {
		return false
	}
	active := b.activeModules[p.status.RepairID]
	if p.status.Operation == "activate" {
		return active.Revision == p.status.Revision && active.Digest == p.moduleDigest
	}
	return p.status.Operation == "withdraw" && active.Revision == 0 && active.Digest == ""
}

func (a *App) recheckSignedModuleRequestLocked(id string, now time.Time) {
	p := a.repairChannel.pending
	if p == nil || p.moduleDigest == "" || p.status.RepairID != id {
		return
	}
	receipt, _ := a.liveRepairScopeAtLocked(now)
	if !a.liveModuleGrantAllowedLocked(now, p, receipt) {
		a.finishRepairCommandLocked("revoked")
	}
}
