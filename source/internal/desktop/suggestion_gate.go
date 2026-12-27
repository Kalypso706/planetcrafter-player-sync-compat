package desktop

import (
	"errors"
	"time"

	"planetcrafter-player-sync/internal/suggestions"
)

var (
	errSuggestionsPending   = errors.New("Review Suggested Mods and Patches before continuing. Select Remind me tomorrow to keep the current setup.")
	errSuggestionsChecking  = errors.New("Player Sync is checking for suggested mods and patches. Try again in a moment.")
	errSuggestionDeployment = errors.New("Wait for Player Sync to finish deploying the accepted suggestion before continuing.")
)

const steamSuggestionsDeferred = "suggestions review deferred"

const (
	suggestionLaunchReview    = "review"
	suggestionLaunchDeploying = "deploying"
)

// The active deployment always holds launches until its writes settle. An
// unaccepted known Viewer offer remains visible but does not hold manual play.
func suggestionLaunchHold(current, snapshot suggestionSelection, rows []suggestionRow, deploying bool) string {
	if deploying {
		return suggestionLaunchDeploying
	}
	if current.root == "" || current != snapshot {
		return ""
	}
	for _, row := range rows {
		switch row.State {
		case "installed", "later", "skipped":
			continue
		case "pending":
			if row.Offer == suggestions.Viewer() {
				continue
			}
		}
		return suggestionLaunchReview
	}
	return ""
}

func (a *App) suggestionLaunchHoldLocked() string {
	s := &a.suggestions
	return suggestionLaunchHold(a.suggestionSelectionLocked(), s.selection, s.rows, a.suggestionDeploymentActiveLocked())
}

// The caller holds App.mu. Decisions come from the desktop's existing
// snapshot, so a Steam poll or launch never performs a service request.
func (a *App) suggestionWorkflowBlockedLocked(workflow string, now time.Time) error {
	var err error
	switch a.suggestionLaunchHoldLocked() {
	case suggestionLaunchDeploying:
		err = errSuggestionDeployment
	case suggestionLaunchReview:
		err = errSuggestionsPending
	default:
		if a.suggestionsPendingLocked() != 0 || a.suggestionsCheckingLocked(now) {
			a.counters[workflow+" continued with optional suggestions"]++
		}
	}
	return a.recordSuggestionDecisionLocked(workflow, now, err)
}

// Steam invitations keep their original deadlines. Optional recommendations
// can be reviewed after the session starts. Wait if a deployment is changing
// the files that the invitation would inspect or launch.
func (a *App) steamSuggestionDeploymentBlockedLocked(workflow string, now time.Time) error {
	if a.suggestionDeploymentActiveLocked() {
		return a.recordSuggestionDecisionLocked(workflow, now, errSuggestionDeployment)
	}
	if a.suggestionsPendingLocked() != 0 || a.suggestionsCheckingLocked(now) {
		a.counters[workflow+" continued with optional suggestions"]++
	}
	return a.recordSuggestionDecisionLocked(workflow, now, nil)
}

func (a *App) recordSuggestionDecisionLocked(workflow string, now time.Time, err error) error {
	counter := workflow + " deferred for suggestions"
	if err == nil {
		delete(a.suppressed, counter)
		return nil
	}
	a.counters[counter]++
	if !a.suppressed[counter] {
		a.suppressed[counter] = true
		a.record(event{now.UTC(), "info", "Player Sync", err.Error()})
		a.workflowCaptureLocked(counter, now)
	}
	return err
}
