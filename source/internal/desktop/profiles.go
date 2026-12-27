package desktop

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type packProfileForm struct {
	Action      string     `json:"action"`
	Revision    string     `json:"revision"`
	Root        string     `json:"root"`
	ID          string     `json:"id"`
	OtherID     string     `json:"other_id"`
	Name        string     `json:"name"`
	Description string     `json:"description"`
	Items       []packItem `json:"items"`
	Code        string     `json:"code"`
	Mode        string     `json:"mode"`
	SourceRef   string     `json:"source_ref"`
	Label       string     `json:"label"`
	Confirm     bool       `json:"confirm,omitempty"`
}

type packProfilesView struct {
	OK                bool             `json:"ok"`
	Revision          string           `json:"revision"`
	Profiles          []packProfile    `json:"profiles"`
	Backups           []packBackupView `json:"backups"`
	ActiveIDs         []string         `json:"active_ids"`
	Active            *packProfile     `json:"active"`
	Previous          *packProfile     `json:"previous"`
	Items             *[]packItem      `json:"items,omitempty"`
	Code              string           `json:"code,omitempty"`
	Path              string           `json:"path,omitempty"`
	Plan              *packPlan        `json:"plan,omitempty"`
	Warnings          []string         `json:"warnings,omitempty"`
	BackupID          string           `json:"backup_id,omitempty"`
	RestoredProfileID string           `json:"restored_profile_id,omitempty"`

	manifestLinks int
}

type packEnvironment struct {
	manager   string
	settings  configRevision
	directory os.FileInfo
	bindings  bindingView
}

var errPackLibraryChanged = errors.New("the ModPack profile library changed. Refresh it and review the action again")

func packLibraryView(library packLibrary, revision, root string) packProfilesView {
	activation := library.Activations[root]
	return packProfilesView{
		OK: true, Revision: revision, Profiles: library.Profiles, Active: activation.Active, Previous: activation.Previous,
		Backups: packBackupViews(library.Backups), ActiveIDs: activePackIDs(library.Activations),
	}
}

func (a *App) getPackProfiles(w http.ResponseWriter, _ *http.Request) {
	a.operations.Lock()
	library, revision, err := loadPackLibrary(a.dir)
	a.mu.Lock()
	root := a.config.Root
	a.mu.Unlock()
	a.operations.Unlock()
	if err != nil {
		a.flag("ModPack library read failures", "warn", "Could not read the saved ModPack profile library.")
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, packLibraryView(library, revision, root))
}

// The operations lock covers local settings and library checks. Inventory
// scans run between checks so they do not hold up unrelated desktop work.
func (a *App) packEnvironment(root string, inspectFiles bool) (packEnvironment, error) {
	a.mu.Lock()
	current, manager, bindings := a.config.Root, selectedManager(a.config, root), a.bindings
	a.mu.Unlock()
	if current != root {
		return packEnvironment{}, errors.New("the selected installation changed. Refresh ModPack Profiles")
	}
	if root != "" || a.diskRevision.present {
		if err := a.verifySavedManager(root, manager); err != nil {
			return packEnvironment{}, err
		}
	} else {
		_, currentSettings, err := readSettingsFile(filepath.Join(a.dir, "settings.json"))
		if err != nil || currentSettings != a.diskRevision {
			return packEnvironment{}, errors.New("the saved installation could not be verified")
		}
	}
	env := packEnvironment{manager: manager, settings: a.diskRevision}
	if !inspectFiles {
		return env, nil
	}
	if root == "" {
		return packEnvironment{}, errors.New("select and save a BepInEx installation first")
	}
	resolved, err := resolveRoot(root)
	if err != nil || resolved != root {
		return packEnvironment{}, errors.New("the selected BepInEx installation could not be verified")
	}
	env.directory, err = os.Lstat(root)
	if err != nil || !env.directory.IsDir() || bridgeReparse(env.directory) {
		return packEnvironment{}, errors.New("the saved profile directory could not be verified")
	}
	if bindings.Status != "" {
		env.bindings = bindingAge(bindings, time.Now())
	}
	return env, nil
}

func samePackEnvironment(reviewed, now packEnvironment) bool {
	return reviewed.manager == now.manager && reviewed.settings == now.settings &&
		(reviewed.directory == nil || (now.directory != nil && os.SameFile(reviewed.directory, now.directory)))
}

func (a *App) postPackProfiles(w http.ResponseWriter, r *http.Request) {
	var form packProfileForm
	if !readJSON(w, r, &form) {
		return
	}
	fail := func(status int, err error) {
		a.flag("ModPack profile actions blocked", "warn", "A ModPack profile action could not be completed. Review the details before retrying.")
		writeError(w, status, err)
	}
	inspectFiles, err := checkPackProfileAction(form)
	if err != nil {
		fail(http.StatusBadRequest, err)
		return
	}
	a.operations.Lock()
	env, err := a.packEnvironment(form.Root, inspectFiles)
	library, revision, loadErr := loadPackLibrary(a.dir)
	a.operations.Unlock()
	if err != nil {
		fail(http.StatusConflict, err)
		return
	}
	if loadErr != nil {
		fail(http.StatusInternalServerError, loadErr)
		return
	}
	if form.Revision != revision {
		fail(http.StatusConflict, errPackLibraryChanged)
		return
	}
	reviewed := func(change bool) error {
		a.operations.Lock()
		defer a.operations.Unlock()
		current, err := a.packEnvironment(form.Root, inspectFiles)
		if err != nil {
			return err
		}
		if !samePackEnvironment(env, current) {
			return errors.New("the selected installation changed during review. Refresh ModPack Profiles")
		}
		if change {
			revision, err = savePackLibrary(a.dir, revision, library)
			if err == nil && (form.Action == "activate" || form.Action == "restore") {
				a.mu.Lock()
				a.invalidateWorkflowReportsLocked()
				a.invalidateSuggestionsLocked()
				a.resetAssistantLocked()
				a.mu.Unlock()
			}
			return err
		}
		_, currentRevision, err := loadPackLibrary(a.dir)
		if err != nil {
			return err
		}
		if revision != currentRevision {
			return errPackLibraryChanged
		}
		return nil
	}
	output, changed, err := applyPackProfileAction(&library, form, env)
	if err != nil {
		fail(http.StatusUnprocessableEntity, err)
		return
	}
	if form.Action == "file" {
		output.Path, err = saveModpackFile(output.Code, func() error { return reviewed(false) })
		output.Code = ""
	} else {
		err = reviewed(changed)
	}
	if err != nil {
		fail(http.StatusConflict, err)
		return
	}
	view := packLibraryView(library, revision, form.Root)
	view.Items, view.Code, view.Path, view.Plan, view.Warnings = output.Items, output.Code, output.Path, output.Plan, output.Warnings
	view.BackupID, view.RestoredProfileID = output.BackupID, output.RestoredProfileID
	view.manifestLinks = output.manifestLinks
	recordPackProfileResult(a, form.Action, view)
	writeJSON(w, http.StatusOK, view)
}

func checkPackProfileAction(form packProfileForm) (bool, error) {
	if form.Revision == "" {
		return false, errors.New("open ModPack Profiles to review the current library")
	}
	if form.Mode != "" && (form.Action != "compare" || (form.Mode != "host" && form.Mode != "guest")) {
		return false, errors.New("choose Host or Guest mode when comparing profiles")
	}
	switch form.Action {
	case "save", "delete", "backup", "remove", "restore_backup", "discard_backup",
		"import", "export", "file", "source":
		return false, nil
	case "inventory", "activate", "restore":
		return true, nil
	case "compare":
		return form.OtherID == "", nil
	default:
		return false, errors.New("choose a ModPack profile action")
	}
}

func applyPackProfileAction(library *packLibrary, form packProfileForm, env packEnvironment) (packProfilesView, bool, error) {
	var output packProfilesView
	switch form.Action {
	case "save":
		return output, true, saveNamedPackProfile(library, form)
	case "backup", "remove", "delete":
		id, changed, err := backUpOrRemovePackProfile(library, form)
		output.BackupID = id
		return output, changed, err
	case "restore_backup":
		id, err := restorePackBackup(library, form)
		output.RestoredProfileID = id
		return output, err == nil, err
	case "discard_backup":
		err := discardPackBackup(library, form)
		return output, err == nil, err
	case "import":
		items, err := decodePackCode(strings.TrimSpace(form.Code))
		output.Items = &items
		return output, false, err
	case "source":
		item, err := newPackSourceItem(form.SourceRef, form.Label)
		if err != nil {
			return output, false, err
		}
		items := []packItem{item}
		output.Items = &items
		return output, false, nil
	case "inventory":
		inventory, err := scanModpack(form.Root, nil)
		if err != nil {
			return output, false, err
		}
		items := inventoryPackRows(inventory)
		items = slices.DeleteFunc(items, func(item packItem) bool { return item.SHA256 == "" })
		for i := range items {
			items[i].Role = capturedPackRole(items[i])
		}
		output.Items, output.Warnings, output.manifestLinks = &items, inventory.warnings, inventory.manifestLinks
		return output, false, nil
	case "export", "file":
		items, err := selectedPackItems(library.Profiles, form)
		if err == nil {
			output.Code, err = encodePackCode(items)
		}
		return output, false, err
	case "compare":
		plan, err := comparePackProfiles(library.Profiles, form, env)
		output.Plan = &plan
		return output, false, err
	case "activate", "restore":
		plan, changed, err := planPackActivation(library, form, env)
		output.Plan = &plan
		return output, changed, err
	default:
		return output, false, errors.New("choose a ModPack profile action")
	}
}

func findPackProfile(profiles []packProfile, id string) int {
	return slices.IndexFunc(profiles, func(profile packProfile) bool { return profile.ID == id })
}

func selectedPackItems(profiles []packProfile, form packProfileForm) ([]packItem, error) {
	if form.Items != nil {
		return normalizePackItems(form.Items)
	}
	i := findPackProfile(profiles, form.ID)
	if i == -1 {
		return nil, errors.New("choose a saved ModPack profile or supply reviewed items")
	}
	return profiles[i].Items, nil
}

func newPackProfileID() (string, error) {
	var random [12]byte
	_, err := rand.Read(random[:])
	return "pack-" + hex.EncodeToString(random[:]), err
}

func saveNamedPackProfile(library *packLibrary, form packProfileForm) error {
	if form.Items == nil {
		return errors.New("include the complete reviewed ModPack item list when saving")
	}
	items, err := normalizePackItems(form.Items)
	if err != nil {
		return err
	}
	profile := packProfile{ID: form.ID, Name: strings.TrimSpace(form.Name), Description: strings.TrimSpace(form.Description), Items: items}
	index := findPackProfile(library.Profiles, form.ID)
	if profile.ID == "" {
		if len(library.Profiles) >= maxPackProfiles {
			return errors.New("the ModPack profile library is full")
		}
		profile.ID, err = newPackProfileID()
		if err != nil {
			return err
		}
	} else if index == -1 {
		return errors.New("the ModPack profile to update was not found")
	}
	if err := validatePackProfile(profile); err != nil {
		return err
	}
	if index == -1 {
		library.Profiles = append(library.Profiles, profile)
	} else {
		library.Profiles[index] = profile
	}
	return nil
}

func comparePackProfiles(profiles []packProfile, form packProfileForm, env packEnvironment) (packPlan, error) {
	target, err := selectedPackItems(profiles, form)
	if err != nil {
		return packPlan{}, err
	}
	if form.OtherID != "" {
		i := findPackProfile(profiles, form.OtherID)
		if i == -1 {
			return packPlan{}, errors.New("the ModPack profile to compare was not found")
		}
		return packPlanForMode(target, profiles[i].Items, form.Mode, env.manager, bindingView{}), nil
	}
	actual, warnings, err := inventoryPackItems(form.Root)
	if err != nil {
		return packPlan{}, err
	}
	plan := packPlanForMode(target, actual, form.Mode, env.manager, env.bindings)
	return withPackScanWarnings(plan, warnings), nil
}

func packPlanForMode(target, actual []packItem, mode, manager string, bindings bindingView) packPlan {
	if mode == "guest" {
		return buildGuestPackPlan(target, actual, manager, bindings)
	}
	return buildPackPlan(target, actual, manager, bindings)
}

func withPackScanWarnings(plan packPlan, warnings []string) packPlan {
	if len(warnings) != 0 {
		plan.Ready = false
		plan.Warnings = append(plan.Warnings, warnings...)
	}
	return plan
}

func planPackActivation(library *packLibrary, form packProfileForm, env packEnvironment) (packPlan, bool, error) {
	activation := library.Activations[form.Root]
	var target packProfile
	if form.Action == "restore" {
		if activation.Active == nil || activation.Previous == nil {
			return packPlan{}, false, errors.New("there is no previous ModPack target for this installation")
		}
		target = *activation.Previous
	} else {
		i := findPackProfile(library.Profiles, form.ID)
		if i == -1 {
			return packPlan{}, false, errors.New("choose a saved ModPack profile to activate")
		}
		target = library.Profiles[i]
	}
	actual, warnings, err := inventoryPackItems(form.Root)
	if err != nil {
		return packPlan{}, false, err
	}
	plan := withPackScanWarnings(buildPackPlan(target.Items, actual, env.manager, env.bindings), warnings)
	if len(warnings) != 0 {
		return plan, false, errors.New("the installation inventory is incomplete. Review the inventory warnings before changing targets")
	}
	if form.Action == "restore" {
		library.Activations[form.Root] = packActivation{Active: activation.Previous, Previous: activation.Active}
		return plan, true, nil
	}
	if activation.Active != nil && samePackTarget(*activation.Active, target) {
		return plan, false, nil
	}
	previous := activation.Active
	if previous == nil {
		id, err := newPackProfileID()
		if err != nil {
			return packPlan{}, false, err
		}
		savedItems := slices.Clone(actual)
		for i := range savedItems {
			savedItems[i].Role = capturedPackRole(savedItems[i])
		}
		savedItems, err = normalizePackItems(savedItems)
		if err != nil {
			return packPlan{}, false, err
		}
		previous = &packProfile{ID: id, Name: "Before activation", Items: savedItems}
	}
	library.Activations[form.Root] = packActivation{Active: &target, Previous: previous}
	return plan, true, nil
}

func samePackTarget(a, b packProfile) bool {
	return a.ID == b.ID && a.Name == b.Name && a.Description == b.Description && slices.Equal(a.Items, b.Items)
}

func recordPackProfileResult(a *App, action string, view packProfilesView) {
	if view.manifestLinks != 0 {
		a.flag("Vortex deployed manifests used", "info", fmt.Sprintf(
			"Verified %d plugin DLLs against both Vortex deployment manifests.", view.manifestLinks))
	}
	if len(view.Warnings) != 0 || (view.Plan != nil && (!view.Plan.Ready || len(view.Plan.Warnings) != 0)) {
		a.flag("ModPack plans need review", "warn", "A ModPack inventory or plan contains entries that need review.")
	}
	switch action {
	case "save":
		a.flag("ModPack profiles saved", "info", "Saved a ModPack profile in the local library.")
	case "backup":
		a.flag("ModPack backups retained", "info", "A backup of the saved ModPack profile is available locally.")
	case "delete", "remove":
		a.flag("ModPack profiles backed up and removed", "info", "Kept a backup of the ModPack profile and removed it from the list.")
	case "restore_backup":
		a.flag("ModPack backups restored", "info", "Restored a backup as a new ModPack profile.")
	case "discard_backup":
		a.flag("ModPack backups discarded", "info", "Removed a ModPack backup from local storage after confirmation.")
	case "activate", "restore":
		a.flag("ModPack target plans reviewed", "info", "Reviewed a ModPack activation or restore target for the selected installation.")
	case "file":
		a.flag("ModPack profile files saved", "info", "Saved a portable ModPack profile file to Downloads.")
	case "source":
		a.flag("ModPack source links reviewed", "info", "Reviewed a source link for a ModPack draft.")
	default:
		a.flag("ModPack profile reviews", "info", "Reviewed ModPack profile information locally.")
	}
}
