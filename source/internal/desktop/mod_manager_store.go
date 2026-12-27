package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
)

type modManagerSelection struct {
	Key     string `json:"key"`
	Enabled bool   `json:"enabled"`
}

// Mutable pointer to immutable package contents. Settings live with the
// selected runtime so the desktop and ModConfMenu use the same files.
type modManagerRecord struct {
	Schema   int                   `json:"schema"`
	Profile  string                `json:"profile"`
	Packages []modManagerSelection `json:"packages"`
}

const modManagerRecordLimit = 64 << 10

func modManagerRecordName(scope profileInventoryScope) string {
	return "mod-manager-" + setupDigest([]byte(steamPathKey(scope.root)+"\x00"+scope.manager)) + ".json"
}

func readModManagerRecord(ctx context.Context, root *os.Root, name string) (modManagerRecord, string, error) {
	var record modManagerRecord
	if _, err := root.Lstat(name); errors.Is(err, os.ErrNotExist) {
		return record, "", nil
	}
	raw, err := sessionSourceFile(ctx, root, nil, name, modManagerRecordLimit)
	if err != nil {
		return record, "", errors.New("The Mod Manager profile selection could not be read.")
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&record) != nil {
		return record, "", errors.New("The Mod Manager profile selection is invalid.")
	}
	if _, err = decoder.Token(); err != io.EOF || !validModManagerRecord(record) {
		return record, "", errors.New("The Mod Manager profile selection is invalid.")
	}
	return record, setupDigest(raw), nil
}

func validModManagerRecord(record modManagerRecord) bool {
	if record.Schema != 1 || !packProfileIDPattern.MatchString(record.Profile) ||
		len(record.Packages) == 0 || len(record.Packages) > modpackMaxEntries {
		return false
	}
	seen := make(map[string]bool, len(record.Packages))
	for _, selection := range record.Packages {
		if !modpackSHA256Pattern.MatchString(selection.Key) || seen[selection.Key] {
			return false
		}
		seen[selection.Key] = true
	}
	return true
}

func (record modManagerRecord) enabledKeys() []string {
	var keys []string
	for _, selection := range record.Packages {
		if selection.Enabled {
			keys = append(keys, selection.Key)
		}
	}
	return keys
}

func (a *App) readModManagerPointer(ctx context.Context, scope profileInventoryScope) (modManagerRecord, string, error) {
	root, err := openLocalInstallRoot(a.dir)
	if err != nil {
		return modManagerRecord{}, "", errors.New("Player Sync could not open its local Mod Manager storage.")
	}
	defer root.Close()
	return readModManagerRecord(ctx, root, modManagerRecordName(scope))
}

// The caller owns launchMu and operations. Re-read the active pointer between
// staging and atomic publication so a concurrent local edit cannot be replaced.
func (a *App) publishModManagerPointer(ctx context.Context, scope profileInventoryScope, revision string, record modManagerRecord) error {
	if !validModManagerRecord(record) {
		return errors.New("The prepared profile selection is incomplete.")
	}
	raw, err := json.Marshal(record)
	if err != nil || len(raw) > modManagerRecordLimit {
		return errors.New("The Mod Manager profile selection exceeds its storage limit.")
	}
	root, err := openLocalInstallRoot(a.dir)
	if err != nil {
		return errors.New("Player Sync could not open its local Mod Manager storage.")
	}
	defer root.Close()
	file, err := createUnique(root, ".mod-manager-", ".part")
	if err != nil {
		return errors.New("The new profile selection could not be staged.")
	}
	temporary := filepath.Base(file.Name())
	defer root.Remove(temporary)
	if _, err = file.Write(raw); err == nil {
		err = file.Sync()
	}
	if errors.Join(err, file.Close()) != nil {
		return errors.New("The new profile selection could not be written.")
	}
	name := modManagerRecordName(scope)
	_, current, err := readModManagerRecord(ctx, root, name)
	if err != nil || current != revision {
		return errors.New("The profile selection changed. Refresh Mod Manager and review the change again.")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := root.Rename(temporary, name); err != nil {
		return errors.New("The new profile selection could not be published.")
	}
	return nil
}

func (a *App) openModManagerProfile(ctx context.Context, record modManagerRecord) (nativeProfile, error) {
	var profile nativeProfile
	invalid := errors.New("The selected Managed profile is unavailable or has changed.")
	home := filepath.Join(a.dir, "Managed")
	root, err := openLocalInstallRoot(home)
	if err != nil {
		return profile, invalid
	}
	defer root.Close()
	folder := path.Join("profiles", record.Profile)
	if verifySessionFolders(root, folder+"/BepInEx") != nil {
		return profile, invalid
	}
	raw, err := sessionSourceFile(ctx, root, nil, folder+"/profile.json", managedInventoryRecordLimit)
	if err != nil || json.Unmarshal(raw, &profile) != nil || !modManagerSameKeys(record.enabledKeys(), profile.Keys) {
		return profile, invalid
	}
	profile.Root = filepath.Join(home, filepath.FromSlash(folder), "BepInEx")
	return profile, nil
}

func modManagerSameKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	left, right := slices.Clone(a), slices.Clone(b)
	slices.Sort(left)
	slices.Sort(right)
	return slices.Equal(left, right)
}
