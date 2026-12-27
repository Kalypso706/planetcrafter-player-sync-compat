package desktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Only repair bytes from the selected profile. Never touch the Steam game
// directory, unowned extras, saves or edited configuration.
func (a *App) nativeRepair(ctx context.Context, form modpackLaunchForm, profileID string) error {
	if !isNativeProfile(form.Root) {
		return errors.New("Not a PlayerSync deployment")
	}
	if !a.launchMu.TryLock() {
		return errors.New("Another launch is active")
	}
	defer a.launchMu.Unlock()
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	current := a.config.Root == form.Root && selectedManager(a.config, form.Root) == "manual" && !a.sessionOwnsLaunchLocked()
	a.mu.Unlock()
	if !current {
		return errors.New("Managed profile changed")
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return errors.New("Close the game before repairing the profile")
	}
	lib, rev, e := loadPackLibrary(a.dir)
	p := lib.Activations[form.Root].Active
	if e != nil || form.Revision != rev || p == nil || p.ID != profileID {
		return errors.New("Profile changed before repair")
	}
	pins := packItemsByID(p.Items)
	home := filepath.Join(a.dir, "Managed")
	c, e := nativeList(home)
	if e != nil {
		return e
	}
	var keys []string
	for _, saved := range c.Profiles {
		if saved.Root == form.Root {
			keys = saved.Keys
		}
	}
	if len(keys) == 0 {
		return errors.New("Missing deployment record")
	}
	plan, e := resolveNative(c, keys)
	if e != nil {
		return e
	}
	root, e := os.OpenRoot(form.Root)
	if e != nil {
		return e
	}
	defer root.Close()
	changes := nativeFiles{}
	exists := map[string]bool{}
	seen := map[string]bool{}
	for _, pkg := range plan {
		files, e := nativeVerify(filepath.Join(home, "packages", pkg.Key), pkg)
		if e != nil {
			return e
		}
		for name, b := range files {
			dll := strings.HasSuffix(strings.ToLower(name), ".dll")
			if strings.HasPrefix(name, "plugins/") && dll {
				id := modpackID(filepath.Base(name))
				if seen[id] {
					continue
				}
				if pins[id].SHA256 != syncDigest(b) {
					return fmt.Errorf("Saved profile changed for %s. Rebuild the selection", id)
				}
				seen[id] = true
			}
			info, e := root.Lstat(name)
			if errors.Is(e, fs.ErrNotExist) {
				changes[name] = b
				continue
			}
			if e != nil || bridgeReparse(info) || !info.Mode().IsRegular() {
				return fmt.Errorf("Cannot safely restore %s", name)
			}
			if !dll {
				continue
			}
			h, e := modpackFileDigest(root, name, info)
			if e != nil {
				return e
			}
			if h != syncDigest(b) {
				changes[name] = b
				exists[name] = true
			}
		}
	}
	if len(changes) == 0 {
		return nil
	}
	if running, e := a.launchGameRunning(ctx); e != nil || running {
		return errors.New("Game opened before repair")
	}
	backup, e := os.MkdirTemp(filepath.Dir(form.Root), "repair-")
	if e != nil {
		return e
	}
	parent, e := os.OpenRoot(filepath.Dir(form.Root))
	if e != nil {
		return e
	}
	defer parent.Close()
	var done []string
	rollback := func(cause error) error {
		for i := len(done) - 1; i >= 0; i-- {
			n := done[i]
			if e := root.Remove(n); e != nil && !errors.Is(e, fs.ErrNotExist) {
				cause = errors.Join(cause, e)
				continue
			}
			if exists[n] {
				cause = errors.Join(cause, parent.Rename(filepath.Base(backup)+"/"+n, "BepInEx/"+n))
			}
		}
		return cause
	}
	for n, b := range changes {
		if err := ctx.Err(); err != nil {
			return rollback(err)
		}
		temp := filepath.Base(backup) + "/new/" + n
		if err := nativeWrite(parent, temp, b); err != nil {
			return rollback(err)
		}
		if exists[n] {
			old := filepath.Base(backup) + "/" + n
			if err := parent.MkdirAll(filepath.Dir(old), 0700); err != nil {
				return rollback(err)
			}
			if err := parent.Rename("BepInEx/"+n, old); err != nil {
				return rollback(err)
			}
		} else if err := root.MkdirAll(filepath.Dir(n), 0700); err != nil {
			return rollback(err)
		}
		done = append(done, n)
		if err := parent.Rename(temp, "BepInEx/"+n); err != nil {
			return rollback(err)
		}
		actual, err := sessionSourceFile(ctx, root, nil, n, int64(len(b)))
		if err != nil || syncDigest(actual) != syncDigest(b) {
			return rollback(fmt.Errorf("Failed to verify %s", n))
		}
	}
	a.flag("PlayerSync library repair", "info", fmt.Sprintf("Restored %d managed files before hosting.", len(done)))
	return nil
}
