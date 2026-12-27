package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/desktopupdate"
)

const managedBridgeRecordFile = "managed-bridge-update.json"

var errManagedBridgeBusy = errors.New("The bridge update will continue when Planet Crafter and other desktop tasks are idle.")
var errManagedBridgeSelection = errors.New("The bridge update is waiting for the selected mod manager profile.")

type managedBridgeRecord struct {
	Version string `json:"version"`
	Profile string `json:"profile"`
	Done    bool   `json:"done"`
}

type managedBridgePlan struct {
	profile, selection, installed string
	current                       bool
	repair                        func(*initializationJob) error
}

type managedBridgePlanner func(context.Context, string, string) (managedBridgePlan, error)

func provisionRetry(view provisionView) time.Duration {
	if view.Message == provisionDesktopConfirmation {
		return 1500 * time.Millisecond
	}
	if view.Phase == "waiting" && len(view.Components) == 1 && view.Components[0].ID == dependencyBridge {
		return 5 * time.Second
	}
	return 0
}

func managedBridgeActivated(u *desktopUpdater) bool {
	if u == nil {
		return false
	}
	state, err := desktopupdate.LoadActivation(u.root)
	return err == nil && state.Current == DesktopVersion && state.Trial == "" && state.Failed == ""
}

// A desktop activation gets one selected profile. Keep its identity across
// restarts, including when a manager finishes deploying after an interruption.
// Never move a pending update to another profile when the selection changes.
func (a *App) reconcileManagedBridge(ctx context.Context, root, manager string, plan managedBridgePlanner) bool {
	if !followsManagerSelection(manager) || !managedBridgeActivated(a.desktopUpdater) {
		return false
	}
	component := provisionComponent{ID: dependencyBridge, Latest: DesktopVersion, Status: "update"}
	report := func(phase, message string) bool {
		a.publishProvision(phase, message, []provisionComponent{component})
		return true
	}
	dir, err := openVortexAbsoluteDirectory(a.desktopUpdater.root)
	if err != nil {
		return report("blocked", "Player Sync could not open the bridge update workspace.")
	}
	defer dir.Close()
	raw, _, err := readProvisionFile(ctx, dir, managedBridgeRecordFile)
	record := managedBridgeRecord{}
	if err != nil || raw != nil && (len(raw) > 1024 || json.Unmarshal(raw, &record) != nil ||
		!desktopupdate.IsVersion(record.Version) || !modpackSHA256Pattern.MatchString(record.Profile)) {
		return report("blocked", "Player Sync could not read the previous bridge update status.")
	}
	if record.Version == DesktopVersion && record.Done {
		return false
	}
	target, err := plan(ctx, root, manager)
	switch {
	case errors.Is(err, errManagedBridgeSelection), errors.Is(err, errManagedBridgeBusy):
		return report("waiting", err.Error())
	case err != nil:
		return report("blocked", err.Error())
	case target.profile == "":
		return false
	case record.Version == DesktopVersion && record.Profile != target.profile:
		return report("waiting", "The bridge update will resume when you return to the profile selected during the desktop update.")
	}
	component.Installed = target.installed
	if !target.current && target.repair == nil {
		return report("blocked", "Review the installed Player Sync bridge in Game setup before updating it.")
	}
	// Write the target before calling a manager. If the desktop exits during
	// deployment, the next attempt checks the same profile and its journal.
	save := func(done bool) error {
		next, _ := json.Marshal(managedBridgeRecord{Version: DesktopVersion, Profile: target.profile, Done: done})
		if err := replaceProvisionFile(ctx, dir, managedBridgeRecordFile, raw, next); err != nil {
			return err
		}
		raw = next
		return nil
	}
	if !target.current {
		job, release := a.reserveManagedBridgeRepair(ctx, root, manager, target)
		if job == nil {
			return report("waiting", errManagedBridgeBusy.Error())
		}
		defer release()
		if record.Version != DesktopVersion && save(false) != nil {
			return report("blocked", "Player Sync could not save the selected profile for the bridge update.")
		}
		report("applying", "Updating the Player Sync bridge in the selected mod manager profile.")
		if err := target.repair(job); err != nil {
			if errors.Is(err, errManagerInitializationSelectionChanged) || errors.Is(err, errR2BridgeSelection) {
				return report("waiting", errManagedBridgeSelection.Error())
			}
			if errors.Is(err, errR2BridgeManagerRunning) || errors.Is(err, errManagedBridgeSelection) ||
				errors.Is(err, errSuggestionDeployment) {
				return report("waiting", err.Error())
			}
			return report("blocked", err.Error())
		}
	}
	if err := save(true); err != nil {
		return report("blocked", "The bridge is current. Player Sync could not save completion and will verify it again.")
	}
	component.Installed, component.Status = DesktopVersion, "current"
	a.signalRefresh()
	return report("current", "The selected mod manager profile has the matching Player Sync bridge.")
}

func (a *App) planManagedBridge(ctx context.Context, root, manager string) (managedBridgePlan, error) {
	if manager == "vortex" && runtime.GOOS != "windows" {
		return managedBridgePlan{}, nil
	}
	bundle, err := verifiedBundledBridge()
	if err != nil || bundle.Version != DesktopVersion {
		return managedBridgePlan{}, errors.New("The bundled Player Sync bridge could not be verified.")
	}
	a.operations.Lock()
	setup := a.setupPlan(bundle)
	saved := sameManagerSelectionRoot(setup.Root, root) && setup.Manager == manager &&
		a.verifySavedManager(root, manager) == nil
	a.operations.Unlock()
	if !saved {
		return managedBridgePlan{}, errManagedBridgeSelection
	}

	target := managedBridgePlan{installed: setup.InstalledVersion}
	if manager == "vortex" {
		profile, view := currentVortexProfileGame(filepath.Dir(root))
		if !view.Fresh {
			profile, _, err = lastAutomaticVortexProfile(filepath.Dir(root))
			if err != nil {
				return managedBridgePlan{}, errManagedBridgeSelection
			}
		}
		target.profile = managedVortexBridgeProfile(root, profile)
		if target.profile == "" || profile.HostBusy {
			return managedBridgePlan{}, errManagedBridgeSelection
		}
		observed, _ := vortexManagerSelection(root, profile, view)
		target.selection = observed.Selection
		target.current = setup.InstalledMatches && compatibleLaunchBridge(setup.setupInspection) &&
			profile.ActiveID == profile.DeployedID && setup.Action != "finish-vortex" && !setup.vortexReview
		if !target.current && (setup.AutomaticRepair || setup.Action == "finish-vortex") {
			target.repair = func(job *initializationJob) error {
				token, err := a.repairVortexManagerBridge(job, root)
				if err != nil {
					return err
				}
				return a.verifyManagedBridge(job, root, manager, token)
			}
		}
		return target, nil
	}

	observed, err := readManagerSelection(ctx, root, manager)
	if checkInitialManagerSelection(observed, manager, err) != nil || !sameManagerSelectionRoot(observed.Root, root) {
		return managedBridgePlan{}, errManagedBridgeSelection
	}
	target.profile = setupDigest([]byte(manager + "\x00" + steamPathKey(root)))
	target.selection = observed.Selection
	if r2BridgeRepairAvailable(setup.setupInspection, bundle.Version) {
		target.repair = func(job *initializationJob) error {
			next, _, err := a.repairR2ManagerBridge(job, observed, setup.setupInspection)
			if err != nil {
				return err
			}
			return a.verifyManagedBridge(job, root, manager, next.Selection)
		}
	} else {
		target.current = setup.InstalledMatches && compatibleLaunchBridge(setup.setupInspection)
	}
	return target, nil
}

func managedVortexBridgeProfile(root string, profile vortexGameProfiles) string {
	if !sameHostVortexProfile(profile, profile) || !sameVortexDirectory(filepath.Dir(root), profile.Path) {
		return ""
	}
	return setupDigest([]byte(strings.Join([]string{
		"vortex", steamPathKey(root), profile.GameID, profile.ActiveID, profile.Instance, steamPathKey(profile.StagingPath),
	}, "\x00")))
}

func (a *App) reserveManagedBridgeRepair(ctx context.Context, root, manager string, target managedBridgePlan) (*initializationJob, func()) {
	if running, err := a.launchGameRunning(ctx); err != nil || running || !managedBridgeActivated(a.desktopUpdater) {
		return nil, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if ctx.Err() != nil || a.config.Root != root || selectedManager(a.config, root) != manager ||
		a.desktopRestartBlockedLocked(now) != "" || a.initializationCompetingLocked() != nil ||
		a.initialization != nil && a.initialization.view.Phase == "guest-ready" {
		return nil, nil
	}
	previous := a.initialization
	jobCtx, cancel := context.WithTimeout(ctx, initializationTimeout)
	job := &initializationJob{
		ctx: jobCtx, cancel: cancel, running: true,
		form:      initializationForm{Source: "manager", Manager: manager, Selection: target.selection},
		view:      initializationView{Phase: "repairing", Root: root, Manager: manager, Selection: target.selection},
		savedRoot: root, savedManager: manager, bridgeProfile: target.profile,
	}
	a.initialization = job
	return job, func() {
		cancel()
		a.mu.Lock()
		if a.initialization == job {
			a.initialization = previous
		}
		a.mu.Unlock()
	}
}

func (a *App) verifyManagedBridge(job *initializationJob, root, manager, token string) error {
	if err := a.checkInitialization(job); err != nil {
		return err
	}
	observed, err := readManagerSelection(job.ctx, root, manager)
	if token == "" || checkInitialManagerSelection(observed, manager, err) != nil ||
		!sameManagerSelectionRoot(observed.Root, root) || observed.Selection != token {
		return errManagedBridgeSelection
	}
	if !compatibleLaunchBridge(a.launchInspect(root, manager, "")) {
		return errors.New("The mod manager finished, but Player Sync could not verify the updated bridge.")
	}
	return nil
}
