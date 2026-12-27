package desktop

import "errors"

// The provisioner holds operations and has verified this new deployment.
// Existing snapshots and user-defined pins must survive repeated discovery.
func (a *App) ensureProvisionProfile(root string) error {
	lib, rev, err := loadPackLibrary(a.dir)
	if err != nil {
		return err
	}
	if lib.Activations[root].Active != nil {
		return nil
	}
	items, warnings, err := inventoryPackItems(root)
	if err != nil || len(warnings) != 0 || len(items) == 0 {
		return errors.New("Cannot create the initial profile until its deployed inventory is verified")
	}
	for i := range items {
		if !startupDependency(items[i].ID) {
			return errors.New("Unexpected plugins in the new installation. Review the deployment before creating a profile")
		}
		if items[i].ID == modpackID(bridgeDLL) {
			items[i].Version = DesktopVersion
		}
		items[i].Role = capturedPackRole(items[i])
	}
	if err := addInitialPackProfile(&lib, root, items); err != nil {
		return err
	}
	if _, err := savePackLibrary(a.dir, rev, lib); err != nil {
		return err
	}
	a.flag("Initial profiles created", "info", "Created a profile for the verified Player Sync installation.")
	return nil
}

func startupDependency(id string) bool {
	return id == modpackID(bridgeDLL) || id == "modconfmenu" || id == "modconfmenu.addon"
}

func addInitialPackProfile(library *packLibrary, root string, items []packItem) error {
	if err := saveNamedPackProfile(library, packProfileForm{Name: "Player Sync", Items: items}); err != nil {
		return err
	}
	active := library.Activations[root]
	active.Active = &library.Profiles[len(library.Profiles)-1]
	library.Activations[root] = active
	return nil
}
