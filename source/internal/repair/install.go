package repair

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const stateDir = "PlayerSync/repairs"

var ErrConflict = errors.New("DLL contents changed since the repair was applied")

type Installed struct {
	ID       string `json:"id"`
	Relative string `json:"relative"`
	Mod      string `json:"mod"`
	Version  string `json:"version"`
	State    string `json:"state"`
}

type record struct {
	Relative string `json:"relative"`
	Patch    Patch  `json:"patch"`
	Key      string `json:"key"`
}

func recordPath(id string) string { return filepath.Join(stateDir, id+".json") }

func target(relative, mod string) (string, error) {
	relative = filepath.ToSlash(relative)
	parts := strings.Split(relative, "/")
	if len(parts) < 2 || parts[0] != "plugins" || !strings.EqualFold(parts[len(parts)-1], mod) {
		return "", errors.New("repair target must match the DLL basename under plugins")
	}
	for _, part := range parts {
		if !filepath.IsLocal(part) || part == "." || strings.ContainsAny(part, ":\\\x00") ||
			strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return "", errors.New("unsafe repair target path")
		}
	}
	return relative, nil
}

func openStore(path string) (*os.Root, error) {
	if !strings.EqualFold(filepath.Base(filepath.Clean(path)), "BepInEx") {
		return nil, errors.New("select a BepInEx directory")
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || isLink(info) {
		return nil, errors.New("BepInEx must be an ordinary directory")
	}
	return os.OpenRoot(path)
}

func checkDirs(root *os.Root, path string, create bool) error {
	current := ""
	for _, component := range strings.Split(filepath.ToSlash(path), "/") {
		current = filepath.Join(current, component)
		info, err := root.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) && create {
			if err = root.Mkdir(current, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
				return err
			}
			info, err = root.Lstat(current)
		}
		if err != nil {
			return err
		}
		if !info.IsDir() || isLink(info) {
			return fmt.Errorf("%s must be an ordinary directory", current)
		}
	}
	return nil
}

func readRegular(root *os.Root, name string, limit int) ([]byte, fs.FileMode, error) {
	if err := checkDirs(root, filepath.Dir(name), false); err != nil {
		return nil, 0, err
	}
	old, err := root.Lstat(name)
	if err != nil {
		return nil, 0, err
	}
	if !old.Mode().IsRegular() || isLink(old) || old.Size() > int64(limit) {
		return nil, 0, fmt.Errorf("%s must be an ordinary file of at most %d bytes", name, limit)
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, 0, err
	}
	defer file.Close()
	current, err := file.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !os.SameFile(old, current) {
		return nil, 0, fmt.Errorf("%s changed during inspection", name)
	}
	data, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err == nil && len(data) > limit {
		err = fmt.Errorf("%s exceeded its size limit during inspection", name)
	}
	return data, old.Mode().Perm(), err
}

func lock(root *os.Root) (*os.File, error) {
	if err := checkDirs(root, stateDir, true); err != nil {
		return nil, err
	}
	name := filepath.Join(stateDir, "session.lock")
	info, err := root.Lstat(name)
	if err == nil && (!info.Mode().IsRegular() || isLink(info)) {
		return nil, errors.New("repair lock must be an ordinary file")
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	file, err := root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, err
	}
	if err = tryLock(file); err != nil {
		file.Close()
		return nil, fmt.Errorf("repair journal is unavailable: %w", err)
	}
	return file, nil
}

func atomicWrite(root *os.Root, name string, data []byte, mode fs.FileMode, expected string) error {
	suffix := make([]byte, 12)
	if _, err := rand.Read(suffix); err != nil {
		return err
	}
	if err := checkDirs(root, filepath.Dir(name), false); err != nil {
		return err
	}
	temp := filepath.Join(filepath.Dir(name), ".playersync-"+hex.EncodeToString(suffix)+".tmp")
	file, err := root.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer root.Remove(temp)
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if expected != "" {
		current, _, err := readRegular(root, name, MaxDLL)
		if err != nil {
			return err
		}
		if digest(current) != expected {
			return ErrConflict
		}
	}
	// Replace the deployment entry instead of opening it for writing. For
	// Vortex hard links the original staging file keeps its contents.
	if err := root.Rename(temp, name); err != nil {
		return err
	}
	return syncDir(root, filepath.Dir(name))
}

func readRecord(root *os.Root, id string) (record, error) {
	data, _, err := readRegular(root, recordPath(id), MaxData+16384)
	if err != nil {
		return record{}, err
	}
	var r record
	if err := json.Unmarshal(data, &r); err != nil {
		return record{}, err
	}
	if id != r.Patch.ID {
		return record{}, errors.New("repair journal ID mismatch")
	}
	if r.Relative, err = target(r.Relative, r.Patch.Mod); err != nil {
		return record{}, err
	}
	key, err := base64.StdEncoding.Strict().DecodeString(r.Key)
	if err != nil {
		return record{}, err
	}
	return r, Verify(r.Patch, ed25519.PublicKey(key))
}

func listRecords(root *os.Root) ([]record, error) {
	if err := checkDirs(root, stateDir, false); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	entries, err := fs.ReadDir(root.FS(), stateDir)
	if err != nil {
		return nil, err
	}
	var out []record
	var problems []error
	for _, entry := range entries {
		id, found := strings.CutSuffix(entry.Name(), ".json")
		if !found {
			continue
		}
		if !idPattern.MatchString(id) {
			problems = append(problems, fmt.Errorf("invalid repair journal name %q", entry.Name()))
			continue
		}
		r, err := readRecord(root, id)
		if err != nil {
			problems = append(problems, fmt.Errorf("repair journal %s: %w", id, err))
			continue
		}
		out = append(out, r)
	}
	return out, errors.Join(problems...)
}

// List inspects installed repairs and incomplete operations. Conflict entries
// identify paths that need attention after a mod manager overrides the DLL.
func List(root string) ([]Installed, error) {
	dir, err := openStore(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	records, err := listRecords(dir)
	out := make([]Installed, 0, len(records))
	for _, r := range records {
		state := "conflict"
		if data, _, err := readRegular(dir, r.Relative, MaxDLL); err == nil {
			switch digest(data) {
			case r.Patch.After:
				state = "applied"
			case r.Patch.Before:
				state = "pending"
			}
		}
		out = append(out, Installed{r.Patch.ID, r.Relative, r.Patch.Mod, r.Patch.Version, state})
	}
	return out, err
}

// Apply validates and stages a repair before replacing the selected DLL.
// The caller coordinates access with the game and mod manager.
func Apply(root, relative string, p Patch, key ed25519.PublicKey) error {
	if err := Verify(p, key); err != nil {
		return err
	}
	relative, err := target(relative, p.Mod)
	if err != nil {
		return err
	}
	dir, err := openStore(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	guard, err := lock(dir)
	if err != nil {
		return err
	}
	defer guard.Close()
	data, mode, err := readRegular(dir, relative, MaxDLL)
	if err != nil {
		return err
	}
	hash := digest(data)
	if hash != p.Before && hash != p.After {
		return ErrConflict
	}
	records, err := listRecords(dir)
	if err != nil {
		return err
	}
	next := record{relative, p, base64.StdEncoding.EncodeToString(key)}
	staged := false
	for _, existing := range records {
		switch {
		case existing == next:
			if hash == p.After {
				return nil
			}
			staged = true
		case strings.EqualFold(existing.Patch.ID, p.ID), strings.EqualFold(existing.Relative, relative):
			return errors.New("another repair is recorded for this ID or DLL")
		}
	}
	if hash != p.Before {
		return errors.New("matching repaired DLL has no local repair record")
	}
	delta, err := decodeDelta(p.Data)
	if err != nil {
		return err
	}
	after, err := delta.transform(data, false)
	if err != nil {
		return err
	}
	if digest(after) != p.After {
		return errors.New("repair result does not match signed digest")
	}
	if !staged {
		payload, err := json.Marshal(next)
		if err != nil {
			return err
		}
		if err := atomicWrite(dir, recordPath(p.ID), payload, 0600, ""); err != nil {
			return err
		}
	}
	return replaceChecked(dir, relative, p.Before, after, mode)
}

func replaceChecked(root *os.Root, path, expected string, data []byte, mode fs.FileMode) error {
	if err := atomicWrite(root, path, data, mode, expected); err != nil {
		return err
	}
	applied, _, err := readRegular(root, path, MaxDLL)
	if err != nil {
		return err
	}
	if digest(applied) != digest(data) {
		return ErrConflict
	}
	return nil
}

// Undo restores the exact original DLL. A newer upstream DLL is preserved.
func Undo(root, id string) error {
	return undo(root, id, nil)
}

// MatchingReceipt checks that a repaired DLL has the journal entry for this
// exact signed patch, path, and trusted key.
func MatchingReceipt(root, relative string, p Patch, key ed25519.PublicKey) bool {
	relative, err := target(relative, p.Mod)
	if err != nil || !idPattern.MatchString(p.ID) {
		return false
	}
	dir, err := openStore(root)
	if err != nil {
		return false
	}
	defer dir.Close()
	actual, err := readRecord(dir, p.ID)
	return err == nil && actual == (record{relative, p, base64.StdEncoding.EncodeToString(key)})
}

// UndoVerified restores only the journal entry that matches the reviewed
// patch, trusted key, and target. The comparison occurs under the repair lock.
func UndoVerified(root, relative string, p Patch, key ed25519.PublicKey) error {
	relative, err := target(relative, p.Mod)
	if err != nil {
		return err
	}
	expected := record{relative, p, base64.StdEncoding.EncodeToString(key)}
	return undo(root, p.ID, &expected)
}

func undo(root, id string, expected *record) error {
	if !idPattern.MatchString(id) {
		return errors.New("invalid repair ID")
	}
	dir, err := openStore(root)
	if err != nil {
		return err
	}
	defer dir.Close()
	guard, err := lock(dir)
	if err != nil {
		return err
	}
	defer guard.Close()
	r, err := readRecord(dir, id)
	if err != nil {
		return err
	}
	if expected != nil && r != *expected {
		return errors.New("the repair journal differs from the reviewed patch")
	}
	data, mode, err := readRegular(dir, r.Relative, MaxDLL)
	if err != nil {
		return err
	}
	switch digest(data) {
	case r.Patch.Before:
		// Retire a journal left by an interrupted apply or undo.
	case r.Patch.After:
		delta, err := decodeDelta(r.Patch.Data)
		if err != nil {
			return err
		}
		before, err := delta.transform(data, true)
		if err != nil {
			return err
		}
		if digest(before) != r.Patch.Before {
			return errors.New("undo result does not match signed original digest")
		}
		if err := replaceChecked(dir, r.Relative, r.Patch.After, before, mode); err != nil {
			return err
		}
	default:
		return ErrConflict
	}
	if err := dir.Remove(recordPath(id)); err != nil {
		return err
	}
	return syncDir(dir, stateDir)
}
