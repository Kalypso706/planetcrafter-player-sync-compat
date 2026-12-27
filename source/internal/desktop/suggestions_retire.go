package desktop

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"

	"planetcrafter-player-sync/internal/repair"
	"planetcrafter-player-sync/internal/suggestions"
)

func hasSuggestedRepairJournal(root string) bool {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return false
	}
	defer dir.Close()
	return verifySessionFolders(dir, "PlayerSync/repairs") == nil
}

func (a *App) retireSuggestedRepairs(ctx context.Context, selection suggestionSelection, scope string, catalogue []catalogueItem, key ed25519.PublicKey) {
	revoked := make(map[string]repair.Patch)
	for _, row := range catalogue {
		if row.Status == "revoked" {
			revoked[row.Patch.ID] = row.Patch
		}
	}
	if len(revoked) == 0 {
		return
	}
	installed, err := repair.List(selection.root)
	a.noteOnce("Suggested repair journal", "warn", "Some installed repair records could not be read.", err != nil)
	if err != nil {
		return
	}
	for _, item := range installed {
		if ctx.Err() != nil {
			a.flag("Suggested repair retirement timeouts", "warn", "Some local repairs still need a revocation check.")
			return
		}
		p, ok := revoked[item.ID]
		if !ok {
			continue
		}
		event := "Suggested repair retirement pending " + p.ID
		if !repair.MatchingReceipt(selection.root, filepath.FromSlash(item.Relative), p, key) {
			a.noteOnce(event, "warn", "A revoked repair differs from its local record. Review the installation.", true)
			continue
		}
		err := a.retireSuggestedRepair(ctx, selection, scope, p, key)
		if err != nil {
			a.noteOnce(event, "warn", redact(err.Error()), true)
			continue
		}
		a.mu.Lock()
		if job := a.suggestions.deployment; job != nil && job.selection == selection && job.scope == scope &&
			job.row.Offer.ID == p.ID && !a.suggestionDeploymentActiveLocked() {
			a.suggestions.deployment = nil
		}
		a.mu.Unlock()
		a.noteOnce(event, "warn", "", false)
		a.flag("Suggested repairs retired", "info", "Restored the original DLL after the signed repair was revoked.")
	}
}

func (a *App) retireSuggestedRepair(ctx context.Context, selection suggestionSelection, scope string, p repair.Patch, key ed25519.PublicKey) error {
	offer, err := suggestions.Patch(p)
	if err != nil {
		return err
	}
	release, ok := a.beginDesktopOperation()
	if !ok {
		return errors.New("the revoked repair will be rechecked after Player Sync restarts")
	}
	defer release()
	confirm := func() error {
		a.mu.Lock()
		idle := !a.suggestionDeploymentBlockedLocked() && !a.suggestionDeploymentActiveLocked()
		selected := a.suggestionSelectionLocked()
		a.mu.Unlock()
		check, err := a.suggestionScope(selected)
		if !idle || err != nil || selected != selection || check != scope {
			return errors.New("the revoked repair can be restored when the same installation is selected and the game is closed")
		}
		return ctx.Err()
	}
	job := &suggestionDeployment{selection: selection, row: suggestionRow{Offer: offer}, undo: true}
	return a.changeLocalModWithContext(ctx, confirm, func() error {
		return a.applySuggestedRepair(job, p, key, confirm)
	})
}
