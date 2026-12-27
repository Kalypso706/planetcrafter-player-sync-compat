package desktop

import (
	"errors"
	"fmt"
	"slices"
)

// Caller holds operations and has already confirmed the archive and scope.
func (a *App) installAndPinLocalMod(form localModRequest, archive *localArchive, item packItem) (packProfilesView, error) {
	library, revision, err := loadPackLibrary(a.dir)
	if err != nil {
		return packProfilesView{}, err
	}
	if revision != form.revision {
		return packProfilesView{}, errPackLibraryChanged
	}
	if err := pinLocalModBuild(&library, form.profileID, form.root, item); err != nil {
		a.flag("Local mod pins blocked", "warn", "The reviewed build could not be pinned to the saved or active profile.")
		return packProfilesView{}, err
	}
	return a.commitLocalModPin(form, archive, library)
}

// The revision was checked before preparing the profile edit. The save checks
// it again after installation to catch a concurrent edit in another process.
func (a *App) commitLocalModPin(form localModRequest, archive *localArchive, library packLibrary) (packProfilesView, error) {
	if err := installLocalArchive(a.dir, form.root, form.sourceRef, archive); err != nil {
		return packProfilesView{}, err
	}
	revision, err := savePackLibrary(a.dir, form.revision, library)
	if err != nil {
		return packProfilesView{}, a.rollbackLocalModPin(form, archive, err)
	}
	a.flag("Local mod builds pinned", "info", "Saved the verified local build in the ModPack and matching active profile.")
	return packLibraryView(library, revision, form.root), nil
}

func (a *App) rollbackLocalModPin(form localModRequest, archive *localArchive, cause error) error {
	if err := removeLocalArchive(a.dir, form.root, form.sourceRef, archive.ID, archive.SHA256); err != nil {
		a.flag("Local mod pin rollbacks failed", "error", "The profile save failed and the verified local installation could not be rolled back.")
		return fmt.Errorf("the profile could not be saved and the local installation could not be rolled back. Review the installed mod before retrying: %w", errors.Join(cause, err))
	}
	a.flag("Local mod pin rollbacks", "warn", "Removed the newly installed files after the profile save failed.")
	return fmt.Errorf("the profile could not be saved. The new installation was rolled back: %w", cause)
}

func pinLocalModBuild(library *packLibrary, profileID, root string, item packItem) error {
	index := findPackProfile(library.Profiles, profileID)
	if index < 0 {
		return errPackLibraryChanged
	}
	saved := library.Profiles[index]
	if !slices.ContainsFunc(saved.Items, func(row packItem) bool { return row.SourceRef == item.SourceRef }) {
		return errPackLibraryChanged
	}
	updated, err := replaceLocalModSource(saved.Items, item)
	if err != nil {
		return err
	}
	activation := library.Activations[root]
	if activation.Active != nil && activation.Active.ID == profileID {
		active := *activation.Active
		active.Items, err = replaceLocalModSource(active.Items, item)
		if err != nil {
			return err
		}
		activation.Active = &active
		library.Activations[root] = activation
	}
	saved.Items = updated
	library.Profiles[index] = saved
	return nil
}

func replaceLocalModSource(items []packItem, item packItem) ([]packItem, error) {
	next := slices.Clone(items)
	matching := -1
	for i, row := range next {
		switch {
		case row.SourceRef == item.SourceRef:
			matching = i
		case row.ID == item.ID:
			return nil, fmt.Errorf("the profile already contains another entry for %s. Review the duplicate before installing", item.ID)
		}
	}
	if matching >= 0 {
		next[matching] = item
	} else {
		next = append(next, item)
	}
	return normalizePackItems(next)
}
