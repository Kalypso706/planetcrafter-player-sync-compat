package desktop

import (
	"context"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"
)

var provisionIDs = []string{"bepinex", "modconfmenu", "bridge"}

const provisionPhaseManager = "manager"
const provisionDesktopConfirmation = "Waiting for the desktop update to finish verification before installing the bundled bridge."

type provisionComponent struct {
	ID        string `json:"id"`
	Installed string `json:"installed,omitempty"`
	Latest    string `json:"latest,omitempty"`
	Status    string `json:"status"`
}

type provisionView struct {
	Phase      string               `json:"phase"`
	Message    string               `json:"message,omitempty"`
	Components []provisionComponent `json:"components"`
}

type provisionState struct {
	sync.Mutex
	wake   chan struct{}
	target string
	view   provisionView
}

func (a *App) provisionSnapshot() provisionView {
	a.provision.Lock()
	defer a.provision.Unlock()
	v := a.provision.view
	if v.Phase == "" {
		v.Phase = "idle"
	}
	v.Components = slices.Clone(v.Components)
	return v
}

func (a *App) requestProvision() {
	a.provision.Lock()
	defer a.provision.Unlock()
	if a.provision.wake == nil {
		a.provision.wake = make(chan struct{}, 1)
	}
	select {
	case a.provision.wake <- struct{}{}:
	default:
	}
}

func (a *App) chooseProvisionTarget(target string) {
	a.provision.Lock()
	a.provision.target = target
	a.provision.Unlock()
	a.requestProvision()
}

func (a *App) publishProvision(phase, message string, components []provisionComponent) {
	message = redact(message)
	a.provision.Lock()
	changed := a.provision.view.Phase != phase || a.provision.view.Message != message
	a.provision.view = provisionView{phase, message, slices.Clone(components)}
	a.provision.Unlock()
	a.mu.Lock()
	a.counters["Dependency provisioning "+phase]++
	a.mu.Unlock()
	switch {
	case phase == "blocked" || phase == "failed" || phase == "waiting":
		a.noteOnce("Dependency provisioning "+phase, "warn", message, true)
	case phase == "current" || phase == provisionPhaseManager:
		for _, other := range []string{"blocked", "failed", "waiting"} {
			a.noteOnce("Dependency provisioning "+other, "info", "", false)
		}
		if changed && phase == "current" {
			a.flag("Dependency provisioning verified", "info", message)
		} else if changed {
			a.flag("Dependency provisioning delegated to selected manager", "info", message)
		}
	}
}

func (a *App) watchProvision(ctx context.Context) {
	if !a.autoProvision || !bundledSetupAvailable() {
		return
	}
	a.provision.Lock()
	if a.provision.wake == nil {
		a.provision.wake = make(chan struct{}, 1)
	}
	wake := a.provision.wake
	a.provision.Unlock()
	sources := normalDependencies().withObservations(a)
	ticker := time.NewTicker(2 * time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		a.reconcileProvision(ctx, sources, discoverProvisionGames())
		var confirmationRetry *time.Timer
		var confirmationWake <-chan time.Time
		if delay := provisionRetry(a.provisionSnapshot()); delay != 0 {
			confirmationRetry = time.NewTimer(delay)
			confirmationWake = confirmationRetry.C
		}
		select {
		case <-ctx.Done():
		case <-wake:
		case <-ticker.C:
		case <-confirmationWake:
		}
		if confirmationRetry != nil {
			confirmationRetry.Stop()
		}
	}
}

func discoverProvisionGames() []steamGame {
	var result []steamGame
	seen := make(map[string]bool)
	for _, path := range nativeSteamRoots() {
		canonical, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		found, _ := steamGames(canonical)
		for _, game := range found {
			key := steamPathKey(game.dir)
			if !seen[key] && !excludedProvisionGame(game.dir) {
				result = append(result, game)
				seen[key] = true
			}
		}
	}
	return result
}

func excludedProvisionGame(game string) bool {
	loader := filepath.Join(game, "BepInEx")
	return !safeSteamLaunchArgument(game) || checkManagerEvidence(loader) != nil
}

func chooseProvisionGame(root, requested string, games []steamGame) (steamGame, error) {
	selected := requested
	if selected == "" && root != "" {
		selected = filepath.Dir(root)
	}
	if selected != "" {
		for _, game := range games {
			if steamPathKey(game.dir) == steamPathKey(selected) {
				return game, nil
			}
		}
		return steamGame{}, errors.New("The selected installation is managed separately or could not be verified.")
	}
	if len(games) != 1 {
		return steamGame{}, errors.New("Select one verified Steam game in Game setup.")
	}
	for _, candidate := range scanSetupLocations(localSetupLocations()) {
		if candidate.BepInEx {
			return steamGame{}, errors.New("A mod manager profile already exists. Confirm the installation to initialize in Game setup.")
		}
	}
	return games[0], nil
}

func (a *App) reconcileProvision(ctx context.Context, sources dependencySources, games []steamGame) {
	done, ok := a.beginDesktopOperation()
	if !ok {
		return
	}
	defer done()
	a.mu.Lock()
	root, manager := a.config.Root, selectedManager(a.config, a.config.Root)
	initializing := a.initializationActiveLocked()
	a.mu.Unlock()
	a.provision.Lock()
	requested := a.provision.target
	a.provision.Unlock()
	// Read-only startup leaves clean games available for native Steam play.
	// Manual setup remains available when the player selects a Steam folder.
	if root == "" && requested == "" {
		// First launch may be a desktop update trial. There is no bridge
		// installation to defer until the player has chosen a destination.
		if a.provisionSnapshot().Message == provisionDesktopConfirmation {
			a.publishProvision("idle", "", nil)
			a.noteOnce("Dependency provisioning waiting", "info", "", false)
		}
		return
	}
	if initializing {
		return
	}
	if !a.desktopProvisionAllowed() {
		a.publishProvision("waiting", provisionDesktopConfirmation, nil)
		return
	}
	// The setup inspection reports the selected manager's actual deployment.
	// Publisher lookups for direct installation do not describe its health.
	if requested == "" && root != "" && (supportedInitializationManager(manager) || manager == "modconfmenu") {
		if a.reconcileManagedBridge(ctx, root, manager, a.planManagedBridge) {
			return
		}
		a.publishProvision(provisionPhaseManager, "Check dependencies to review this manager's deployment.", nil)
		return
	}
	game, targetErr := chooseProvisionGame(root, requested, games)
	if requested == "" && root != "" && manager != "manual" {
		targetErr = errors.New("The selected mod manager owns this deployment. Player Sync needs a supported automatic installer for it.")
	}
	if targetErr == nil {
		if err := a.recoverProvision(ctx, game); err != nil {
			a.publishProvision("waiting", err.Error(), nil)
			return
		}
	}
	a.runProvision(ctx, sources, root, requested, game, targetErr)
}

func (a *App) runProvision(ctx context.Context, sources dependencySources, root, requested string, game steamGame, targetErr error) {
	components := make([]provisionComponent, len(provisionIDs))
	for i, id := range provisionIDs {
		components[i] = provisionComponent{ID: id, Status: "checking"}
	}
	a.publishProvision("checking", "Checking the latest dependency releases.", components)
	var receipt provisionReceipt
	var receiptPresent bool
	if targetErr == nil {
		targetErr = verifyProvisionGameBinary(game.dir)
		if targetErr != nil {
			a.flag("Dependency game architecture rejected", "warn", targetErr.Error())
		}
	}
	if targetErr == nil {
		dir, err := openLocalInstallRoot(game.dir)
		if err == nil {
			receipt, receiptPresent, err = readProvisionReceipt(dir)
			dir.Close()
		}
		if err != nil {
			targetErr = err
		}
		if !receiptPresent && !cleanProvisionGame(game.dir) {
			targetErr = errors.New("This installation already has loader files. Player Sync needs a supported installer for the existing deployment.")
		}
	}
	// A new desktop may already carry the exact bridge this owned install
	// needs. Upgrade that dependency independently of BepInEx and ModConfMenu
	// publisher availability. The next pass can check those sources.
	if targetErr == nil && receiptPresent && len(receipt.Components) == len(provisionIDs) &&
		root == filepath.Join(game.dir, "BepInEx") &&
		a.reconcileBundledBridgeUpgrade(ctx, root, requested, game, receipt, components) {
		return
	}
	type update struct {
		release dependencyRelease
		files   map[string][]byte
	}
	var queued []update
	var sourceError error
	missingArtifact := false
	for i, id := range provisionIDs {
		if ctx.Err() != nil {
			return
		}
		unit := &components[i]
		unit.Installed = receipt.Components[id].Version
		release, err := sources.Resolve(ctx, id)
		if err != nil {
			unit.Status = "blocked"
			if sourceError == nil {
				sourceError = err
			}
			// A publisher-verified cached version can bootstrap a missing
			// dependency. It never replaces an installed version on a
			// failed latest lookup.
			if targetErr == nil && unit.Installed == "" && release.ID == id &&
				release.Version != "" && modpackSHA256Pattern.MatchString(release.SHA256) && release.Size > 0 {
				queued = append(queued, update{release: release})
			} else if unit.Installed == "" {
				missingArtifact = true
			}
			continue
		}
		unit.Latest = release.Version
		if targetErr != nil {
			unit.Status = "manager"
			continue
		}
		if old := receipt.Components[id]; old.Version == release.Version && old.SHA256 == release.SHA256 &&
			verifyProvisionFiles(game.dir, old.Files) == nil {
			unit.Status = "current"
			continue
		}
		unit.Status = "missing"
		if unit.Installed == unit.Latest {
			unit.Status = "repair"
		} else if unit.Installed != "" {
			if !validVersionOrder(unit.Installed, unit.Latest) {
				unit.Status = "blocked"
				sourceError = errors.New("The release source would downgrade a deployed dependency.")
				continue
			}
			unit.Status = "update"
		}
		queued = append(queued, update{release: release})
	}
	if ctx.Err() != nil {
		return
	}
	message := "A dependency release could not be verified. Player Sync will retry."
	if sourceError != nil {
		switch {
		case errors.Is(sourceError, errDependencyAuthorization):
			message = "ModConfMenu automatic download needs publisher-authorized access. Player Sync will check again."
		case errors.Is(sourceError, errDependencyDesktopUpdate):
			message = "The current desktop and latest Player Sync bridge do not match. Update the desktop to continue."
		case errors.Is(sourceError, errDependencyReview):
			message = "The latest dependency package needs publisher verification before installation. Player Sync will check again."
		}
	}
	if targetErr != nil {
		a.publishProvision("blocked", targetErr.Error(), components)
		return
	}
	if missingArtifact || sourceError != nil && len(queued) == 0 && root == filepath.Join(game.dir, "BepInEx") {
		a.publishProvision("blocked", message, components)
		return
	}
	if len(queued) == 0 && root == filepath.Join(game.dir, "BepInEx") {
		a.publishProvisionReady(root, components)
		return
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil || running {
		a.publishProvision("waiting", "Dependency changes will resume after Planet Crafter closes.", components)
		return
	}
	for i := range queued {
		update := &queued[i]
		data, err := sources.Download(ctx, update.release)
		if err == nil {
			update.files, err = unpackProvisionRelease(update.release, data)
		}
		if err != nil {
			a.flag("Dependency package verification failed "+update.release.ID, "warn", "A dependency archive did not pass verification.")
			if errors.Is(err, errProvisionLoaderArchitecture) {
				a.publishProvision("failed", errProvisionLoaderArchitecture.Error(), components)
			} else {
				a.publishProvision("failed", "A dependency download failed verification. Player Sync will retry.", components)
			}
			return
		}
		a.flag("Dependency package verified "+update.release.ID, "info", "A dependency archive passed verification.")
	}
	newReceipt := provisionReceipt{Components: maps.Clone(receipt.Components)}
	if newReceipt.Components == nil {
		newReceipt.Components = make(map[string]provisionRecord)
	}
	changes := make(map[string][]byte)
	total := 0
	for _, update := range queued {
		record := provisionRecord{Version: update.release.Version, SHA256: update.release.SHA256, Files: map[string]string{}}
		for file, data := range update.files {
			total += len(data)
			if total > provisionSetLimit {
				a.publishProvision("failed", "The verified dependency set exceeds the installation size limit.", components)
				return
			}
			record.Files[file] = setupDigest(data)
			changes[file] = data
		}
		newReceipt.Components[update.release.ID] = record
	}
	a.publishProvision("applying", "Installing and verifying the dependency set.", components)
	if err := a.applyProvision(ctx, root, requested, game, receipt, newReceipt, changes); err != nil {
		var pathError *os.PathError
		if errors.As(err, &pathError) {
			a.publishProvision("failed", "A dependency destination could not be written or restored. Check installation permissions.", components)
		} else {
			a.publishProvision("failed", err.Error(), components)
		}
		return
	}
	for i := range components {
		unit := &components[i]
		unit.Installed = newReceipt.Components[unit.ID].Version
		if unit.Status != "blocked" {
			unit.Status = "current"
		}
	}
	if sourceError != nil {
		a.publishProvision("blocked", message, components)
		return
	}
	a.publishProvisionReady(filepath.Join(game.dir, "BepInEx"), components)
}

func verifyProvisionGameBinary(game string) error {
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "windows" && runtime.GOOS != "linux") {
		return errors.New("BepInEx provisioning requires Windows x64 or Linux x64 with Proton.")
	}
	root, err := openLocalInstallRoot(game)
	if err != nil {
		return errors.New("The Steam game directory could not be opened for architecture verification.")
	}
	defer root.Close()
	if err := verifySteamNativeFile(root, "Planet Crafter.exe", false); err != nil {
		return errors.New("The Steam game executable is not a verified Windows x64 Planet Crafter build.")
	}
	return nil
}

func verifyProvisionLoaderBinaries(game string) error {
	root, err := openLocalInstallRoot(game)
	if err != nil {
		return errors.New("The installed BepInEx loader directory could not be opened for verification.")
	}
	defer root.Close()
	if err := verifySteamNativeFile(root, "winhttp.dll", true); err != nil {
		return errors.New("The installed Doorstop library is not a verified Windows x64 DLL.")
	}
	for _, name := range []string{"BepInEx/core/BepInEx.dll", "BepInEx/core/BepInEx.Preloader.dll"} {
		if err := verifySteamManagedFile(root, name); err != nil {
			return errors.New("The installed BepInEx core or preloader is not compatible with Windows x64 or Proton.")
		}
	}
	return nil
}

func (a *App) publishProvisionReady(root string, components []provisionComponent) {
	setup := inspectSetup(root, "manual", "")
	bundle, err := checkCompiledBridge()
	if err != nil || setup.Problem != "" || !setup.BepInEx || !setup.ModConfMenu ||
		setup.F7Ownership == "ambiguous" || !setup.F7FlagsVerified || setup.F7Pending || setup.F7Disabled ||
		setup.InstalledSHA256 != bundle.DLLSHA {
		a.publishProvision("blocked", "The installed dependency set needs review before launching.", components)
		return
	}
	if _, err := a.launchCommand(root, "manual"); err != nil {
		a.publishProvision("blocked", "The dependency files are current. Player Sync could not verify the Steam and Doorstop launch configuration.", components)
		return
	}
	a.publishProvision("current", "The latest dependencies are installed and verified.", components)
}

func cleanProvisionGame(game string) bool {
	for _, name := range []string{"BepInEx", "winhttp.dll", "doorstop_config.ini", ".doorstop_version"} {
		if _, err := os.Lstat(filepath.Join(game, name)); !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	return !excludedProvisionGame(game)
}
