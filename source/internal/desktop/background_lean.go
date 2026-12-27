package desktop

import (
	"context"
	"os"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

func (a *App) startDesktop(ctx context.Context) {
	a.startSuggestions(ctx)
	if a.desktopUpdater != nil {
		go a.watchDesktopUpdates(ctx)
	}
	go a.watchLiveRepairStore(ctx)
	go a.watchLiveRecipes(ctx)
	go a.watchLiveModules(ctx)
	go a.watchProfileVault(ctx)
	go a.watchSupportPatches(ctx)
	go a.watchSessionState(ctx)
	go a.watchManagerSelection(ctx)
	go a.runGuestHistory(ctx)
	a.startSessionInbox(ctx)
	go a.watchRemoteSupportShortcut(ctx)
	go a.watchSteamLaunchHints(ctx)
	go a.watchPreparationPackages(ctx)
	go a.watchPreflight(ctx)
	go a.watchPresence(ctx)
	if a.autoProvision {
		go a.watchProvision(ctx)
		if bundledSetupAvailable() {
			a.startSteamOptionsSetup(ctx)
		}
	}
}

func (a *App) populateDesktopStateLocked(view *stateView) {
	view.Edition = DesktopEdition
	view.GameState = a.gameState
	if view.GameState == "" {
		view.GameState = "checking"
	}
	// Steam Play uses the snapshot's session identity internally. Binding
	// controls and rows are available in ModConfMenu.
	view.Bindings.Rows = []bindingRow{}
	view.LiveRepairs = a.liveRepairViewLocked(time.Now(), false)
	view.RuntimeModStatus = a.runtimeModStatusLocked(time.Now())
	view.Suggestions = a.suggestionsViewLocked()
	a.populateManagerSelectionLocked(view, time.Now())
}

func (a *App) watchSessionState(ctx context.Context) {
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()
	for ctx.Err() == nil {
		a.scanSessionState(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) scanSessionState(ctx context.Context) {
	a.mu.Lock()
	startupScope := a.startupModScopeLocked()
	rootPath := startupScope.root
	startSession := a.bindings.Session
	startLive := a.lastLiveBinding
	startGuest := a.guestSession
	startHostLaunch := a.hostLaunch
	startCompletedSetup := a.completedInitializationLocked()
	repairScope := a.liveRepairs.scope
	catalog := a.liveRepairs.catalog
	a.mu.Unlock()

	processCheckStarted := time.Now()
	running, processErr := a.launchGameRunning(ctx)
	if ctx.Err() != nil {
		return
	}
	observed := time.Now()
	var bindings bindingDocument
	var compatibility sessionCheckDocument
	var bindErr, checkErr error
	var repairs liverepair.Receipt
	var repairErr error
	var bindingRead, repairRead snapshotReadObservation
	var runtimeMods runtimeModDocument
	var runtimeModsErr error
	var runtimeModsRead snapshotReadObservation
	if running && processErr == nil && rootPath != "" {
		root, err := os.OpenRoot(rootPath)
		if err == nil {
			bindings, bindErr, bindingRead = readObservedBindings(root)
			compatibility, checkErr = readSessionCheck(root, observed)
			if bindErr == nil {
				repairs, repairErr, repairRead = readObservedLiveRepairs(root, catalog)
				runtimeMods, runtimeModsErr, runtimeModsRead = readRuntimeModStatus(root)
			}
			_ = root.Close()
		} else {
			bindErr, checkErr = err, err
			bindingRead.terminal = snapshotFileIssue(err)
		}
	}

	a.mu.Lock()
	a.counters["Game process checks"]++
	a.observeGameLaunchLocked(running, processErr, processCheckStarted)
	if !running && processErr == nil && (a.runtimeRootLocked() != rootPath || a.liveRepairs.scope != repairScope ||
		a.bindings.Session != startSession || a.lastLiveBinding != startLive || a.guestSession != startGuest) {
		a.counters["Closed game observations superseded"]++
		a.mu.Unlock()
		return
	}
	if !running && processErr == nil && a.gameLaunchAwaitingStartupLocked(rootPath, observed) {
		a.counters["Game launch absent observations deferred"]++
		a.mu.Unlock()
		return
	}
	wasRunning := a.gameOpen
	a.gameOpen = running || processErr != nil
	isolatedOwnsObservation := a.observeIsolatedPlayProcessLocked(rootPath, running, processErr, observed)
	if !running && processErr == nil && !isolatedOwnsObservation {
		a.observeConfirmedGameExitLocked(observed)
		a.retireClosedHostLaunchLocked(startHostLaunch, processCheckStarted, observed)
		a.clearLoadedManagerSelectionLocked()
		a.retireCompletedInitializationLocked(startCompletedSetup, observed)
	}
	if !running || processErr != nil {
		a.clearSteamInvitePresenceLocked()
	}
	switch {
	case processErr != nil:
		a.gameState = "unknown"
	case running:
		a.gameState = "running"
	default:
		a.gameState = "closed"
	}
	reconciled := time.Now()
	switch {
	case a.runtimeRootLocked() != rootPath:
		a.counters["Installation scans superseded"]++
	case !running || processErr != nil || rootPath == "":
		a.bindings = bindingView{}
		a.sessionCompatibility = sessionCompatibilityView{}
	case a.liveRepairs.scope != repairScope:
		a.counters["Installation scans superseded"]++
	default:
		if a.runtimeRoot != "" {
			a.counters["Temporary session runtime scans"]++
		}
		a.recordSnapshotReadLocked("Binding", bindingRead)
		a.recordSnapshotReadLocked("Live repair", repairRead)
		a.updateBindings(bindings, bindErr, reconciled, running, processErr)
		a.updateSessionCompatibility(compatibility, checkErr, observed)
	}
	a.observeRuntimeModsLocked(rootPath, repairScope, running, processErr, runtimeMods, runtimeModsErr, runtimeModsRead, reconciled)
	a.observeLiveRepairLocked(rootPath, repairScope, repairs, repairErr, reconciled)
	a.observeLifecycleLocked(observed)
	a.refreshSteamLaunchHintLocked(observed)
	a.mu.Unlock()
	a.observeStartupModDiagnostics(ctx, startupScope, running, processErr, observed)
	if wasRunning && !running && processErr == nil {
		a.requestProvision()
	}
	a.noteOnce("Game process check", "warn", "Unable to check game processes. DLL changes are paused.", processErr != nil)
}
