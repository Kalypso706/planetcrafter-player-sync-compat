package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const hostDirectReceiptDir = "host-mod-installs"

type hostDirectReceipt struct {
	ID     string `json:"id"`
	SHA256 string `json:"sha256"`
}

type hostDirectRepair struct {
	item    packItem
	data    []byte
	oldFile modpackLocal
}

func hostDirectDLLPath(id string) string {
	if id == modpackID(bridgeDLL) {
		return manualSetupPath
	}
	return "plugins/PlayerSync-Host-" + id + "/" + id + ".dll"
}

func (a *App) prepareDirectHostReconcile(ctx context.Context, root string, target []packItem, inventory hostReconcileInventory) (hostReconcileApply, error) {
	if inventory.deployed.incomplete || len(inventory.deployed.warnings) != 0 {
		return nil, errors.New("Host deployment is incomplete or ambiguous. Review the installed DLLs before repairing it.")
	}
	// The cache authorizes exact DLL bytes, not deleting an unrelated mod or
	// replacing a package with separately managed assets.
	items := packItemsByID(target)
	var repairs []hostDirectRepair
	var total int64
	for _, row := range inventory.plan.Entries {
		switch {
		case row.Status == "installed", row.Status == "excluded", row.Status == "missing" && row.Role == "optional", hostImplicitPlugin(row):
			continue
		case row.Status != "missing" && row.Status != "mismatch":
			return nil, fmt.Errorf("Host profile needs review for %s (%s). Player Sync will preserve the existing deployment.", row.ID, row.Status)
		}
		item := items[row.ID]
		if !validLocalInstallID(item.ID) && item.ID != modpackID(bridgeDLL) {
			return nil, fmt.Errorf("Restore %s through automatic dependency setup before hosting.", row.ID)
		}
		old := inventory.deployed.files[row.ID]
		if old.copies != 0 && old.path != hostDirectDLLPath(row.ID) {
			return nil, fmt.Errorf("The installed %s DLL is outside Player Sync's host repair folder. Its owner must deploy the pinned build.", row.ID)
		}
		raw, err := a.hostPinnedDLL(ctx, item)
		if err != nil {
			return nil, err
		}
		total += int64(len(raw))
		if len(raw) > provisionFileLimit || total > sessionMaxBytes {
			return nil, errors.New("The host repair exceeds its verified file size limit.")
		}
		repairs = append(repairs, hostDirectRepair{item, raw, old})
	}
	if len(repairs) == 0 {
		return nil, errors.New("The active host profile has dependencies that cannot be repaired from exact cached builds.")
	}
	return func(ctx context.Context) error {
		return a.installDirectHostRepairs(ctx, root, inventory.deployed, repairs)
	}, nil
}

func hostDirectDisabled(root *os.Root, selected map[string]bool) error {
	if selected[modpackID(bridgeDLL)] {
		disabled, dErr := bridgeDisabled(root)
		pending, pErr := bridgePending(root)
		if dErr != nil || pErr != nil || disabled || pending {
			return errors.New("Verify that Player Sync is enabled and no import is pending in ModConfMenu.")
		}
	}
	count := 0
	return fs.WalkDir(root.FS(), "plugins", func(_ string, entry fs.DirEntry, err error) error {
		count++
		if err != nil || count > 12000 {
			return errors.New("Disabled plugin files could not be verified before host repair.")
		}
		if !entry.IsDir() {
			filename := strings.ToLower(entry.Name())
			if id, found := strings.CutSuffix(filename, ".disabled"); found && selected[modpackID(id)] {
				return fmt.Errorf("The pinned %s DLL has a disabled copy. Review its manager state before repairing it.", modpackID(id))
			}
		}
		return nil
	})
}

type hostDirectWrite struct {
	root          *os.Root
	name          string
	before, after []byte
}

func (a *App) installDirectHostRepairs(ctx context.Context, root string, before modpackInventory, repairs []hostDirectRepair) (result error) {
	if err := checkManagerEvidence(root); err != nil {
		return errors.New("The host files are owned by another manager.")
	}
	current, err := scanModpackWithLinks(root, nil, false)
	if err != nil || current.incomplete || len(current.warnings) != 0 || !maps.Equal(current.files, before.files) {
		return errors.New("The deployed host DLLs changed while preparing repair.")
	}
	dir, err := openLocalInstallRoot(root)
	if err != nil {
		return errors.New("The selected host deployment could not be opened for repair.")
	}
	defer dir.Close()
	selected := make(map[string]bool, len(repairs))
	for _, repair := range repairs {
		selected[repair.item.ID] = true
	}
	if err := hostDirectDisabled(dir, selected); err != nil {
		return err
	}
	private, err := a.privateSessionDir(hostDirectReceiptDir, true)
	if err != nil {
		return errors.New("The private host repair ownership record could not be opened.")
	}
	defer private.Close()
	var writes []hostDirectWrite
	for _, repair := range repairs {
		destination := hostDirectDLLPath(repair.item.ID)
		record := localReceiptName(root, repair.item.ID)
		priorRecord, recordExists, err := readProvisionFile(ctx, private, record)
		if err != nil || len(priorRecord) > 1024 {
			return errors.New("A prior host repair ownership record could not be read.")
		}
		var receipt hostDirectReceipt
		if recordExists && (json.Unmarshal(priorRecord, &receipt) != nil || receipt.ID != repair.item.ID ||
			!modpackSHA256Pattern.MatchString(receipt.SHA256)) {
			return errors.New("A prior host repair ownership record could not be verified.")
		}
		priorFile, exists, err := readProvisionFile(ctx, dir, destination)
		if err != nil || exists != (repair.oldFile.copies == 1) ||
			exists && (!recordExists || setupDigest(priorFile) != repair.oldFile.digest || receipt.SHA256 != repair.oldFile.digest) {
			return fmt.Errorf("Player Sync cannot prove ownership of the installed %s DLL. Use the manager that installed it.", repair.item.ID)
		}
		if setupDigest(repair.data) != repair.item.SHA256 || !managedLocalDLL(repair.data) {
			return errors.New("An exact-build artifact changed before installation.")
		}
		newReceipt, _ := json.Marshal(hostDirectReceipt{repair.item.ID, repair.item.SHA256})
		writes = append(writes, hostDirectWrite{dir, destination, priorFile, repair.data}, hostDirectWrite{private, record, priorRecord, newReceipt})
	}
	// Records implicate only files owned by this operation. An ordinary
	// failure unwinds them in reverse order and never overwrites outside edits.
	var done []hostDirectWrite
	var created []string
	defer func() {
		if result == nil {
			return
		}
		compensation := context.WithoutCancel(ctx)
		for i := len(done) - 1; i >= 0; i-- {
			write := done[i]
			if err := replaceProvisionFile(compensation, write.root, write.name, write.after, write.before); err != nil {
				result = errors.Join(result, errors.New("A repaired host file changed before it could be restored. Review the deployment."))
			}
		}
		for i := len(created) - 1; i >= 0; i-- {
			_ = dir.Remove(created[i])
		}
	}()
	if err := verifySetupDirectory(dir, root); err != nil {
		return err
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return errors.New("Planet Crafter must remain closed while the host repair is being committed.")
	}
	for _, write := range writes {
		if write.root == dir {
			if err := ensureProvisionDirs(dir, path.Dir(write.name), &created); err != nil {
				return errors.New("The Player Sync-owned host repair folder could not be opened.")
			}
		}
		if err := replaceProvisionFile(ctx, write.root, write.name, write.before, write.after); err != nil {
			return errors.New("A host repair could not be committed. Check whether its files changed or became unavailable.")
		}
		done = append(done, write)
	}
	for _, write := range writes {
		if err := verifyManualSetupFile(write.root, write.name, setupDigest(write.after)); err != nil {
			return errors.New("The repaired host files did not pass readback.")
		}
	}
	if err := verifySetupDirectory(dir, root); err != nil {
		return err
	}
	return verifySetupDirectory(private, filepath.Join(a.dir, hostDirectReceiptDir))
}
