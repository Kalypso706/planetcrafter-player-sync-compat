package desktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"
)

// Cache entries locate the provider. Only a freshly read entry can supply
// data to compare, validate, or save as a new profile.
func (a *App) freshInventorySelection(ctx context.Context, form profileInventoryForm, scope profileInventoryScope) ([]profileInventoryEntry, error) {
	a.mu.Lock()
	if a.profileInventoryScopeLocked() != scope {
		a.mu.Unlock()
		return nil, errors.New("The selected installation changed. Refresh Profile inventory.")
	}
	cached := a.profileInventory.entries
	a.mu.Unlock()
	selected, err := knownInventoryProfile(cached, form.ID, form.Revision)
	if err != nil {
		return nil, err
	}
	targets := []profileInventoryEntry{selected}
	if form.Action == "compare" {
		other, err := knownInventoryProfile(cached, form.OtherID, form.OtherRevision)
		if err != nil {
			return nil, err
		}
		targets = append(targets, other)
	}
	observed := make(map[string][]profileInventoryEntry, len(targets))
	out := make([]profileInventoryEntry, 0, len(targets))
	for _, wanted := range targets {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		provider := wanted.Source
		if provider == "thunderstore" {
			provider = "r2modman"
		}
		current, seen := observed[provider]
		if !seen {
			current, err = a.readInventoryProvider(ctx, scope, provider)
			if err != nil {
				return nil, err
			}
			observed[provider] = current
		}
		fresh, err := knownInventoryProfile(current, wanted.ID, wanted.Revision)
		if err != nil {
			return nil, err
		}
		out = append(out, fresh)
	}
	return out, ctx.Err()
}

func (a *App) readInventoryProvider(ctx context.Context, scope profileInventoryScope, provider string) ([]profileInventoryEntry, error) {
	var entries []profileInventoryEntry
	var warnings []string
	switch provider {
	case "saved":
		library, _, err := loadPackLibrary(a.dir)
		if err != nil {
			return nil, errors.New("The saved ModPack library could not be read.")
		}
		entries = savedInventoryProfiles(library, scope)
	case "r2modman":
		entries, warnings = a.scanR2ProfileInventory(ctx, scope)
	case "vortex":
		entries, warnings = a.scanVortexProfileInventory(ctx, scope)
	case "managed":
		entries, warnings = a.scanNativeProfileInventory(ctx, scope)
	default:
		return nil, errors.New("No current evidence is available for the selected profile source.")
	}
	entries, normalizedWarnings := normalizeInventoryProfiles(entries)
	if len(warnings)+len(normalizedWarnings) != 0 {
		a.flag("Profile inventory provider review warnings", "info", "A profile source reported incomplete evidence during review.")
	}
	return entries, ctx.Err()
}

func (a *App) reviewProfileInventory(ctx context.Context, form profileInventoryForm, scope profileInventoryScope) (profileInventoryView, error) {
	entries, err := a.freshInventorySelection(ctx, form, scope)
	if err != nil {
		return profileInventoryEmpty(), err
	}
	if err := a.reviewInventoryLibraryRevision(form.LibraryRevision); err != nil {
		return profileInventoryEmpty(), err
	}
	view := inventoryReviewPlan(form.Action, entries, scope, nil)
	if err := a.reviewInventoryLibraryRevision(form.LibraryRevision); err != nil {
		return profileInventoryEmpty(), err
	}
	return view, ctx.Err()
}

func (a *App) reviewInventoryLibraryRevision(expected string) error {
	if expected == "" {
		return nil
	}
	_, current, err := loadPackLibrary(a.dir)
	if err != nil || current != expected {
		return errPackLibraryChanged
	}
	return nil
}

type inventoryDeploymentObservation struct {
	items    []packItem
	warnings []string
	err      error
}

func inventoryReviewUsesDeployment(target profileInventoryEntry, scope profileInventoryScope) bool {
	return scope.root != "" && (target.Source == "saved" ||
		(target.Active && target.root != "" && steamPathKey(target.root) == steamPathKey(scope.root)))
}

func readInventoryDeployment(scope profileInventoryScope) *inventoryDeploymentObservation {
	items, warnings, err := inventoryPackItems(scope.root)
	return &inventoryDeploymentObservation{items, warnings, err}
}

func inventoryReviewPlan(action string, entries []profileInventoryEntry, scope profileInventoryScope, deployment *inventoryDeploymentObservation) profileInventoryView {
	view := profileInventoryEmpty()
	for _, e := range entries {
		view.Profiles = append(view.Profiles, e.profileInventoryProfile)
	}
	if slices.ContainsFunc(entries, func(e profileInventoryEntry) bool { return e.Status != "ready" }) {
		view.Warnings = append(view.Warnings, "At least one profile has incomplete evidence. Unknown files cannot be verified.")
	}
	target := entries[0]
	manager := target.Manager
	if manager == "unknown" {
		manager = scope.manager
	}
	actual := target.items
	actualComplete := target.Status == "ready"
	switch action {
	case "compare":
		actual = entries[1].items
		actualComplete = entries[1].Status == "ready"
		view.Result = "Compared reviewed profile contents. Runtime validation requires a game launch."
	case "validate":
		view.Result = "Checked the current staged files and known dependencies. Runtime validation requires a game launch."
		if inventoryReviewUsesDeployment(target, scope) {
			if deployment == nil {
				deployment = readInventoryDeployment(scope)
			}
			actual, actualComplete = deployment.items, deployment.err == nil && len(deployment.warnings) == 0
			if deployment.err != nil {
				view.Warnings = append(view.Warnings, "The selected deployment could not be read. No disk match was established.")
			}
			view.Warnings = append(view.Warnings, deployment.warnings...)
			view.Result = "Compared this profile with DLLs in the selected installation. Runtime validation requires a game launch."
		} else if target.Source == "saved" {
			view.Warnings = append(view.Warnings, "Select a deployment to validate these saved pins against disk.")
			view.Result = "Checked the saved profile and its known dependency rules."
		} else if target.Evidence == "manager" {
			view.Result = "Reviewed the manager's package metadata. Staged files could not be verified."
		}
	}
	plan := withPackScanWarnings(packPlanForMode(target.items, actual, "host", manager, bindingView{}), view.Warnings)
	for i := range plan.Entries {
		row := &plan.Entries[i]
		if (row.Status == "missing" && !actualComplete) ||
			(row.Status == "extra" && target.Status != "ready") ||
			(row.Status == "installed" && (row.SHA256 == "" || row.InstalledSHA256 == "")) {
			row.Status = "unresolved"
			plan.Ready = false
		}
	}
	if action == "validate" {
		for _, row := range plan.Entries {
			if row.Status == "extra" || row.Status == "unmapped" {
				plan.Ready = false
				plan.Warnings = append(plan.Warnings, "Additional or unresolved DLLs need review before the deployment can match this profile.")
				break
			}
		}
	}
	view.Plan, view.Phase = &plan, "ready"
	return view
}

func (a *App) cloneInventoryProfile(ctx context.Context, form profileInventoryForm, scope profileInventoryScope, assistantConsent bool) (profileInventoryView, error) {
	view := profileInventoryEmpty()
	entries, err := a.freshInventorySelection(ctx, form, scope)
	if err != nil {
		return view, err
	}
	source := entries[0]
	if !source.Cloneable {
		return view, errors.New("This source does not have a complete portable profile to copy.")
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	current := a.profileInventoryScopeLocked() == scope && (!assistantConsent || a.config.Assistant)
	a.mu.Unlock()
	if !current || ctx.Err() != nil {
		return view, errors.New("The selected installation, Assistant permission or copy request changed.")
	}
	library, revision, err := loadPackLibrary(a.dir)
	if err != nil {
		return view, errors.New("The saved ModPack library could not be read.")
	}
	if revision != form.LibraryRevision {
		return view, errPackLibraryChanged
	}
	if slices.ContainsFunc(library.Profiles, func(p packProfile) bool { return strings.EqualFold(p.Name, form.Name) }) {
		return view, errors.New("That ModPack name is already in use. Choose a new name.")
	}
	if err := saveNamedPackProfile(&library, packProfileForm{Name: form.Name, Items: source.items}); err != nil {
		return view, err
	}
	if err := ctx.Err(); err != nil {
		return view, err
	}
	revision, err = savePackLibrary(a.dir, revision, library)
	if err != nil {
		return view, err
	}
	view.Result = "Saved an inactive ModPack copy. Validate its files and dependencies before activation."
	view.LibraryRevision, view.Phase = revision, "ready"
	a.publishInventoryClone(scope, library, revision)
	return view, nil
}

func (a *App) publishInventoryClone(scope profileInventoryScope, library packLibrary, revision string) {
	saved, _ := normalizeInventoryProfiles(savedInventoryProfiles(library, scope))
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.profileInventoryScopeLocked() == scope && a.profileInventory.scope == scope {
		catalog := slices.Clone(a.profileInventory.entries)
		catalog = slices.DeleteFunc(catalog, func(e profileInventoryEntry) bool { return e.Source == "saved" })
		// Preserve immutable normalized rows. Their revision includes
		// evidence beyond the display limit.
		catalog = append(catalog, saved...)
		slices.SortFunc(catalog, inventoryProfileCompare)
		catalog = catalog[:min(profileInventoryLimit, len(catalog))]
		profiles := make([]profileInventoryProfile, 0, len(catalog))
		for _, e := range catalog {
			profiles = append(profiles, e.profileInventoryProfile)
		}
		a.profileInventory.entries = catalog
		a.profileInventory.view.Profiles = profiles
		a.profileInventory.view.LibraryRevision = revision
	}
	a.counters["Profile inventory inactive copies saved"]++
	a.record(event{time.Now().UTC(), "info", "Player Sync", "Profile inventory saved a reviewed ModPack copy without activating it."})
}

func (a *App) assistantProfileInventory(ctx context.Context) profileInventoryView {
	view := a.profileInventorySnapshot()
	if view.Phase == "idle" {
		_, _ = a.startProfileInventory(profileInventoryForm{Action: "refresh"})
	}
	a.mu.Lock()
	job := a.profileInventory.job
	a.mu.Unlock()
	if job != nil && len(view.Profiles) == 0 {
		select {
		case <-ctx.Done():
		case <-job.done:
		}
	}
	return a.profileInventorySnapshot()
}

func (a *App) assistantInventoryReview(ctx context.Context, form profileInventoryForm) (profileInventoryView, error) {
	if (form.Action != "compare" && form.Action != "validate") || validateProfileInventoryForm(form) != nil {
		return profileInventoryView{}, errors.New("Choose a reviewed profile for Assistant inventory analysis.")
	}
	a.mu.Lock()
	a.syncProfileInventoryLocked()
	scope := a.profileInventory.scope
	a.counters["Assistant profile inventory reviews"]++
	a.mu.Unlock()
	view, err := a.reviewProfileInventory(ctx, form, scope)
	a.mu.Lock()
	current := a.profileInventoryScopeLocked() == scope
	a.mu.Unlock()
	if !current || err != nil {
		a.flag("Assistant profile inventory unresolved", "warn", "The Assistant could not establish a current profile inventory comparison.")
		if err != nil {
			return view, err
		}
		return view, errors.New("The selected installation changed during profile review.")
	}
	return view, nil
}

func (a *App) assistantInventoryReviewPair(ctx context.Context, form profileInventoryForm) (comparison, left, right profileInventoryView, err error) {
	if form.Action != "compare" || validateProfileInventoryForm(form) != nil {
		err = errors.New("Choose two reviewed profiles to compare.")
		return
	}
	a.mu.Lock()
	a.syncProfileInventoryLocked()
	scope := a.profileInventory.scope
	a.counters["Assistant profile inventory pair reviews"]++
	a.mu.Unlock()
	entries, err := a.freshInventorySelection(ctx, form, scope)
	if err != nil {
		return
	}
	if err = a.reviewInventoryLibraryRevision(form.LibraryRevision); err != nil {
		return
	}
	var deployment *inventoryDeploymentObservation
	if slices.ContainsFunc(entries, func(e profileInventoryEntry) bool { return inventoryReviewUsesDeployment(e, scope) }) {
		deployment = readInventoryDeployment(scope)
	}
	comparison = inventoryReviewPlan("compare", entries, scope, nil)
	left = inventoryReviewPlan("validate", entries[:1], scope, deployment)
	right = inventoryReviewPlan("validate", entries[1:], scope, deployment)
	a.mu.Lock()
	current := a.profileInventoryScopeLocked() == scope
	a.mu.Unlock()
	if !current {
		err = errors.New("The selected installation changed during profile review.")
	} else if err = ctx.Err(); err == nil {
		err = a.reviewInventoryLibraryRevision(form.LibraryRevision)
	}
	return
}

func (a *App) assistantInventoryClone(ctx context.Context, form profileInventoryForm) (profileInventoryView, error) {
	if form.Action != "clone" || validateProfileInventoryForm(form) != nil {
		return profileInventoryView{}, errors.New("Choose the reviewed source and name for the inactive copy.")
	}
	a.mu.Lock()
	a.syncProfileInventoryLocked()
	scope := a.profileInventory.scope
	a.mu.Unlock()
	view, err := a.cloneInventoryProfile(ctx, form, scope, true)
	if err != nil {
		a.flag("Assistant profile inventory copies refused", "warn", "A reviewed profile copy could not be saved.")
	}
	return view, err
}
