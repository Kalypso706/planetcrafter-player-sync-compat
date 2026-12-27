package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"runtime"
	"time"
)

const (
	workflowIdleTimeout = 3 * time.Minute
	workflowMaxDuration = 10 * time.Minute
	workflowQueueSize   = 8
	workflowStepLimit   = 24
	workflowHourlyLimit = 12
)

type workflowRole string

const (
	workflowHost  workflowRole = "host"
	workflowGuest workflowRole = "guest"
)

type workflowMark struct {
	role    workflowRole
	code    string
	outcome string
}

// Only these compiled-in events can enter a report. Messages and values
// from Steam, providers, and the bridge stay local.
var workflowMarks = map[string]workflowMark{
	"Host launch checking":                                    {workflowHost, "host_check", ""},
	"Host launch starting":                                    {workflowHost, "host_launch", ""},
	"Host launch verifying":                                   {workflowHost, "host_verify", ""},
	"Host launch ready":                                       {workflowHost, "host_ready", ""},
	"Host launch hosting":                                     {workflowHost, "host_online", "hosting"},
	"Host launch failed":                                      {workflowHost, "host_launch_failed", "failed"},
	"Host launch unverified":                                  {workflowHost, "host_bridge_unverified", "unresolved"},
	"Steam host peers automatically authorized":               {workflowHost, "host_peer_authorized", ""},
	"Temporary session Steam host inventory blocked":          {workflowHost, "host_inventory_blocked", "failed"},
	"Temporary session Steam host proof blocked":              {workflowHost, "host_proof_blocked", "failed"},
	"Temporary session Steam host inventory changed":          {workflowHost, "host_inventory_changed", "failed"},
	"Temporary session Steam host inventory planned":          {workflowHost, "host_inventory_planned", ""},
	"Temporary session Steam offer queued":                    {workflowHost, "host_offer_queued", "offer_queued"},
	"Steam invitation guest refusal":                          {workflowHost, "host_observed_refusal", "refused"},
	"Steam launch requests observed":                          {workflowGuest, "steam_invite", ""},
	"Steam launch hints confirmation":                         {workflowGuest, "steam_confirmation", ""},
	"Steam launch prompt responses observed":                  {workflowGuest, "steam_confirmed", ""},
	"Steam guest preflight ready":                             {workflowGuest, "steam_route_ready", ""},
	"Steam guest preflight enabled":                           {workflowGuest, "steam_route_enabled", ""},
	"Steam guest preflight disabled":                          {workflowGuest, "steam_route_disabled", ""},
	"Steam launch hints bridge_verified":                      {workflowGuest, "bridge_verified", ""},
	"Steam launch hints host_proof":                           {workflowGuest, "host_proof_verified", ""},
	"Steam launch hints joining":                              {workflowGuest, "join_started", ""},
	"Steam launch hints expired":                              {workflowGuest, "invite_not_verified", "expired"},
	"Steam launch hints failed":                               {workflowGuest, "invite_failed", "failed"},
	"Temporary session received":                              {workflowGuest, "bridge_invite", ""},
	"Temporary session guest retry received":                  {workflowGuest, "bridge_invite_retry", ""},
	"Temporary session prepared guest runtime adopted":        {workflowGuest, "bridge_invite_prepared", ""},
	"Temporary session offer accepted":                        {workflowGuest, "sync_offer_accepted", ""},
	"Temporary session host proof accepted":                   {workflowGuest, "host_proof_accepted", ""},
	"Temporary session Steam guest file blocked":              {workflowGuest, "mod_file_blocked", "failed"},
	"Temporary session Steam guest files verified":            {workflowGuest, "mod_files_verified", ""},
	"Temporary session game returned to menu without joining": {workflowGuest, "returned_to_menu", "failed"},
	"Temporary session invitation wait expired":               {workflowGuest, "invitation_wait_expired", "expired"},
	"Temporary session invitation scope ended":                {workflowGuest, "invitation_scope_ended", "unresolved"},
	"Temporary session Steam guest needs host profile":        {workflowGuest, "mod_file_blocked", "failed"},
	"Temporary session prepared guest runtime reused":         {workflowGuest, "prepared_runtime_reused", ""},
	"Temporary session required sharing unavailable":          {workflowGuest, "sharing_unavailable", "failed"},
	"Temporary session peer upgrade required":                 {workflowGuest, "peer_upgrade_required", "failed"},
	"Temporary session guest admitted":                        {workflowGuest, "world_entered", "admitted"},
	"Temporary session guest disconnected":                    {workflowGuest, "world_disconnected", "disconnected"},

	// Keep evidence, intent, process exit and actual admission separate.
	// The local lease and settings values never enter a workflow report.
	"Temporary session Steam running guest reused":                       {workflowGuest, "running_game_reused", ""},
	"Temporary session Steam retained guest runtime reused":              {workflowGuest, "retained_game_reused", ""},
	"Temporary session Steam running guest plugin difference":            {workflowGuest, "plugin_mismatch", ""},
	"Temporary session Steam running guest gameplay settings difference": {workflowGuest, "settings_mismatch", ""},
	"Temporary session Steam running guest asset difference":             {workflowGuest, "asset_mismatch", ""},
	"Temporary session Steam running guest inventory unavailable":        {workflowGuest, "inventory_unavailable", "unresolved"},
	"Temporary session Steam running guest deployment unverified":        {workflowGuest, "deployment_unverified", "unresolved"},
	"Temporary session Steam running guest evidence recovered":           {workflowGuest, "inventory_recovered", ""},
	"Temporary session Steam guest startup inventory wait started":       {workflowGuest, "startup_inventory_wait", ""},
	"Temporary session Steam guest startup inventory wait completed":     {workflowGuest, "startup_inventory_wait_over", ""},
	"Temporary session Steam guest startup inventory wait interrupted":   {workflowGuest, "startup_inventory_interrupted", "unresolved"},
	"Temporary session Steam guest startup inventory wait expired":       {workflowGuest, "startup_inventory_expired", "expired"},
	"Temporary session Steam guest temporary settings waiting for menu":  {workflowGuest, "session_settings_waiting_menu", ""},
	"Temporary session Steam guest temporary settings offered":           {workflowGuest, "session_settings_offered", ""},
	"Temporary session Steam guest temporary settings verified":          {workflowGuest, "session_settings_verified", ""},
	"Temporary session Steam guest temporary settings unavailable":       {workflowGuest, "session_settings_unavailable", ""},
	"Steam guest invitations superseded by connected world":              {workflowGuest, "independent_world", "superseded"},
	"Temporary session cancelled":                                        {workflowGuest, "invitation_cancelled", "superseded"},
}

type workflowStep struct {
	Code      string `json:"code"`
	ElapsedMS int64  `json:"elapsed_ms"`
	Count     int    `json:"count"`
}

// Keep only stage and classification in the uploaded workflow. The reviewed
// settings owner and file details stay in the local verification events.
func workflowSettingsFailureCode(err error, launched bool) string {
	stage := "staged_"
	if launched {
		stage = "runtime_"
	}
	switch {
	case errors.Is(err, errSessionGameplayChanged):
		return stage + "settings_changed"
	case errors.Is(err, errSessionStagedSettingsChanged), errors.Is(err, errSessionDiagnosticSettingsChange):
		return "staged_local_settings_changed"
	case errors.Is(err, errSessionSettingsUnreadable):
		return stage + "settings_unreadable"
	case errors.Is(err, errSessionSettingsUnstable):
		return stage + "settings_unstable"
	case errors.Is(err, errSessionSettingsMalformed):
		return stage + "settings_malformed"
	default:
		return ""
	}
}

type workflowTransfer struct {
	CacheHits     int   `json:"cache_hits"`
	DownloadBytes int64 `json:"download_bytes"`
}

// Workflow permission covers desktop stages only. In-game evidence has its
// own consent check and must never be inferred from an absent bridge.
type workflowFailure struct {
	Stage    string `json:"stage"`
	First    int64  `json:"first_at"`
	Last     int64  `json:"last_at"`
	Count    int    `json:"count"`
	Evidence string `json:"evidence"`
}

type workflowTimeline struct {
	Role     workflowRole      `json:"role"`
	Manager  string            `json:"manager"`
	Outcome  string            `json:"outcome"`
	Steps    []workflowStep    `json:"steps"`
	Transfer *workflowTransfer `json:"transfer,omitempty"`
	Failure  *workflowFailure  `json:"first_failure,omitempty"`
	started  time.Time
	latest   time.Time
}

func (r *workflowTimeline) noteFailure(stage string, now time.Time) {
	if r.Failure == nil {
		r.Failure = &workflowFailure{Stage: stage, First: now.Unix(), Evidence: "desktop_only"}
	}
	if r.Failure.Stage == stage {
		r.Failure.Count = min(1000000, r.Failure.Count+1)
		r.Failure.Last = max(r.Failure.First, now.Unix())
	}
}

type workflowScope struct {
	root, manager, server string
}

// The app mutex guards capture, queued work, and cancellation. The worker
// encodes the report and calls the service outside the mutex.
type workflowReporter struct {
	active     map[workflowRole]*workflowTimeline
	queue      []workflowTimeline
	scope      workflowScope
	cancel     context.CancelFunc
	generation uint64
	sentAt     []time.Time
}

func (a *App) workflowScopeLocked() workflowScope {
	return workflowScope{a.config.Root, selectedManager(a.config, a.config.Root), a.config.Server}
}

func (a *App) workflowAvailableLocked() bool {
	return a.allowGameSend != nil && a.allowGameSend(a.config.Server)
}

func (a *App) invalidateWorkflowReportsLocked() {
	r := &a.workflow
	n := len(r.active) + len(r.queue)
	if r.cancel != nil {
		r.cancel()
		r.cancel = nil
		n++
	}
	if n != 0 {
		a.counters["Workflow reports discarded"] += uint64(n)
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Pending workflow reports were discarded after reporting settings or installation changed."})
	}
	r.active, r.queue = nil, nil
	r.scope = a.workflowScopeLocked()
	r.generation++
}

func (a *App) workflowCaptureLocked(counter string, now time.Time) {
	if mark, ok := workflowMarks[counter]; ok {
		a.workflowMarkLocked(mark, nil, now)
	}
}

func (a *App) capturePreparationWorkflowLocked(role, phase string, now time.Time) {
	mark := workflowMark{role: workflowRole(role)}
	if mark.role != workflowHost && mark.role != workflowGuest {
		return
	}
	switch phase {
	case "scanning", "reviewing":
		mark.code = "preparing_session"
	case "publishing":
		mark.code = "publishing_offer"
	case "preparing":
		mark.code = "preparing_mods"
	case "launching":
		mark.code = "launching_prepared_game"
	case "hostReady", "guestReady":
		mark.code, mark.outcome = "preparation_ready", "prepared"
	case "failed", "expired", "canceled":
		mark.code, mark.outcome = "preparation_"+phase, phase
	default:
		return
	}
	a.workflowMarkLocked(mark, nil, now)
}

func (a *App) workflowMarkLocked(mark workflowMark, transfer *workflowTransfer, now time.Time) {
	if !a.config.WorkflowReports || !a.workflowAvailableLocked() {
		return
	}
	r := &a.workflow
	if a.workflowScopeLocked() != r.scope {
		a.invalidateWorkflowReportsLocked()
	}
	a.expireWorkflowTimelinesLocked(now)
	if r.active == nil {
		r.active = make(map[workflowRole]*workflowTimeline)
	}
	report := r.active[mark.role]
	if report != nil && mark.code == "steam_invite" {
		a.finishWorkflowLocked(mark.role, "superseded", now)
		report = nil
	}
	if report == nil {
		report = &workflowTimeline{Role: mark.role, Manager: r.scope.manager, started: now}
		r.active[mark.role] = report
	}
	report.latest = now
	a.counters["Workflow events captured"]++
	switch mark.code {
	case "host_loaded_mismatch", "session_settings_unavailable", "restart_upgrade_needed":
		report.noteFailure(mark.code, now)
	}
	if transfer != nil {
		report.Transfer = transfer
	}
	steps := report.Steps
	switch {
	case len(steps) > 0 && steps[len(steps)-1].Code == mark.code:
		steps[len(steps)-1].Count = min(1000, steps[len(steps)-1].Count+1)
		a.counters["Workflow events coalesced"]++
	case len(steps) < workflowStepLimit:
		report.Steps = append(steps, workflowStep{mark.code, max(0, now.Sub(report.started).Milliseconds()), 1})
	case mark.outcome != "":
		steps[len(steps)-1] = workflowStep{mark.code, max(0, now.Sub(report.started).Milliseconds()), 1}
		a.counters["Workflow events omitted"]++
	default:
		a.counters["Workflow events omitted"]++
	}
	if mark.outcome != "" {
		a.finishWorkflowLocked(mark.role, mark.outcome, now)
	}
}

func (a *App) expireWorkflowTimelinesLocked(now time.Time) {
	for _, role := range []workflowRole{workflowHost, workflowGuest} {
		if report := a.workflow.active[role]; report != nil &&
			(now.Sub(report.latest) >= workflowIdleTimeout || now.Sub(report.started) >= workflowMaxDuration) {
			a.counters["Workflow timelines timed out"]++
			a.finishWorkflowLocked(role, "unresolved", now)
		}
	}
}

func (a *App) finishWorkflowLocked(role workflowRole, outcome string, now time.Time) {
	r := &a.workflow
	report := r.active[role]
	delete(r.active, role)
	if len(r.queue) >= workflowQueueSize {
		a.counters["Workflow reports queue full"]++
		a.record(event{now.UTC(), "warn", "Player Sync", "A workflow report was dropped because the queue is full."})
		return
	}
	report.Outcome = outcome
	switch outcome {
	case "failed", "expired", "unresolved", "refused":
		if report.Failure == nil && len(report.Steps) > 0 {
			report.noteFailure(report.Steps[len(report.Steps)-1].Code, now)
		}
		if report.Failure != nil {
			a.counters["Workflow desktop failure summaries"]++
		}
	default:
		// A later verified match can resolve a partial startup inventory.
		report.Failure = nil
	}
	r.queue = append(r.queue, *report)
	a.counters["Workflow reports queued"]++
	if outcome == "unresolved" || outcome == "expired" || outcome == "superseded" {
		a.record(event{now.UTC(), "info", "Player Sync", "A workflow timeline ended before the session outcome was confirmed."})
	}
}

func (a *App) setWorkflowReports(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Enabled *bool `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, errors.New("choose whether to share workflow diagnostics"))
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	c, allowed := a.config, a.workflowAvailableLocked()
	a.mu.Unlock()
	if *req.Enabled && !allowed {
		writeError(w, http.StatusConflict, errors.New("workflow diagnostics require the official Player Sync service"))
		return
	}
	if c.WorkflowReports != *req.Enabled {
		c.WorkflowReports = *req.Enabled
		if err := a.save(c); err != nil {
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		a.mu.Lock()
		a.config.WorkflowReports = c.WorkflowReports
		a.invalidateWorkflowReportsLocked()
		a.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, result{OK: true})
}

func (a *App) watchWorkflowReports(ctx context.Context) {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			a.mu.Lock()
			a.invalidateWorkflowReportsLocked()
			a.mu.Unlock()
			return
		case now := <-tick.C:
			a.dispatchWorkflowReport(ctx, now)
		}
	}
}

func (a *App) dispatchWorkflowReport(parent context.Context, now time.Time) {
	a.mu.Lock()
	r := &a.workflow
	if a.workflowScopeLocked() != r.scope && (len(r.active) > 0 || len(r.queue) > 0) {
		a.invalidateWorkflowReportsLocked()
	}
	a.expireWorkflowTimelinesLocked(now)
	if parent.Err() != nil || !a.config.WorkflowReports || !a.workflowAvailableLocked() || len(r.queue) == 0 {
		a.mu.Unlock()
		return
	}
	report := r.queue[0]
	r.queue[0] = workflowTimeline{}
	r.queue = r.queue[1:]
	for len(r.sentAt) != 0 && now.Sub(r.sentAt[0]) >= time.Hour {
		r.sentAt = r.sentAt[1:]
	}
	if len(r.sentAt) >= workflowHourlyLimit {
		a.counters["Workflow reports rate limited locally"]++
		a.record(event{now.UTC(), "warn", "Player Sync", "A workflow report was dropped at the hourly submission limit."})
		a.mu.Unlock()
		return
	}
	r.sentAt = append(r.sentAt, now)
	ctx, cancel := context.WithCancel(parent)
	r.cancel = cancel
	server, generation := r.scope.server, r.generation
	a.mu.Unlock()
	defer cancel()

	err := a.deliverWorkflowReport(ctx, server, report)
	a.mu.Lock()
	defer a.mu.Unlock()
	if generation != r.generation {
		return
	}
	r.cancel = nil
	if err != nil {
		a.counters["Workflow reports unconfirmed"]++
		a.record(event{time.Now().UTC(), "warn", "Player Sync", "The service did not confirm a workflow report."})
		return
	}
	a.counters["Workflow reports acknowledged"]++
	a.record(event{time.Now().UTC(), "info", "Player Sync", "The service acknowledged a multiplayer workflow report."})
}

func (a *App) deliverWorkflowReport(ctx context.Context, server string, report workflowTimeline) error {
	log, err := json.Marshal(struct {
		Schema   int    `json:"schema"`
		Version  string `json:"version"`
		Platform string `json:"platform"`
		workflowTimeline
	}{1, DesktopVersion, runtime.GOOS, report})
	if err != nil {
		return err
	}
	data, err := json.Marshal(map[string]string{
		"kind": "bug", "mod": "Player Sync workflow",
		"summary": "Multiplayer workflow " + string(report.Role) + " " + report.Outcome,
		"log":     string(log),
	})
	if err != nil {
		return err
	}
	var token [16]byte
	if _, err := rand.Read(token[:]); err != nil {
		return err
	}
	id := hex.EncodeToString(token[:])
	for attempt := 0; attempt < 2; attempt++ {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		request, cancel := context.WithTimeout(ctx, 8*time.Second)
		_, err = a.sendReport(request, server, data, id)
		cancel()
		var status reportHTTPError
		if err == nil || attempt == 1 ||
			(errors.As(err, &status) && status.code < 500 && status.code != http.StatusTooManyRequests) {
			return err
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
			a.mu.Lock()
			a.counters["Workflow report retries"]++
			a.mu.Unlock()
		}
	}
	return err
}
