package desktop

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"planetcrafter-player-sync/internal/assistant"
)

func (a *App) getAssistant(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	a.syncAssistantScopeLocked()
	view := a.assistantViewLocked("")
	a.mu.Unlock()
	writeAssistantJSON(w, http.StatusOK, view)
}

func writeAssistantJSON(w http.ResponseWriter, status int, view assistantView) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	encoder := json.NewEncoder(w)
	encoder.SetEscapeHTML(false)
	_ = encoder.Encode(view)
}

func (a *App) postAssistant(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var form struct {
		Enabled   *bool                        `json:"enabled"`
		Question  string                       `json:"question"`
		Apply     string                       `json:"apply"`
		Proposal  string                       `json:"proposal"`
		Name      string                       `json:"name"`
		Clear     bool                         `json:"clear"`
		Inventory *assistantInventorySelection `json:"inventory"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	actionCount := 0
	for _, selected := range []bool{form.Enabled != nil, form.Question != "", form.Apply != "", form.Clear} {
		if selected {
			actionCount++
		}
	}
	name := strings.TrimSpace(form.Name)
	question := assistantText(form.Question, assistantQuestionLimit)
	requiresName := form.Apply == assistant.ActionDraftProfile || form.Apply == assistant.ActionCloneProfile
	if actionCount != 1 || len(form.Question) > assistantQuestionLimit ||
		(form.Question != "" && question == "") || (form.Apply != "" && len(form.Proposal) != 32) ||
		(form.Apply == "" && form.Proposal != "") || (!requiresName && form.Name != "") ||
		(requiresName && (name == "" || len(name) > 64 || !validPackText(name, false))) ||
		(form.Inventory != nil && (question == "" || !form.Inventory.valid())) {
		writeError(w, http.StatusBadRequest, errors.New("Choose an Assistant action or enter a question within the length limit."))
		return
	}
	if form.Enabled != nil {
		a.setAssistantEnabled(w, *form.Enabled)
		return
	}
	a.mu.Lock()
	a.syncAssistantScopeLocked()
	t := &a.assistant.desktop
	var err error
	status := http.StatusAccepted
	switch {
	case form.Clear:
		a.clearAssistantThreadLocked(t)
		status = http.StatusOK
	case form.Apply != "":
		p := t.proposal
		if p.id != form.Proposal || p.action != form.Apply ||
			(p.action == assistant.ActionDraftProfile && p.draft == nil) ||
			(p.action == assistant.ActionCloneProfile && p.clone == nil) {
			a.assistantEventLocked("stale proposals rejected", "warn", "The Assistant declined an expired local action proposal.")
			err = errors.New("The Assistant proposal changed or expired. Ask for a new review.")
		} else {
			err = a.startAssistantLocked("", "", assistant.Evidence{}, nil, nil, p, name)
		}
	default:
		var evidence assistant.Evidence
		if t.evidence != nil {
			evidence = *t.evidence
		}
		err = a.startAssistantLocked("", question, evidence, nil, form.Inventory, assistantProposal{}, "")
	}
	view := a.assistantViewLocked("")
	a.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeAssistantJSON(w, status, view)
}

func (a *App) setAssistantEnabled(w http.ResponseWriter, enabled bool) {
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	current := a.config
	available := a.assistantServiceAllowed(current.Server)
	a.mu.Unlock()
	if enabled && !available {
		writeError(w, http.StatusConflict, errors.New("This Player Sync service is unavailable for AI requests."))
		return
	}
	if enabled != current.Assistant {
		current.Assistant = enabled
		if err := a.save(current); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		a.mu.Lock()
		a.config.Assistant = enabled
		a.resetAssistantLocked()
		a.counters["Assistant consent changes"]++
		a.mu.Unlock()
	}
	a.getAssistant(w, nil)
}

func (a *App) bridgeAssistant(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var form struct {
		Session  string `json:"session"`
		Question string `json:"question,omitempty"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	question := assistantText(form.Question, assistantQuestionLimit)
	if !bindingSessionID.MatchString(form.Session) || len(form.Question) > assistantQuestionLimit ||
		(form.Question != "" && question == "") {
		writeError(w, http.StatusBadRequest, errors.New("The Assistant needs a valid game session and a question within the length limit."))
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	session, err := a.activeBoundGameSession(r.Context(), a.assistantServiceAllowed)
	if err != nil || session.Session != form.Session {
		a.flag("Assistant bridge sessions rejected", "warn", "The Assistant rejected an in-game request for an unverified session.")
		writeError(w, http.StatusConflict, errors.New("The game session changed. Reopen the Assistant in F7."))
		return
	}
	a.mu.Lock()
	a.syncAssistantScopeLocked()
	a.bindAssistantGameLocked(session.Session)
	a.counters["Assistant bridge sessions verified"]++
	status := http.StatusOK
	if question != "" {
		var evidence assistant.Evidence
		if t := &a.assistant.game; t.evidence != nil {
			evidence = *t.evidence
		}
		err = a.startAssistantLocked(session.Session, question, evidence, nil, nil, assistantProposal{}, "")
		status = http.StatusAccepted
	}
	view := a.assistantViewLocked(session.Session)
	a.mu.Unlock()
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeAssistantJSON(w, status, view)
}

func (a *App) bindAssistantGameLocked(session string) {
	if a.assistant.gameSession != session {
		a.endAssistantGameLocked()
		a.assistant.gameSession = session
	}
}

// The report route already verifies explicit consent for this game session.
// The separate Assistant setting governs inference. Only a short exception
// class is retained. Report text, log excerpts, and identifiers stay local.
func (a *App) observeAssistantGameError(session, summary string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncAssistantScopeLocked()
	if !a.config.Assistant || !a.assistantServiceAllowed(a.config.Server) {
		return
	}
	a.bindAssistantGameLocked(session)
	class := assistantException.FindString(summary)
	if class == "" {
		class = "Unknown"
	}
	if a.assistant.gameErrors[class] {
		a.counters["Assistant repeated game errors"]++
		return
	}
	if len(a.assistant.gameErrors) >= assistantPackageLimit {
		a.counters["Assistant additional game error classes omitted"]++
		return
	}
	if a.assistant.gameErrors == nil {
		a.assistant.gameErrors = make(map[string]bool)
	}
	a.assistant.gameErrors[class] = true
	e := assistant.Evidence{Kind: "game_error", Manager: a.assistant.scope.manager, ErrorClass: class}
	if err := a.startAssistantLocked(session, "What should I check first for this game error?", e, nil, nil, assistantProposal{}, ""); err != nil {
		a.assistantEventLocked("automatic analyses dropped", "warn", "The Assistant could not queue automatic analysis of this game error.")
	} else {
		a.counters["Assistant game errors queued"]++
	}
}
