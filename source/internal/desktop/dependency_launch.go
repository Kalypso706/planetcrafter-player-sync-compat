package desktop

import (
	"errors"
	"os"
	"path/filepath"
)

// Re-read the owned deployment even while the provider is offline. Only the
// selected manual root can have an ownership receipt. Third-party managers
// continue through their own launch and inventory checks.
func (a *App) checkProvisionLaunch(root, manager string) error {
	if !a.autoProvision || !bundledSetupAvailable() {
		return nil
	}
	defer a.requestProvision()
	if manager != "manual" {
		return nil
	}
	base := filepath.Dir(root)
	dir, err := openLocalInstallRoot(base)
	if err != nil {
		return errors.New("The installation could not be opened for dependency checks.")
	}
	defer dir.Close()
	if _, err := dir.Lstat(provisionJournalName); !errors.Is(err, os.ErrNotExist) {
		return errors.New("Dependency recovery must finish before launch.")
	}
	receipt, present, err := readProvisionReceipt(dir)
	if err != nil || !present {
		return err
	}
	switch a.provisionSnapshot().Phase {
	case "idle", "checking", "applying":
		return errors.New("Player Sync is checking dependencies. Wait for Game setup to finish and try again.")
	}
	if len(receipt.Components) != len(provisionIDs) || verifyProvisionFiles(base, provisionFileMap(receipt)) != nil {
		a.flag("Dependency launch drift", "warn", "A managed dependency changed since deployment. Rechecking the installation.")
		return errors.New("A managed dependency needs repair. Check Game setup before launching.")
	}
	return nil
}
