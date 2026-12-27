package desktop

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"time"
)

const (
	runtimeModStatusFile  = "runtime-mod-status.json"
	runtimeModStatusLimit = 32 << 10
	runtimeModStatusAge   = 35 * time.Second
)

type runtimeModDocument struct {
	session      string
	generated    int64
	snapshot     *runtimeModSnapshot
	lastError    *runtimeModSnapshot
	lastErrorBad bool
	digest       [sha256.Size]byte
}

// The worker replaces accepted immutable documents under App.mu. The UI
// sees their timestamps but never the profile location or binding ID.
type runtimeModDesktop struct {
	root, session string
	scope         uint64
	doc           runtimeModDocument
	firstSeen     int64
	lastErrorSeen int64
	problem       string
	errorWater    *runtimeModSnapshot
}

type runtimeModStatusView struct {
	Status        string              `json:"status"`
	Message       string              `json:"message"`
	Generated     int64               `json:"generated,omitempty"`
	FirstObserved int64               `json:"firstObserved,omitempty"`
	Snapshot      *runtimeModSnapshot `json:"snapshot,omitempty"`
	LastError     *runtimeModSnapshot `json:"lastError,omitempty"`
	LastErrorSeen int64               `json:"lastErrorObserved,omitempty"`
	LastErrorBad  bool                `json:"lastErrorUnavailable,omitempty"`
}

func readRuntimeModStatus(root *os.Root) (runtimeModDocument, error, snapshotReadObservation) {
	return readObservedSnapshot(root, runtimeModStatusFile, runtimeModStatusLimit, func(raw []byte) (runtimeModDocument, error) {
		return parseRuntimeModDocument(raw, time.Now())
	})
}

func parseRuntimeModDocument(raw []byte, now time.Time) (runtimeModDocument, error) {
	fields, ok := exactDiagnosticObject(raw)
	last, hasLast := fields["lastError"]
	expected := 3
	if hasLast {
		expected++
	}
	var doc runtimeModDocument
	if !ok || len(fields) != expected ||
		json.Unmarshal(fields["session"], &doc.session) != nil || !bindingSessionID.MatchString(doc.session) ||
		json.Unmarshal(fields["generated"], &doc.generated) != nil ||
		doc.generated <= 0 || doc.generated > now.Add(5*time.Second).UnixMilli() {
		return runtimeModDocument{}, errors.New("invalid runtime mod status envelope")
	}
	view, err := decodeRuntimeModSnapshot(fields["snapshot"])
	if err != nil || view == nil {
		return runtimeModDocument{}, errors.New("invalid current runtime mod status")
	}
	doc.snapshot = view
	if hasLast {
		errorView, err := decodeRuntimeModSnapshot(last)
		if err != nil || errorView == nil || errorView.Sequence > view.Sequence {
			doc.lastErrorBad = true
		} else {
			doc.lastError = errorView
		}
	}
	doc.digest = sha256.Sum256(raw)
	return doc, nil
}

// Caller holds App.mu after checking the selected runtime, binding and game
// process for this scan. Counters count repeats while events report changes.
func (a *App) observeRuntimeModsLocked(root string, scope uint64, running bool, processErr error, doc runtimeModDocument,
	readErr error, read snapshotReadObservation, now time.Time) {
	if root != a.runtimeRootLocked() || scope != a.liveRepairs.scope {
		a.counters["Runtime mod observations superseded"]++
		return
	}
	if (!running && processErr == nil) || root == "" {
		a.runtimeMods = runtimeModDesktop{}
		return
	}
	binding := bindingAge(a.bindings, now)
	status := &a.runtimeMods
	if status.root != root || status.scope != scope || (binding.Session != "" && status.session != binding.Session) {
		*status = runtimeModDesktop{root: root, scope: scope, session: binding.Session}
	}
	switch {
	case processErr != nil:
		a.runtimeModProblemLocked("process unconfirmed", "The Planet Crafter process could not be verified.", now)
		return
	case binding.Status != "ready" || binding.Stale || a.bindingRetiredLocked(binding.Session):
		a.runtimeModProblemLocked("binding unconfirmed", "Waiting for the running game’s Player Sync binding.", now)
		return
	}
	a.recordSnapshotReadLocked("Runtime mod", read)
	switch {
	case errors.Is(readErr, os.ErrNotExist):
		a.runtimeModProblemLocked("sidecar missing", "Waiting for runtime mod status from the game. Use a current Player Sync bridge.", now)
		return
	case readErr != nil || doc.snapshot == nil:
		a.runtimeModProblemLocked("invalid sidecar", "The game’s runtime mod snapshot could not be verified.", now)
		return
	case doc.session != binding.Session:
		a.runtimeModProblemLocked("session mismatch", "Waiting for a runtime mod snapshot from this game launch.", now)
		return
	case now.Sub(time.UnixMilli(doc.generated)) > runtimeModStatusAge:
		a.runtimeModProblemLocked("heartbeat overdue", "The bridge has not refreshed its runtime mod snapshot.", now)
		return
	}
	previous := status.doc
	if previous.snapshot != nil {
		switch {
		case doc.snapshot.Sequence < previous.snapshot.Sequence || doc.generated < previous.generated ||
			(doc.snapshot.Sequence == previous.snapshot.Sequence && doc.digest != previous.digest):
			a.runtimeModProblemLocked("replay rejected", "An older runtime mod observation was rejected.", now)
			return
		case doc.snapshot.Sequence == previous.snapshot.Sequence:
			status.problem = ""
			return
		}
	}
	if status.firstSeen == 0 {
		status.firstSeen = now.UnixMilli()
		a.record(event{now.UTC(), "info", "Player Sync", "Runtime mod status is available for this game launch."})
	}
	if old := status.errorWater; old != nil && !doc.lastErrorBad {
		if doc.lastError == nil || doc.lastError.Sequence < old.Sequence ||
			(doc.lastError.Sequence == old.Sequence && !reflect.DeepEqual(doc.lastError, old)) {
			doc.lastError, doc.lastErrorBad = nil, true
		}
	}
	if doc.lastErrorBad {
		a.counters["Last-error runtime snapshots rejected"]++
		if !previous.lastErrorBad {
			a.record(event{now.UTC(), "warn", "Player Sync", "A local last-error snapshot could not be verified."})
		}
	} else if doc.lastError != nil &&
		(status.errorWater == nil || status.errorWater.Sequence != doc.lastError.Sequence) {
		status.errorWater = doc.lastError
		status.lastErrorSeen = now.UnixMilli()
		a.counters["Last-error runtime snapshots observed"]++
	}
	status.problem = ""
	status.doc = doc
	a.counters["Runtime mod observations accepted"]++
}

func (a *App) runtimeModProblemLocked(reason, message string, now time.Time) {
	a.counters["Runtime mod status "+reason]++
	if a.runtimeMods.problem != message {
		a.runtimeMods.problem = message
		a.record(event{now.UTC(), "info", "Player Sync", message})
	}
}

func (a *App) runtimeModStatusLocked(now time.Time) runtimeModStatusView {
	switch a.gameState {
	case "closed":
		return runtimeModStatusView{Status: "unavailable", Message: "Start Planet Crafter with Player Sync to see runtime mod status."}
	case "running":
	default:
		return runtimeModStatusView{Status: "unavailable", Message: "Waiting to verify the Planet Crafter process."}
	}

	status := a.runtimeMods
	if status.root != a.runtimeRootLocked() || status.scope != a.liveRepairs.scope ||
		status.session != a.bindings.Session || a.bindingRetiredLocked(status.session) {
		return runtimeModStatusView{Status: "unavailable", Message: "Waiting for the running game’s runtime mod snapshot."}
	}
	if status.doc.snapshot == nil {
		message := status.problem
		if message == "" {
			message = "Waiting for the running game’s runtime mod snapshot."
		}
		return runtimeModStatusView{Status: "unavailable", Message: message}
	}
	statusName, message := "current", "Reported by the running game."
	switch {
	case status.problem != "":
		statusName, message = "stale", status.problem
	case bindingAge(a.bindings, now).Stale || a.bindings.Status != "ready":
		statusName, message = "stale", "The running game’s Player Sync binding is stale."
	case now.Sub(time.UnixMilli(status.doc.generated)) > runtimeModStatusAge:
		statusName, message = "stale", "The bridge has not refreshed its runtime mod snapshot."
	}
	view := runtimeModStatusView{
		Status: statusName, Message: message,
		Generated: status.doc.generated, FirstObserved: status.firstSeen, Snapshot: status.doc.snapshot,
		LastError: status.doc.lastError, LastErrorBad: status.doc.lastErrorBad,
	}
	if view.LastError != nil {
		view.LastErrorSeen = status.lastErrorSeen
	}
	return view
}
