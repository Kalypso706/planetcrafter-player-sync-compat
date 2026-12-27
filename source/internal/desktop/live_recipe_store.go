package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/liverecipe"
)

const (
	liveRecipeInboxName    = "repair-inbox"
	liveRecipeRegistryName = "live-recipe-registry.json"
	liveRecipeInboxLimit   = 32
	liveRecipeStoreLimit   = 2*liverecipe.MaxBytes + 1024
	liveRecipePollInterval = 15 * time.Second
)

// A verified envelope remains intact on disk so the desktop can authenticate
// the revision floor after a restart, even after the offer expires.
type verifiedLiveRecipe struct {
	recipe   liverecipe.Recipe
	digest   string
	envelope json.RawMessage
}

type liveRecipeBook struct {
	ready      bool
	blocked    bool
	writing    bool
	latest     verifiedLiveRecipe
	revocation verifiedLiveRecipe
}

type liveRecipeRegistry struct {
	Schema     int             `json:"schema"`
	Latest     json.RawMessage `json:"latest"`
	Revocation json.RawMessage `json:"revocation,omitempty"`
}

func (b liveRecipeBook) revokedThrough() int {
	return b.revocation.recipe.Revision
}

func (b liveRecipeBook) offer(now time.Time) (verifiedLiveRecipe, bool) {
	row := b.latest
	return row, b.ready && !b.blocked && !b.writing && row.digest != "" && !row.recipe.Revoked &&
		row.recipe.Revision > b.revokedThrough() && row.recipe.Expires > now.Unix()
}

// No destructive change to an installed recipe happens on import. Recording
// a newer offer retires queued activation of the previous digest. A signed
// tombstone only raises the revocation floor.
func (b liveRecipeBook) importOffer(row verifiedLiveRecipe) (liveRecipeBook, bool, error) {
	if !b.ready || b.blocked || row.digest == "" {
		return b, false, errors.New("The signed repair registry is unavailable.")
	}
	revision := row.recipe.Revision
	if revision == b.latest.recipe.Revision {
		if row.digest != b.latest.digest {
			return b, false, errors.New("A different signed package already uses this revision.")
		}
		return b, false, nil
	}
	if row.recipe.Revoked && row.digest == b.revocation.digest {
		return b, false, nil
	}
	if revision < b.latest.recipe.Revision && (!row.recipe.Revoked || revision <= b.revokedThrough()) {
		return b, false, errors.New("An older signed repair revision cannot replace the current one.")
	}
	if revision > b.latest.recipe.Revision {
		b.latest = row
	}
	if row.recipe.Revoked && revision > b.revokedThrough() {
		b.revocation = row
	}
	return b, true, nil
}

func archivedLiveRecipe(raw json.RawMessage) (verifiedLiveRecipe, error) {
	r, err := liverecipe.VerifyArchived(raw)
	if err != nil {
		return verifiedLiveRecipe{}, err
	}
	return verifiedLiveRecipe{recipe: r, digest: liverecipe.Digest(r), envelope: raw}, nil
}

func readLiveRecipeRegistry(root *os.Root) (liveRecipeBook, error) {
	b := liveRecipeBook{ready: true}
	raw, _, err := readObservedSnapshotLeaf(root, liveRecipeRegistryName, liveRecipeStoreLimit,
		snapshotLeafIO{openObservedSnapshotLeaf, (*os.Root).Lstat})
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return liveRecipeBook{}, err
	}
	fields, ok := exactDiagnosticObject(raw)
	expected := 2
	if len(fields["revocation"]) != 0 {
		expected++
	}
	var disk liveRecipeRegistry
	if !ok || len(fields) != expected || len(fields["latest"]) == 0 ||
		json.Unmarshal(raw, &disk) != nil || disk.Schema != 1 {
		return liveRecipeBook{}, errors.New("Invalid signed repair registry.")
	}
	b.latest, err = archivedLiveRecipe(disk.Latest)
	if err != nil {
		return liveRecipeBook{}, err
	}
	if len(disk.Revocation) != 0 {
		b.revocation, err = archivedLiveRecipe(disk.Revocation)
		if err != nil {
			return liveRecipeBook{}, err
		}
		if !b.revocation.recipe.Revoked || b.revocation.recipe.Revision > b.latest.recipe.Revision ||
			b.revocation.recipe.Revision == b.latest.recipe.Revision && b.revocation.digest != b.latest.digest {
			return liveRecipeBook{}, errors.New("Invalid signed repair revocation state.")
		}
	}
	if b.latest.recipe.Revoked && b.revocation.digest != b.latest.digest {
		return liveRecipeBook{}, errors.New("Signed repair registry lost its current revocation.")
	}
	return b, nil
}

func writeLiveRecipeRegistry(root *os.Root, b liveRecipeBook) error {
	name, err := newFriendID()
	if err != nil {
		return err
	}
	tmp := "live-recipe-" + name + ".tmp"
	f, err := root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	disk := liveRecipeRegistry{Schema: 1, Latest: b.latest.envelope, Revocation: b.revocation.envelope}
	err = json.NewEncoder(f).Encode(disk)
	if err == nil {
		err = f.Sync()
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, liveRecipeRegistryName)
}

func (a *App) openLiveRecipeRoot() (*os.Root, error) {
	if err := os.MkdirAll(a.dir, 0700); err != nil {
		return nil, err
	}
	return openVortexAbsoluteDirectory(a.dir)
}

// Caller holds liveRecipeMu. The work reads only private storage and never
// takes the game locks during disk I/O.
func (a *App) loadLiveRecipeBook(root *os.Root) error {
	a.mu.Lock()
	ready := a.liveRecipes.ready
	blocked := a.liveRecipes.blocked
	a.mu.Unlock()
	if ready {
		if blocked {
			return errors.New("The signed repair registry could not be verified.")
		}
		return nil
	}
	book, err := readLiveRecipeRegistry(root)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.liveRecipes = liveRecipeBook{ready: true, blocked: true}
		a.counters["Signed repair registry rejected"]++
		a.record(event{time.Now().UTC(), "warn", "Player Sync", "The signed repair registry could not be verified. No new signed repairs can be selected."})
		return err
	}
	a.liveRecipes = book
	if book.latest.digest != "" {
		a.counters["Signed repair registry loaded"]++
	}
	return nil
}

func (a *App) acceptLiveRecipe(root *os.Root, row verifiedLiveRecipe) (bool, error) {
	a.liveRecipeMu.Lock()
	defer a.liveRecipeMu.Unlock()
	if err := a.loadLiveRecipeBook(root); err != nil {
		return false, errors.New("The signed repair registry is unavailable.")
	}
	a.mu.Lock()
	next, changed, err := a.liveRecipes.importOffer(row)
	if err != nil {
		a.counters["Signed repair revision conflicts"]++
	} else if changed {
		a.liveRecipes.writing = true
	}
	a.mu.Unlock()
	if err != nil || !changed {
		return false, err
	}
	if err := writeLiveRecipeRegistry(root, next); err != nil {
		a.mu.Lock()
		a.liveRecipes.writing = false
		a.mu.Unlock()
		a.flag("Signed repair registry writes failed", "warn", "Could not safely record the signed repair revision.")
		return false, errors.New("Could not save the signed repair package.")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.liveRecipes = next
	now := time.Now()
	a.counters["Signed repair packages accepted"]++
	message := "A signed repair is ready to review in Live repairs."
	if row.recipe.Revoked {
		a.counters["Signed repair revocations accepted"]++
		message = "Player Sync recorded a signed repair revocation."
	}
	a.record(event{now.UTC(), "info", "Player Sync", message})
	if p := a.repairChannel.pending; p != nil && p.recipeDigest != "" && p.status.Operation == "activate" {
		offer, ok := next.offer(now)
		if !ok || p.recipeDigest != offer.digest {
			a.finishRepairCommandLocked("revoked")
		}
	}
	return true, nil
}

func (a *App) importLiveRecipe(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, liverecipe.MaxBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		writeError(w, http.StatusBadRequest, errors.New("Select a signed repair JSON package within the size limit."))
		return
	}
	recipe, err := liverecipe.Verify(data, time.Now())
	if err != nil {
		a.flag("Signed repair uploads rejected", "warn", "A repair package failed signature, schema or expiry verification.")
		writeError(w, http.StatusBadRequest, errors.New("The repair package is invalid or expired."))
		return
	}
	root, err := a.openLiveRecipeRoot()
	if err != nil {
		writeError(w, http.StatusConflict, errors.New("The signed repair registry is unavailable."))
		return
	}
	defer root.Close()
	changed, err := a.acceptLiveRecipe(root, verifiedLiveRecipe{recipe: recipe, digest: liverecipe.Digest(recipe), envelope: data})
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		OK       bool `json:"ok"`
		Imported bool `json:"imported"`
	}{true, changed})
}

func (a *App) watchLiveRecipes(ctx context.Context) {
	ticker := time.NewTicker(liveRecipePollInterval)
	defer ticker.Stop()
	for {
		a.scanLiveRecipeInbox(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) scanLiveRecipeInbox(ctx context.Context) {
	done, ok := a.beginDesktopOperation()
	if !ok {
		return
	}
	defer done()
	root, err := a.openLiveRecipeRoot()
	if err != nil {
		a.noteOnce("Signed repair inbox unavailable", "warn", "The signed repair inbox could not be opened.", true)
		return
	}
	defer root.Close()
	a.liveRecipeMu.Lock()
	err = a.loadLiveRecipeBook(root)
	a.liveRecipeMu.Unlock()
	if err != nil {
		return
	}
	if err := root.Mkdir(liveRecipeInboxName, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		a.noteOnce("Signed repair inbox unavailable", "warn", "The signed repair inbox could not be opened.", true)
		return
	}
	inbox, err := openVortexDirectories(root, liveRecipeInboxName)
	if err != nil {
		a.noteOnce("Signed repair inbox unavailable", "warn", "The signed repair inbox could not be opened.", true)
		return
	}
	defer inbox.Close()
	files, err := inbox.Open(".")
	if err != nil {
		return
	}
	names, err := files.Readdirnames(liveRecipeInboxLimit + 1)
	files.Close()
	if err != nil && !errors.Is(err, io.EOF) || len(names) > liveRecipeInboxLimit {
		a.noteOnce("Signed repair inbox unavailable", "warn", "The signed repair inbox could not be checked within its file limit.", true)
		return
	}
	a.noteOnce("Signed repair inbox unavailable", "info", "", false)
	for _, name := range names {
		if ctx.Err() != nil {
			return
		}
		if !strings.EqualFold(filepath.Ext(name), ".json") {
			continue
		}
		raw, _, err := readObservedSnapshotLeaf(inbox, name, liverecipe.MaxBytes,
			snapshotLeafIO{openObservedSnapshotLeaf, (*os.Root).Lstat})
		if err != nil {
			a.mu.Lock()
			a.counters["Signed repair inbox files unreadable"]++
			a.mu.Unlock()
			continue
		}
		r, err := liverecipe.Verify(raw, time.Now())
		if err != nil {
			a.mu.Lock()
			a.counters["Signed repair inbox files rejected"]++
			a.mu.Unlock()
			continue
		}
		_, _ = a.acceptLiveRecipe(root, verifiedLiveRecipe{recipe: r, digest: liverecipe.Digest(r), envelope: raw})
	}
}
