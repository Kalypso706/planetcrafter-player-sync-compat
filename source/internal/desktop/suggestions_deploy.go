package desktop

import (
	"context"
	"crypto/ed25519"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/repair"
	"planetcrafter-player-sync/internal/suggestions"
)

const (
	maxViewerZIP                = 64 << 10
	suggestionDeploymentTimeout = 4 * time.Minute
)

type suggestionDeploymentView struct {
	Key     string `json:"key,omitempty"`
	Status  string `json:"status,omitempty"`
	Message string `json:"message,omitempty"`
}

// The worker owns the job's reviewed target. App.mu protects the view while it
// is visible to the UI and launch gates.
type suggestionDeployment struct {
	selection suggestionSelection
	scope     string
	row       suggestionRow
	view      suggestionDeploymentView
	undo      bool
}

func (a *App) suggestionDeploymentActiveLocked() bool {
	return a.suggestions.deployment != nil && a.suggestions.deployment.view.Status == "deploying"
}

func (a *App) suggestionDeploymentBlockedLocked() bool {
	now := time.Now()
	return a.gameOpen || a.gameState != "closed" || a.gameLaunch != nil ||
		a.sessionOwnsLaunchLocked() || a.hostLaunchActiveLocked() || a.initializationActiveLocked() ||
		a.pendingSteamLaunchLocked(now) || a.isolatedPlay != nil || !preflightFinished(a.preparation)
}

func (a *App) queueSuggestionDeployment(w http.ResponseWriter, key string, zip []byte, undo bool) {
	view, err := a.startSuggestionDeployment(key, zip, undo)
	if err != nil {
		a.flag("Suggestion deployments refused", "warn", err.Error())
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, view)
}

func (a *App) startSuggestionDeployment(key string, zip []byte, undo bool) (suggestionsView, error) {
	a.suggestionsMu.Lock()
	defer a.suggestionsMu.Unlock()
	row, selection, scope, err := a.currentSuggestion(key)
	if err != nil {
		return suggestionsView{}, err
	}
	if undo && (row.Kind != suggestions.KindPatch || !row.Installed || !row.Undoable) {
		return suggestionsView{}, errors.New("only a verified, locally applied repair can be undone")
	}
	if !undo && (row.State != "accepted" || row.Installed) {
		return suggestionsView{}, errors.New("accept this suggestion in the active profile before deploying it")
	}
	if row.Offer.Validate() != nil || zip != nil && row.Offer != suggestions.Viewer() {
		return suggestionsView{}, errors.New("this suggestion does not match the reviewed publisher archive or signed repair")
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if a.suggestionDeploymentActiveLocked() {
		return suggestionsView{}, errSuggestionDeployment
	}
	if a.suggestionDeploymentBlockedLocked() {
		return suggestionsView{}, errors.New("close Planet Crafter and finish session preparation before deploying suggestions")
	}
	if parent := a.sessionParent; parent == nil || parent.Err() != nil {
		return suggestionsView{}, errors.New("the Player Sync monitor is unavailable")
	}
	release, ok := a.beginDesktopOperation()
	if !ok {
		return suggestionsView{}, errors.New("Player Sync is preparing to restart")
	}

	ctx, cancel := context.WithTimeout(a.sessionParent, suggestionDeploymentTimeout)
	message := "Checking and deploying the accepted suggestion…"
	if undo {
		message = "Checking and restoring the original DLL…"
	}
	job := &suggestionDeployment{
		selection: selection, scope: scope, row: row, undo: undo,
		view: suggestionDeploymentView{Key: key, Status: "deploying", Message: message},
	}
	a.suggestions.deployment = job
	a.counters["Suggestion deployments started"]++
	view := a.suggestionsViewLocked()
	go func() {
		defer release()
		defer cancel()
		a.finishSuggestionDeployment(job, a.deploySuggestion(ctx, job, zip))
	}()
	return view, nil
}

func (a *App) finishSuggestionDeployment(job *suggestionDeployment, err error) {
	a.suggestionsMu.Lock()
	defer a.suggestionsMu.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	counter, level := "Suggestion deployments verified", "info"
	if err != nil {
		counter, level = "Suggestion deployments failed", "warn"
		job.view.Status, job.view.Message = "failed", redact(err.Error())
	} else {
		job.view.Status, job.view.Message = "installed", "Verified the deployment in the active installation."
		if job.undo {
			job.view.Status, job.view.Message = "restored", "Restored the original DLL. You can apply the repair again or skip it."
		}
		if a.suggestions.selection == job.selection && a.suggestions.scope == job.scope {
			rows := append([]suggestionRow(nil), a.suggestions.rows...)
			for i, row := range rows {
				if row.Key == job.row.Key {
					rows[i].Installed, rows[i].Undoable, rows[i].State = !job.undo, !job.undo && row.Kind == suggestions.KindPatch, "installed"
					if job.undo {
						rows[i].State = "accepted"
					}
				}
			}
			a.suggestions.rows = rows
			a.suggestions.epoch++
		}
	}
	a.counters[counter]++
	a.record(event{now.UTC(), level, "Player Sync", job.view.Message})
	a.workflowCaptureLocked(counter, now)
	select {
	case a.suggestions.refresh <- struct{}{}:
	default:
	}
}

func (a *App) deploySuggestion(ctx context.Context, job *suggestionDeployment, zip []byte) error {
	// Review without reserving the mod manager for file search or network I/O.
	if !a.operations.TryLock() {
		return errors.New("another installation operation is running. Try deploying again")
	}
	reviewed, err := a.packEnvironment(job.selection.root, true)
	_, revision, libraryErr := loadPackLibrary(a.dir)
	a.operations.Unlock()
	if err != nil || libraryErr != nil || reviewed.manager != job.selection.manager {
		return errors.New("the selected installation or profile could not be verified")
	}

	var apply func(func() error) error
	switch job.row.Kind {
	case suggestions.KindMod:
		if zip == nil {
			zip, err = findSuggestedViewerZIP(ctx)
			if err != nil {
				return err
			}
		}
		archive, err := verifiedSuggestedViewer(zip)
		if err != nil {
			return err
		}
		apply = func(confirm func() error) error {
			return a.installSuggestedViewerArchive(ctx, job, zip, archive, confirm)
		}
	case suggestions.KindPatch:
		key, err := publicKey(job.selection.publicKey)
		if err != nil {
			return err
		}
		patch, err := a.fetchSuggestedPatch(ctx, job.selection.server, job.row.Offer, key, job.undo)
		if err != nil {
			return err
		}
		apply = func(confirm func() error) error {
			return a.applySuggestedRepair(job, patch, key, confirm)
		}
	default:
		return errors.New("this suggestion cannot be deployed")
	}

	confirm := func() error {
		a.mu.Lock()
		blocked := a.suggestionDeploymentBlockedLocked()
		a.mu.Unlock()
		if blocked {
			return errors.New("the game or a session started during deployment")
		}
		env, envErr := a.packEnvironment(job.selection.root, true)
		_, currentRevision, revisionErr := loadPackLibrary(a.dir)
		row, selection, scope, suggestionErr := a.currentSuggestion(job.row.Key)
		approved := !job.undo && row.State == "accepted" || job.undo && row.Installed && row.Undoable
		if envErr != nil || !samePackEnvironment(reviewed, env) || revisionErr != nil || currentRevision != revision ||
			suggestionErr != nil || selection != job.selection || scope != job.scope ||
			!approved || row.Offer != job.row.Offer {
			return errors.New("the suggestion or profile changed during deployment. Recheck Suggested Mods and Patches")
		}
		return ctx.Err()
	}
	return a.changeLocalModWithContext(ctx, confirm, func() error {
		return apply(confirm)
	})
}

func verifiedSuggestedViewer(data []byte) (*localArchive, error) {
	if len(data) > maxViewerZIP || setupDigest(data) != suggestions.ViewerArchiveSHA256 {
		return nil, errors.New("this ZIP does not match Nexus #288 version 1.0.0")
	}
	archive, err := parseLocalArchive(data)
	if err != nil || archive.ID != suggestions.ViewerID || archive.SHA256 != suggestions.ViewerSHA256 {
		return nil, errors.New("this ZIP does not contain the verified Viewer DLL")
	}
	return archive, nil
}

func findSuggestedViewerZIP(ctx context.Context) ([]byte, error) {
	noArchive := errors.New("download the original Nexus #288 ZIP, then try Install Viewer or choose Install from Nexus ZIP")
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, noArchive
	}
	root, err := os.OpenRoot(home)
	if err != nil {
		return nil, noArchive
	}
	defer root.Close()
	for _, path := range []string{"Downloads", exportFolder} {
		if err := verifySessionFolders(root, path); err != nil {
			continue
		}
		dir, err := root.OpenRoot(path)
		if err != nil {
			continue
		}
		data := findSuggestedViewerInDirectory(ctx, dir)
		_ = dir.Close()
		if data != nil {
			return data, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, noArchive
}

func findSuggestedViewerInDirectory(ctx context.Context, dir *os.Root) []byte {
	d, err := dir.Open(".")
	if err != nil {
		return nil
	}
	defer d.Close()
	budget := int64(16 << 20)
	// A large Downloads folder still has a bounded scan. The explicit picker
	// accepts the verified archive regardless of its location.
	for remaining := 4096; remaining > 0 && ctx.Err() == nil; remaining -= 128 {
		entries, err := d.ReadDir(128)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil
		}
		for _, entry := range entries {
			if ctx.Err() != nil || budget <= 0 {
				return nil
			}
			if !strings.EqualFold(filepath.Ext(entry.Name()), ".zip") {
				continue
			}
			info, err := dir.Lstat(entry.Name())
			if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() <= 0 || info.Size() > maxViewerZIP {
				continue
			}
			budget -= info.Size()
			file, err := setupOpenDLL(dir, entry.Name(), info)
			if err != nil {
				continue
			}
			linked, linkErr := bridgeHardLink(file, info)
			if linked || linkErr != nil {
				_ = file.Close()
				continue
			}
			data, err := io.ReadAll(io.LimitReader(file, maxViewerZIP+1))
			_ = file.Close()
			if err == nil && int64(len(data)) == info.Size() && setupDigest(data) == suggestions.ViewerArchiveSHA256 {
				return data
			}
		}
		if err == io.EOF || len(entries) == 0 {
			return nil
		}
	}
	return nil
}

func (a *App) installSuggestedViewerArchive(ctx context.Context, job *suggestionDeployment, zip []byte, archive *localArchive, confirm func() error) error {
	root, manager := job.selection.root, job.selection.manager
	switch {
	case manager == "vortex":
		if err := a.deploySuggestedViewerVortex(ctx, root, zip, confirm); err != nil {
			return err
		}
	case setupVortexMarkers(root):
		return errors.New("select Vortex as the manager for this deployment before installing the Viewer")
	case manager == "unknown" || isNativeProfile(root):
		return errors.New("select the original installation and its manager before installing the Viewer")
	default:
		if err := installLocalArchive(a.dir, root, job.row.URL, archive); err != nil {
			return err
		}
	}
	actual, err := suggestedPluginFile(root, manager, archive.ID)
	if err != nil || actual.digest != archive.SHA256 {
		return errors.New("the Viewer was installed but a unique deployed DLL could not be verified. Check the active profile")
	}
	return nil
}

func suggestedPluginFile(root, manager, id string) (modpackLocal, error) {
	inventory, err := scanModpackWithLinks(root, map[string]bool{id: true}, allowVortexRead(manager))
	file := inventory.files[id]
	if err != nil || inventory.incomplete || file.copies != 1 || file.digest == "" {
		return modpackLocal{}, errors.New("a unique deployed DLL could not be verified")
	}
	return file, nil
}

func (a *App) fetchSuggestedPatch(parent context.Context, server string, offer suggestions.Offer, key ed25519.PublicKey, undo bool) (repair.Patch, error) {
	ctx, cancel := context.WithTimeout(parent, suggestionsCheckTimeout)
	defer cancel()
	items, err := a.fetchCatalogue(ctx, server)
	if err != nil {
		return repair.Patch{}, errors.New("the signed repair catalogue could not be refreshed")
	}
	for _, item := range items {
		ref, err := suggestions.Patch(item.Patch)
		if (item.Status == "active" || undo && item.Status == "revoked") && err == nil && ref == offer && repair.Verify(item.Patch, key) == nil {
			return item.Patch, nil
		}
	}
	return repair.Patch{}, errors.New("this repair has changed, been withdrawn, or could not be verified")
}

func (a *App) applySuggestedRepair(job *suggestionDeployment, patch repair.Patch, key ed25519.PublicKey, confirm func() error) error {
	root, manager := job.selection.root, job.selection.manager
	if err := a.legacyAllowed(root); err != nil {
		return err
	}
	if isNativeProfile(root) {
		return errors.New("this repair needs a managed package update for the selected profile")
	}
	id := suggestionPluginID(job.row.Offer)
	library, _, err := loadPackLibrary(a.dir)
	if err != nil {
		return err
	}
	if active := library.Activations[root].Active; active != nil {
		for _, item := range active.Items {
			if item.ID == id && item.Role != "excluded" && item.SHA256 != "" {
				return errors.New("the active ModPack pins this DLL. Review the matching publisher update through your mod manager")
			}
		}
	}
	file, err := suggestedPluginFile(root, manager, id)
	expected, wanted := patch.Before, patch.After
	if job.undo {
		expected, wanted = patch.After, patch.Before
	}
	if err != nil || file.digest != expected {
		if job.undo {
			return errors.New("the applied repair no longer matches a unique DLL")
		}
		return errors.New("this repair requires one copy of the exact original DLL")
	}
	if err := confirm(); err != nil {
		return err
	}
	if err := a.legacyAllowed(root); err != nil {
		return err
	}
	path := filepath.FromSlash(file.path)
	if job.undo {
		err = repair.UndoVerified(root, path, patch, key)
	} else {
		err = repair.Apply(root, path, patch, key)
	}
	if err != nil {
		return err
	}
	after, err := suggestedPluginFile(root, manager, id)
	if err != nil || after.path != file.path || after.digest != wanted {
		if job.undo {
			return errors.New("the restored DLL could not be confirmed in the active profile. Review the installation")
		}
		if err := repair.UndoVerified(root, path, patch, key); err != nil {
			a.flag("Suggestion repair rollback failed", "error", err.Error())
			return errors.New("the repaired DLL could not be verified or rolled back. Review the installation before launching")
		}
		return errors.New("the repaired DLL could not be verified. The original was restored")
	}
	return nil
}
