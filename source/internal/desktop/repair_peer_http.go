package desktop

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

type repairPeerForm struct {
	Action   string `json:"action"`
	Session  string `json:"session,omitempty"`
	Epoch    uint64 `json:"epoch,omitempty"`
	Code     string `json:"code,omitempty"`
	Proof    string `json:"proof,omitempty"`
	Repair   string `json:"repair,omitempty"`
	Revision int    `json:"revision,omitempty"`
	Request  string `json:"request,omitempty"`
}

func (form repairPeerForm) valid() bool {
	if form.Action != "host" && form.Action != "helper" {
		if !validSupportChallenge(form.Session) {
			return false
		}
		form.Session = ""
	}
	switch form.Action {
	case "host", "revoke":
		form.Action = ""
	case "helper":
		if len(form.Code) == 0 || len(form.Code) > 64 {
			return false
		}
		form.Action, form.Code = "", ""
	case "verify":
		if !validSupportChallenge(form.Proof) {
			return false
		}
		form.Action, form.Proof = "", ""
	case "inspect", "restore", "withdraw":
		if form.Epoch == 0 || form.Epoch > repairPeerMaxID ||
			len(form.Repair) == 0 || len(form.Repair) > 64 || form.Revision <= 0 {
			return false
		}
		form.Action, form.Repair, form.Revision, form.Epoch = "", "", 0, 0
	case "approve", "decline":
		if form.Epoch == 0 || form.Epoch > repairPeerMaxID ||
			repairPeerID(form.Request) == 0 || !validSupportChallenge(form.Proof) {
			return false
		}
		form.Action, form.Request, form.Proof, form.Epoch = "", "", "", 0
	default:
		return false
	}
	return form == (repairPeerForm{})
}

func (a *App) repairPeerStatus(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	v := a.repairPeerViewLocked(time.Now())
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, v)
}

func (a *App) repairPeerAction(transport repairPeerTransport) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 1024)
		var form repairPeerForm
		if !readJSON(w, r, &form) {
			a.observeRepairPeer("invalid request")
			return
		}
		if !form.valid() {
			a.observeRepairPeer("invalid action")
			writeError(w, http.StatusBadRequest, errors.New("invalid remote repair action"))
			return
		}
		if form.Action == "host" || form.Action == "helper" {
			a.beginRepairPeer(w, transport, form)
			return
		}
		a.mu.Lock()
		now := time.Now()
		ok := a.changeRepairPeerLocked(a.repairPeer.session, form, now)
		if !ok {
			a.countRepairPeerLocked("action denied")
		}
		v := a.repairPeerViewLocked(now)
		a.mu.Unlock()
		if !ok {
			writeError(w, http.StatusConflict, errors.New("the remote repair action is no longer available"))
			return
		}
		writeJSON(w, http.StatusOK, v)
	}
}

func (a *App) beginRepairPeer(w http.ResponseWriter, transport repairPeerTransport, form repairPeerForm) {
	role, display := "helper", form.Code
	if form.Action == "host" {
		role, display = "host", repairPeerInvite+newPackInvite()
	}
	code, err := canonicalRepairPeerInvite(display)
	if err != nil {
		a.observeRepairPeer("invalid pairing code")
		writeError(w, http.StatusBadRequest, errors.New("enter a valid PSFIX code from the host"))
		return
	}
	catalog, err := liverepair.Load()
	if err != nil {
		a.observeRepairPeer("catalog unavailable")
		writeError(w, http.StatusServiceUnavailable, errors.New("the local repair catalog is unavailable"))
		return
	}
	viewToken, err := newFriendID()
	if err != nil {
		a.observeRepairPeer("local view token unavailable")
		writeError(w, http.StatusServiceUnavailable, errors.New("the remote repair session identifier is unavailable"))
		return
	}
	a.mu.Lock()
	now := time.Now()
	_, host, ready := a.repairPeerHostLocked(now)
	if a.sessionParent == nil || a.sessionParent.Err() != nil || a.repairPeer.busy || role == "host" && !ready {
		a.countRepairPeerLocked("start denied")
		a.mu.Unlock()
		writeError(w, http.StatusConflict, errors.New("the host game is unverified or another remote repair session is open"))
		return
	}
	phase := "connecting"
	if role == "host" {
		phase = "offering"
	}
	ctx, cancel := context.WithTimeout(a.sessionParent, repairPeerDuration)
	s := &repairPeerSession{role: role, phase: phase, viewToken: viewToken, expires: now.Add(repairPeerPairTTL),
		cancel: cancel, catalog: catalog, host: host}
	a.repairPeer.session, a.repairPeer.busy = s, true
	a.countRepairPeerLocked("started " + role)
	v := a.repairPeerViewLocked(now)
	a.mu.Unlock()
	go a.runRepairPeer(ctx, transport, s, code, display)
	writeJSON(w, http.StatusOK, v)
}

func canonicalRepairPeerInvite(input string) (string, error) {
	upper := strings.ToUpper(strings.TrimSpace(input))
	code, ok := strings.CutPrefix(upper, repairPeerInvite)
	if !ok {
		return "", errPackInviteInvalid
	}
	return canonicalPackInvite(code)
}

func (a *App) changeRepairPeerLocked(s *repairPeerSession, form repairPeerForm, now time.Time) bool {
	receipt, ok := a.repairPeerCurrentLocked(s, now)
	if !ok || s.viewToken == "" || s.viewToken != form.Session {
		return false
	}
	a.refreshRepairPeerRequestLocked(s, now)
	switch form.Action {
	case "revoke":
		a.endRepairPeerLocked(s, "revoked")
		return true
	case "verify":
		if s.phase != "verify" || s.proof == "" || s.proof != form.Proof || s.confirmed {
			return false
		}
		s.confirmed, s.proof, s.phrase = true, "", ""
		a.countRepairPeerLocked("verified " + s.role)
		a.pairRepairPeerLocked(s, now)
		return true
	}
	if s.phase != "paired" || s.epoch == 0 || form.Epoch != s.epoch {
		return false
	}
	switch form.Action {
	case "inspect", "withdraw", "restore":
		if s.role != "helper" || s.request != nil || s.lastID >= repairPeerMaxID {
			return false
		}
		op := repairPeerOperation{ID: strconv.FormatUint(s.lastID+1, 10), Operation: form.Action,
			Repair: form.Repair, Revision: form.Revision,
			ExpiresAt: min(s.expires.Unix(), now.Add(repairPeerRequestTTL).Unix())}
		if op.changesGame() {
			op.ExpiresAt = min(op.ExpiresAt, s.expires.Add(-repairPeerResultWait).Unix())
		}
		if !op.valid(s.catalog) || op.ExpiresAt <= now.Unix() {
			return false
		}
		s.lastID++
		s.request, s.result = &repairPeerRequest{repairPeerOperation: op, State: "waiting"}, nil
		a.countRepairPeerLocked("request queued")
		return true
	case "approve", "decline":
		if s.role != "host" || s.request == nil || s.request.ID != form.Request ||
			s.request.Proof == "" || s.request.Proof != form.Proof || s.request.State != "waiting" || s.command != "" {
			return false
		}
		if form.Action == "decline" {
			a.finishRepairPeerRequestLocked(s, "declined")
		} else {
			a.approveRepairPeerLocked(s, receipt)
		}
		return true
	}
	return false
}
