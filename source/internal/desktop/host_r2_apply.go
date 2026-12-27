package desktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type hostR2Applied struct {
	dest  string
	info  os.FileInfo
	hash  string
	prior []byte
	mode  fs.FileMode
}

type hostR2CreatedDir struct {
	path string
	info os.FileInfo
}

func applyHostR2Repairs(ctx context.Context, root, manager string, before hostR2Profile, repairs []hostR2Repair, managerRunning func(context.Context, string) (bool, error)) (result error) {
	verifyProfile := func() error {
		current, err := hostR2ReadProfile(ctx, root, manager)
		if err != nil || current.metadata != before.metadata || !os.SameFile(current.identity, before.identity) {
			return errors.New("The manager changed the selected profile during preparation. Check and retry.")
		}
		return nil
	}
	if err := verifyProfile(); err != nil {
		return err
	}
	cache, err := os.OpenRoot(before.location)
	if err != nil {
		return err
	}
	defer cache.Close()
	bepinex, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer bepinex.Close()
	info, err := bepinex.Stat(".")
	if err != nil || !os.SameFile(info, before.identity) {
		return errors.New("The manager's BepInEx directory changed during preparation.")
	}

	applied := []hostR2Applied{}
	created := []hostR2CreatedDir{}
	defer func() {
		if result != nil {
			result = errors.Join(result, rollbackHostR2Repairs(bepinex, applied, created))
		}
	}()
	for _, repair := range repairs {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := verifyProfile(); err != nil {
			return err
		}
		if err := verifyHostR2DisabledPaths(bepinex, repair.destinations, repair.id); err != nil {
			return err
		}
		if err := verifyHostR2Attestations(ctx, cache, repair); err != nil {
			return err
		}
		source, err := sessionSourceFile(ctx, cache, nil, repair.source, addonDLLLimit)
		if err != nil || len(source) != len(repair.contents) || syncDigest(source) != repair.expected {
			return fmt.Errorf("The verified manager cache changed for %s.", repair.id)
		}
		dir := path.Dir(repair.dest)
		if err := ensureHostR2Parents(bepinex, dir, &created); err != nil {
			return err
		}
		target, err := bepinex.OpenRoot(dir)
		if err != nil {
			return err
		}
		change, err := applyHostR2File(ctx, target, repair, manager, managerRunning)
		target.Close()
		if change.info != nil {
			applied = append(applied, change)
		}
		if err != nil {
			return err
		}
	}
	deployed, err := scanModpackWithLinks(root, nil, false)
	if err != nil || deployed.incomplete || len(deployed.warnings) != 0 {
		return errors.New("The repaired profile inventory could not be verified.")
	}
	for _, repair := range repairs {
		if err := verifyHostR2DisabledPaths(bepinex, repair.destinations, repair.id); err != nil {
			return err
		}
		if err := verifyHostR2Attestations(ctx, cache, repair); err != nil {
			return err
		}
		file := deployed.files[repair.id]
		if file.copies != 1 || file.path != repair.dest || file.digest != repair.expected {
			return fmt.Errorf("The deployed build of %s could not be verified.", repair.id)
		}
	}
	return verifyProfile()
}

func verifyHostR2Attestations(ctx context.Context, root *os.Root, repair hostR2Repair) error {
	for _, record := range repair.attestations {
		data, err := sessionSourceFile(ctx, root, nil, record.path, hostR2MetadataCap)
		if err != nil || syncDigest(data) != record.digest {
			return fmt.Errorf("The manager's native package records changed for %s. Check and retry.", repair.id)
		}
	}
	return nil
}

func ensureHostR2Parents(root *os.Root, dir string, created *[]hostR2CreatedDir) error {
	current := "."
	for _, part := range strings.Split(dir, "/") {
		current = path.Join(current, part)
		info, err := root.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			mkdirErr := root.Mkdir(current, 0700)
			if mkdirErr != nil && !errors.Is(mkdirErr, fs.ErrExist) {
				return mkdirErr
			}
			info, err = root.Lstat(current)
			if mkdirErr == nil && err == nil && info.IsDir() && !bridgeReparse(info) {
				*created = append(*created, hostR2CreatedDir{path: current, info: info})
			}
		}
		if err != nil || !info.IsDir() || bridgeReparse(info) {
			return errors.New("The manager package directory changed or is redirected.")
		}
	}
	return nil
}

func applyHostR2File(ctx context.Context, dir *os.Root, repair hostR2Repair, manager string, managerRunning func(context.Context, string) (bool, error)) (hostR2Applied, error) {
	name := path.Base(repair.dest)
	info, err := dir.Lstat(name)
	change := hostR2Applied{dest: repair.dest, hash: repair.expected}
	switch {
	case errors.Is(err, fs.ErrNotExist) && repair.prior == "":
		change.mode = 0600
	case err == nil && info.Mode().IsRegular() && !bridgeReparse(info):
		b, err := sessionSourceFile(ctx, dir, nil, name, addonDLLLimit)
		if err != nil || !managedLocalDLL(b) {
			return change, fmt.Errorf("The deployed file for %s could not be verified.", repair.id)
		}
		switch digest := syncDigest(b); {
		case digest == repair.expected:
			return change, nil
		case repair.prior != "" && digest == repair.prior:
			running, err := managerRunning(ctx, manager)
			if err != nil || running {
				return change, errors.New("Close the mod manager before replacing an existing package file.")
			}
			change.prior, change.mode = b, info.Mode().Perm()
		default:
			return change, fmt.Errorf("The deployed file for %s changed. Check and retry.", repair.id)
		}
	default:
		return change, fmt.Errorf("The manager target for %s changed. Check and retry.", repair.id)
	}
	change.info, err = publishHostR2File(dir, name, repair.contents, change.mode, info)
	return change, err
}

// Missing files use a no-clobber publication, even if the manager installs
// the same file while the transaction is preparing it.
func publishHostR2File(dir *os.Root, name string, data []byte, mode fs.FileMode, prior os.FileInfo) (os.FileInfo, error) {
	f, err := createUnique(dir, ".playersync-", ".partial")
	if err != nil {
		return nil, err
	}
	temp := filepath.Base(f.Name())
	defer dir.Remove(temp)
	_, err = f.Write(data)
	if err == nil {
		err = f.Chmod(mode)
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return nil, err
	}
	staged, err := dir.Lstat(temp)
	if err != nil {
		return nil, err
	}
	if prior == nil {
		if err := dir.Link(temp, name); err != nil {
			return nil, err
		}
	} else {
		current, err := dir.Lstat(name)
		if err != nil || bridgeReparse(current) || !sameVortexFile(prior, current) {
			return nil, errors.New("The existing manager file changed before replacement.")
		}
		if err := dir.Rename(temp, name); err != nil {
			return nil, err
		}
	}
	return staged, nil
}

func rollbackHostR2Repairs(root *os.Root, applied []hostR2Applied, created []hostR2CreatedDir) error {
	var failures error
	for i := len(applied) - 1; i >= 0; i-- {
		file := applied[i]
		err := rollbackHostR2File(root, file)
		if err != nil {
			failures = errors.Join(failures, err)
		}
	}
	for i := len(created) - 1; i >= 0; i-- {
		dir := created[i]
		if info, err := root.Lstat(dir.path); err == nil && info.IsDir() && os.SameFile(info, dir.info) && !bridgeReparse(info) {
			// A manager may have put files here. Remove only empty directories.
			_ = root.Remove(dir.path)
		}
	}
	return failures
}

func rollbackHostR2File(root *os.Root, file hostR2Applied) error {
	dir := path.Dir(file.dest)
	if err := verifySessionFolders(root, dir); err != nil {
		return errors.New("Rollback needs review because a manager directory changed.")
	}
	target, err := root.OpenRoot(dir)
	if err != nil {
		return errors.New("Rollback could not open a manager directory.")
	}
	defer target.Close()
	name := path.Base(file.dest)
	info, err := target.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) && file.prior == nil {
		return nil
	}
	if err != nil || bridgeReparse(info) || !os.SameFile(info, file.info) {
		return errors.New("Rollback needs review because a manager file changed.")
	}
	data, err := sessionSourceFile(context.Background(), target, nil, name, addonDLLLimit)
	if err != nil || syncDigest(data) != file.hash {
		return errors.New("Rollback needs review because a manager file's bytes changed.")
	}
	if file.prior != nil {
		_, err = publishHostR2File(target, name, file.prior, file.mode, info)
	} else {
		err = target.Remove(name)
	}
	return err
}
