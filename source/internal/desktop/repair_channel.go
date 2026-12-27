package desktop

import (
	"errors"
	"net/http"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
	"planetcrafter-player-sync/internal/liverecipe"
	"planetcrafter-player-sync/internal/liverepair"
)

const (
	repairChannelVersion = 1
	repairPollAge        = 6 * time.Second
	repairIntentLifetime = 45 * time.Second
	repairGrantLifetime  = 4 * time.Second
	repairHistoryLimit   = 16
)

// The broker operates under App.mu. Its only execution authority is a
// short-lived grant returned to the same local game bridge that requested it.
// The bridge still verifies its live kit and acts on an explicit F7 approval.
type repairChannelBroker struct {
	scope                repairCommandScope
	root                 string
	bridgeNonce          string
	controlID            string
	sequence             uint64
	polled               time.Time
	recipeVersion        int
	activeRecipeRevision int
	activeRecipeDigest   string
	moduleVersion        int
	activeModules        map[string]liveModuleActive
	pending              *repairOperationLease
	history              [repairHistoryLimit]repairCommandResult
	historyNext          int
	retired              [repairHistoryLimit]repairBridgeStamp
	retiredNext          int
}

type repairBridgeStamp struct {
	nonce, root string
	scope       repairCommandScope
	sequence    uint64
}

type repairCommandScope struct {
	Session       string `json:"session"`
	CatalogSHA256 string `json:"catalogSha256"`
	KitSHA256     string `json:"kitSha256"`
	Role          string `json:"role"`
	Generation    uint64 `json:"generation"`
}

func repairScope(r liverepair.Receipt) repairCommandScope {
	return repairCommandScope{
		Session: r.Session, CatalogSHA256: r.CatalogSHA256, KitSHA256: liverepair.KitSHA256(r.Kit),
		Role: r.Role, Generation: r.Generation,
	}
}

func (s repairCommandScope) valid() bool {
	return bindingSessionID.MatchString(s.Session) &&
		modpackSHA256Pattern.MatchString(s.CatalogSHA256) &&
		modpackSHA256Pattern.MatchString(s.KitSHA256) && s.Generation > 0 && s.Generation <= (1<<63)-1 &&
		(s.Role == "host" || s.Role == "guest" || s.Role == "solo")
}

// This proof stays on the host. It is comparable, so the peer channel and
// local broker can revalidate the same scope through host world transitions.
type repairHostProof struct {
	root, self, epoch, target, managedGeneration string
	scope                                        repairCommandScope
}

func (a *App) captureRepairHostProofLocked(now time.Time, r liverepair.Receipt, root string) (repairHostProof, bool) {
	p := a.steamInvitePresence
	scope := repairScope(r)
	if root == "" || !r.Verified || !scope.valid() || scope.Role != "host" ||
		root != a.runtimeRootLocked() || p.root != root || p.session != scope.Session ||
		!friendSteamID(p.self) || p.context.World != "hosting" || p.context.Phase != "hosting" ||
		!bindingSessionID.MatchString(p.context.Epoch) || !modpackSHA256Pattern.MatchString(p.context.Target) ||
		!a.verifiedRepairHostRuntimeLocked(now, root) {
		return repairHostProof{}, false
	}
	proof := repairHostProof{root: root, self: p.self, epoch: p.context.Epoch, target: p.context.Target, scope: scope}
	if a.runtimeRoot != "" && a.guestSession != nil {
		proof.managedGeneration = a.guestSession.view.Generation
	}
	return proof, true
}

type repairCommandStatus struct {
	ID           string `json:"id"`
	Operation    string `json:"operation"`
	RepairID     string `json:"repairId"`
	Revision     int    `json:"revision"`
	State        string `json:"state"`
	Origin       string `json:"origin"`
	RecipeDigest string `json:"recipeDigest,omitempty"`
	ModuleDigest string `json:"moduleDigest,omitempty"`
}

type repairChannelCommand struct {
	ID             string             `json:"id"`
	Operation      string             `json:"operation"`
	RepairID       string             `json:"repairId"`
	Revision       int                `json:"revision"`
	Origin         string             `json:"origin"`
	ExpiresAt      int64              `json:"expiresAt"`
	RecipeDigest   string             `json:"recipeDigest,omitempty"`
	Recipe         *liverecipe.Recipe `json:"recipe,omitempty"`
	Module         *livemodule.Module `json:"module,omitempty"`
	ModuleDigest   string             `json:"moduleDigest,omitempty"`
	ModuleEnvelope string             `json:"moduleEnvelope,omitempty"`
}

type repairOperationLease struct {
	status              repairCommandStatus
	proof               repairHostProof
	expires             time.Time
	grantUntil          time.Time
	recipeDigest        string
	recipe              *liverecipe.Recipe
	priorRecipeRevision int
	priorRecipeDigest   string
	moduleDigest        string
	moduleEnvelope      string
	module              *livemodule.Module
	priorModule         liveModuleActive
}

type repairCommandResult struct {
	status repairCommandStatus
	scope  repairCommandScope
	root   string
}

func (p *repairOperationLease) command() *repairChannelCommand {
	return &repairChannelCommand{
		ID: p.status.ID, Operation: p.status.Operation, RepairID: p.status.RepairID,
		Revision: p.status.Revision, Origin: p.status.Origin, ExpiresAt: p.expires.Unix(),
		RecipeDigest: p.recipeDigest, Recipe: p.recipe,
		ModuleDigest: p.moduleDigest, Module: p.module, ModuleEnvelope: p.moduleEnvelope,
	}
}

type repairPollForm struct {
	repairCommandScope
	Schema               int                `json:"schema"`
	BridgeNonce          string             `json:"bridgeNonce"`
	Nonce                string             `json:"nonce"`
	Sequence             uint64             `json:"sequence"`
	CommandID            string             `json:"commandId"`
	Intent               string             `json:"intent"`
	Outcome              string             `json:"outcome"`
	RecipeVersion        int                `json:"recipeVersion,omitempty"`
	ActiveRecipeRevision int                `json:"activeRecipeRevision,omitempty"`
	ActiveRecipeDigest   string             `json:"activeRecipeDigest,omitempty"`
	ModuleVersion        int                `json:"moduleVersion,omitempty"`
	ActiveModules        []liveModuleActive `json:"activeModules,omitempty"`
}

type repairPollReply struct {
	repairCommandScope
	Schema              int                    `json:"schema"`
	BridgeNonce         string                 `json:"bridgeNonce"`
	Nonce               string                 `json:"nonce"`
	Sequence            uint64                 `json:"sequence"`
	Command             *repairChannelCommand  `json:"command,omitempty"`
	GrantID             string                 `json:"grantId,omitempty"`
	GrantUntil          int64                  `json:"grantUntil,omitempty"`
	ObservedID          string                 `json:"observedId,omitempty"`
	ObservedIntent      string                 `json:"observedIntent,omitempty"`
	RevokeRecipeThrough int                    `json:"revokeRecipeThrough,omitempty"`
	RevokeModules       []liveModuleRevocation `json:"revokeModules,omitempty"`
}

func (f repairPollForm) valid() bool {
	if f.Schema != repairChannelVersion || !f.repairCommandScope.valid() ||
		!bindingSessionID.MatchString(f.Nonce) || !bindingSessionID.MatchString(f.BridgeNonce) ||
		f.Sequence == 0 || f.Sequence > (1<<63)-1 {
		return false
	}
	if (f.RecipeVersion != 0 && f.RecipeVersion != liveRecipeVersion) || !validLiveModulePoll(f.ModuleVersion, f.ActiveModules) {
		return false
	}
	if f.ActiveRecipeRevision != 0 || f.ActiveRecipeDigest != "" {
		if f.RecipeVersion != liveRecipeVersion || f.ActiveRecipeRevision <= 0 || f.ActiveRecipeRevision > 1<<31-1 ||
			!modpackSHA256Pattern.MatchString(f.ActiveRecipeDigest) {
			return false
		}
	}
	if f.Intent == "" {
		return f.CommandID == "" && f.Outcome == ""
	}
	if !bindingSessionID.MatchString(f.CommandID) {
		return false
	}
	switch f.Intent {
	case "approve", "reject":
		return f.Outcome == ""
	case "result":
		return f.Outcome == "applied" || f.Outcome == "blocked"
	default:
		return false
	}
}

func (a *App) gameRepairSession(w http.ResponseWriter, r *http.Request) {
	a.operations.Lock()
	v, err := a.activeBoundGameSession(r.Context(), func(string) bool { return true })
	a.operations.Unlock()
	if err != nil {
		writeError(w, http.StatusConflict, errors.New("No current game binding for live repairs."))
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Schema        int    `json:"schema"`
		Session       string `json:"session"`
		CSRF          string `json:"csrf"`
		RecipeVersion int    `json:"recipeVersion"`
		ModuleVersion int    `json:"moduleVersion"`
	}{repairChannelVersion, v.Session, v.CSRF, liveRecipeVersion, liveModuleVersion})
}

func (a *App) gameRepairPoll(w http.ResponseWriter, r *http.Request) {
	var form repairPollForm
	// The negotiated 16-module list includes complete, bounded target GUIDs.
	r.Body = http.MaxBytesReader(w, r.Body, 8<<10)
	if !readJSON(w, r, &form) {
		return
	}
	if !form.valid() {
		a.mu.Lock()
		a.counters["Repair channel invalid requests"]++
		a.mu.Unlock()
		writeError(w, http.StatusBadRequest, errors.New("Invalid live repair poll."))
		return
	}
	a.mu.Lock()
	reply, ok := a.pollRepairChannelLocked(time.Now(), form)
	a.mu.Unlock()
	if !ok {
		writeError(w, http.StatusConflict, errors.New("The game repair channel changed or has no current scope."))
		return
	}
	writeJSON(w, http.StatusOK, reply)
}

func (a *App) pollRepairChannelLocked(now time.Time, f repairPollForm) (repairPollReply, bool) {
	r, root := a.liveRepairScopeLocked()
	b := &a.repairChannel
	a.refreshRepairChannelLocked(now, r, root)
	if root == "" || !r.Verified || repairScope(r) != f.repairCommandScope {
		a.counters["Repair channel scope refusals"]++
		return repairPollReply{}, false
	}
	if b.bridgeNonce != "" && (b.bridgeNonce != f.BridgeNonce || f.Sequence <= b.sequence) {
		a.counters["Repair channel replay or bridge refusals"]++
		return repairPollReply{}, false
	}
	if b.bridgeNonce == "" {
		for _, retired := range b.retired {
			if retired.nonce == f.BridgeNonce &&
				(retired.root != root || retired.scope != f.repairCommandScope || f.Sequence <= retired.sequence) {
				a.counters["Repair channel replay or bridge refusals"]++
				return repairPollReply{}, false
			}
		}
		controlID, err := newFriendID()
		if err != nil {
			a.counters["Repair channel ID failures"]++
			return repairPollReply{}, false
		}
		b.controlID = controlID
	}
	b.scope, b.root, b.bridgeNonce = f.repairCommandScope, root, f.BridgeNonce
	b.sequence, b.polled = f.Sequence, now
	a.counters["Repair channel polls accepted"]++
	reply := repairPollReply{
		repairCommandScope: b.scope, Schema: repairChannelVersion, BridgeNonce: f.BridgeNonce,
		Nonce: f.Nonce, Sequence: f.Sequence,
	}
	b.recipeVersion, b.activeRecipeRevision, b.activeRecipeDigest = f.RecipeVersion, f.ActiveRecipeRevision, f.ActiveRecipeDigest
	if f.RecipeVersion == liveRecipeVersion {
		reply.RevokeRecipeThrough = a.liveRecipes.revokedThrough()
	} else if b.pending != nil && b.pending.recipeDigest != "" {
		a.finishRepairCommandLocked("revoked")
	}
	b.moduleVersion, b.activeModules = f.ModuleVersion, nil
	if f.ModuleVersion == liveModuleVersion {
		b.activeModules = make(map[string]liveModuleActive, len(f.ActiveModules))
		for _, active := range f.ActiveModules {
			b.activeModules[active.ID] = active
		}
		reply.RevokeModules = a.moduleRevocationsLocked()
	} else if b.pending != nil && b.pending.moduleDigest != "" {
		a.finishRepairCommandLocked("revoked")
	}
	p := b.pending
	if p != nil && f.CommandID == p.status.ID {
		a.handleRepairIntentLocked(now, f, r, &reply)
		p = b.pending
	} else if f.CommandID != "" {
		// An identical acknowledgement after a lost HTTP reply is harmless.
		if old, ok := a.lookupRepairCommandStatusLocked(f.CommandID); ok &&
			(f.Intent == "reject" && old.State == "rejected" || f.Intent == "result" && old.State == f.Outcome) {
			reply.ObservedID, reply.ObservedIntent = f.CommandID, f.Intent
		} else {
			a.counters["Repair channel invalid intents"]++
		}
	}
	if p != nil {
		if p.status.State == "awaiting-game" {
			p.status.State = "awaiting-f7"
			a.counters["Repair channel commands delivered"]++
		}
		reply.Command = p.command()
	}
	return reply, true
}

func (a *App) handleRepairIntentLocked(now time.Time, f repairPollForm, r liverepair.Receipt, reply *repairPollReply) {
	p := a.repairChannel.pending
	switch f.Intent {
	case "approve":
		allowed := false
		switch {
		case p.moduleDigest != "":
			allowed = a.liveModuleGrantAllowedLocked(now, p, r)
		case p.recipeDigest != "":
			allowed = a.liveRecipeGrantAllowedLocked(now, p, r)
		default:
			allowed = repairDecisionAllows(r, p.status.Operation, p.status.RepairID, p.status.Revision)
		}
		if p.status.State != "awaiting-f7" || !allowed {
			if p.grantUntil.IsZero() {
				a.finishRepairCommandLocked("blocked")
			} else {
				a.finishRepairCommandLocked("unconfirmed")
			}
			return
		}
		if p.grantUntil.IsZero() {
			p.grantUntil = minRepairTime(now.Add(repairGrantLifetime), p.expires)
			a.counters["Repair channel grants issued"]++
			if p.recipeDigest != "" {
				a.counters["Signed repair grants issued"]++
			}
			if p.moduleDigest != "" {
				a.counters["Signed module grants issued"]++
			}
		}
		if p.grantUntil.After(now) {
			reply.GrantID, reply.GrantUntil = p.status.ID, p.grantUntil.Unix()
		}
	case "reject":
		if p.grantUntil.IsZero() && p.status.State == "awaiting-f7" {
			reply.ObservedID, reply.ObservedIntent = f.CommandID, f.Intent
			a.finishRepairCommandLocked("rejected")
		}
	case "result":
		if !p.grantUntil.IsZero() && p.status.State == "awaiting-f7" {
			reply.ObservedID, reply.ObservedIntent = f.CommandID, f.Intent
			outcome := f.Outcome
			if p.recipeDigest != "" && outcome == "applied" && !liveRecipeResultMatches(&a.repairChannel, p) {
				outcome = "unconfirmed"
				a.counters["Signed repair result evidence missing"]++
			}
			if p.moduleDigest != "" && outcome == "applied" && !liveModuleResultMatches(&a.repairChannel, p) {
				outcome = "unconfirmed"
				a.counters["Signed module result evidence missing"]++
			}
			a.finishRepairCommandLocked(outcome)
		} else {
			a.counters["Repair channel results without grants"]++
		}
	}
}

func minRepairTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func repairDecisionAllows(r liverepair.Receipt, op, id string, revision int) bool {
	if !r.Verified || revision < 1 {
		return false
	}
	for _, d := range r.Decisions {
		if d.ID == id && d.Revision == revision {
			switch op {
			case "activate":
				return d.State == "withdrawn" && d.Reason == "operator-disabled"
			case "withdraw":
				return d.State == "armed" || d.State == "intervened"
			}
		}
	}
	return false
}

type liveRepairOperationForm struct {
	Operation       string `json:"operation"`
	RepairID        string `json:"repairId"`
	Revision        int    `json:"revision"`
	Consent         bool   `json:"consent"`
	ReceiptSequence uint64 `json:"receiptSequence"`
	Generation      uint64 `json:"generation"`
	CatalogSHA256   string `json:"catalogSha256"`
	ControlID       string `json:"controlId"`
}

func (a *App) liveRepairOperation(w http.ResponseWriter, r *http.Request) {
	var f liveRepairOperationForm
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if !readJSON(w, r, &f) {
		return
	}
	if !f.Consent || f.ReceiptSequence == 0 || f.Generation == 0 || !bindingSessionID.MatchString(f.ControlID) ||
		!modpackSHA256Pattern.MatchString(f.CatalogSHA256) ||
		(f.Operation != "activate" && f.Operation != "withdraw") ||
		f.Revision < 1 || len(f.RepairID) == 0 || len(f.RepairID) > 64 {
		writeError(w, http.StatusBadRequest, errors.New("Confirm a valid repair for the current game."))
		return
	}
	a.mu.Lock()
	now := time.Now()
	receipt, root := a.liveRepairScopeLocked()
	var err error
	var status repairCommandStatus
	// A healthy heartbeat alone can advance the receipt sequence. The
	// generation, current catalog and live rule state must still agree.
	if a.repairChannel.controlID != f.ControlID ||
		receipt.Generation != f.Generation || receipt.CatalogSHA256 != f.CatalogSHA256 ||
		f.ReceiptSequence > receipt.Sequence {
		err = errors.New("The game repair list changed. Review it again.")
	} else {
		status, err = a.queueRepairCommandLocked(now, receipt, root, f.Operation, f.RepairID, f.Revision,
			time.Time{}, repairHostProof{})
	}
	a.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, status)
}

func (a *App) queueRemoteRepairCommand(
	expected liverepair.Receipt, operation, id string, revision int, expiry time.Time,
) (string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.queueRemoteRepairCommandLocked(expected, operation, id, revision, expiry)
}

func (a *App) queueRemoteRepairCommandLocked(
	expected liverepair.Receipt, operation, id string, revision int, expiry time.Time,
) (string, error) {
	now := time.Now()
	r, root := a.liveRepairScopeLocked()
	proof, ok := a.captureRepairHostProofLocked(now, r, root)
	if !ok || !expected.Verified || repairScope(r) != repairScope(expected) || !expiry.After(now) {
		a.counters["Repair channel remote scope refusals"]++
		return "", errors.New("The hosting session or repair request changed.")
	}
	p, err := a.queueRepairCommandLocked(now, r, root, operation, id, revision, expiry, proof)
	return p.ID, err
}

func (a *App) queueRepairCommandLocked(
	now time.Time, r liverepair.Receipt, root, operation, repairID string, revision int,
	expiry time.Time, proof repairHostProof,
) (repairCommandStatus, error) {
	a.refreshRepairChannelLocked(now, r, root)
	b := &a.repairChannel
	if b.bridgeNonce == "" || now.Sub(b.polled) >= repairPollAge || root == "" ||
		!repairDecisionAllows(r, operation, repairID, revision) {
		a.counters["Repair channel commands blocked"]++
		return repairCommandStatus{}, errors.New("The current game or repair state could not be verified.")
	}
	if b.pending != nil {
		a.counters["Repair channel commands busy"]++
		return repairCommandStatus{}, errors.New("Complete the pending repair request in F7 first.")
	}
	id, err := newFriendID()
	if err != nil {
		a.counters["Repair channel ID failures"]++
		return repairCommandStatus{}, errors.New("A repair request ID is unavailable.")
	}
	origin, deadline := "local", now.Add(repairIntentLifetime)
	if !expiry.IsZero() {
		origin, deadline = "remote", minRepairTime(deadline, expiry)
	}
	status := repairCommandStatus{
		ID: id, Operation: operation, RepairID: repairID, Revision: revision, State: "awaiting-game", Origin: origin,
	}
	b.pending = &repairOperationLease{status: status, proof: proof, expires: deadline}
	a.counters["Repair channel commands queued"]++
	return status, nil
}

func (a *App) refreshRepairChannelLocked(now time.Time, r liverepair.Receipt, root string) {
	b := &a.repairChannel
	if b.bridgeNonce == "" {
		return
	}
	if root == "" || !r.Verified || b.root != root || b.scope != repairScope(r) {
		a.resetRepairChannelLocked()
		return
	}
	p := b.pending
	if p == nil {
		return
	}
	if !p.expires.After(now) {
		a.finishRepairCommandLocked("expired")
		return
	}
	if !p.grantUntil.IsZero() && now.Sub(p.grantUntil) >= repairPollAge {
		a.finishRepairCommandLocked("unconfirmed")
		return
	}
	if now.Sub(b.polled) >= repairPollAge {
		// Preserve the bridge identity and sequence across a pause so an old
		// poll cannot acquire a fresh lease when the game resumes.
		a.finishRepairCommandLocked("revoked")
		return
	}
	if p.status.Origin == "remote" {
		proof, ok := a.captureRepairHostProofLocked(now, r, root)
		if !ok || proof != p.proof {
			a.finishRepairCommandLocked("revoked")
		}
	}
}

func (a *App) finishRepairCommandLocked(state string) {
	b := &a.repairChannel
	if b.pending == nil {
		return
	}
	state = repairEndState(b.pending, state)
	b.pending.status.State = state
	status := b.pending.status
	b.history[b.historyNext] = repairCommandResult{status: status, scope: b.scope, root: b.root}
	b.historyNext = (b.historyNext + 1) % len(b.history)
	b.pending = nil
	a.counters["Repair channel commands "+state]++
	if status.RecipeDigest != "" {
		a.counters["Signed repair commands "+state]++
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Signed repair request " + state + "."})
	}
	if status.ModuleDigest != "" {
		a.counters["Signed module commands "+state]++
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Signed module request " + state + "."})
	}
}

func repairEndState(p *repairOperationLease, state string) string {
	// After the game has redeemed its one-shot grant, it may have applied the
	// operation before a session closed or the acknowledgement arrived.
	if !p.grantUntil.IsZero() && (state == "revoked" || state == "expired") {
		return "unconfirmed"
	}
	return state
}

func (a *App) resetRepairChannelLocked() {
	b := &a.repairChannel
	a.finishRepairCommandLocked("revoked")
	if b.bridgeNonce != "" {
		b.retired[b.retiredNext] = repairBridgeStamp{
			nonce: b.bridgeNonce, root: b.root, scope: b.scope, sequence: b.sequence,
		}
		b.retiredNext = (b.retiredNext + 1) % len(b.retired)
	}
	b.root, b.bridgeNonce, b.controlID = "", "", ""
	b.sequence = 0
	b.recipeVersion, b.activeRecipeRevision, b.activeRecipeDigest = 0, 0, ""
	b.moduleVersion, b.activeModules = 0, nil
	b.polled = time.Time{}
	b.scope = repairCommandScope{}
}

func (a *App) repairChannelReadyLocked() bool {
	r, root := a.liveRepairScopeLocked()
	b := &a.repairChannel
	return root != "" && root == b.root && r.Verified && b.bridgeNonce != "" &&
		b.scope == repairScope(r) && time.Since(b.polled) < repairPollAge
}

func (a *App) repairChannelControlIDLocked() string {
	if a.repairChannelReadyLocked() {
		return a.repairChannel.controlID
	}
	return ""
}

func (a *App) repairChannelStatusLocked() *repairCommandStatus {
	r, root := a.liveRepairScopeLocked()
	if root == "" || !r.Verified {
		return nil
	}
	scope := repairScope(r)
	b := &a.repairChannel
	if b.pending != nil && b.root == root && b.scope == scope {
		status := b.pending.status
		now := time.Now()
		if !b.pending.expires.After(now) {
			status.State = repairEndState(b.pending, "expired")
		} else if !b.pending.grantUntil.IsZero() && now.Sub(b.pending.grantUntil) >= repairPollAge {
			status.State = "unconfirmed"
		} else if now.Sub(b.polled) >= repairPollAge {
			status.State = repairEndState(b.pending, "revoked")
		} else if status.Origin == "remote" {
			proof, ok := a.captureRepairHostProofLocked(now, r, root)
			if !ok || proof != b.pending.proof {
				status.State = repairEndState(b.pending, "revoked")
			}
		}
		return &status
	}
	i := (b.historyNext + len(b.history) - 1) % len(b.history)
	last := b.history[i]
	if last.status.ID == "" || last.root != root || last.scope != scope {
		return nil
	}
	return &last.status
}

func (a *App) repairCommandStatus(id string) (repairCommandStatus, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.repairCommandStatusLocked(id)
}

func (a *App) repairCommandStatusLocked(id string) (repairCommandStatus, bool) {
	r, root := a.liveRepairScopeLocked()
	a.refreshRepairChannelLocked(time.Now(), r, root)
	return a.lookupRepairCommandStatusLocked(id)
}

func (a *App) lookupRepairCommandStatusLocked(id string) (repairCommandStatus, bool) {
	if !bindingSessionID.MatchString(id) {
		return repairCommandStatus{}, false
	}
	b := &a.repairChannel
	if b.pending != nil && b.pending.status.ID == id {
		return b.pending.status, true
	}
	for _, item := range b.history {
		if item.status.ID == id {
			return item.status, true
		}
	}
	return repairCommandStatus{}, false
}

func (a *App) revokeRemoteRepairCommand(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.revokeRemoteRepairCommandLocked(id)
}

func (a *App) revokeRemoteRepairCommandLocked(id string) {
	if p := a.repairChannel.pending; p != nil && p.status.ID == id && p.status.Origin == "remote" {
		a.finishRepairCommandLocked("revoked")
	}
}
