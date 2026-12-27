package desktop

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"planetcrafter-player-sync/internal/assistant"
)

// assistantDraft saves an inactive copy. The proposed IDs select from local
// evidence, and the desktop supplies the reviewed revision and hashes.
func (a *App) assistantDraft(ctx context.Context, root, manager, revision, name string, include, exclude []string, reviewed map[string]string) (string, error) {
	items, err := a.saveAssistantDraft(ctx, root, manager, revision, name, include, exclude, reviewed)
	if err != nil {
		a.flag("Assistant ModPack drafts refused", "warn", "A proposed ModPack copy could not be saved after review.")
		return "", err
	}
	a.flag("Assistant ModPack drafts saved", "info", "Saved a reviewed inactive ModPack copy.")
	return assistantDraftSummary(items), nil
}

func (a *App) saveAssistantDraft(ctx context.Context, root, manager, revision, name string, include, exclude []string, reviewed map[string]string) ([]packItem, error) {
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 64 || !validPackText(name, false) {
		return nil, errors.New("Enter a name of up to 64 bytes for the new ModPack.")
	}
	if err := validateAssistantDraftIDs(include, exclude); err != nil {
		return nil, err
	}
	a.operations.Lock()
	env, library, err := a.readAssistantDraftTarget(ctx, root, manager, revision)
	a.operations.Unlock()
	if err != nil {
		return nil, err
	}
	active := library.Activations[root].Active
	if active == nil {
		return nil, errors.New("Select an active ModPack before saving a copy.")
	}
	if slices.ContainsFunc(library.Profiles, func(p packProfile) bool { return strings.EqualFold(p.Name, name) }) {
		return nil, errors.New("That ModPack name is already in use. Enter a new name.")
	}
	items, err := assistantDraftItems(root, active.Items, include, exclude, reviewed)
	if err != nil {
		return nil, err
	}
	if err := saveNamedPackProfile(&library, packProfileForm{Name: name, Items: items}); err != nil {
		return nil, err
	}

	a.operations.Lock()
	defer a.operations.Unlock()
	current, err := a.packEnvironment(root, true)
	if err != nil {
		return nil, err
	}
	if !samePackEnvironment(env, current) {
		return nil, errors.New("The selected installation changed. Request a new ModPack draft.")
	}
	// The operations lock serializes consent and selection changes with this
	// commit. The store compares the reviewed revision at the atomic write.
	if err := a.checkAssistantDraftConsent(ctx); err != nil {
		return nil, err
	}
	_, err = savePackLibrary(a.dir, revision, library)
	return items, err
}

func assistantDraftSummary(items []packItem) string {
	selected := packItemsByID(items)
	var dependencyReview packPlan
	checkPackDependencies(&dependencyReview, selected, selected, false)
	message := "Saved an inactive ModPack copy. Validate its dependencies and launch before using it for multiplayer."
	if len(dependencyReview.Warnings) > 0 {
		message += "\n\n" + strings.Join(dependencyReview.Warnings, "\n")
	}
	return message
}

// Call under operations so saved settings and the library can be read
// together. Release operations before hashing the local inventory.
func (a *App) readAssistantDraftTarget(ctx context.Context, root, manager, revision string) (packEnvironment, packLibrary, error) {
	if err := a.checkAssistantDraftConsent(ctx); err != nil {
		return packEnvironment{}, packLibrary{}, err
	}
	env, err := a.packEnvironment(root, true)
	if err != nil {
		return packEnvironment{}, packLibrary{}, err
	}
	if manager != env.manager || manager == "" || manager == "unknown" {
		return packEnvironment{}, packLibrary{}, errors.New("The selected mod manager changed. Request a new ModPack draft.")
	}
	library, current, err := loadPackLibrary(a.dir)
	if err == nil && revision != current {
		err = errPackLibraryChanged
	}
	return env, library, err
}

func (a *App) checkAssistantDraftConsent(ctx context.Context) error {
	a.mu.Lock()
	enabled := a.config.Assistant
	a.mu.Unlock()
	if !enabled {
		return errors.New("Enable the assistant before saving an assistant draft.")
	}
	return ctx.Err()
}

func validateAssistantDraftIDs(include, exclude []string) error {
	count := len(include) + len(exclude)
	if count == 0 || count > assistant.MaxDraftChanges || len(include) > modpackMaxEntries || len(exclude) > modpackMaxEntries {
		return errors.New("A ModPack draft needs at least one change within the review limit.")
	}
	seen := make(map[string]bool, count)
	for _, list := range [][]string{include, exclude} {
		for _, id := range list {
			if id == "" || id != modpackID(id+".dll") || seen[id] {
				return errors.New("The proposed ModPack changes contain an invalid or repeated mod ID.")
			}
			if id == modpackID(bridgeDLL) || id == "modconfmenu" || strings.HasPrefix(id, "modconfmenu.") ||
				id == "bepinex" || strings.HasPrefix(id, "bepinex.") {
				return errors.New("The proposed ModPack changes include a protected game dependency.")
			}
			seen[id] = true
		}
	}
	return nil
}

func assistantDraftItems(root string, active []packItem, include, exclude []string, reviewed map[string]string) ([]packItem, error) {
	selected := packItemsByID(active)
	for _, id := range exclude {
		item := selected[id]
		if item.ID == "" || !packItemEnabled(item, false) || !modpackSHA256Pattern.MatchString(item.SHA256) {
			return nil, fmt.Errorf("Only enabled entries with a verified pin can be removed from a ModPack copy (%s).", id)
		}
		delete(selected, id)
	}
	if len(include) != 0 {
		required := make(map[string]bool, len(include))
		for _, id := range include {
			if !modpackSHA256Pattern.MatchString(reviewed[id]) {
				return nil, fmt.Errorf("The review did not verify the deployed file for %s.", id)
			}
			item := selected[id]
			if item.ID != "" && (item.Role != "excluded" || item.SHA256 != reviewed[id]) {
				return nil, fmt.Errorf("The proposed inclusion would replace an existing ModPack entry (%s).", id)
			}
			required[id] = true
		}
		inventory, err := scanModpack(root, required)
		if err != nil || inventory.incomplete || len(inventory.warnings) != 0 {
			return nil, errors.New("The deployed mod inventory needs review before saving this copy.")
		}
		for _, id := range include {
			deployed := inventory.files[id]
			if deployed.copies != 1 || deployed.digest != reviewed[id] {
				return nil, fmt.Errorf("The deployed file for %s changed or was ambiguous. Request a new ModPack draft.", id)
			}
			item := selected[id]
			if item.ID == "" {
				item = packItem{ID: id, SHA256: deployed.digest}
				if release, ok := findModpackRelease(id, deployed.digest); ok {
					item.Version = release.version
				}
			}
			item.Role = "optional"
			selected[id] = item
		}
	}
	items := make([]packItem, 0, len(selected))
	for _, item := range selected {
		items = append(items, item)
	}
	return normalizePackItems(items)
}
