package desktop

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const (
	suggestionDecisionFile    = "suggestion-decisions.json"
	maxSuggestionDecisionSize = 1 << 20
	maxSuggestionDecisions    = 4096
)

type suggestionDecision struct {
	Action string `json:"action"`
	Until  int64  `json:"until,omitempty"`
}

type suggestionDecisions map[string]suggestionDecision

func readSuggestionDecisions(dir string) (suggestionDecisions, error) {
	root, err := os.OpenRoot(dir)
	if errors.Is(err, os.ErrNotExist) {
		return make(suggestionDecisions), nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	return readSuggestionDecisionFile(root)
}

func readSuggestionDecisionFile(root *os.Root) (suggestionDecisions, error) {
	info, err := root.Lstat(suggestionDecisionFile)
	if errors.Is(err, os.ErrNotExist) {
		return make(suggestionDecisions), nil
	}
	invalid := errors.New("the suggestion decision file is invalid or cannot be read safely")
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > maxSuggestionDecisionSize {
		return nil, invalid
	}
	file, err := setupOpenDLL(root, suggestionDecisionFile, info)
	if err != nil {
		return nil, invalid
	}
	defer file.Close()
	linked, err := bridgeHardLink(file, info)
	if err != nil || linked {
		return nil, invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, maxSuggestionDecisionSize+1))
	var decisions suggestionDecisions
	if err != nil || int64(len(data)) != info.Size() || json.Unmarshal(data, &decisions) != nil ||
		decisions == nil || len(decisions) > maxSuggestionDecisions {
		return nil, invalid
	}
	for key, decision := range decisions {
		if !modpackSHA256Pattern.MatchString(key) || !decision.valid() {
			return nil, invalid
		}
	}
	return decisions, nil
}

func (d suggestionDecision) valid() bool {
	switch d.Action {
	case "accepted", "skipped":
		return d.Until == 0
	case "later":
		return d.Until > 0
	}
	return false
}

func saveSuggestionDecision(dir, key string, decision suggestionDecision, now time.Time) (suggestionDecisions, error) {
	root, err := openLocalInstallRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	decisions, err := readSuggestionDecisionFile(root)
	if err != nil {
		return nil, err
	}
	for key, previous := range decisions {
		if previous.Action == "later" && previous.Until <= now.Unix() {
			delete(decisions, key)
		}
	}
	decisions[key] = decision
	if len(decisions) > maxSuggestionDecisions {
		return nil, errors.New("the suggestion decision history is full")
	}
	data, err := json.Marshal(decisions)
	if err != nil {
		return nil, err
	}
	file, err := createUnique(root, ".suggestions-", ".part")
	if err != nil {
		return nil, err
	}
	path := filepath.Base(file.Name())
	defer root.Remove(path)
	if _, err := file.Write(data); err != nil {
		_ = file.Close()
		return nil, err
	}
	if err := errors.Join(file.Sync(), file.Close()); err != nil {
		return nil, err
	}
	if err := root.Rename(path, suggestionDecisionFile); err != nil {
		return nil, err
	}
	return decisions, nil
}

func applySuggestionDecisions(rows []suggestionRow, decisions suggestionDecisions, now time.Time) []suggestionRow {
	applied := append([]suggestionRow(nil), rows...)
	for i := range applied {
		row := &applied[i]
		decision := decisions[row.Key]
		row.State = "pending"
		switch {
		case row.Installed:
			row.State = "installed"
		case decision.Action == "later" && decision.Until > now.Unix():
			row.State = "later"
		case decision.Action == "accepted" || decision.Action == "skipped":
			row.State = decision.Action
		}
	}
	return applied
}

func (a *App) getSuggestions(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.suggestionsViewLocked()
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, view)
}

type suggestionForm struct {
	Action string `json:"action"`
	Key    string `json:"key,omitempty"`
}

func (a *App) postSuggestions(w http.ResponseWriter, r *http.Request) {
	var form suggestionForm
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !readJSON(w, r, &form) {
		return
	}
	if form.Action == "refresh" && form.Key == "" {
		a.requestSuggestionsRefresh()
		a.getSuggestions(w, r)
		return
	}
	if (form.Action == "deploy" || form.Action == "undo") && modpackSHA256Pattern.MatchString(form.Key) {
		a.queueSuggestionDeployment(w, form.Key, nil, form.Action == "undo")
		return
	}
	decision := suggestionDecision{Action: form.Action}
	now := time.Now()
	if form.Action == "later" {
		decision.Until = now.Add(24 * time.Hour).Unix()
	}
	if !modpackSHA256Pattern.MatchString(form.Key) || !decision.valid() {
		writeError(w, http.StatusBadRequest, errors.New("choose a suggested mod or patch and a review action"))
		return
	}
	a.suggestionsMu.Lock()
	defer a.suggestionsMu.Unlock()
	a.mu.Lock()
	deploying := a.suggestionDeploymentActiveLocked()
	a.mu.Unlock()
	if deploying {
		writeError(w, http.StatusConflict, errSuggestionDeployment)
		return
	}
	row, _, _, err := a.currentSuggestion(form.Key)
	if err != nil || row.Installed {
		if err == nil {
			err = errors.New("this suggestion is already installed")
		}
		writeError(w, http.StatusConflict, err)
		return
	}
	decisions, err := saveSuggestionDecision(a.dir, form.Key, decision, now)
	if err != nil {
		a.flag("Suggestion decision failures", "warn", "Could not save the suggestion decision.")
		writeError(w, http.StatusConflict, errors.New("could not save the suggestion decision"))
		return
	}
	a.mu.Lock()
	a.suggestions.rows = applySuggestionDecisions(a.suggestions.rows, decisions, now)
	a.counters["Suggestion decisions "+decision.Action]++
	view := a.suggestionsViewLocked()
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, view)
}

// Revalidate the saved scope before changing anything. The lock-free disk read
// distinguishes another activated profile using the same BepInEx folder.
func (a *App) currentSuggestion(key string) (suggestionRow, suggestionSelection, string, error) {
	notCurrent := errors.New("this suggestion or profile changed. Check for suggestions again")
	a.mu.Lock()
	s := a.suggestions
	selected := a.suggestionSelectionLocked()
	gameClosed := !a.gameOpen && a.gameState == "closed"
	a.mu.Unlock()
	if !gameClosed {
		return suggestionRow{}, selected, "", errors.New("close Planet Crafter before accepting or dismissing suggestions")
	}
	if s.selection != selected {
		return suggestionRow{}, selected, "", notCurrent
	}
	scope, err := a.suggestionScope(selected)
	if err != nil || scope != s.scope {
		return suggestionRow{}, selected, "", notCurrent
	}
	for _, row := range s.rows {
		if row.Key == key {
			return row, selected, scope, nil
		}
	}
	return suggestionRow{}, selected, "", notCurrent
}

func (a *App) installSuggestedViewer(w http.ResponseWriter, r *http.Request) {
	key := r.Header.Get("X-Suggestion-Key")
	if !modpackSHA256Pattern.MatchString(key) || r.Header.Get("Content-Type") != "application/zip" {
		writeError(w, http.StatusBadRequest, errors.New("choose the original Nexus ZIP for this suggestion"))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxViewerZIP)
	data, err := io.ReadAll(r.Body)
	if err != nil || len(data) == 0 {
		a.flag("Suggested ZIPs rejected", "warn", "The chosen Viewer ZIP differs from the verified Nexus archive.")
		writeError(w, http.StatusUnprocessableEntity, errors.New("this ZIP does not match Nexus #288 version 1.0.0"))
		return
	}
	if _, err := verifiedSuggestedViewer(data); err != nil {
		a.flag("Suggested ZIPs rejected", "warn", "The chosen Viewer could not be verified.")
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	a.queueSuggestionDeployment(w, key, data, false)
}
