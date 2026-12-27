package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"planetcrafter-player-sync/internal/assistant"
)

const (
	assistantQuestionLimit = 1200
	assistantTextLimit     = 2400
	assistantMessageLimit  = 8
	assistantPackageLimit  = 16
	assistantTimeout       = 35 * time.Second
)

var (
	assistantSensitive = regexp.MustCompile(`(?i)\b(?:S2-[a-z0-9_+=/-]{8,}|[a-z0-9+_-]{28,}|[0-9]{15,})\b|(?:[a-z]:[\\/]|\\\\|/)[^\s"'<>]{2,}`)
	assistantPackageID = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,79}$`)
	assistantException = regexp.MustCompile(`\b(?:[A-Z][a-zA-Z0-9]{0,47}Exception|Exception)\b`)
)

type assistantView struct {
	Available bool                `json:"available"`
	Enabled   bool                `json:"enabled"`
	Busy      bool                `json:"busy"`
	Messages  []assistant.Message `json:"messages"`
	Evidence  *assistant.Evidence `json:"evidence,omitempty"`
	Action    string              `json:"action,omitempty"`
	Proposal  string              `json:"proposal,omitempty"`
	Draft     *assistant.Draft    `json:"draft,omitempty"`
	Clone     *assistantCloneView `json:"clone,omitempty"`
	Error     string              `json:"error,omitempty"`
}

type assistantScope struct {
	root, manager, server, origin string
}

type assistantProposal struct {
	id, action, revision string
	draft                *assistant.Draft
	clone                *assistantCloneSource
	reviewed             map[string]string
}

type assistantThread struct {
	messages []assistant.Message
	evidence *assistant.Evidence
	proposal assistantProposal
	err      string
	job      *assistantJob
}

// All state is guarded by App.mu. A job has exactly one goroutine and
// owns its context plus immutable input snapshots.
type assistantState struct {
	scope       assistantScope
	desktop     assistantThread
	game        assistantThread
	gameSession string
	gameErrors  map[string]bool
	active      int
}

type assistantJob struct {
	ctx       context.Context
	cancel    context.CancelFunc
	scope     assistantScope
	session   string
	question  string
	history   []assistant.Message
	evidence  assistant.Evidence
	inventory *assistantHostInventory
	selection *assistantInventorySelection
	proposal  assistantProposal
	name      string
	owner     string
}

func assistantText(s string, limit int) string {
	s = assistantSensitive.ReplaceAllString(redact(s), "<redacted>")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, s)
	if len(s) > limit {
		s = s[:limit]
		for len(s) > 0 && !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return strings.TrimSpace(s)
}

func (a *App) assistantServiceAllowed(server string) bool {
	return assistantServiceOrigin(server) != ""
}

func assistantServiceOrigin(server string) string {
	if dev := os.Getenv("PLAYER_SYNC_ASSISTANT_DEV_ORIGIN"); dev != "" {
		return assistantDevelopmentOrigin(dev)
	}
	if os.Getenv("PLAYER_SYNC_ASSISTANT_DEVELOPMENT") == "1" {
		return assistantDevelopmentOrigin(server)
	}
	return ""
}

func assistantDevelopmentOrigin(server string) string {
	u, err := url.Parse(server)
	if err != nil || u.Scheme != "http" || u.User != nil || u.Hostname() != "127.0.0.1" ||
		u.Port() == "" || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || u.RawPath != "" ||
		(u.Path != "" && u.Path != "/") {
		return ""
	}
	return "http://" + u.Host
}

func (a *App) assistantScopeLocked() assistantScope {
	return assistantScope{
		root: a.config.Root, manager: selectedManager(a.config, a.config.Root),
		server: a.config.Server, origin: assistantServiceOrigin(a.config.Server),
	}
}

func (a *App) assistantEventLocked(counter, level, message string) {
	a.counters["Assistant "+counter]++
	a.record(event{time.Now().UTC(), level, "Player Sync", message})
}

func (a *App) syncAssistantScopeLocked() {
	current := a.assistantScopeLocked()
	if a.assistant.scope != current {
		a.resetAssistantLocked()
		a.assistant.scope = current
	}
}

func (a *App) clearAssistantThreadLocked(t *assistantThread) {
	if t.job != nil {
		t.job.cancel()
		a.assistantEventLocked("jobs canceled", "info", "An Assistant request was canceled after its local scope changed.")
	}
	*t = assistantThread{}
}

func (a *App) endAssistantGameLocked() {
	a.clearAssistantThreadLocked(&a.assistant.game)
	a.assistant.gameSession, a.assistant.gameErrors = "", nil
}

func (a *App) resetAssistantLocked() {
	a.clearAssistantThreadLocked(&a.assistant.desktop)
	a.endAssistantGameLocked()
}

func (a *App) assistantThreadLocked(session string) *assistantThread {
	if session != "" {
		return &a.assistant.game
	}
	return &a.assistant.desktop
}

func (a *App) assistantViewLocked(session string) assistantView {
	t := a.assistantThreadLocked(session)
	available := a.assistantServiceAllowed(a.config.Server)
	v := assistantView{
		Available: available, Enabled: a.config.Assistant, Busy: t.job != nil,
		Messages: append([]assistant.Message{}, t.messages...), Evidence: t.evidence,
		Action: t.proposal.action, Proposal: t.proposal.id, Draft: t.proposal.draft, Error: t.err,
	}
	if session != "" {
		v.Evidence = nil // The game shows the conversation. Keep evidence snapshots in the desktop.
	} else if t.proposal.clone != nil {
		v.Clone = &t.proposal.clone.view
	}
	return v
}

func appendAssistantMessage(t *assistantThread, role, body string) {
	t.messages = append(t.messages, assistant.Message{Role: role, Text: body})
	if len(t.messages) > assistantMessageLimit {
		t.messages = slices.Clone(t.messages[len(t.messages)-assistantMessageLimit:])
	}
}

func (a *App) startAssistantLocked(session, question string, evidence assistant.Evidence, inventory *assistantHostInventory, selection *assistantInventorySelection, proposal assistantProposal, name string) error {
	a.syncAssistantScopeLocked()
	t := a.assistantThreadLocked(session)
	if !a.config.Assistant || !a.assistantServiceAllowed(a.config.Server) {
		return errors.New("Enable the Assistant in Player Sync before sending a question.")
	}
	if t.job != nil || a.assistant.active >= 2 {
		a.assistantEventLocked("busy requests rejected", "warn", "The Assistant declined a request because its background work is busy.")
		return errors.New("The Assistant is busy. Wait for the current request to finish.")
	}
	if a.sessionParent == nil || a.sessionParent.Err() != nil {
		return errors.New("The Assistant worker is unavailable.")
	}
	ctx, cancel := context.WithTimeout(a.sessionParent, assistantTimeout)
	job := &assistantJob{
		ctx: ctx, cancel: cancel, scope: a.assistant.scope, session: session,
		question: question, evidence: evidence, inventory: inventory, selection: selection, proposal: proposal, name: name,
		history: slices.Clone(t.messages), owner: a.config.F7Owners[a.config.Root][bridgeID],
	}
	t.job, t.proposal, t.err = job, assistantProposal{}, ""
	if question != "" {
		appendAssistantMessage(t, "user", question)
	}
	a.assistant.active++
	a.counters["Assistant requests started"]++
	go a.runAssistant(job)
	return nil
}

func (a *App) assistantStillCurrentLocked(j *assistantJob) bool {
	return a.config.Assistant && a.assistantScopeLocked() == j.scope &&
		a.assistantThreadLocked(j.session).job == j &&
		(j.session == "" || (a.assistant.gameSession == j.session && !a.bindingRetiredLocked(j.session)))
}

func (a *App) runAssistant(j *assistantJob) {
	defer j.cancel()
	var reply assistant.Response
	var revision string
	var reviewed map[string]string
	var clones map[string]assistantCloneSource
	var err error
	switch j.proposal.action {
	case assistant.ActionCheckDependencies:
		reply.Answer, err = a.checkAssistantDependencies(j)
	case assistant.ActionDraftProfile:
		reply.Answer, err = a.assistantDraft(j.ctx, j.scope.root, j.scope.manager, j.proposal.revision,
			j.name, j.proposal.draft.Include, j.proposal.draft.Exclude, j.proposal.reviewed)
	case assistant.ActionCloneProfile:
		reply.Answer, err = a.applyAssistantInventoryClone(j)
	default:
		j.evidence.Inventory, j.evidence.InventoryCount, j.evidence.InventoryComparison = nil, 0, nil
		if j.selection == nil {
			j.evidence, revision, reviewed = a.assistantEvidence(j)
		} else {
			j.evidence = assistant.Evidence{Kind: "chat"}
		}
		if j.session == "" && j.inventory == nil {
			clones, err = a.reviewAssistantInventory(j.ctx, j.selection, &j.evidence)
		}
		if err == nil {
			reply, err = a.askAssistant(j)
		}
		if err == nil && revision != "" {
			if _, current, readErr := loadPackLibrary(a.dir); readErr != nil || current != revision {
				err = errors.New("The ModPack changed during analysis. Ask the Assistant to review it again.")
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.assistant.active--
	if !a.assistantStillCurrentLocked(j) {
		a.assistantEventLocked("stale results", "info", "The Assistant discarded a response for an expired session or selection.")
		return
	}
	t := a.assistantThreadLocked(j.session)
	t.job = nil
	if j.evidence.Kind != "" {
		t.evidence = &j.evidence
	}
	if err != nil {
		t.err = assistantText(err.Error(), assistantTextLimit)
		a.assistantEventLocked("unresolved requests", "warn", "An Assistant request ended without a verified result.")
		return
	}
	text := assistantText(reply.Answer, assistantTextLimit)
	if text == "" {
		t.err = "The Assistant returned no answer."
		a.assistantEventLocked("unresolved requests", "warn", "The Assistant returned no usable answer.")
		return
	}
	appendAssistantMessage(t, "assistant", text)
	a.counters["Assistant requests completed"]++
	if j.proposal.action != "" {
		a.counters["Assistant approved actions completed"]++
	}
	var clone *assistantCloneSource
	if reply.Action == assistant.ActionCloneProfile && reply.Clone != nil {
		source, exists := clones[reply.Clone.Ref]
		if exists {
			clone = &source
		} else {
			a.assistantEventLocked("unresolved proposals", "warn", "The Assistant returned an unreviewed inventory source.")
		}
	}
	activeProfileProposal := revision != "" && (reply.Action == assistant.ActionCheckDependencies ||
		(reply.Action == assistant.ActionDraftProfile && reply.Draft != nil))
	if j.session == "" && (activeProfileProposal || clone != nil) {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			a.assistantEventLocked("unresolved proposals", "warn", "The Assistant could not create a local proposal.")
			return
		}
		t.proposal = assistantProposal{
			id: hex.EncodeToString(id[:]), action: reply.Action, revision: revision, draft: reply.Draft, reviewed: reviewed, clone: clone,
		}
		a.counters["Assistant proposals "+reply.Action]++
	}
}

func (a *App) askAssistant(j *assistantJob) (assistant.Response, error) {
	var reply assistant.Response
	var body bytes.Buffer
	encoder := json.NewEncoder(&body)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(assistant.Request{Question: j.question, History: j.history, Evidence: j.evidence})
	if err != nil || body.Len() > assistant.MaxRequestBytes {
		return reply, errors.New("The Assistant request exceeded its context limit. Clear the conversation and retry.")
	}
	a.mu.Lock()
	current := a.assistantStillCurrentLocked(j) && a.assistantServiceAllowed(j.scope.server)
	a.mu.Unlock()
	if !current || j.ctx.Err() != nil {
		return reply, errors.New("The Assistant request expired.")
	}
	req, err := http.NewRequestWithContext(j.ctx, http.MethodPost, j.scope.origin+assistant.Path, &body)
	if err != nil {
		return reply, errors.New("The Assistant service address is unavailable.")
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return reply, errors.New("The Assistant service did not respond. Try again.")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return reply, errors.New("The Assistant service is unavailable or has reached its usage limit.")
	}
	response, err := io.ReadAll(io.LimitReader(resp.Body, assistant.MaxResponseBytes+1))
	if err != nil || len(response) > assistant.MaxResponseBytes || json.Unmarshal(response, &reply) != nil {
		return reply, errors.New("The Assistant service returned an invalid response.")
	}
	return reply, nil
}
