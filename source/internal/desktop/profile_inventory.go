package desktop

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	profileInventoryLimit        = 256
	profileInventoryPackageLimit = 512
	profileInventoryTimeout      = 45 * time.Second
)

type profileInventoryPackage struct {
	ID            string `json:"id"`
	Name          string `json:"name,omitempty"`
	Version       string `json:"version,omitempty"`
	SHA256        string `json:"sha256,omitempty"`
	Status        string `json:"status,omitempty"`
	Source        string `json:"source,omitempty"`
	ModID         string `json:"mod_id,omitempty"`
	FileID        string `json:"file_id,omitempty"`
	Disabled      bool   `json:"disabled,omitempty"`
	ManagerRecord bool   `json:"manager_record,omitempty"`
}

type profileInventoryProfile struct {
	ID        string                    `json:"id"`
	Name      string                    `json:"name"`
	Source    string                    `json:"source"`
	Manager   string                    `json:"manager"`
	Revision  string                    `json:"revision"`
	Evidence  string                    `json:"evidence"`
	Status    string                    `json:"status"`
	Note      string                    `json:"note,omitempty"`
	Active    bool                      `json:"active"`
	Deployed  bool                      `json:"deployed,omitempty"`
	Cloneable bool                      `json:"cloneable"`
	FileCount int                       `json:"file_count"`
	Packages  []profileInventoryPackage `json:"packages"`
}

type profileInventoryView struct {
	Phase           string                    `json:"phase"`
	Busy            bool                      `json:"busy"`
	Profiles        []profileInventoryProfile `json:"profiles"`
	LibraryRevision string                    `json:"library_revision,omitempty"`
	Error           string                    `json:"error,omitempty"`
	Warnings        []string                  `json:"warnings"`
	Plan            *packPlan                 `json:"plan,omitempty"`
	Result          string                    `json:"result,omitempty"`
	Prepared        *isolatedPlayView         `json:"prepared,omitempty"`
}

type profileInventoryForm struct {
	Action          string `json:"action"`
	ID              string `json:"id,omitempty"`
	OtherID         string `json:"other_id,omitempty"`
	Revision        string `json:"revision,omitempty"`
	OtherRevision   string `json:"other_revision,omitempty"`
	LibraryRevision string `json:"library_revision,omitempty"`
	Name            string `json:"name,omitempty"`
}

type profileInventoryEntry struct {
	profileInventoryProfile
	root, nativeID string
	items          []packItem
	cloneable      bool
}

type profileInventoryScope struct {
	root, manager string
	deployment    uint64
}

type profileInventoryJob struct {
	scope  profileInventoryScope
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// The App mutex protects both the published snapshot and current job. The
// worker scans without either application lock and replaces whole snapshots.
type profileInventoryState struct {
	scope    profileInventoryScope
	entries  []profileInventoryEntry
	view     profileInventoryView
	job      *profileInventoryJob
	prepared *isolatedPlayCandidate
}

func (a *App) profileInventoryScopeLocked() profileInventoryScope {
	return profileInventoryScope{a.config.Root, selectedManager(a.config, a.config.Root), a.managerFollow.generation}
}

func profileInventoryEmpty() profileInventoryView {
	return profileInventoryView{Phase: "idle", Profiles: []profileInventoryProfile{}, Warnings: []string{}}
}

func (a *App) syncProfileInventoryLocked() {
	scope := a.profileInventoryScopeLocked()
	if a.profileInventory.scope == scope {
		return
	}
	if job := a.profileInventory.job; job != nil {
		job.cancel()
		a.counters["Profile inventory jobs canceled"]++
		a.record(event{time.Now().UTC(), "info", "Player Sync", "A profile inventory request ended after the selected installation changed."})
	}
	a.profileInventory = profileInventoryState{scope: scope, view: profileInventoryEmpty()}
}

func (a *App) profileInventorySnapshot() profileInventoryView {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncProfileInventoryLocked()
	return a.profileInventoryViewLocked()
}

func (a *App) profileInventoryViewLocked() profileInventoryView {
	view := a.profileInventory.view
	if view.Phase == "" {
		view = profileInventoryEmpty()
	}
	view.Prepared = a.isolatedPlayViewLocked()
	return view
}

func (a *App) startProfileInventory(form profileInventoryForm) (profileInventoryView, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.syncProfileInventoryLocked()
	state := &a.profileInventory
	if state.job != nil {
		a.counters["Profile inventory busy requests"]++
		return profileInventoryView{}, errors.New("Wait for the profile inventory operation to finish.")
	}
	if a.sessionParent == nil || a.sessionParent.Err() != nil {
		return profileInventoryView{}, errors.New("The profile inventory worker is unavailable.")
	}
	if form.Action != "refresh" {
		if _, err := knownInventoryProfile(state.entries, form.ID, form.Revision); err != nil {
			a.counters["Profile inventory stale requests"]++
			return profileInventoryView{}, err
		}
		if form.Action == "compare" {
			if _, err := knownInventoryProfile(state.entries, form.OtherID, form.OtherRevision); err != nil {
				a.counters["Profile inventory stale requests"]++
				return profileInventoryView{}, err
			}
		}
	}
	if form.Action == "play" {
		if p := state.prepared; p == nil || p.id != form.ID || p.revision != form.Revision {
			a.counters["Isolated profile stale launch requests"]++
			return profileInventoryView{}, errors.New("Validate the active Vortex profile again before launching its isolated copy.")
		}
	}
	ctx, cancel := context.WithTimeout(a.sessionParent, profileInventoryTimeout)
	job := &profileInventoryJob{scope: state.scope, ctx: ctx, cancel: cancel, done: make(chan struct{})}
	view := a.profileInventoryViewLocked()
	view.Phase, view.Busy, view.Error, view.Result, view.Plan = "scanning", true, "", "", nil
	state.job, state.view = job, view
	a.counters["Profile inventory "+form.Action+" started"]++
	go a.runProfileInventory(job, form)
	return view, nil
}

func (a *App) runProfileInventory(job *profileInventoryJob, form profileInventoryForm) {
	defer job.cancel()
	defer close(job.done)
	var next profileInventoryView
	var entries []profileInventoryEntry
	var err error
	switch form.Action {
	case "refresh":
		entries, next, err = a.scanProfileInventory(job.ctx, job.scope)
	case "clone":
		next, err = a.cloneInventoryProfile(job.ctx, form, job.scope, false)
	case "play":
		next.Result, err = a.launchInventoryIsolatedPlay(job.ctx, form, job.scope)
	default:
		next, err = a.reviewProfileInventory(job.ctx, form, job.scope)
		if err == nil && form.Action == "validate" {
			a.prepareInventoryIsolatedPlay(job, form, &next)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.profileInventory.job != job || a.profileInventoryScopeLocked() != job.scope {
		a.counters["Profile inventory stale results"]++
		return
	}
	s := &a.profileInventory
	s.job = nil
	if err == nil && form.Action != "clone" && form.Action != "play" {
		err = job.ctx.Err()
	}
	if err != nil {
		s.view.Busy, s.view.Phase, s.view.Error = false, "failed", redact(err.Error())
		a.counters["Profile inventory unresolved requests"]++
		a.record(event{time.Now().UTC(), "warn", "Player Sync", "Profile inventory could not complete the " + form.Action + " request."})
		return
	}
	if form.Action == "refresh" {
		s.entries, s.view = entries, next
		if p := s.prepared; p != nil {
			if e, err := knownInventoryProfile(entries, p.id, p.revision); err != nil || !e.Active {
				s.prepared = nil
				a.counters["Isolated profile prepared copies invalidated"]++
			}
		}
		a.counters["Profile inventory profiles observed"] += uint64(len(entries))
		for _, entry := range entries {
			a.counters["Profile inventory "+entry.Source+" profiles"]++
			if entry.Status != "ready" {
				a.counters["Profile inventory profiles unresolved"]++
			}
		}
	} else {
		// Preserve the cache. A comparison or validation describes the
		// requested source revisions without replacing unrelated rows.
		s.view.Plan, s.view.Result = next.Plan, next.Result
		if next.LibraryRevision != "" {
			s.view.LibraryRevision = next.LibraryRevision
		}
	}
	s.view.Phase, s.view.Busy = "ready", false
	a.counters["Profile inventory "+form.Action+" completed"]++
	if len(next.Warnings) != 0 {
		a.counters["Profile inventory warnings observed"] += uint64(len(next.Warnings))
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Some manager profile or file evidence remains incomplete. See Profile inventory for details."})
	}
}

func (a *App) scanProfileInventory(ctx context.Context, scope profileInventoryScope) ([]profileInventoryEntry, profileInventoryView, error) {
	view := profileInventoryEmpty()
	library, revision, err := loadPackLibrary(a.dir)
	if err == nil {
		view.LibraryRevision = revision
	} else {
		view.Warnings = append(view.Warnings, "The saved ModPack library could not be read.")
	}
	entries := savedInventoryProfiles(library, scope)
	for _, provider := range []func(context.Context, profileInventoryScope) ([]profileInventoryEntry, []string){
		a.scanR2ProfileInventory, a.scanVortexProfileInventory, a.scanNativeProfileInventory,
	} {
		if err := ctx.Err(); err != nil {
			return nil, view, err
		}
		profiles, warnings := provider(ctx, scope)
		entries = append(entries, profiles...)
		view.Warnings = append(view.Warnings, warnings...)
	}
	entries, warnings := normalizeInventoryProfiles(entries)
	view.Warnings = append(view.Warnings, warnings...)
	for _, entry := range entries {
		view.Profiles = append(view.Profiles, entry.profileInventoryProfile)
	}
	view.Phase = "ready"
	return entries, view, ctx.Err()
}

func savedInventoryProfiles(library packLibrary, scope profileInventoryScope) []profileInventoryEntry {
	active := library.Activations[scope.root].Active
	profiles := make([]profileInventoryEntry, 0, len(library.Profiles)+1)
	for _, saved := range library.Profiles {
		profiles = append(profiles, inventorySavedProfile(saved, scope, active != nil && samePackTarget(saved, *active)))
	}
	if active != nil && !slices.ContainsFunc(library.Profiles, func(p packProfile) bool { return samePackTarget(p, *active) }) {
		// An activation is a snapshot. The editable library record can
		// differ from it while the saved selection stays active on disk.
		entry := inventorySavedProfile(*active, scope, true)
		entry.root, entry.nativeID = scope.root, "activation/"+active.ID
		entry.Note = "Active saved snapshot. Its pinned files can differ from the editable library entry."
		profiles = append(profiles, entry)
	}
	return profiles
}

func inventorySavedProfile(p packProfile, scope profileInventoryScope, active bool) profileInventoryEntry {
	manager := "unknown"
	if active {
		manager = scope.manager
	}
	entry := profileInventoryEntry{
		profileInventoryProfile: profileInventoryProfile{
			Name: p.Name, Source: "saved", Manager: manager, Evidence: "saved",
			Status: "ready", Active: active, Note: "Saved file pins. Verify them against a deployment before use.",
			Packages: make([]profileInventoryPackage, 0, len(p.Items)),
		},
		nativeID: p.ID, items: slices.Clone(p.Items), cloneable: true,
	}
	for _, item := range p.Items {
		pkg := profileInventoryPackage{
			ID: item.ID, Name: item.Label, Version: item.Version, SHA256: item.SHA256,
			Disabled: !packItemEnabled(item, false), Status: "pinned",
		}
		if source, _, err := canonicalPackSource(item.SourceRef); err == nil {
			pkg.Source = source
		}
		switch {
		case pkg.Disabled:
			pkg.Status = "disabled"
		case item.SHA256 == "":
			pkg.Status = "unresolved"
			entry.Status, entry.cloneable = "incomplete", false
		}
		entry.Packages = append(entry.Packages, pkg)
	}
	return entry
}

func inventoryProfileIdentity(e profileInventoryEntry) string {
	root := e.root
	if root != "" {
		root = filepath.Clean(root)
	}
	if runtime.GOOS == "windows" {
		root = strings.ToLower(root)
	}
	data, _ := json.Marshal([]string{e.Source, root, e.nativeID})
	return setupDigest(data)
}

func normalizeInventoryProfiles(entries []profileInventoryEntry) ([]profileInventoryEntry, []string) {
	seen := make(map[string]int, len(entries))
	var warnings []string
	entries = slices.DeleteFunc(entries, func(e profileInventoryEntry) bool {
		if e.nativeID == "" {
			warnings = append(warnings, "A manager profile had no reliable identity and was omitted.")
			return true
		}
		seen[inventoryProfileIdentity(e)]++
		return false
	})
	entries = slices.DeleteFunc(entries, func(e profileInventoryEntry) bool {
		if seen[inventoryProfileIdentity(e)] > 1 {
			warnings = append(warnings, "Conflicting records used the same manager profile identity and were omitted.")
			return true
		}
		return false
	})
	for i := range entries {
		e := &entries[i]
		e.ID = inventoryProfileIdentity(*e)
		e.Packages = append([]profileInventoryPackage{}, e.Packages...)
		e.items = append([]packItem{}, e.items...)
		// Canonicalize exact records. Package display labels, enabled states,
		// versions and content pins remain meaningful after manager reorder.
		slices.SortFunc(e.Packages, inventoryPackageCompare)
		slices.SortFunc(e.items, func(a, b packItem) int {
			return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Version, b.Version), cmp.Compare(a.SHA256, b.SHA256),
				cmp.Compare(a.Role, b.Role), cmp.Compare(a.SourceRef, b.SourceRef), cmp.Compare(a.Label, b.Label))
		})
		if e.cloneable {
			items, err := normalizePackItems(e.items)
			if err != nil {
				e.cloneable = false
				e.Status, e.Note = "incomplete", "The profile does not have an unambiguous portable DLL inventory."
			} else {
				e.items = items
			}
		}
		e.Cloneable = e.cloneable
		e.FileCount = 0
		for _, item := range e.items {
			if item.SHA256 != "" && packItemEnabled(item, false) {
				e.FileCount++
			}
		}
		e.Revision = inventoryProfileRevision(*e)
		if len(e.Packages) > profileInventoryPackageLimit {
			e.Packages = e.Packages[:profileInventoryPackageLimit:profileInventoryPackageLimit]
			e.Note = "The inventory contains additional packages beyond the display limit."
			warnings = append(warnings, "A profile exceeded the package display limit.")
		}
	}
	slices.SortFunc(entries, inventoryProfileCompare)
	if len(entries) > profileInventoryLimit {
		warnings = append(warnings, fmt.Sprintf("Only the first %d profiles are shown.", profileInventoryLimit))
		entries = entries[:profileInventoryLimit:profileInventoryLimit]
	}
	slices.Sort(warnings)
	return entries, slices.Compact(warnings)
}

func inventoryProfileCompare(a, b profileInventoryEntry) int {
	return cmp.Or(cmp.Compare(a.Source, b.Source), cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
}

func inventoryPackageCompare(a, b profileInventoryPackage) int {
	var disabled int
	if a.Disabled != b.Disabled {
		disabled = -1
		if a.Disabled {
			disabled = 1
		}
	}
	return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Source, b.Source),
		cmp.Compare(a.ModID, b.ModID), cmp.Compare(a.FileID, b.FileID), cmp.Compare(a.Version, b.Version),
		cmp.Compare(a.SHA256, b.SHA256), cmp.Compare(a.Status, b.Status), cmp.Compare(a.Name, b.Name), disabled)
}

func inventoryProfileRevision(e profileInventoryEntry) string {
	data, _ := json.Marshal(struct {
		ID, Source, Manager, Evidence, Status string
		Cloneable                             bool
		Packages                              []profileInventoryPackage
		Items                                 []packItem
	}{e.ID, e.Source, e.Manager, e.Evidence, e.Status, e.cloneable, e.Packages, e.items})
	return setupDigest(data)
}

func knownInventoryProfile(entries []profileInventoryEntry, id, revision string) (profileInventoryEntry, error) {
	for _, e := range entries {
		if e.ID == id && e.Revision == revision {
			return e, nil
		}
	}
	return profileInventoryEntry{}, errors.New("The selected profile or revision changed. Refresh Profile inventory and review it again.")
}
