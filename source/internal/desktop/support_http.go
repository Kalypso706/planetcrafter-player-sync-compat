package desktop

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"net/http"
	"time"
)

type supportForm struct {
	Action string `json:"action"`
	Code   string `json:"code,omitempty"`
	Step   string `json:"step,omitempty"`
	ID     uint64 `json:"id,omitempty"`
	Phrase string `json:"phrase,omitempty"`
}

func (f supportForm) valid() bool {
	if f.Action == "confirm" {
		return len(f.Phrase) == 9 && f.Code == "" && f.Step == "" && f.ID == 0
	}
	if f.Phrase != "" {
		return false
	}
	switch f.Action {
	case "join":
		return f.Code != "" && len(f.Code) <= 64 && f.Step == "" && f.ID == 0
	case "suggest":
		return f.Code == "" && validSupportStep(f.Step) && f.ID == 0
	case "review", "decline":
		return f.Code == "" && f.Step == "" && f.ID != 0
	case "start", "end":
		return f.Code == "" && f.Step == "" && f.ID == 0
	}
	return false
}

func (a *App) supportStatus(w http.ResponseWriter, _ *http.Request) {
	a.support.mu.Lock()
	v := a.support.session.view(time.Now())
	a.support.mu.Unlock()
	writeJSON(w, http.StatusOK, v)
}

func (a *App) supportAction(transport supportTransport) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, supportWireLimit)
		var form supportForm
		if !readJSON(w, r, &form) {
			a.supportAudit("invalid request")
			return
		}
		if !form.valid() {
			a.supportAudit("invalid action")
			writeError(w, http.StatusBadRequest, errors.New("invalid AI Support action"))
			return
		}
		switch form.Action {
		case "start", "join":
			a.beginSupport(w, transport, form)
		default:
			v, ok := a.changeSupport(form, time.Now())
			if !ok {
				a.supportAudit("action denied")
				writeError(w, http.StatusConflict, errors.New("this support action is no longer available. Refresh the session and try again"))
				return
			}
			a.supportAudit(form.Action)
			writeJSON(w, http.StatusOK, v)
		}
	}
}

func (a *App) beginSupport(w http.ResponseWriter, transport supportTransport, form supportForm) {
	role, displayCode := "helper", ""
	if form.Action == "start" {
		role = "player"
		displayCode = supportInvitePrefix + newPackInvite()
		form.Code = displayCode
	}
	code, err := canonicalSupportInvite(form.Code)
	if err != nil {
		a.supportAudit("invalid invite")
		writeError(w, http.StatusBadRequest, errors.New("enter a valid PSHELP invite from Player Sync"))
		return
	}
	now := time.Now()
	a.support.mu.Lock()
	previous := a.support.session
	if a.support.parent == nil || a.support.parent.Err() != nil ||
		(previous != nil && previous.view(now).Phase != "ended") {
		a.support.mu.Unlock()
		a.supportAudit("start denied")
		writeError(w, http.StatusConflict, errors.New("the monitor is unavailable or a support session is already open"))
		return
	}
	if previous != nil && previous.phase != "ended" {
		previous.end("expired")
	}
	ctx, cancel := context.WithTimeout(a.support.parent, supportTTL)
	s := &supportSession{role: role, phase: "starting", expires: now.Add(supportPairTTL), cancel: cancel}
	if role == "helper" {
		var raw [8]byte
		rand.Read(raw[:])
		s.lastID = binary.LittleEndian.Uint64(raw[:]) & (1<<52 - 1)
	}
	a.support.session = s
	v := s.view(now)
	a.support.mu.Unlock()
	a.supportAudit(form.Action)
	go a.runSupport(ctx, transport, s, code)
	v.Code = displayCode
	writeJSON(w, http.StatusOK, v)
}

func (a *App) changeSupport(form supportForm, now time.Time) (supportView, bool) {
	a.mu.Lock()
	root := a.config.Root
	a.mu.Unlock()
	a.support.mu.Lock()
	defer a.support.mu.Unlock()
	s := a.support.session
	if s == nil || s.phase == "ended" || !now.Before(s.expires) {
		return supportView{}, false
	}
	switch form.Action {
	case "end":
		s.end("closed")
	case "confirm":
		if s.role != "player" || s.phase != "confirm" || form.Phrase != s.phrase {
			return supportView{}, false
		}
		s.phase, s.phrase = "active", ""
	case "suggest":
		if s.role != "helper" || s.phase != "active" || s.peer == nil || s.proposal != nil {
			return supportView{}, false
		}
		s.lastID++
		s.proposal = &supportInstruction{
			supportProposal: supportProposal{ID: s.lastID, Step: form.Step},
			Revision:        s.revision, Expires: min(s.expires.Unix(), now.Add(supportStepTTL).Unix()),
		}
		s.result = nil
	case "review", "decline":
		if s.role != "player" || s.phase != "active" || s.proposal == nil || s.proposal.ID != form.ID ||
			s.proposal.Expires <= now.Unix() || s.proposal.Revision != s.revision || s.root != root {
			return supportView{}, false
		}
		step := s.proposal.Step
		s.proposal = nil
		s.result = &supportResult{ID: form.ID, Outcome: "declined"}
		v := s.view(now)
		if form.Action == "review" {
			s.result = &supportResult{ID: form.ID, Outcome: "reviewed"}
			v.Result, v.ReviewStep = s.result, step
		}
		return v, true
	}
	return s.view(now), true
}
