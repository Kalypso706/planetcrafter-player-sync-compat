package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

// Record the expected content on each side of an interrupted operation.
// Recovery refuses to overwrite a file that matches neither side.
type provisionJournal struct {
	Old      provisionReceipt  `json:"old"`
	Next     provisionReceipt  `json:"next"`
	Original map[string][]byte `json:"original"`
	Applied  map[string]string `json:"applied"`
}

const provisionJournalLimit = provisionSetLimit * 2

func writeProvisionJournal(root *os.Root, old, next provisionReceipt, original, writes map[string][]byte) error {
	entry := provisionJournal{Old: old, Next: next, Original: original, Applied: make(map[string]string)}
	for name, data := range writes {
		entry.Applied[name] = provisionDigest(data)
	}
	data, err := json.Marshal(entry)
	if err != nil || len(data) > provisionJournalLimit {
		return errors.New("Dependency rollback data exceeds its limit.")
	}
	f, err := createUnique(root, ".playersync-operation-", ".part")
	if err != nil {
		return err
	}
	temp := filepath.Base(f.Name())
	defer root.Remove(temp)
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := errors.Join(f.Sync(), f.Close()); err != nil {
		return err
	}
	return root.Link(temp, provisionJournalName)
}

func provisionDigest(data []byte) string {
	if data == nil {
		return ""
	}
	return setupDigest(data)
}

func (a *App) recoverProvision(ctx context.Context, game steamGame) error {
	if _, err := os.Lstat(filepath.Join(game.dir, provisionJournalName)); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	a.operations.Lock()
	defer a.operations.Unlock()
	if a.sessionOwnsLaunch() || !a.lastLaunch.IsZero() && time.Since(a.lastLaunch) < modpackLaunchCooldown {
		return errors.New("An interrupted dependency update is waiting for the game to close.")
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil || running {
		return errors.New("An interrupted dependency update is waiting for the game to close.")
	}
	verified, present, err := scanSteamGame(game.library)
	if err != nil || !present || verified.dir != game.dir || excludedProvisionGame(game.dir) {
		return errors.New("The interrupted dependency update has an unverified target.")
	}
	if err := recoverProvisionFiles(ctx, game.dir); err != nil {
		a.flag("Dependency recovery failed", "warn", "An interrupted dependency update could not be recovered.")
		return err
	}
	a.flag("Dependency recovery completed", "info", "Recovered an interrupted dependency update.")
	return nil
}

func recoverProvisionFiles(ctx context.Context, dir string) error {
	root, err := openLocalInstallRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	data, present, err := readF7File(root, provisionJournalName, provisionJournalLimit)
	if err != nil || !present {
		return err
	}
	var entry provisionJournal
	if json.Unmarshal(data, &entry) != nil || !validProvisionReceipt(entry.Old, true) ||
		!validProvisionReceipt(entry.Next, false) || len(entry.Original) != len(entry.Applied) ||
		len(entry.Applied) == 0 || len(entry.Applied) > provisionMemberLimit {
		return errors.New("The interrupted dependency update has an invalid operation record.")
	}
	old, next := provisionFileMap(entry.Old), provisionFileMap(entry.Next)
	for name, digest := range entry.Applied {
		if name == provisionReceiptName {
			continue
		}
		prior, found := entry.Original[name]
		if !found || old[name] == "" && (next[name] == "" || prior != nil) || next[name] != digest ||
			len(prior) > provisionFileLimit || !validProvisionPath(name) {
			return errors.New("The interrupted dependency update has invalid file records.")
		}
	}
	var originalReceipt provisionReceipt
	rawReceipt, present := entry.Original[provisionReceiptName]
	if !present || len(rawReceipt) != 0 && json.Unmarshal(rawReceipt, &originalReceipt) != nil ||
		!sameProvisionReceipt(originalReceipt, entry.Old) {
		return errors.New("The interrupted dependency update has invalid ownership records.")
	}
	nextJSON, err := json.Marshal(entry.Next)
	if err != nil || provisionDigest(nextJSON) != entry.Applied[provisionReceiptName] {
		return errors.New("The interrupted dependency update has invalid ownership records.")
	}
	current, present, err := readProvisionReceipt(root)
	if err != nil {
		return err
	}
	if present && sameProvisionReceipt(current, entry.Next) && verifyProvisionFiles(dir, next) == nil {
		return root.Remove(provisionJournalName)
	}
	if !sameProvisionReceipt(current, entry.Old) && !sameProvisionReceipt(current, entry.Next) {
		return errors.New("Ownership changed after the dependency update was interrupted.")
	}
	for _, name := range slices.Sorted(maps.Keys(entry.Applied)) {
		last, _, err := readProvisionFile(ctx, root, name)
		if err != nil {
			return err
		}
		before := entry.Original[name]
		if bytes.Equal(last, before) {
			continue
		}
		if provisionDigest(last) != entry.Applied[name] {
			return errors.New("A dependency changed after the update was interrupted.")
		}
		if err := replaceProvisionFile(ctx, root, name, last, before); err != nil {
			return err
		}
	}
	if len(old) == 0 {
		// Remove only now-empty directories created by provisioning.
		candidates := make(map[string]bool)
		for name := range entry.Applied {
			for folder := path.Dir(name); folder != "."; folder = path.Dir(folder) {
				candidates[folder] = true
			}
		}
		for _, folder := range slices.SortedFunc(maps.Keys(candidates), func(a, b string) int {
			return strings.Count(b, "/") - strings.Count(a, "/")
		}) {
			if verifySessionFolders(root, folder) == nil {
				_ = root.Remove(folder)
			}
		}
	}
	return root.Remove(provisionJournalName)
}
