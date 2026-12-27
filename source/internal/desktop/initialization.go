package desktop

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"time"
)

const initializationTimeout = 8 * time.Minute
const nativeStartupTimeout = 120 * time.Second
const initialManagedHostVerifyWait = 180 * time.Second

const guestPayloadRequired = "Set up Steam Launch Options once, then choose Play Game in your friend’s Steam invitation."

type initializationForm struct {
	Action       string `json:"action"`
	Source       string `json:"source,omitempty"`
	Vanilla      bool   `json:"vanilla,omitempty"`
	Manager      string `json:"manager,omitempty"`
	Selection    string `json:"selection,omitempty"`
	DeployIntent string `json:"deploy_intent,omitempty"`
	Generation   string `json:"generation,omitempty"`
}

type initializationView struct {
	Phase        string   `json:"phase"`
	Mode         string   `json:"mode,omitempty"`
	Role         string   `json:"role,omitempty"`
	Manager      string   `json:"manager,omitempty"`
	Root         string   `json:"root,omitempty"`
	Selection    string   `json:"selection,omitempty"`
	DeployIntent string   `json:"deploy_intent,omitempty"`
	Message      string   `json:"message,omitempty"`
	Recovery     string   `json:"recovery,omitempty"`
	Generation   string   `json:"generation,omitempty"`
	CanCancel    bool     `json:"can_cancel"`
	Managers     []string `json:"managers,omitempty"`
}

const (
	recoveryUseVortex         = "use-vortex"
	recoveryReviewBridge      = "review-bridge"
	recoveryReviewDeployment  = "review-deployment"
	recoverySwitchSteamRoute  = "switch-steam-route"
	recoveryEnableSteamRoute  = "enable-steam-route"
	recoveryReviewSteamRoute  = "review-steam-route"
	recoveryReviewSuggestions = "review-suggestions"
)

type initializationRecovery struct {
	error
	action string
}

func (r *initializationRecovery) Unwrap() error { return r.error }

// The view, running flag and saved selection are protected by App.mu.
type initializationJob struct {
	ctx               context.Context
	cancel            context.CancelFunc
	running           bool
	form              initializationForm
	view              initializationView
	savedRoot         string
	savedManager      string
	bridgeProfile     string // nonempty only for the selected profile at desktop activation
	guestExpected     map[string]bool
	guestStarted      time.Time
	guestExistingGame string
	guestVerifiedGame string
	guestMismatch     bool
}

func initializationConflicts(path string) bool {
	switch path {
	case "/api/library", "/api/setup", "/api/settings", "/api/steam-route", "/api/launch",
		"/api/host-launch", "/api/preflight", "/api/modpack-profiles", "/api/guest-session":
		return true
	}
	return false
}

func (a *App) initializationActiveLocked() bool {
	return a.vortexUpgrade.view.Phase == "pending" || a.initialization != nil && a.initialization.running
}

func (a *App) completedInitializationLocked() *initializationJob {
	job := a.initialization
	if job == nil || job.running {
		return nil
	}
	// A managed guest waiting for a Steam invitation has no game to retire.
	if job.view.Phase == "host-ready" || job.view.Phase == "guest-ready" &&
		(job.view.Mode != "managed" || job.guestExistingGame != "") {
		return job
	}
	return nil
}

func (a *App) retireCompletedInitializationLocked(observed *initializationJob, now time.Time) {
	// A process observation that started before the current setup finished
	// cannot retire that setup's ready state.
	if observed == nil || observed != a.completedInitializationLocked() {
		return
	}
	a.initialization = nil
	a.counters["Multiplayer setup game exits"]++
	a.record(event{now.UTC(), "info", "Player Sync", "Planet Crafter closed. Cleared the completed multiplayer setup status."})
}

func (a *App) getInitialization(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	view := initializationView{Phase: "idle"}
	if job := a.initialization; job != nil {
		view = job.view
	}
	a.mu.Unlock()
	if r.URL.Query().Get("managers") == "1" {
		view.Managers = initializationManagers(discoverInstalledManagers())
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) postInitialization(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	var form initializationForm
	if !readJSON(w, r, &form) {
		return
	}
	view, err := a.changeInitialization(form)
	if err != nil {
		a.flag("Multiplayer setup requests rejected", "warn", err.Error())
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) changeInitialization(form initializationForm) (initializationView, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	current := a.initialization
	if form.Action == "cancel" {
		if form.Vanilla || form.Manager != "" || form.Source != "" || form.Selection != "" || form.DeployIntent != "" ||
			current == nil || !current.running || !current.view.CanCancel ||
			current.view.Generation != form.Generation {
			return initializationView{}, errors.New("This multiplayer setup can no longer be cancelled.")
		}
		a.initializationPhaseLocked(current, "cancelled", "Multiplayer setup was cancelled. A deployment already accepted by your manager may still finish.")
		current.cancel()
		return current.view, nil
	}
	if (form.Action != "host" && form.Action != "guest") || form.Generation != "" {
		return initializationView{}, errors.New("Choose Host or Join to begin multiplayer setup.")
	}
	if form.Source != "" && (form.Source != "manager" || form.Vanilla) {
		return initializationView{}, errors.New("Use a managed Host or Join request for the selected mod manager.")
	}
	if form.Selection != "" && (form.Source != "manager" || !modpackSHA256Pattern.MatchString(form.Selection)) {
		return initializationView{}, errors.New("Select the mod manager profile again before preparing multiplayer.")
	}
	if form.DeployIntent != "" && (form.Source != "manager" || form.Manager != "vortex" || form.Vanilla ||
		form.Selection != "" || !modpackSHA256Pattern.MatchString(form.DeployIntent) ||
		a.config.Root == "" || selectedManager(a.config, a.config.Root) != "vortex") {
		return initializationView{}, errors.New("Select the Vortex profile again before asking it to confirm deployment.")
	}
	if form.Manager != "" && (form.Vanilla || !supportedInitializationManager(form.Manager)) {
		return initializationView{}, errors.New("Choose one installed mod manager for managed setup.")
	}
	if a.sessionParent == nil || a.sessionParent.Err() != nil {
		return initializationView{}, errors.New("The desktop monitor is unavailable.")
	}
	if a.initializationActiveLocked() {
		if current != nil && current.running && current.form == form && current.ctx.Err() == nil {
			return current.view, nil
		}
		return initializationView{}, errors.New("Another multiplayer setup is still in progress.")
	}
	if err := a.initializationCompetingLocked(); err != nil {
		return initializationView{}, err
	}
	generation, err := newFriendID()
	if err != nil {
		return initializationView{}, errors.New("Could not identify this multiplayer setup request.")
	}
	ctx, cancel := context.WithTimeout(a.sessionParent, initializationTimeout)
	job := &initializationJob{
		ctx: ctx, cancel: cancel, running: true, form: form,
		savedRoot: a.config.Root, savedManager: selectedManager(a.config, a.config.Root),
		view: initializationView{Generation: generation, Role: form.Action, DeployIntent: form.DeployIntent},
	}
	a.initialization = job
	a.initializationPhaseLocked(job, "checking", "Checking the Steam game and installed mod managers.")
	go a.runInitialization(job)
	return job.view, nil
}

func (a *App) initializationCompetingLocked() error {
	if a.suggestionDeploymentActiveLocked() {
		return errSuggestionDeployment
	}
	// Steam launches identify the game before a BepInEx root is selected.
	hint := a.steamLaunchHint
	if hint.observation.target != "" && hint.generation == "" && time.Now().Before(hint.activeUntil) {
		return errors.New(steamLaunchInProgress)
	}
	if a.sessionOwnsLaunchLocked() || a.hostLaunchActiveLocked() || !preflightFinished(a.preparation) {
		return errors.New("Finish the current multiplayer session or launch before starting a new one.")
	}
	return nil
}

func (a *App) initializationScopeLocked(job *initializationJob) bool {
	return a.initialization == job && job.running && a.config.Root == job.savedRoot &&
		selectedManager(a.config, a.config.Root) == job.savedManager
}

func (a *App) initializationPhaseLocked(job *initializationJob, phase, message string) {
	job.view.Phase = phase
	job.view.Message = redact(message)
	job.view.CanCancel = phase == "checking" || phase == "preparing" || phase == "repairing"
	severity := "info"
	if phase == "blocked" {
		severity = "warn"
	}
	a.counters["Multiplayer setup "+phase]++
	a.record(event{time.Now().UTC(), severity, "Player Sync", job.view.Message})
}

func (a *App) checkInitialization(job *initializationJob) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.checkInitializationLocked(job)
}

func (a *App) checkInitializationLocked(job *initializationJob) error {
	if err := job.ctx.Err(); err != nil {
		return err
	}
	if !a.initializationScopeLocked(job) {
		return errors.New("The selected installation changed during multiplayer setup.")
	}
	return a.initializationCompetingLocked()
}

// Installed executables and deployment ownership are separate facts.
// A known deployment wins over other installed managers. An unidentified
// or ambiguous managed game must be reviewed before it can be changed.
func initializationManager(game steamGame, saved, requested string, installed []installedManager) (string, error) {
	deployed := setupVortexMarkers(filepath.Join(game.dir, "BepInEx"))
	return resolveInitializationManager(saved, requested, deployed, installed)
}

func supportedInitializationManager(manager string) bool {
	return manager == "r2modman" || manager == "thunderstore" || manager == "vortex"
}

func initializationManagers(installed []installedManager) []string {
	var managers []string
	for _, candidate := range installed {
		if supportedInitializationManager(candidate.ID) && !slices.Contains(managers, candidate.ID) {
			managers = append(managers, candidate.ID)
		}
	}
	return managers
}

func resolveInitializationManager(saved, requested string, vortexDeployment bool, installed []installedManager) (string, error) {
	if requested == "" {
		return chooseInitializationManager(saved, vortexDeployment, installed)
	}
	if vortexDeployment && requested != "vortex" {
		return chooseInitializationManager(requested, true, installed)
	}
	if !slices.Contains(initializationManagers(installed), requested) {
		return "", errors.New("The chosen mod manager could not be detected. Start or install it and try again.")
	}
	return chooseInitializationManager(requested, vortexDeployment, installed)
}

func chooseInitializationManager(explicit string, vortexDeployment bool, installed []installedManager) (string, error) {
	managers := initializationManagers(installed)
	if vortexDeployment {
		if explicit != "unknown" && explicit != "modconfmenu" && explicit != "vortex" {
			return "", &initializationRecovery{
				error:  errors.New("Vortex manages this installation. Select Vortex and try again."),
				action: recoveryUseVortex,
			}
		}
		return "vortex", nil
	}
	switch explicit {
	case "r2modman", "thunderstore", "vortex":
		return explicit, nil
	case "manual", "modconfmenu":
		return "", errors.New("The selected modded installation needs an active profile. Review Game setup or choose Play without mods.")
	}
	switch len(managers) {
	case 0:
		return "", nil
	case 1:
		return managers[0], nil
	default:
		return "", errors.New("Several mod managers are installed. Choose a manager under Multiplayer session and try again.")
	}
}

func (a *App) runInitialization(job *initializationJob) {
	if a.autoProvision {
		defer a.requestProvision()
	}
	release, ok := a.beginDesktopOperation()
	var err error
	if ok {
		defer release()
		err = a.prepareInitialization(job)
	} else {
		err = errors.New("Player Sync is preparing to restart. Try Host or Join again after it reopens.")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	defer job.cancel()
	job.running = false
	if a.initialization != job || job.view.Phase == "cancelled" || job.view.Phase == "blocked" {
		return
	}
	if errors.Is(err, context.DeadlineExceeded) {
		err = errors.New("Multiplayer setup timed out. Check Steam and your mod manager, then try again.")
	}
	if err != nil {
		var recovery *initializationRecovery
		if errors.As(err, &recovery) {
			job.view.Recovery = recovery.action
		} else if job.form.Source == "manager" && errors.Is(err, errSuggestionsPending) {
			job.view.Recovery = recoveryReviewSuggestions
		}
		if job.view.Recovery != "" {
			a.counters["Multiplayer setup recovery "+job.view.Recovery]++
		}
		a.initializationPhaseLocked(job, "blocked", err.Error())
	}
}

func (a *App) prepareInitialization(job *initializationJob) error {
	ctx := job.ctx
	managerGuest := job.form.Source == "manager" && job.form.Action == "guest"
	if running, err := a.launchGameRunning(ctx); err != nil || running && !managerGuest {
		return errors.New("Close Planet Crafter before preparing a new multiplayer session.")
	}
	if job.form.Vanilla {
		return a.prepareVanillaInitialization(job)
	}
	game, err := discoverInstalledSteamGame(ctx, "")
	if err != nil {
		return err
	}
	manager, err := initializationManager(game, job.savedManager, job.form.Manager, discoverInstalledManagers())
	if err != nil {
		return err
	}
	if manager == "" {
		if job.form.Source == "manager" || job.form.Action == "guest" {
			return errors.New("Choose your mod manager before accepting a Steam invitation, or select Play without mods.")
		}
		return a.prepareVanillaInitialization(job)
	}
	if job.form.Manager != "" && job.savedRoot != "" && manager != job.savedManager &&
		(job.savedManager == "r2modman" || job.savedManager == "thunderstore") {
		a.operations.Lock()
		route := a.planSteamRoute(ctx, nativeSteamRoots(), runtime.GOOS)
		a.operations.Unlock()
		if route.CanRestore {
			return errors.New("Restore the previous Steam launch options under Join through Steam using the current setup before switching managers.")
		}
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil || running && !managerGuest {
		return errors.New("Close Planet Crafter before installing manager dependencies.")
	}
	if err := a.beginManagerInitialization(job, manager); err != nil {
		return err
	}
	if job.form.Source == "manager" {
		return a.prepareInitialManagerSession(job, game, manager, running)
	}
	sources := normalDependencies().withObservations(a)
	var root string
	switch manager {
	case "r2modman", "thunderstore":
		if job.savedRoot != "" && job.savedManager == manager &&
			compatibleLaunchBridge(a.launchInspect(job.savedRoot, manager, "")) {
			root = job.savedRoot
		} else {
			root, err = bootstrapR2Profile(ctx, game, manager, sources)
		}
	case "vortex":
		root, err = a.bootstrapVortexProfile(ctx, game, sources)
	default:
		return errors.New("This mod manager cannot initialize a Player Sync profile.")
	}
	if err != nil {
		return err
	}
	form, err := a.activateInitialManagerProfile(job, root, manager)
	if err != nil {
		return err
	}
	if job.form.Action == "host" {
		return a.launchInitialHost(job, form)
	}
	return a.holdInitialGuestForPayload(job)
}

func (a *App) beginManagerInitialization(job *initializationJob, manager string) error {
	label := steamRouteManagerName(manager)
	if manager == "vortex" {
		label = "Vortex"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkInitializationLocked(job); err != nil {
		return err
	}
	job.view.Mode, job.view.Manager = "managed", manager
	a.initializationPhaseLocked(job, "preparing", "Preparing verified dependencies through "+label+".")
	return nil
}

func (a *App) prepareVanillaInitialization(job *initializationJob) error {
	if err := a.checkInitialization(job); err != nil {
		return err
	}
	a.mu.Lock()
	job.view.Mode = "vanilla"
	a.mu.Unlock()
	game, command, err := discoverCleanSteamLaunch(job.ctx, "")
	if err != nil {
		return err
	}
	if err := a.checkInitialization(job); err != nil {
		return err
	}
	if err := a.dispatchVanillaInitialization(job, game, command); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(job.ctx, nativeStartupTimeout)
	defer cancel()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return errors.New("Planet Crafter did not confirm startup. Check Steam before trying again.")
		case <-tick.C:
			running, err := a.launchGameRunning(ctx)
			if err == nil && running {
				a.mu.Lock()
				if job.view.Phase == "launching" {
					if job.form.Action == "guest" {
						a.initializationPhaseLocked(job, "guest-ready", "Planet Crafter opened without mods. Once the main menu is visible, choose Play Game on your friend’s Steam invitation.")
					} else {
						a.initializationPhaseLocked(job, "host-ready", "Planet Crafter opened. Load an online world and invite your friends through Steam.")
					}
				}
				a.mu.Unlock()
				return nil
			}
		}
	}
}

func (a *App) dispatchVanillaInitialization(job *initializationJob, game steamGame, command modpackLaunchCommand) error {
	if !a.launchMu.TryLock() {
		return errors.New("Another launch is already in progress.")
	}
	defer a.launchMu.Unlock()
	a.operations.Lock()
	defer a.operations.Unlock()
	if running, err := a.launchGameRunning(job.ctx); err != nil || running {
		return errors.New("Close Planet Crafter before starting a new session.")
	}
	now, launch, err := discoverCleanSteamLaunch(job.ctx, game.dir)
	if err != nil {
		return err
	}
	if now.dir != game.dir || launch.executable != command.executable || !slices.Equal(launch.args, command.args) {
		return errors.New("The Steam installation changed during review.")
	}
	return a.dispatchGameLaunch(job.ctx, launch, steamLaunchBaseline{}, func(_ time.Time) error {
		if err := a.checkInitializationLocked(job); err != nil {
			return err
		}
		a.initializationPhaseLocked(job, "launching", "Opening the unmodded game through Steam.")
		return nil
	}, func(err error) {
		if err != nil {
			a.mu.Lock()
			defer a.mu.Unlock()
			if a.initialization == job && job.view.Phase == "launching" {
				a.initializationPhaseLocked(job, "blocked", "Steam reported that the game launch failed.")
				job.cancel()
			}
		}
	})
}

func (a *App) beginInitializationDispatch(job *initializationJob, message string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkInitializationLocked(job); err != nil {
		return err
	}
	a.initializationPhaseLocked(job, "launching", message)
	return nil
}

func (a *App) activateInitialManagerProfile(job *initializationJob, root, manager string) (hostLaunchForm, error) {
	a.operations.Lock()
	defer a.operations.Unlock()
	if err := a.checkInitialization(job); err != nil {
		return hostLaunchForm{}, err
	}
	a.mu.Lock()
	owner := selectedManager(a.config, root)
	a.mu.Unlock()
	if owner != "unknown" && owner != manager {
		return hostLaunchForm{}, errors.New("Another manager is already selected for that installation folder. Review Game setup before continuing.")
	}
	if running, err := a.launchGameRunning(job.ctx); err != nil || running {
		return hostLaunchForm{}, errors.New("Planet Crafter opened during setup. Close it before activating the new profile.")
	}
	if !compatibleLaunchBridge(a.launchInspect(root, manager, "")) {
		return hostLaunchForm{}, errors.New("The manager's deployed dependencies did not pass verification.")
	}
	if _, err := a.launchCommand(root, manager); err != nil {
		return hostLaunchForm{}, err
	}
	if err := a.beginInitializationDispatch(job, "Activating the verified manager profile."); err != nil {
		return hostLaunchForm{}, err
	}
	library, revision, err := loadPackLibrary(a.dir)
	if err != nil {
		return hostLaunchForm{}, errors.New("Player Sync could not read the existing profile library.")
	}
	var ownership initializedDeployment
	created := library.Activations[root].Active == nil
	if created {
		ownership, revision, err = a.captureInitialManagerProfile(job, root, manager, &library, revision)
		if err != nil {
			return hostLaunchForm{}, err
		}
	}
	a.mu.Lock()
	selection := a.config
	a.mu.Unlock()
	selection.Root = root
	selection.Managers = maps.Clone(selection.Managers)
	selection.Managers[root] = manager
	if created {
		selection.StartupProfiles = maps.Clone(selection.StartupProfiles)
		if selection.StartupProfiles == nil {
			selection.StartupProfiles = make(map[string]initializedManagerProfile)
		}
		profile := library.Activations[root].Active
		selection.StartupProfiles[root] = initializedManagerProfile{
			Manager: manager, Profile: profile.ID, Digest: initializedProfileDigest(profile),
			ManagerProfile: ownership.profile, ManagerMetadata: ownership.metadata,
		}
	}
	if err := a.save(selection); err != nil {
		return hostLaunchForm{}, err
	}
	a.publishInitializationSelection(job, selection, nil, "")
	return hostLaunchForm{Action: "start", Root: root, Revision: revision, Profile: library.Activations[root].Active.ID}, nil
}

// The caller holds operations and has committed the new selection to disk.
func (a *App) publishInitializationSelection(job *initializationJob, selection config, observed *managerSelection, routeNote string) {
	root := selection.Root
	a.mu.Lock()
	a.config = selection
	job.savedRoot, job.savedManager = root, selectedManager(selection, root)
	if observed != nil {
		a.recordAppliedManagerSelectionLocked(*observed, routeNote)
		a.invalidateManagerDeploymentLocked()
		a.initializationPhaseLocked(job, "preparing", "Selected the profile from your mod manager. Checking its dependencies.")
	} else {
		a.invalidateInitialModPackSelectionLocked()
		a.initializationPhaseLocked(job, "launching", "The manager profile and launch files passed verification.")
	}
	a.mu.Unlock()
	a.friends.mu.Lock()
	outcome := a.friends.maintain(time.Now(), root)
	a.friends.mu.Unlock()
	a.auditFriend(outcome)
	a.signalRefresh()
}

func (a *App) invalidateInitialModPackSelectionLocked() {
	a.reconcileGuestPackageRecoveryLocked()
	a.invalidateLiveRepairScopeLocked()
	a.invalidateWorkflowReportsLocked()
	a.mods, a.drafts, a.repairs = nil, nil, nil
	a.addons = nil
	a.bindings, a.f7 = bindingView{}, f7View{}
	a.clearSteamInvitePresenceLocked()
	a.friendDiagnostics = friendDiagnostics{}
	a.sessionCompatibility = sessionCompatibilityView{}
}

func (a *App) holdInitialGuestForPayload(job *initializationJob) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.checkInitializationLocked(job); err != nil {
		return err
	}
	job.view.Root = job.savedRoot
	a.counters["Guest setups waiting for host payload"]++
	a.initializationPhaseLocked(job, "guest-ready", guestPayloadRequired)
	return nil
}

func initialGuestSteamRouteRecovery(view steamRouteView) error {
	if view.State == "switch" && view.CanSwitch {
		return &initializationRecovery{
			error:  errors.New("Switch Steam launch options to the selected profile before joining."),
			action: recoverySwitchSteamRoute,
		}
	}
	return nil
}

// Invoked only for a poll that passed the local binding and session checks.
func (a *App) observeInitialGuestRuntimeLocked(f steamInviteBridgeForm, now time.Time) {
	job := a.initialization
	if job == nil || !a.initializationScopeLocked(job) || job.view.Phase != "launching" ||
		f.Context == nil || f.Context.Phase != "menu" || len(job.guestExpected) == 0 ||
		job.guestExistingGame == "" || f.Session != job.guestExistingGame || now.Before(job.guestStarted) {
		return
	}
	job.guestVerifiedGame = ""
	if steamInviteMatches(f.Loaded, job.guestExpected) {
		job.guestVerifiedGame = f.Session
		return
	}
	if len(f.Loaded) > 0 && !job.guestMismatch {
		job.guestMismatch = true
		a.counters["Initialized guest plugin inventory mismatches"]++
		a.record(event{now.UTC(), "warn", "Player Sync", "The initialized guest has not reported the exact required plugin set."})
	}
}

func recentInitializationInvite(client string, now time.Time) bool {
	observations, _ := recentSteamLaunchObservations(client, now)
	for _, observation := range observations {
		if observation.target != "" {
			return true
		}
	}
	return false
}

func (a *App) launchInitialHost(job *initializationJob, form hostLaunchForm) error {
	a.mu.Lock()
	if err := a.checkInitializationLocked(job); err != nil {
		a.mu.Unlock()
		return err
	}
	_, err := a.startHostLaunchWithVerifyWaitLocked(form, nil, initialManagedHostVerifyWait)
	host := a.hostLaunch
	a.mu.Unlock()
	if err != nil {
		return err
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-job.ctx.Done():
			return job.ctx.Err()
		case <-tick.C:
			a.mu.Lock()
			if a.hostLaunch != host || !a.initializationScopeLocked(job) {
				a.mu.Unlock()
				return errors.New("The host profile changed during startup.")
			}
			view := host.view
			switch view.Phase {
			case "ready", "hosting":
				a.initializationPhaseLocked(job, "host-ready", view.Message)
			case "failed", "unverified", "cancelled":
				err := errors.New(view.Message)
				if form.Source == "manager" && view.Phase == "failed" {
					err = a.initializationSuggestionDispatchErrorLocked(err)
				}
				a.mu.Unlock()
				return err
			default:
				a.mu.Unlock()
				continue
			}
			a.mu.Unlock()
			return nil
		}
	}
}

// Asynchronous launch adapters expose a status and message rather than the
// original error. Recover a real review hold from the current scoped gate.
func (a *App) initializationSuggestionDispatchErrorLocked(err error) error {
	if a.suggestionLaunchHoldLocked() == suggestionLaunchReview {
		return &initializationRecovery{error: err, action: recoveryReviewSuggestions}
	}
	return err
}
