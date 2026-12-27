package desktop

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func namedManager(s string) bool {
	switch s {
	case "unknown", "vortex", "r2modman", "thunderstore", "modconfmenu", "manual":
		return true
	default:
		return false
	}
}

// ModConfMenu can manage settings in a Vortex deployment. Reads still
// require a current Vortex snapshot, manifest and verified target identity.
// Never use this predicate to authorize writes or select a Vortex profile.
func allowVortexRead(manager string) bool {
	return manager == "vortex" || manager == "modconfmenu"
}

func selectedManager(c config, root string) string {
	value := c.Managers[root]
	if !namedManager(value) {
		return "unknown"
	}
	return value
}

func legacyPermission(root, manager string) error {
	if root == "" {
		return errors.New("select a BepInEx installation first")
	}
	if manager != "manual" {
		return errors.New("DLL edits require an explicitly selected manual installation. Use your mod manager for add-ons.")
	}
	return checkManagerEvidence(root)
}

// checkManagerEvidence runs again immediately before each legacy disk mutation.
func checkManagerEvidence(root string) error {
	if setupVortexMarkers(root) {
		return errors.New("this installation has Vortex deployment metadata. Choose Vortex as its mod manager")
	}
	path := strings.ToLower(filepath.ToSlash(root))
	for _, segment := range strings.Split(path, "/") {
		switch segment {
		case "r2modmanplus-local", "thunderstore mod manager", "thunderstoremodmanager", "vortex":
			return fmt.Errorf("the selected location is in a managed %s directory", segment)
		}
	}
	locations := []string{root, filepath.Dir(root), filepath.Join(root, "plugins"), filepath.Join(root, "patchers")}
	for _, location := range locations {
		for _, marker := range []string{"mods.yml", "mods.yaml", "vortex.deployment.json", ".vortex.deployment.json", "__folder_managed_by_vortex"} {
			if _, err := os.Lstat(filepath.Join(location, marker)); err == nil {
				return fmt.Errorf("this installation has manager metadata (%s). Choose its mod manager.", marker)
			} else if !errors.Is(err, os.ErrNotExist) {
				return fmt.Errorf("could not verify the manual installation: %w", err)
			}
		}
	}
	return nil
}

func (a *App) legacyAllowed(root string) error {
	a.mu.Lock()
	selected, manager := a.config.Root, selectedManager(a.config, root)
	a.mu.Unlock()
	if root != selected {
		return errors.New("the selected installation changed")
	}
	if err := legacyPermission(root, manager); err != nil {
		return err
	}
	return a.verifySavedManager(root, manager)
}

func (a *App) verifySavedManager(root, manager string) error {
	data, revision, err := readSettingsFile(filepath.Join(a.dir, "settings.json"))
	if err != nil || !revision.present {
		return errors.New("installation selection could not be verified on disk")
	}
	var saved config
	if err := json.Unmarshal(data, &saved); err != nil || revision != a.diskRevision ||
		saved.Root != root || selectedManager(saved, root) != manager {
		return errors.New("the saved installation or manager changed. Reopen Settings.")
	}
	return nil
}
