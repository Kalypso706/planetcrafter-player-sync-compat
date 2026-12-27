package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"slices"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
)

const (
	liveModuleRegistryName = "live-module-registry.json"
	liveModuleMaxIDs       = 16
	liveModuleStoreLimit   = 2*livemodule.MaxBytes*liveModuleMaxIDs + 4096
	liveModuleScanInterval = 15 * time.Second
	liveModuleProofAge     = 30 * time.Second
)

type verifiedLiveModule struct {
	module   livemodule.Module
	digest   string
	envelope json.RawMessage
}

type liveModuleEntry struct {
	latest, revocation verifiedLiveModule
}

func (e liveModuleEntry) floor() int {
	return e.revocation.module.Revision
}

func (e liveModuleEntry) offer(now time.Time) bool {
	m := e.latest
	return m.digest != "" && !m.module.Revoked && m.module.Revision > e.floor() && m.module.Expires > now.Unix()
}

type liveModuleBook struct {
	ready, blocked bool
	writingID      string
	entries        map[string]liveModuleEntry
	revision       uint64
}

// Only the watched runtime root is represented here. The game independently
// re-verifies the file and signature before using a module.
type liveModuleFiles struct {
	root   string
	proofs map[string]time.Time
}

type liveModuleDiskEntry struct {
	Latest     json.RawMessage `json:"latest"`
	Revocation json.RawMessage `json:"revocation,omitempty"`
}

type liveModuleDisk struct {
	Schema  int                   `json:"schema"`
	Entries []liveModuleDiskEntry `json:"entries"`
}

func (b liveModuleBook) orderedIDs() []string {
	ids := make([]string, 0, len(b.entries))
	for id := range b.entries {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

func (b liveModuleBook) accept(row verifiedLiveModule) (liveModuleBook, bool, error) {
	if !b.ready || b.blocked || row.digest == "" {
		return b, false, errors.New("The signed module registry is unavailable.")
	}
	id, revision := row.module.ID, row.module.Revision
	e, exists := b.entries[id]
	if !exists && len(b.entries) >= liveModuleMaxIDs {
		return b, false, errors.New("The signed module registry is full.")
	}
	if revision == e.latest.module.Revision {
		if row.digest != e.latest.digest {
			return b, false, errors.New("A different signed module already uses this revision.")
		}
		return b, false, nil
	}
	if row.module.Revoked && row.digest == e.revocation.digest {
		return b, false, nil
	}
	if revision < e.latest.module.Revision && (!row.module.Revoked || revision <= e.floor()) {
		return b, false, errors.New("This module has a newer signed revision on record.")
	}
	if revision > e.latest.module.Revision {
		e.latest = row
	}
	if row.module.Revoked && revision > e.floor() {
		e.revocation = row
	}
	entries := make(map[string]liveModuleEntry, len(b.entries)+1)
	for id, entry := range b.entries {
		entries[id] = entry
	}
	entries[id] = e
	b.entries, b.revision = entries, b.revision+1
	return b, true, nil
}

func archivedLiveModule(raw json.RawMessage) (verifiedLiveModule, error) {
	m, err := livemodule.VerifyArchived(raw)
	if err != nil {
		return verifiedLiveModule{}, err
	}
	return verifiedLiveModule{module: m, digest: livemodule.Digest(m), envelope: raw}, nil
}

func readLiveModuleBook(root *os.Root) (liveModuleBook, error) {
	b := liveModuleBook{ready: true, entries: make(map[string]liveModuleEntry)}
	raw, _, err := readObservedSnapshotLeaf(root, liveModuleRegistryName, liveModuleStoreLimit,
		snapshotLeafIO{openObservedSnapshotLeaf, (*os.Root).Lstat})
	if errors.Is(err, os.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return liveModuleBook{}, err
	}
	fields, ok := exactDiagnosticObject(raw)
	var disk struct {
		Schema  int               `json:"schema"`
		Entries []json.RawMessage `json:"entries"`
	}
	if !ok || len(fields) != 2 || json.Unmarshal(raw, &disk) != nil || disk.Schema != 1 ||
		disk.Entries == nil || len(disk.Entries) > liveModuleMaxIDs {
		return liveModuleBook{}, errors.New("Invalid signed module registry.")
	}
	for _, entry := range disk.Entries {
		fields, ok := exactDiagnosticObject(entry)
		if !ok || len(fields) == 0 || len(fields) > 2 || fields["latest"] == nil ||
			(len(fields) == 2 && fields["revocation"] == nil) {
			return liveModuleBook{}, errors.New("Invalid signed module record.")
		}
		latest, err := archivedLiveModule(fields["latest"])
		if err != nil {
			return liveModuleBook{}, err
		}
		record := liveModuleEntry{latest: latest}
		id := latest.module.ID
		if _, exists := b.entries[id]; exists {
			return liveModuleBook{}, errors.New("Duplicate signed module ID.")
		}
		if raw := fields["revocation"]; raw != nil {
			record.revocation, err = archivedLiveModule(raw)
			if err != nil {
				return liveModuleBook{}, err
			}
			revoke := record.revocation
			if revoke.module.ID != id || !revoke.module.Revoked || record.floor() > latest.module.Revision ||
				(record.floor() == latest.module.Revision && revoke.digest != latest.digest) {
				return liveModuleBook{}, errors.New("Invalid signed module revocation.")
			}
		}
		if latest.module.Revoked && record.revocation.digest != latest.digest {
			return liveModuleBook{}, errors.New("Missing signed module revocation.")
		}
		b.entries[id] = record
	}
	return b, nil
}

func writeLiveModuleBook(root *os.Root, book liveModuleBook) error {
	disk := liveModuleDisk{Schema: 1, Entries: make([]liveModuleDiskEntry, 0, len(book.entries))}
	for _, id := range book.orderedIDs() {
		entry := book.entries[id]
		disk.Entries = append(disk.Entries, liveModuleDiskEntry{Latest: entry.latest.envelope, Revocation: entry.revocation.envelope})
	}
	raw, err := json.Marshal(disk)
	if err != nil {
		return err
	}
	return writeLiveModuleFile(root, liveModuleRegistryName, raw)
}

func writeLiveModuleFile(root *os.Root, name string, raw []byte) error {
	id, err := newFriendID()
	if err != nil {
		return err
	}
	tmp := "live-module-" + id + ".tmp"
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(tmp)
	_, err = f.Write(raw)
	if err == nil {
		err = f.Sync()
	}
	if closer := f.Close(); err == nil {
		err = closer
	}
	if err != nil {
		return err
	}
	return root.Rename(tmp, name)
}

func openLiveModuleFolder(path string, create bool) (*os.Root, error) {
	root, err := openVortexAbsoluteDirectory(path)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if create {
		if err := root.Mkdir("PlayerSync", 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	parent, err := openVortexDirectories(root, "PlayerSync")
	if err != nil {
		return nil, err
	}
	defer parent.Close()
	if create {
		if err := parent.Mkdir("repair-modules", 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return openVortexDirectories(parent, "repair-modules")
}

func readLiveModuleDLL(dir *os.Root, digest string) ([]byte, error) {
	if !modpackSHA256Pattern.MatchString(digest) {
		return nil, errors.New("Invalid signed module digest.")
	}
	name := digest + ".dll"
	leaf := snapshotLeafIO{openObservedSnapshotLeaf, (*os.Root).Lstat}
	before, _, err := statObservedSnapshotLeaf(dir, name, livemodule.MaxDLLBytes, leaf)
	if err != nil {
		return nil, err
	}
	f, err := leaf.open(dir, name)
	if err != nil {
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil || !os.SameFile(before, opened) {
		f.Close()
		return nil, errors.New("The staged module changed while opening.")
	}
	raw, err := io.ReadAll(io.LimitReader(f, livemodule.MaxDLLBytes+1))
	closeErr := f.Close()
	linked, _, linkErr := statObservedSnapshotLeaf(dir, name, livemodule.MaxDLLBytes, leaf)
	if err != nil || closeErr != nil || linkErr != nil || !os.SameFile(opened, linked) ||
		len(raw) > livemodule.MaxDLLBytes {
		return nil, errors.New("The staged module changed while verifying.")
	}
	if syncDigest(raw) != digest || !managedLocalDLL(raw) {
		return nil, errors.New("Staged module DLL did not match its verified digest and format.")
	}
	return raw, nil
}

func stageLiveModuleDLL(path string, digest string, raw []byte) error {
	if !modpackSHA256Pattern.MatchString(digest) || len(raw) > livemodule.MaxDLLBytes ||
		syncDigest(raw) != digest || !managedLocalDLL(raw) {
		return errors.New("Module DLL did not match its signed digest and managed assembly format.")
	}
	dir, err := openLiveModuleFolder(path, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	existing, err := readLiveModuleDLL(dir, digest)
	if err == nil {
		if bytes.Equal(existing, raw) {
			return nil
		}
		return errors.New("The content-addressed module already has different bytes.")
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return writeLiveModuleFile(dir, digest+".dll", raw)
}

// Caller holds liveModuleMu. Neither loading nor validating the files takes
// App.mu. Workers publish a complete immutable snapshot after disk operations.
func (a *App) loadLiveModuleBook(root *os.Root) error {
	a.mu.Lock()
	ready, blocked := a.liveModules.ready, a.liveModules.blocked
	a.mu.Unlock()
	if ready {
		if blocked {
			return errors.New("The signed module registry is unavailable.")
		}
		return nil
	}
	b, err := readLiveModuleBook(root)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.liveModules = liveModuleBook{ready: true, blocked: true}
		a.counters["Signed module registry rejected"]++
		a.record(event{time.Now().UTC(), "warn", "Player Sync", "The signed module registry could not be authenticated."})
		return err
	}
	a.liveModules = b
	a.counters["Signed module registry loaded"]++
	return nil
}

func (a *App) readLiveModuleUpload(w http.ResponseWriter, req *http.Request) ([]byte, []byte, error) {
	req.Body = http.MaxBytesReader(w, req.Body, livemodule.MaxBytes+livemodule.MaxDLLBytes+(8<<10))
	reader, err := req.MultipartReader()
	if err != nil {
		return nil, nil, errors.New("Select a signed module manifest and its matching DLL.")
	}
	var manifest, dll []byte
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, errors.New("The signed module upload could not be read.")
		}
		var target *[]byte
		var limit int64
		switch part.FormName() {
		case "manifest":
			target, limit = &manifest, livemodule.MaxBytes
		case "module":
			target, limit = &dll, livemodule.MaxDLLBytes
		default:
			return nil, nil, errors.New("Unexpected signed module upload field.")
		}
		if *target != nil {
			return nil, nil, errors.New("The upload repeated a signed module file.")
		}
		raw, err := io.ReadAll(io.LimitReader(part, limit+1))
		if err != nil || len(raw) == 0 || int64(len(raw)) > limit {
			return nil, nil, errors.New("The manifest or module DLL is empty, unreadable or too large.")
		}
		*target = raw
		part.Close()
	}
	if manifest == nil {
		return nil, nil, errors.New("A signed module manifest is required.")
	}
	return manifest, dll, nil
}

func (a *App) importLiveModule(w http.ResponseWriter, req *http.Request) {
	manifest, dll, err := a.readLiveModuleUpload(w, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	m, err := livemodule.Verify(manifest, time.Now())
	if err != nil {
		a.flag("Signed module uploads rejected", "warn", "A module manifest failed signature, schema or expiry verification.")
		writeError(w, http.StatusBadRequest, errors.New("The signed module manifest is invalid or expired."))
		return
	}
	if m.Revoked != (dll == nil) ||
		(!m.Revoked && (livemodule.VerifyDLL(m, dll) != nil || !managedLocalDLL(dll))) {
		a.flag("Signed module uploads rejected", "warn", "A module upload did not match its signed DLL requirements.")
		writeError(w, http.StatusBadRequest, errors.New("Provide the matching managed DLL with an offer, or just the signed manifest for a revocation."))
		return
	}
	changed, err := a.commitLiveModuleImport(req.Context(), verifiedLiveModule{module: m, digest: livemodule.Digest(m), envelope: manifest}, dll)
	if err != nil {
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		OK       bool `json:"ok"`
		Imported bool `json:"imported"`
	}{true, changed})
}

func (a *App) commitLiveModuleImport(ctx context.Context, row verifiedLiveModule, dll []byte) (bool, error) {
	a.liveModuleMu.Lock()
	defer a.liveModuleMu.Unlock()
	disk, err := a.openLiveRecipeRoot()
	if err != nil {
		return false, errors.New("The signed module registry is unavailable.")
	}
	defer disk.Close()
	if err := a.loadLiveModuleBook(disk); err != nil {
		return false, errors.New("The signed module registry is unavailable.")
	}
	a.mu.Lock()
	m := row.module
	root := a.runtimeRootLocked()
	next, changed, err := a.liveModules.accept(row)
	if a.isCompiledRepairIDLocked(m.ID) {
		err = errors.New("This module ID belongs to a built-in repair.")
	}
	if err != nil {
		a.counters["Signed module revision conflicts"]++
		a.mu.Unlock()
		return false, err
	}
	a.liveModules.writingID = m.ID
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.liveModules.writingID = ""
		a.mu.Unlock()
	}()
	if !m.Revoked {
		if root == "" {
			return false, errors.New("Choose the BepInEx profile that should receive this signed module.")
		}
		if err := stageLiveModuleDLL(root, m.ModuleSHA256, dll); err != nil {
			a.flag("Signed module staging failed", "warn", "A verified module could not be staged in the selected runtime.")
			return false, errors.New("The signed module DLL could not be safely staged in this profile.")
		}
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	a.mu.Lock()
	current := a.runtimeRootLocked() == root
	a.mu.Unlock()
	if !m.Revoked && !current {
		return false, errors.New("The running or selected profile changed. Review the new profile before importing.")
	}
	if changed {
		if err := writeLiveModuleBook(disk, next); err != nil {
			a.flag("Signed module registry writes failed", "warn", "The signed module revision could not be recorded.")
			return false, errors.New("The signed module revision could not be saved.")
		}
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	a.liveModules = next
	if !m.Revoked && a.runtimeRootLocked() == root {
		if a.liveModuleFiles.root != root || a.liveModuleFiles.proofs == nil {
			a.liveModuleFiles = liveModuleFiles{root: root, proofs: make(map[string]time.Time)}
		}
		a.liveModuleFiles.proofs[m.ModuleSHA256] = now
		a.counters["Signed module files staged"]++
	}
	if changed {
		a.counters["Signed module manifests recorded"]++
		message := "A signed module is ready to review in Live repairs."
		if m.Revoked {
			a.counters["Signed module revocations recorded"]++
			message = "Player Sync recorded a signed module revocation."
		}
		a.record(event{now.UTC(), "info", "Player Sync", message})
		a.recheckSignedModuleRequestLocked(m.ID, now)
	}
	return changed || !m.Revoked, nil
}

func (a *App) watchLiveModules(ctx context.Context) {
	tick := time.NewTicker(liveModuleScanInterval)
	defer tick.Stop()
	for {
		a.scanLiveModuleFiles(ctx)
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (a *App) scanLiveModuleFiles(ctx context.Context) {
	a.liveModuleMu.Lock()
	defer a.liveModuleMu.Unlock()
	disk, err := a.openLiveRecipeRoot()
	if err != nil {
		a.noteOnce("Signed module registry unavailable", "warn", "The signed module registry folder could not be opened.", true)
		return
	}
	err = a.loadLiveModuleBook(disk)
	disk.Close()
	if err != nil {
		return
	}
	a.mu.Lock()
	root, book := a.runtimeRootLocked(), a.liveModules
	a.mu.Unlock()
	dir, err := openLiveModuleFolder(root, false)
	proofs := make(map[string]time.Time)
	if err == nil {
		defer dir.Close()
		for _, row := range book.entries {
			if ctx.Err() != nil {
				return
			}
			digest := row.latest.module.ModuleSHA256
			if row.offer(time.Now()) && proofs[digest].IsZero() {
				if _, err := readLiveModuleDLL(dir, digest); err == nil {
					proofs[digest] = time.Now()
				}
			}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.counters["Signed module staging scans"]++
	if root != a.runtimeRootLocked() || book.revision != a.liveModules.revision {
		a.counters["Signed module staging scans superseded"]++
		return
	}
	a.liveModuleFiles = liveModuleFiles{root: root, proofs: proofs}
}

func (a *App) liveModuleStagedLocked(root, digest string, now time.Time) bool {
	witness := a.liveModuleFiles.proofs[digest]
	return root != "" && root == a.liveModuleFiles.root && !witness.IsZero() && now.Sub(witness) <= liveModuleProofAge
}
