package desktop

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
)

// The operation record contains fingerprints only. The unchanged, verified
// shared cache supplies the old package if a closed-manager rollback is needed.
// No operation is allowed to overwrite a file outside the two package folders
// and the one reviewed profile record.
func (p *r2BridgeRepair) apply(ctx context.Context, read managerSelectionReader, idle func(context.Context) error,
	verify func() error, observe func(string, string, string)) (_ managerSelection, result error) {
	profile, err := openVortexDirectories(p.root, filepath.FromSlash(p.profile.profile))
	if err != nil {
		return managerSelection{}, errR2BridgeSelection
	}
	defer profile.Close()
	observed := p.current
	check := func() error { return p.guard(ctx, read, idle, observed) }
	if err := check(); err != nil {
		return managerSelection{}, err
	}
	if !p.resuming {
		var created []hostR2Applied
		if err := publishR2BootstrapFile(ctx, profile, r2BridgeOperationName, p.operationData, false, &created); err != nil {
			return managerSelection{}, err
		}
	}
	guard := func() error {
		if err := check(); err != nil {
			return err
		}
		return p.verifyOperation(ctx, profile)
	}

	defer func() {
		if result == nil {
			return
		}
		if err := p.rollback(ctx, profile, observed, read, idle); err != nil {
			observe("Manager bridge updates pending recovery", "warn", "The bridge update was interrupted. Player Sync will recheck this operation on the next Host or Join.")
			result = errors.Join(result, errors.New("The Player Sync bridge update is paused. Close the game and mod manager, then retry Host or Join."))
			return
		}
		observe("Manager bridge updates rolled back", "warn", "The previous verified bridge was restored after the update stopped.")
	}()

	if p.operation.NewCache {
		if err := p.next.cache.publish(ctx, p.root, guard); err != nil {
			return managerSelection{}, err
		}
	} else if err := p.next.cache.verify(ctx, p.root, true); err != nil {
		return managerSelection{}, err
	}
	if err := guard(); err != nil {
		return managerSelection{}, err
	}
	if err := p.old.deployed.removeDeployment(ctx, p.root, guard); err != nil {
		return managerSelection{}, err
	}
	if err := p.next.deployed.publish(ctx, p.root, guard); err != nil {
		return managerSelection{}, err
	}
	if observed.Selection != p.after.Selection {
		if err := guard(); err != nil {
			return managerSelection{}, err
		}
		if err := replaceR2BridgeMods(ctx, profile, p.beforeMods, p.afterMods); err != nil {
			return managerSelection{}, err
		}
		observed = p.after
	}
	if err := guard(); err != nil {
		return managerSelection{}, err
	}
	if err := verify(); err != nil {
		return managerSelection{}, err
	}
	if err := guard(); err != nil {
		return managerSelection{}, err
	}
	if err := profile.Remove(r2BridgeOperationName); err != nil {
		return managerSelection{}, errR2BridgeOperation
	}
	return p.after, nil
}

func (p *r2BridgeRepair) guard(ctx context.Context, read managerSelectionReader, idle func(context.Context) error, expected managerSelection) error {
	if err := idle(ctx); err != nil {
		return err
	}
	selection, err := read(ctx, expected.Root, expected.Manager)
	if err != nil || !sameReadyManagerSelection(selection, expected) || selection.Name != expected.Name {
		return errR2BridgeSelection
	}
	current, err := hostR2ReadProfile(ctx, expected.Root, expected.Manager)
	if err != nil || current.location != p.profile.location || current.profile != p.profile.profile ||
		!os.SameFile(current.identity, p.profile.identity) {
		return errR2BridgeSelection
	}
	want := p.beforeMods
	if expected.Selection == p.after.Selection {
		want = p.afterMods
	}
	if current.metadata != setupDigest(want)+p.stateSuffix {
		return errR2BridgeSelection
	}
	// Recheck the pinned directory's exact mods.yml after the fresh
	// selection and manager state checks, before writing anything.
	profile, err := openVortexDirectories(p.root, filepath.FromSlash(p.profile.profile))
	if err != nil {
		return errR2BridgeSelection
	}
	defer profile.Close()
	actual, present, err := readProvisionFile(ctx, profile, "mods.yml")
	if err != nil || !present || !bytes.Equal(actual, want) {
		return errR2BridgeSelection
	}
	return ctx.Err()
}

func (p *r2BridgeRepair) verifyOperation(ctx context.Context, profile *os.Root) error {
	entry, raw, err := readR2BridgeOperation(ctx, profile)
	if err != nil || entry != p.operation || !bytes.Equal(raw, p.operationData) {
		return errR2BridgeOperation
	}
	return nil
}

func (p *r2BridgeRepair) rollback(ctx context.Context, profile *os.Root, observed managerSelection,
	read managerSelectionReader, idle func(context.Context) error) error {
	guard := func() error {
		if err := p.guard(ctx, read, idle, observed); err != nil {
			return err
		}
		return p.verifyOperation(ctx, profile)
	}
	if err := guard(); err != nil {
		return err
	}
	if err := p.old.cache.verify(ctx, p.root, true); err != nil {
		return err
	}
	if err := p.next.deployed.removeDeployment(ctx, p.root, guard); err != nil {
		return err
	}
	if err := p.old.deployed.publish(ctx, p.root, guard); err != nil {
		return err
	}
	if observed.Selection != p.before.Selection {
		if err := guard(); err != nil {
			return err
		}
		if err := replaceR2BridgeMods(ctx, profile, p.afterMods, p.beforeMods); err != nil {
			return err
		}
		observed = p.before
	}
	if err := guard(); err != nil {
		return err
	}
	if p.operation.NewCache {
		// Keep a verified completed cache available for the next attempt.
		// If a write was interrupted, retain the operation so the verified
		// subset can be completed on the next user-initiated launch.
		if err := p.next.cache.verify(ctx, p.root, true); err != nil {
			if _, statErr := p.root.Lstat(p.next.cache.path); !errors.Is(statErr, fs.ErrNotExist) {
				return err
			}
		}
	}
	return profile.Remove(r2BridgeOperationName)
}

func replaceR2BridgeMods(ctx context.Context, profile *os.Root, before, after []byte) error {
	info, err := profile.Lstat("mods.yml")
	if err != nil {
		return errR2BridgeSelection
	}
	actual, err := sessionSourceFileWithIdentity(ctx, profile, nil, "mods.yml", hostR2MetadataCap, info)
	if err != nil || !bytes.Equal(actual, before) {
		return errR2BridgeSelection
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = publishHostR2File(profile, "mods.yml", after, info.Mode().Perm(), info)
	return err
}
