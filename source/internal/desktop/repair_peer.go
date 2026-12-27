package desktop

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

const (
	repairPeerDuration   = 10 * time.Minute
	repairPeerPairTTL    = 2 * time.Minute
	repairPeerRequestTTL = time.Minute
	repairPeerResultWait = 10 * time.Second
	repairPeerProtocol   = "PSFIX/2"
	repairPeerInvite     = "PSFIX-"
	repairPeerDomain     = "player-sync/live-repair/v2/"
	repairPeerWireLimit  = 4096
	repairPeerDisclosure = "reviewed-repairs"
	repairPeerMaxID      = 1<<53 - 1
)

type repairPeerOperation struct {
	ID        string `json:"id"`
	Operation string `json:"op"`
	Repair    string `json:"repair"`
	Revision  int    `json:"revision"`
	ExpiresAt int64  `json:"expiresAt"`
}

type repairPeerRequest struct {
	repairPeerOperation
	State string `json:"state"`
	Proof string `json:"proof,omitempty"`
}

type repairPeerResult struct {
	ID        string                `json:"id"`
	Operation string                `json:"op"`
	Repair    string                `json:"repair"`
	Revision  int                   `json:"revision"`
	Outcome   string                `json:"outcome"`
	Scope     string                `json:"scope,omitempty"`
	Builds    []liverepair.Build    `json:"builds,omitempty"`
	Decisions []liverepair.Decision `json:"decisions,omitempty"`
}

type repairPeerView struct {
	Available bool               `json:"available"`
	Role      string             `json:"role,omitempty"`
	Phase     string             `json:"phase"`
	Session   string             `json:"session,omitempty"`
	Epoch     uint64             `json:"epoch,omitempty"`
	ExpiresAt int64              `json:"expiresAt,omitempty"`
	Code      string             `json:"code,omitempty"`
	Phrase    string             `json:"phrase,omitempty"`
	Proof     string             `json:"proof,omitempty"`
	Reason    string             `json:"reason,omitempty"`
	Request   *repairPeerRequest `json:"request,omitempty"`
	Result    *repairPeerResult  `json:"result,omitempty"`
}

// App.mu guards this coordinator and its relationship to the bridge lease.
// Only the network worker owns relay credentials and sequence state.
type repairPeerCoordinator struct {
	session *repairPeerSession
	busy    bool
}

type repairPeerSession struct {
	role, phase, reason, code, phrase, proof string
	viewToken                                string
	expires, transportExpires                time.Time
	cancel                                   context.CancelFunc
	cancelPublish                            context.CancelFunc
	catalog                                  *liverepair.Catalog
	host                                     repairHostProof
	confirmed, peerConfirmed                 bool
	established                              bool
	epoch                                    uint64
	epochToken                               string
	lastID                                   uint64
	request                                  *repairPeerRequest
	result                                   *repairPeerResult
	command                                  string
}

func (op repairPeerOperation) rule(catalog *liverepair.Catalog) (liverepair.Rule, bool) {
	rule, ok := catalog.Lookup(op.Repair)
	return rule, ok && !rule.Revoked && rule.Revision == op.Revision
}

func (op repairPeerOperation) valid(catalog *liverepair.Catalog) bool {
	id := repairPeerID(op.ID)
	if id == 0 || op.ExpiresAt <= 0 {
		return false
	}
	if _, ok := op.rule(catalog); !ok {
		return false
	}
	return op.Operation == "inspect" || op.changesGame()
}

func (op repairPeerOperation) changesGame() bool {
	return op.Operation == "withdraw" || op.Operation == "restore"
}

func (op repairPeerOperation) resultDeadline() int64 {
	if op.changesGame() {
		return op.ExpiresAt + int64(repairPeerResultWait/time.Second)
	}
	return op.ExpiresAt
}

func repairPeerID(raw string) uint64 {
	if len(raw) == 0 || len(raw) > 16 {
		return 0
	}
	id, err := strconv.ParseUint(raw, 10, 53)
	if err != nil || strconv.FormatUint(id, 10) != raw {
		return 0
	}
	return id
}

func (a *App) countRepairPeerLocked(code string) {
	a.counters["Remote repair "+code]++
}

func (a *App) observeRepairPeer(code string) {
	a.mu.Lock()
	a.countRepairPeerLocked(code)
	a.mu.Unlock()
}

func (a *App) repairPeerHostLocked(now time.Time) (liverepair.Receipt, repairHostProof, bool) {
	receipt, ok := a.currentHostRepairReceiptLocked(now)
	if !ok {
		return liverepair.Receipt{}, repairHostProof{}, false
	}
	proof, ok := a.captureRepairHostProofLocked(now, receipt, a.runtimeRootLocked())
	return receipt, proof, ok
}

func (a *App) endRepairPeerLocked(s *repairPeerSession, reason string) {
	if a.repairPeer.session != s || s == nil || s.phase == "closed" {
		return
	}
	a.revokeRemoteRepairCommandLocked(s.command)
	s.stopPublish()
	s.phase, s.reason, s.command = "closed", reason, ""
	s.code, s.phrase, s.proof, s.viewToken = "", "", "", ""
	s.epoch, s.epochToken = 0, ""
	s.request, s.result = nil, nil
	s.host = repairHostProof{}
	s.cancel()
	a.countRepairPeerLocked("closed " + reason)
	a.record(event{time.Now().UTC(), "info", "Player Sync", "Remote repair session closed (" + reason + ")."})
}

func (s *repairPeerSession) stopPublish() {
	if s.cancelPublish != nil {
		s.cancelPublish()
		s.cancelPublish = nil
	}
}

// Called by the desktop's runtime root/session invalidation under App.mu.
func (a *App) resetRepairPeerLocked() {
	if s := a.repairPeer.session; s != nil && s.role == "host" {
		a.endRepairPeerLocked(s, "host-changed")
	}
}

// Reevaluate after a validated game presence update, including when a sector
// transition begins and ends between the relay's polling ticks.
func (a *App) observeRepairPeerPresenceLocked(now time.Time) {
	if s := a.repairPeer.session; s != nil && s.role == "host" {
		_, _ = a.repairPeerCurrentLocked(s, now)
	}
}

func (a *App) repairPeerSameLoadingHostLocked(s *repairPeerSession, now time.Time) bool {
	if !s.established {
		return false
	}
	receipt, root := a.liveRepairScopeAtLocked(now)
	p := a.steamInvitePresence
	if !receipt.Verified || root != s.host.root || repairScope(receipt) != s.host.scope ||
		p.root != root || p.session != s.host.scope.Session || !friendSteamID(p.self) || p.self != s.host.self ||
		p.context.World != "other" || p.context.Phase != "loading" || p.context.Target != "" ||
		!bindingSessionID.MatchString(p.context.Epoch) || p.context.Epoch != s.host.epoch ||
		!a.verifiedRepairHostRuntimeLocked(now, root) {
		return false
	}
	managed := ""
	if a.runtimeRoot != "" {
		managed = a.guestSession.view.Generation // verifiedRepairHostRuntimeLocked checked ownership.
	}
	return managed == s.host.managedGeneration
}

func (a *App) advanceRepairPeerHostLocked(s *repairPeerSession, phase string) bool {
	if s.epoch >= repairPeerMaxID {
		a.endRepairPeerLocked(s, "invalid-data")
		return false
	}
	token, err := newFriendID()
	if err != nil {
		a.countRepairPeerLocked("ready epoch token unavailable")
		a.endRepairPeerLocked(s, "unavailable")
		return false
	}
	s.stopPublish()
	s.epoch++
	s.epochToken = token
	s.phase = phase
	return true
}

func repairPeerInterrupted(result *repairPeerResult) bool {
	return result != nil && (result.Outcome == "unconfirmed" || result.Outcome == "revoked") &&
		result.Scope == "" && len(result.Builds) == 0 && len(result.Decisions) == 0
}

func (a *App) suspendRepairPeerHostLocked(s *repairPeerSession, now time.Time) bool {
	if !a.advanceRepairPeerHostLocked(s, "suspended") {
		return false
	}
	if !repairPeerInterrupted(s.result) {
		s.result = nil
	}
	if s.request != nil {
		outcome := "revoked"
		if s.command != "" {
			a.revokeRemoteRepairCommandLocked(s.command)
			if status, ok := a.lookupRepairCommandStatusLocked(s.command); !ok || status.State == "unconfirmed" {
				outcome = "unconfirmed"
			} else if status.State != "revoked" {
				outcome = "" // The broker already has a terminal result.
			}
		}
		if outcome != "" {
			a.finishRepairPeerRequestLocked(s, outcome)
		}
		a.countRepairPeerLocked("requests cleared for loading")
	}
	s.request, s.command = nil, ""
	a.countRepairPeerLocked("suspended for loading")
	a.record(event{now.UTC(), "info", "Player Sync", "Remote repair paused while the verified host loads a sector."})
	return true
}

func (a *App) repairPeerCurrentLocked(s *repairPeerSession, now time.Time) (liverepair.Receipt, bool) {
	if s == nil || a.repairPeer.session != s || s.phase == "closed" {
		return liverepair.Receipt{}, false
	}
	if !now.Before(s.expires) {
		a.endRepairPeerLocked(s, "expired")
		return liverepair.Receipt{}, false
	}
	if s.role == "helper" {
		return liverepair.Receipt{}, true
	}
	receipt, proof, ok := a.repairPeerHostLocked(now)
	if ok && proof == s.host {
		if s.phase == "suspended" {
			if !a.advanceRepairPeerHostLocked(s, "resuming") {
				return liverepair.Receipt{}, false
			}
			a.countRepairPeerLocked("waiting for helper after loading")
		}
		return receipt, true
	}
	if a.repairPeerSameLoadingHostLocked(s, now) {
		if s.phase == "suspended" || a.suspendRepairPeerHostLocked(s, now) {
			return liverepair.Receipt{}, true
		}
		return liverepair.Receipt{}, false
	}
	a.endRepairPeerLocked(s, "host-changed")
	return liverepair.Receipt{}, false
}

func (a *App) repairPeerViewLocked(now time.Time) repairPeerView {
	_, _, ready := a.repairPeerHostLocked(now)
	v := repairPeerView{Available: ready && a.sessionParent != nil && a.sessionParent.Err() == nil, Phase: "off"}
	s := a.repairPeer.session
	_, _ = a.repairPeerCurrentLocked(s, now)
	if s == nil {
		return v
	}
	v.Role, v.Phase, v.Reason = s.role, s.phase, s.reason
	if s.phase != "closed" {
		a.refreshRepairPeerRequestLocked(s, now)
		v.ExpiresAt, v.Code, v.Phrase, v.Proof = s.expires.Unix(), s.code, s.phrase, s.proof
		v.Session = s.viewToken
		v.Epoch = s.epoch
		v.Request, v.Result = s.request, s.result
		if s.role == "helper" && s.request != nil && now.Unix() >= s.request.ExpiresAt {
			pending := *s.request
			pending.State, pending.ExpiresAt = "awaiting-result", min(s.request.resultDeadline(), s.expires.Unix())
			v.Request = &pending
		}
	}
	return v
}

func (a *App) pairRepairPeerLocked(s *repairPeerSession, now time.Time) {
	if s.phase == "verify" && s.confirmed && s.peerConfirmed && now.Before(s.transportExpires) {
		s.phrase, s.proof = "", ""
		s.expires = s.transportExpires
		if s.role == "host" {
			a.advanceRepairPeerHostLocked(s, "resuming")
		} else {
			s.phase = "resuming"
		}
	}
}

func (a *App) confirmRepairPeerEpochLocked(s *repairPeerSession, now time.Time) {
	s.phase = "paired"
	if !s.established {
		s.established = true
		a.countRepairPeerLocked("paired " + s.role)
		a.record(event{now.UTC(), "info", "Player Sync", "Remote repair session verified."})
	} else {
		a.countRepairPeerLocked("resumed " + s.role)
		a.record(event{now.UTC(), "info", "Player Sync", "Remote repair resumed after the host returned."})
	}
}

func (a *App) finishRepairPeerRequestLocked(s *repairPeerSession, outcome string) *repairPeerResult {
	req := s.request
	s.result = &repairPeerResult{ID: req.ID, Operation: req.Operation, Repair: req.Repair, Revision: req.Revision,
		Outcome: outcome}
	s.command, s.request = "", nil
	a.countRepairPeerLocked("request " + outcome)
	if s.role == "host" && outcome == "unconfirmed" {
		a.record(event{time.Now().UTC(), "warn", "Player Sync", "The game did not acknowledge an authorized remote repair."})
	} else if s.role == "host" && (outcome == "applied" || outcome == "shared" || outcome == "declined") {
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Remote repair " + req.Operation + " " + outcome + "."})
	}
	return s.result
}

func (a *App) refreshRepairPeerRequestLocked(s *repairPeerSession, now time.Time) {
	if s.request == nil {
		return
	}
	if s.command != "" {
		status, ok := a.repairCommandStatusLocked(s.command)
		if !ok {
			a.finishRepairPeerRequestLocked(s, "unavailable")
			return
		}
		switch status.State {
		case "applied":
			a.finishRepairPeerRequestLocked(s, "applied")
			return
		case "rejected":
			a.finishRepairPeerRequestLocked(s, "declined")
			return
		case "blocked":
			a.finishRepairPeerRequestLocked(s, "failed")
			return
		case "expired", "revoked", "unconfirmed":
			a.finishRepairPeerRequestLocked(s, status.State)
			return
		}
	}
	deadline := s.request.ExpiresAt
	if s.role == "helper" {
		deadline = s.request.resultDeadline()
	}
	if now.Unix() < deadline {
		return
	}
	a.revokeRemoteRepairCommandLocked(s.command)
	if status, ok := a.lookupRepairCommandStatusLocked(s.command); ok && status.State == "unconfirmed" {
		a.finishRepairPeerRequestLocked(s, "unconfirmed")
		return
	}
	a.finishRepairPeerRequestLocked(s, "expired")
}

func repairPeerDecision(receipt liverepair.Receipt, op repairPeerOperation) (liverepair.Decision, bool) {
	for _, decision := range receipt.Decisions {
		if decision.ID == op.Repair && decision.Revision == op.Revision {
			return decision, true
		}
	}
	return liverepair.Decision{}, false
}

func repairPeerBuilds(receipt liverepair.Receipt, rule liverepair.Rule) []liverepair.Build {
	var builds []liverepair.Build
	for _, spec := range rule.Requires {
		if slices.ContainsFunc(receipt.Kit, func(build liverepair.Build) bool {
			return strings.EqualFold(build.GUID, spec.GUID) && build.Version == spec.Version &&
				strings.EqualFold(build.SHA256, spec.SHA256)
		}) {
			builds = append(builds, spec)
		}
	}
	return builds
}

func (a *App) approveRepairPeerLocked(s *repairPeerSession, receipt liverepair.Receipt) {
	op := s.request.repairPeerOperation
	rule, ok := op.rule(s.catalog)
	if !ok {
		a.finishRepairPeerRequestLocked(s, "stale")
		return
	}
	decision, hasDecision := repairPeerDecision(receipt, op)
	builds := repairPeerBuilds(receipt, rule)
	if op.Operation == "inspect" {
		result := a.finishRepairPeerRequestLocked(s, "shared")
		result.Scope, result.Builds = repairPeerDisclosure, builds
		if hasDecision {
			result.Decisions = []liverepair.Decision{decision}
		}
		return
	}
	if !slices.Contains(rule.Roles, "host") || len(builds) != len(rule.Requires) || !hasDecision {
		a.finishRepairPeerRequestLocked(s, "unavailable")
		return
	}
	operation := "withdraw"
	if op.Operation == "restore" {
		if decision.State != "withdrawn" || decision.Reason != "operator-disabled" {
			a.finishRepairPeerRequestLocked(s, "stale")
			return
		}
		operation = "activate"
	} else if decision.State != "armed" && decision.State != "intervened" {
		a.finishRepairPeerRequestLocked(s, "stale")
		return
	}
	id, err := a.queueRemoteRepairCommandLocked(receipt, operation, op.Repair, op.Revision, time.Unix(op.ExpiresAt, 0))
	if err != nil {
		a.finishRepairPeerRequestLocked(s, "unavailable")
		return
	}
	// Replace the request instead of modifying an object already published in
	// an HTTP view. The bridge still needs separate in-game authorization.
	s.command = id
	s.request = &repairPeerRequest{repairPeerOperation: op, State: "awaiting-game"}
	a.countRepairPeerLocked("request sent to game")
}
