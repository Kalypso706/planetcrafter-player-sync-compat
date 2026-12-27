package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const r2BridgeOperationName = ".playersync-bridge-operation.json"
const r2BridgeManagerWait = 90 * time.Second

var errR2BridgeSelection = errors.New("The selected mod manager profile changed. Review it and retry.")
var errR2BridgeOperation = errors.New("The interrupted Player Sync bridge update could not be verified. Review the selected profile before playing.")

type r2BridgeOperation struct {
	Schema   int    `json:"schema"`
	Source   string `json:"source"`
	Target   string `json:"target"`
	Before   string `json:"before"`
	After    string `json:"after"`
	NewCache bool   `json:"new_cache"`
}

type r2BridgeRepair struct {
	root                   *os.Root
	profile                hostR2Profile
	old, next              r2BridgePackage
	before, after, current managerSelection
	beforeMods, afterMods  []byte
	stateSuffix            string
	operation              r2BridgeOperation
	operationData          []byte
	resuming               bool
}

// This read-only hint routes Host/Join through the repair worker when its
// managed profile might need it. The worker still proves all file ownership.
func r2BridgeRepairAvailable(inspection setupInspection, targetVersion string) bool {
	if (inspection.Manager != "r2modman" && inspection.Manager != "thunderstore") ||
		!filepath.IsAbs(inspection.Root) || targetVersion == "" {
		return false
	}
	if dir, err := openVortexAbsoluteDirectory(filepath.Dir(inspection.Root)); err == nil {
		_, err := dir.Lstat(r2BridgeOperationName)
		dir.Close()
		if !errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	kind, _ := launchRepair(inspection)
	if kind != "bridge" || inspection.F7Ownership != "external" {
		return false
	}
	return slices.ContainsFunc(r2OwnedBridgeSources, func(source r2OwnedBridgeRelease) bool {
		return source.dllSHA == inspection.InstalledSHA256 && validVersionOrder(source.version, targetVersion) &&
			filepath.ToSlash(inspection.F7Path) == path.Join("plugins", source.name(), bridgeDLL)
	})
}

// A multiplayer request or a confirmed desktop activation can update this
// profile. Game setup inspection and ordinary profile selection are read-only.
func (a *App) repairR2ManagerBridge(job *initializationJob, observed managerSelection, inspection setupInspection) (managerSelection, bool, error) {
	if observed.Manager != "r2modman" && observed.Manager != "thunderstore" {
		return observed, false, nil
	}
	review := func(err error) (managerSelection, bool, error) {
		a.flag("Manager bridge updates need review", "warn", err.Error())
		return observed, false, &initializationRecovery{error: err, action: recoveryReviewBridge}
	}
	bundle, err := checkCompiledBridge()
	if err != nil || bundle.Version != DesktopVersion {
		return observed, false, nil
	}
	dir, err := openVortexAbsoluteDirectory(filepath.Dir(observed.Root))
	if err != nil {
		return review(errR2BridgeSelection)
	}
	operation, raw, err := readR2BridgeOperation(job.ctx, dir)
	dir.Close()
	if err != nil {
		return review(err)
	}
	digest := inspection.InstalledSHA256
	if raw != nil {
		digest = operation.Source
	}
	source := slices.IndexFunc(r2OwnedBridgeSources, func(source r2OwnedBridgeRelease) bool {
		return source.dllSHA == digest && validVersionOrder(source.version, bundle.Version)
	})
	if source < 0 || digest == bundle.DLLSHA {
		if raw != nil {
			return review(errR2BridgeOperation)
		}
		return observed, false, nil
	}
	target, err := r2BridgeTarget(bundle)
	if err != nil {
		return review(err)
	}
	if raw == nil {
		kind, _ := launchRepair(inspection)
		pkg := r2OwnedBridgeSources[source]
		if kind != "bridge" || inspection.F7Ownership != "external" ||
			filepath.ToSlash(inspection.F7Path) != path.Join("plugins", pkg.name(), bridgeDLL) {
			return observed, false, nil
		}
	}
	cfg, err := os.UserConfigDir()
	if err != nil {
		return review(errR2BridgeSelection)
	}
	locations := discoverR2SelectionLocations(observed.Manager, cfg)
	release := r2OwnedBridgeSources[source]
	prepare := func() (*r2BridgeRepair, error) {
		p, err := prepareR2BridgeRepair(job.ctx, observed, locations, bundle, release, target)
		if err != nil {
			return nil, err
		}
		// Never let an operation found after the user initiated repair take
		// over that intent, even if it names the same package.
		if p.resuming != (raw != nil) || p.resuming && !bytes.Equal(p.operationData, raw) {
			p.root.Close()
			return nil, errR2BridgeOperation
		}
		return p, nil
	}
	plan, err := prepare()
	if err != nil {
		return review(err)
	}
	plan.root.Close()
	if err := a.waitR2BridgeManager(job, observed); err != nil {
		return review(err)
	}

	if !a.launchMu.TryLock() {
		return review(errors.New("Another launch is already in progress. Retry after it finishes."))
	}
	defer a.launchMu.Unlock()
	a.operations.Lock()
	defer a.operations.Unlock()
	plan, err = prepare()
	if err != nil {
		return review(err)
	}
	defer plan.root.Close()
	if err := a.setAutomaticRepairPhase(job, "Updating the Player Sync bridge in the selected mod manager profile."); err != nil {
		return observed, false, err
	}
	checkIdle := func(ctx context.Context) error {
		if appErr := a.checkInitialization(job); appErr != nil {
			return appErr
		}
		if err := a.verifySavedManager(observed.Root, observed.Manager); err != nil {
			return errR2BridgeSelection
		}
		if open, err := r2BridgeManagerRunning(ctx, observed.Manager); err != nil || open {
			return errR2BridgeManagerRunning
		}
		if open, err := a.launchGameRunning(ctx); err != nil || open {
			return errors.New("Planet Crafter opened during the bridge update. Close the game and retry.")
		}
		return ctx.Err()
	}
	verify := func() error {
		next := a.launchInspect(observed.Root, observed.Manager, "")
		if !compatibleLaunchBridge(next) || next.InstalledSHA256 != target.dllSHA ||
			filepath.ToSlash(next.F7Path) != path.Join("plugins", target.name(), bridgeDLL) {
			return errors.New("The updated bridge could not be verified in the selected mod manager profile.")
		}
		return nil
	}
	a.flag("Manager bridge updates started", "info", "Updating the verified Player Sync bridge in the selected manager profile.")
	if plan.resuming {
		a.flag("Manager bridge updates resumed", "info", "Resuming a verified bridge update after interruption.")
	}
	observe := func(name, level, text string) {
		a.flag(name, level, text)
	}
	next, err := plan.apply(job.ctx, readManagerSelection, checkIdle, verify, observe)
	if err != nil {
		return review(err)
	}
	a.flag("Manager bridge updates completed", "info", "Verified the matching Player Sync bridge in the same mod manager profile.")
	return next, true, nil
}

var errR2BridgeManagerRunning = errors.New("The mod manager did not close or its process state could not be verified. Quit it and retry.")

func (a *App) waitR2BridgeManager(job *initializationJob, observed managerSelection) error {
	ctx, cancel := context.WithTimeout(job.ctx, r2BridgeManagerWait)
	defer cancel()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	waiting := false
	for {
		if err := a.checkInitialization(job); err != nil {
			return err
		}
		selection, err := readManagerSelection(ctx, observed.Root, observed.Manager)
		if err != nil || !sameReadyManagerSelection(selection, observed) {
			return errR2BridgeSelection
		}
		open, err := r2BridgeManagerRunning(ctx, observed.Manager)
		if err != nil {
			return errR2BridgeManagerRunning
		}
		if !open {
			return nil
		}
		if !waiting {
			message := "Quit r2modman to finish the update. Player Sync will continue."
			if observed.Manager == "thunderstore" {
				message = "Quit Thunderstore Mod Manager and Overwolf to finish the update. Player Sync will continue."
			}
			if err := a.setAutomaticRepairPhase(job, message); err != nil {
				return err
			}
			a.flag("Manager bridge updates deferred", "info", message)
			waiting = true
		}
		select {
		case <-ctx.Done():
			if err := job.ctx.Err(); err != nil {
				return err
			}
			return errR2BridgeManagerRunning
		case <-ticker.C:
		}
	}
}

func readR2BridgeOperation(ctx context.Context, root *os.Root) (r2BridgeOperation, []byte, error) {
	info, err := root.Lstat(r2BridgeOperationName)
	if errors.Is(err, fs.ErrNotExist) {
		return r2BridgeOperation{}, nil, nil
	}
	if err != nil {
		return r2BridgeOperation{}, nil, errR2BridgeOperation
	}
	raw, err := sessionSourceFileWithIdentity(ctx, root, nil, r2BridgeOperationName, 2048, info)
	var entry r2BridgeOperation
	if err != nil || json.Unmarshal(raw, &entry) != nil || entry.Schema != 1 ||
		!modpackSHA256Pattern.MatchString(entry.Source) || !modpackSHA256Pattern.MatchString(entry.Target) ||
		!modpackSHA256Pattern.MatchString(entry.Before) || !modpackSHA256Pattern.MatchString(entry.After) ||
		entry.Before == entry.After {
		return r2BridgeOperation{}, nil, errR2BridgeOperation
	}
	canonical, err := json.Marshal(entry)
	if err != nil || !bytes.Equal(raw, canonical) {
		return r2BridgeOperation{}, nil, errR2BridgeOperation
	}
	return entry, raw, nil
}

func prepareR2BridgeRepair(ctx context.Context, observed managerSelection, locations []r2ManagerLocation,
	bundle setupBundle, source, target r2OwnedBridgeRelease) (_ *r2BridgeRepair, result error) {
	profile, err := hostR2ReadProfile(ctx, observed.Root, observed.Manager)
	if err != nil || filepath.Base(profile.profile) != observed.Name {
		return nil, errR2BridgeSelection
	}
	root, err := openVortexAbsoluteDirectory(profile.location)
	if err != nil {
		return nil, errR2BridgeSelection
	}
	defer func() {
		if result != nil {
			root.Close()
		}
	}()
	managerProfile, err := openVortexDirectories(root, filepath.FromSlash(profile.profile))
	if err != nil {
		return nil, errR2BridgeSelection
	}
	defer managerProfile.Close()

	p := &r2BridgeRepair{root: root, profile: profile, current: observed}
	p.operation, p.operationData, err = readR2BridgeOperation(ctx, managerProfile)
	if err != nil {
		return nil, err
	}
	p.resuming = p.operationData != nil
	if p.resuming && (p.operation.Source != source.dllSHA || p.operation.Target != target.dllSHA ||
		observed.Selection != p.operation.Before && observed.Selection != p.operation.After) {
		return nil, errR2BridgeOperation
	}
	p.old, err = r2CachedBridgePackage(ctx, root, profile, source)
	if err != nil {
		return nil, err
	}
	p.next, err = makeR2BridgePackage(profile, target, bundle.DLL)
	if err != nil {
		return nil, err
	}
	if err := p.old.deployed.verify(ctx, root, !p.resuming); err != nil {
		return nil, err
	}
	mods, present, err := readProvisionFile(ctx, managerProfile, "mods.yml")
	metadata, matches := strings.CutPrefix(profile.metadata, setupDigest(mods))
	if err != nil || !present || !matches || len(mods) > hostR2MetadataCap {
		return nil, errR2BridgeSelection
	}
	p.stateSuffix = metadata
	p.beforeMods, p.afterMods = mods, nil
	if p.resuming && observed.Selection == p.operation.After {
		p.afterMods = mods
		p.beforeMods, err = replaceR2BridgeRecord(mods, p.next.record, p.old.record)
	} else {
		p.afterMods, err = replaceR2BridgeRecord(mods, p.old.record, p.next.record)
	}
	if err != nil {
		return nil, err
	}
	var database string
	for _, location := range locations {
		if r2ManagerSelectionToken(location.db, observed, profile.metadata) == observed.Selection {
			if database != "" {
				return nil, errR2BridgeSelection
			}
			database = location.db
		}
	}
	if database == "" {
		return nil, errR2BridgeSelection
	}
	p.before, p.after = observed, observed
	p.before.Selection = r2ManagerSelectionToken(database, observed, setupDigest(p.beforeMods)+metadata)
	p.after.Selection = r2ManagerSelectionToken(database, observed, setupDigest(p.afterMods)+metadata)
	if p.resuming {
		if p.operation.Before != p.before.Selection || p.operation.After != p.after.Selection {
			return nil, errR2BridgeOperation
		}
		if err := p.next.deployed.verify(ctx, root, false); err != nil {
			return nil, err
		}
	} else {
		if _, err := root.Lstat(p.next.deployed.path); !errors.Is(err, fs.ErrNotExist) {
			return nil, errR2BridgePackage
		}
		_, err := root.Lstat(p.next.cache.path)
		p.operation = r2BridgeOperation{1, source.dllSHA, target.dllSHA, p.before.Selection, p.after.Selection, errors.Is(err, fs.ErrNotExist)}
		p.operationData, err = json.Marshal(p.operation)
		if err != nil {
			return nil, err
		}
	}
	if !p.operation.NewCache || p.resuming {
		if err := p.next.cache.verify(ctx, root, !p.operation.NewCache); err != nil {
			return nil, err
		}
	}
	return p, nil
}
