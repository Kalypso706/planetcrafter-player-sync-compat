package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
)

type gameSessionView struct {
	CSRF                   string `json:"csrf"`
	Session                string `json:"session"`
	Server                 string `json:"server"`
	ModDiagnosticsVersion  int    `json:"modDiagnosticsVersion,omitempty"`
	ModFailureVersion      int    `json:"modFailureVersion,omitempty"`
	GameplayContextVersion int    `json:"gameplayContextVersion,omitempty"`
	DroneCargoVersion      int    `json:"droneCargoVersion,omitempty"`
	RuntimeChangesVersion  int    `json:"runtimeChangesVersion,omitempty"`
	runtimeRoot            string
}

type gameErrorForm struct {
	ID              string                `json:"id"`
	Session         string                `json:"session"`
	Server          string                `json:"server"`
	Mod             string                `json:"mod"`
	Summary         string                `json:"summary"`
	Consent         bool                  `json:"consent"`
	ModDiagnostics  *modDiagnosticsReport `json:"modDiagnostics,omitempty"`
	GameplayContext gameplayContextField  `json:"gameplayContext,omitzero"`
}

const gameReportOperationLimit = 256

type gameReportOperation struct {
	fingerprint  string
	acknowledged bool
}

// A retry from the same active binding should not run assistant inference
// or count a successful report twice. Keep digests and flags only.
type gameReportOperationLedger struct {
	root, server, session string
	order                 []string
	entries               map[string]gameReportOperation
}

func (a *App) observeGameReportOperation(v gameSessionView, id string, body []byte) (bool, error) {
	hash := syncDigest(body)
	a.mu.Lock()
	defer a.mu.Unlock()
	l := &a.modFailures.gameReports
	if l.root != v.runtimeRoot || l.server != v.Server || l.session != v.Session {
		*l = gameReportOperationLedger{root: v.runtimeRoot, server: v.Server, session: v.Session,
			entries: make(map[string]gameReportOperation)}
	}
	if item, ok := l.entries[id]; ok {
		if item.fingerprint != hash {
			return false, errors.New("this delivery operation already carried a different report")
		}
		a.counters["In-game report duplicate operations"]++
		return false, nil
	}
	if len(l.order) >= gameReportOperationLimit {
		delete(l.entries, l.order[0])
		l.order = slices.Delete(l.order, 0, 1)
		a.counters["In-game report old operations omitted"]++
	}
	l.order = append(l.order, id)
	l.entries[id] = gameReportOperation{fingerprint: hash}
	return true, nil
}

func (a *App) acknowledgeGameReportOperation(id string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	l := &a.modFailures.gameReports
	item := l.entries[id]
	if item.acknowledged {
		return false
	}
	item.acknowledged = true
	l.entries[id] = item
	return true
}

// activeGameSession is called while operations is held. It reads the active
// runtime's binding snapshot at request time.
func (a *App) activeGameSession(parent context.Context) (gameSessionView, error) {
	return a.activeBoundGameSession(parent, a.allowGameSend)
}

func (a *App) activeBoundGameSession(parent context.Context, allowed func(string) bool) (gameSessionView, error) {
	var v gameSessionView
	a.mu.Lock()
	rootPath := a.runtimeRootLocked()
	server := a.config.Server
	binding, lastLive, guest := a.bindings.Session, a.lastLiveBinding, a.guestSession
	a.mu.Unlock()
	if rootPath == "" {
		return v, errors.New("select the active BepInEx profile in Player Sync")
	}
	if allowed == nil || !allowed(server) {
		return v, errors.New("the configured Player Sync service is unavailable for this in-game request")
	}
	ctx, cancel := context.WithTimeout(parent, 4*time.Second)
	defer cancel()
	running, err := a.checkGame(ctx)
	if err != nil || !running {
		if err == nil {
			a.mu.Lock()
			if a.runtimeRootLocked() == rootPath && a.bindings.Session == binding &&
				a.lastLiveBinding == lastLive && a.guestSession == guest {
				a.observeConfirmedGameExitLocked(time.Now())
			}
			a.mu.Unlock()
		}
		return v, errors.New("could not confirm a running Planet Crafter session")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return v, errors.New("the selected BepInEx profile could not be opened")
	}
	defer root.Close()
	now := time.Now()
	snapshot, err := readBindings(root, now)
	if err != nil || now.Sub(time.Unix(snapshot.Generated, 0)) > bindingMaxAge {
		return v, errors.New("the selected profile has no recent Player Sync game session")
	}
	a.mu.Lock()
	stillCurrent := a.runtimeRootLocked() == rootPath && a.config.Server == server &&
		(a.bindings.Session == binding || a.bindings.Session == snapshot.Session) &&
		(a.lastLiveBinding == lastLive || a.lastLiveBinding == snapshot.Session)
	retired := a.bindingRetiredLocked(snapshot.Session)
	if retired {
		a.counters["In-game report sessions rejected after restart"]++
	} else if stillCurrent {
		a.lastLiveBinding = snapshot.Session
	}
	a.mu.Unlock()
	if !stillCurrent {
		return v, errors.New("game session changed during the report check")
	}
	if retired {
		return v, errors.New("waiting for the restarted game to publish a new binding")
	}
	return gameSessionView{CSRF: a.csrf, Session: snapshot.Session, Server: server, runtimeRoot: rootPath}, nil
}

func (a *App) gameSession(w http.ResponseWriter, r *http.Request) {
	a.operations.Lock()
	defer a.operations.Unlock()
	allowed := a.allowGameSend
	assistant := r.URL.Query().Get("assistant") == "1"
	if assistant {
		allowed = a.assistantServiceAllowed
	}
	v, err := a.activeBoundGameSession(r.Context(), allowed)
	if err != nil {
		a.noteOnce("In-game report session unavailable", "warn", err.Error(), true)
		writeError(w, http.StatusConflict, err)
		return
	}
	a.noteOnce("In-game report session unavailable", "warn", "", false)
	if !assistant {
		if a.canSendModDiagnostics(r.Context(), v) {
			v.ModDiagnosticsVersion = modDiagnosticsVersion
			v.ModFailureVersion = modFailureVersion
			v.GameplayContextVersion = gameplayContextVersion
			v.DroneCargoVersion = droneCargoVersion
			v.RuntimeChangesVersion = runtimeChangesVersion
		} else {
			a.discardModFailureSession(v)
		}
	}
	a.mu.Lock()
	a.counters["In-game report sessions checked"]++
	if v.DroneCargoVersion != 0 {
		a.counters["Drone cargo reporting capability advertised"]++
	}
	if v.RuntimeChangesVersion != 0 {
		a.counters["Runtime change reporting capability advertised"]++
	}
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, v)
}

func (a *App) gameError(w http.ResponseWriter, r *http.Request) {
	var raw json.RawMessage
	if !readJSON(w, r, &raw) {
		return
	}
	var form gameErrorForm
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	decodeErr := decoder.Decode(&form)
	mod, summary := strings.TrimSpace(form.Mod), strings.TrimSpace(form.Summary)
	droneCargo := mod == droneCargoName || summary == droneCargoSummary ||
		(form.ModDiagnostics != nil && form.ModDiagnostics.DroneCargoDestroyed != nil)
	runtimeChanges := form.ModDiagnostics != nil && !form.ModDiagnostics.RuntimeChanges.IsZero()
	if decodeErr != nil {
		a.noteDroneCargoRejection(droneCargo, "The drone cargo report did not match the reporting contract.")
		a.noteRuntimeChangesRejection(runtimeChanges, "The in-game report did not match the reporting contract.")
		writeError(w, http.StatusBadRequest, errors.New("invalid JSON request"))
		return
	}
	gameplay := form.GameplayContext.value
	if form.GameplayContext.invalid {
		err := errors.New("the gameplay context has an unsupported format")
		a.flag("Gameplay context rejected", "warn", err.Error())
		a.noteDroneCargoRejection(droneCargo, "The drone cargo report included an unrelated attachment.")
		a.noteRuntimeChangesRejection(runtimeChanges, "The report included malformed gameplay context.")
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if !form.Consent || !bindingSessionID.MatchString(form.ID) || !bindingSessionID.MatchString(form.Session) ||
		len(mod) > 240 || len(summary) == 0 || len(summary) > 4000 {
		err := errors.New("review the in-game report and confirm sharing a valid summary")
		a.flag("In-game reports blocked", "warn", err.Error())
		a.noteGameplayContextRejection(gameplay, "The report did not have valid consent or identification.")
		a.noteDroneCargoRejection(droneCargo, "The drone cargo report lacked valid consent or identification.")
		a.noteRuntimeChangesRejection(runtimeChanges, "The report lacked valid consent or identification.")
		writeError(w, http.StatusBadRequest, err)
		return
	}
	standalone := mod == modDiagnosticsIncidentName && summary == modDiagnosticsIncidentSummary
	failure := mod == modFailureName && summary == modFailureSummary
	hasFailure := form.ModDiagnostics != nil && form.ModDiagnostics.Incident != nil
	if runtimeChanges && (mod == modDiagnosticsIncidentName || mod == modFailureName || hasFailure || droneCargo ||
		!validRuntimeChangesEnvelope(raw)) {
		err := errors.New("runtime change evidence requires an ordinary error with mod diagnostics")
		a.noteRuntimeChangesRejection(true, "The runtime change evidence was attached to an unsupported report.")
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if gameplay != nil && (form.ModDiagnostics == nil || mod == modDiagnosticsIncidentName || mod == modFailureName || hasFailure || droneCargo) {
		err := errors.New("gameplay context requires an ordinary error with mod diagnostics")
		a.flag("Gameplay context rejected", "warn", err.Error())
		a.noteDroneCargoRejection(droneCargo, "The drone cargo report included an unrelated attachment.")
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if (mod == modFailureName && !failure) || failure != hasFailure {
		err := errors.New("first-failure evidence requires a standalone incident report")
		a.flag("Mod diagnostics rejected", "warn", err.Error())
		a.noteDroneCargoRejection(droneCargo, "The drone cargo report included unrelated first-failure evidence.")
		writeError(w, http.StatusBadRequest, err)
		return
	}
	now := time.Now()
	var attachment string
	var runtimeOmitted int
	var err error
	if droneCargo {
		attachment, err = droneCargoAttachment(raw, form)
	} else {
		attachment, runtimeOmitted, err = form.ModDiagnostics.attachmentAt(standalone, now, nil, gameplay, mod)
	}
	if err != nil {
		a.flag("Mod diagnostics rejected", "warn", err.Error())
		a.noteGameplayContextRejection(gameplay, "The accompanying mod diagnostics were invalid.")
		a.noteDroneCargoRejection(droneCargo, "The drone cargo report did not contain the required standalone count.")
		a.noteRuntimeChangesRejection(runtimeChanges, "The report contained invalid runtime change evidence or mod diagnostics.")
		writeError(w, http.StatusBadRequest, err)
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	v, err := a.activeGameSession(r.Context())
	if err == nil && (v.Session != form.Session || v.Server != form.Server) {
		err = errors.New("the game session or configured report service changed. Review the report again.")
	}
	if err != nil {
		a.flag("In-game reports blocked", "warn", err.Error())
		a.noteGameplayContextRejection(gameplay, "The report did not match an active game session.")
		a.noteDroneCargoRejection(droneCargo, "The drone cargo report did not match an active game session.")
		a.noteRuntimeChangesRejection(runtimeChanges, "The report did not match an active game session.")
		writeError(w, http.StatusConflict, err)
		return
	}
	if attachment != "" && !a.canSendModDiagnostics(r.Context(), v) {
		a.discardModFailureSession(v)
		err := errors.New("mod diagnostics sharing is disabled or the game session has changed")
		a.flag("Mod diagnostics rejected", "warn", err.Error())
		a.noteGameplayContextRejection(gameplay, "The active profile did not authorize mod diagnostics.")
		a.noteDroneCargoRejection(droneCargo, "The active profile did not authorize mod diagnostics.")
		a.noteRuntimeChangesRejection(runtimeChanges, "The active profile did not authorize mod diagnostics.")
		writeError(w, http.StatusConflict, err)
		return
	}
	var data []byte
	if failure {
		data, err = a.rememberModFailure(v, form.ID, form.ModDiagnostics, now)
		if err != nil {
			a.flag("Mod diagnostic incident evidence discarded", "warn", err.Error())
			writeError(w, http.StatusConflict, err)
			return
		}
	} else if droneCargo {
		data, err = json.Marshal(map[string]string{
			"kind": "bug", "mod": droneCargoName, "summary": droneCargoSummary, "log": attachment, "screenshot": "",
		})
	} else {
		fields := a.reportFields("bug", mod, summary, "", "")
		// The validated attachment has only fixed labels and bounded integers.
		// Replacing a profile name in it could corrupt the diagnostic structure.
		fields["log"] = attachment
		data, err = json.Marshal(fields)
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	id := strings.ToLower(form.ID)
	first, err := a.observeGameReportOperation(v, id, data)
	if err != nil {
		a.flag("In-game report duplicate operations declined", "warn", err.Error())
		a.noteGameplayContextRejection(gameplay, "The report changed after this operation had already been registered.")
		a.noteDroneCargoRejection(droneCargo, "The drone cargo count changed after this operation was registered.")
		a.noteRuntimeChangesRejection(runtimeChanges, "The runtime change evidence differed after this operation was registered.")
		writeError(w, http.StatusConflict, err)
		return
	}
	if first && gameplay != nil {
		a.flag("Gameplay context accepted", "info", "Accepted bounded gameplay context with the in-game error report.")
	}
	if first && runtimeChanges {
		a.flag("Runtime change evidence accepted", "info", "Accepted bounded runtime mod evidence with the in-game error report.")
		if runtimeOmitted > 0 {
			a.mu.Lock()
			a.counters["Runtime change evidence omitted entries"] += uint64(runtimeOmitted)
			a.mu.Unlock()
			a.flag("Runtime change evidence trimmed", "info", "Some runtime mod entries exceeded the report attachment budget.")
		}
	}
	if first && droneCargo {
		a.flag("Drone cargo reports accepted", "info", "Accepted a validated standalone drone cargo report.")
	}
	if first && !standalone && !failure && !droneCargo {
		a.observeAssistantGameError(v.Session, summary)
	}
	ctx, cancel := context.WithTimeout(r.Context(), reportAttemptTimeout)
	defer cancel()
	if droneCargo {
		a.mu.Lock()
		a.counters["Drone cargo report attempts"]++
		a.mu.Unlock()
	}
	receipt, err := a.sendReportAttempt(ctx, v.Server, data, id)
	if err != nil {
		if gameplay != nil {
			a.flag("Gameplay context sends unconfirmed", "warn", "The report service did not acknowledge this gameplay context attempt.")
		}
		if runtimeChanges {
			a.flag("Runtime change evidence unconfirmed", "warn", "The report service did not acknowledge this runtime evidence attempt.")
		}
		if droneCargo {
			a.flag("Drone cargo report attempts unconfirmed", "warn", "The report service did not acknowledge this drone cargo attempt.")
		}
		retryable, after := reportRetry(err)
		if retryable {
			a.flag("In-game report transient failures", "warn", "The report service could not acknowledge this attempt.")
			writeJSON(w, http.StatusBadGateway, struct {
				result
				Retryable         bool `json:"retryable"`
				RetryAfterSeconds int  `json:"retryAfterSeconds,omitempty"`
			}{result: result{Error: redact(err.Error())}, Retryable: true, RetryAfterSeconds: int(after / time.Second)})
			return
		}
		a.flag("In-game report sends failed", "warn", "The report service did not confirm this submission.")
		if attachment != "" {
			a.flag("Mod diagnostics sends failed", "warn", "The service did not acknowledge the mod diagnostics.")
		}
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if a.acknowledgeGameReportOperation(id) {
		if attachment != "" {
			a.flag("Mod diagnostics acknowledged", "info", "The report service acknowledged the mod diagnostics.")
		}
		if gameplay != nil {
			a.flag("Gameplay context acknowledged", "info", "The report service acknowledged the gameplay context.")
		}
		if droneCargo {
			a.flag("Drone cargo reports acknowledged", "info", "The report service acknowledged the standalone drone cargo report.")
		}
		if runtimeChanges {
			a.flag("Runtime change evidence acknowledged", "info", "The report service acknowledged the runtime mod evidence.")
		}
		a.flag("In-game reports acknowledged", "info", "In-game report acknowledged by the service: "+receipt)
	}
	writeJSON(w, http.StatusOK, result{OK: true, ID: receipt})
}

func (a *App) noteGameplayContextRejection(gameplay *gameplayContext, message string) {
	if gameplay != nil {
		a.flag("Gameplay context rejected", "warn", message)
	}
}

func (a *App) noteDroneCargoRejection(droneCargo bool, message string) {
	if droneCargo {
		a.flag("Drone cargo reports rejected", "warn", message)
	}
}

func (a *App) noteRuntimeChangesRejection(hasRuntimeChanges bool, message string) {
	if hasRuntimeChanges {
		a.flag("Runtime change evidence rejected", "warn", message)
	}
}
