package desktop

import (
	"context"
	"errors"
	"net/http"
	"sync/atomic"
	"time"
)

const modpackLaunchCooldown = 15 * time.Second

type modpackLaunchForm struct {
	Root       string `json:"root"`
	Revision   string `json:"revision"`
	Guest      bool   `json:"guest"`
	DryRun     bool   `json:"dryRun"`
	Play       bool   `json:"play"`
	Generation string `json:"generation,omitempty"`
	Source     string `json:"source,omitempty"`
	Manager    string `json:"manager,omitempty"`
	Selection  string `json:"selection,omitempty"`
}

type modpackLaunchView struct {
	OK      bool      `json:"ok"`
	Status  string    `json:"status"`
	Message string    `json:"message"`
	Plan    *packPlan `json:"plan,omitempty"`
	Repair  string    `json:"repair,omitempty"`
}

func (a *App) launchModpack(w http.ResponseWriter, r *http.Request) {
	var form modpackLaunchForm
	if !readJSON(w, r, &form) {
		return
	}
	var plan *packPlan
	var repair string
	sessionRequest := form.Generation != ""
	reply := func(status, message string) {
		ok := status == "ready" || status == "requested" || status == "running"
		level := "info"
		if status == "blocked" || status == "manager" {
			level = "warn"
		}
		counter := "ModPack launch " + status
		if form.DryRun {
			counter = "ModPack preflight " + status
		}
		if sessionRequest {
			counter = "Temporary session launch " + status
		}
		if form.Source == "manager" {
			counter = "Manager Play " + status
		}
		if repair != "" {
			counter += " " + repair
		}
		a.flag(counter, level, message)
		writeJSON(w, http.StatusOK, modpackLaunchView{OK: ok, Status: status, Message: message, Plan: plan, Repair: repair})
	}
	if !a.launchMu.TryLock() {
		reply("blocked", "A ModPack launch check is already running.")
		return
	}
	defer a.launchMu.Unlock()
	if form.Guest && !form.DryRun && !sessionRequest {
		reply("blocked", guestPayloadRequired)
		return
	}
	if form.Source == "manager" && !validManagerSoloLaunch(form) ||
		form.Source != "" && form.Source != "manager" ||
		form.Source == "" && (form.Manager != "" || form.Selection != "") {
		reply("blocked", "Review the current manager profile before requesting local Play.")
		return
	}
	if sessionRequest {
		status, message := a.launchPreparedSession(r.Context(), form)
		reply(status, message)
		return
	}
	if a.deferForSteamLaunch() {
		reply("blocked", steamLaunchInProgress)
		return
	}
	if !form.DryRun {
		a.mu.Lock()
		blocked := a.gameLaunchBlockedLocked(steamLaunchBaseline{}, time.Now())
		a.mu.Unlock()
		if blocked != nil {
			status, message := modpackDispatchError(a.gameLaunchDecision(blocked))
			reply(status, message)
			return
		}
	}
	if a.sessionOwnsLaunch() {
		reply("blocked", "Finish or end the temporary session before starting a personal profile.")
		return
	}
	if form.Source == "manager" {
		status, message, guidance := a.launchManagerSolo(r.Context(), form)
		repair = guidance
		reply(status, message)
		return
	}
	if form.Revision == "" || form.Root == "" {
		reply("blocked", "Select a BepInEx installation and review an active ModPack profile before launching.")
		return
	}
	env, activation, owner, err := a.readLaunchTarget(form)
	if err != nil {
		reply("blocked", err.Error())
		return
	}
	if err := a.checkProvisionLaunch(form.Root, env.manager); err != nil {
		reply("blocked", err.Error())
		return
	}
	running, err := a.launchGameRunning(r.Context())
	if err != nil {
		reply("blocked", "Player Sync could not verify whether Planet Crafter is already running.")
		return
	}
	if running {
		reply("running", "Planet Crafter is already open. Exit the game before changing its launch profile.")
		return
	}
	actual, warnings, err := inventoryPackItems(form.Root)
	if err != nil {
		reply("blocked", "Player Sync could not read the deployed mods. Review the selected installation.")
		return
	}
	mode := "host"
	if form.Guest {
		mode = "guest"
	}
	scanned := withPackScanWarnings(packPlanForMode(activation.Active.Items, actual, mode, env.manager, env.bindings), warnings)
	plan = &scanned
	if !plan.Ready {
		reply("blocked", "The deployed mods need review before launch. Apply the required changes through the installation's mod manager.")
		return
	}
	inspection := a.launchInspect(form.Root, env.manager, owner)
	if !compatibleLaunchBridge(inspection) {
		var reason string
		repair, reason = launchRepair(inspection)
		reply("blocked", reason)
		return
	}
	if form.DryRun && !form.Guest {
		effective, err := hostReconcileManager(form.Root, env.manager)
		if err != nil {
			reply("blocked", err.Error())
			return
		}
		if _, err := a.reviewHostInvitationManifest(r.Context(), form.Root, effective, activation.Active.Items); err != nil {
			reply("blocked", hostManifestBlocker(err))
			return
		}
	}
	var comparison *playAttempt
	if form.Play {
		if len(warnings) != 0 {
			repair = "inventory"
			reply("blocked", "Resolve the deployed mod inventory warnings before playing with a friend.")
			return
		}
		comparison, err = preparePlay(form, env, activation.Active.ID, actual)
		if err != nil {
			reply("blocked", err.Error())
			return
		}
	}
	command, err := a.launchCommand(form.Root, env.manager)
	if err != nil {
		reply("manager", err.Error())
		return
	}
	status, message := a.finishModpackLaunch(r.Context(), form, env, command, comparison)
	reply(status, message)
}

// Only local, known repair IDs drive the UI. Never use a path or URL from a scan as an action.
func launchRepair(v setupInspection) (string, string) {
	switch {
	case v.Problem != "":
		return "inventory", v.Problem
	case !v.BepInEx:
		return "loader", "BepInEx 5 was not detected. Check the game folder and enable the loader for this installation."
	case !v.ModConfMenu:
		return "menu", "ModConfMenu.dll was not found in the selected profile. Enable ModConfMenu if it is already installed, or get it below."
	case v.F7Ownership == "ambiguous":
		return "inventory", "Player Sync could not identify a single bridge. Check for duplicate or unreadable PlayerSyncPlugin.dll files before installing another copy."
	case !v.F7FlagsVerified:
		return "inventory", "Player Sync could not read ModConfMenu’s disabled or pending imports. Check the profile’s configuration and file permissions."
	case v.F7Disabled:
		return "disabled", "Player Sync is disabled in ModConfMenu. Launch modded through your manager, enable Player Sync in ModConfMenu, then exit the game."
	case v.F7Pending:
		return "pending", "A Player Sync import is pending. Launch modded through your manager once, then exit the game to finish the import."
	case v.InstalledSHA256 != "":
		return "bridge", "Install the Player Sync bridge bundled with this desktop before launching."
	default:
		return "bridge", "PlayerSyncPlugin.dll was not detected. Enable the Player Sync bridge or install it for this profile."
	}
}

func compatibleLaunchBridge(view setupInspection) bool {
	return launchBridgeVersion(view) != "" && view.Problem == "" && view.BepInEx &&
		view.ModConfMenu && view.F7FlagsVerified && view.F7Ownership != "ambiguous" &&
		!view.F7Disabled && !view.F7Pending
}

func launchBridgeVersion(view setupInspection) string {
	bundle, err := checkCompiledBridge()
	if err == nil && bundle.Version == DesktopVersion && bundle.DLLSHA == view.InstalledSHA256 {
		return bundle.Version
	}
	return ""
}

func (a *App) launchGameRunning(ctx context.Context) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	return a.checkGame(ctx)
}

func (a *App) readLaunchTarget(form modpackLaunchForm) (packEnvironment, packActivation, string, error) {
	a.operations.Lock()
	defer a.operations.Unlock()
	return a.readLaunchTargetLocked(form)
}

func (a *App) readLaunchTargetLocked(form modpackLaunchForm) (packEnvironment, packActivation, string, error) {
	env, err := a.packEnvironment(form.Root, true)
	if err != nil {
		return env, packActivation{}, "", err
	}
	library, revision, err := loadPackLibrary(a.dir)
	if err != nil {
		return env, packActivation{}, "", errors.New("Player Sync could not read the ModPack profile library.")
	}
	if revision != form.Revision {
		return env, packActivation{}, "", errors.New("The ModPack profile library changed. Refresh the launch review.")
	}
	activation := library.Activations[form.Root]
	if activation.Active == nil {
		return env, activation, "", errors.New("Choose an active ModPack profile for this installation first.")
	}
	a.mu.Lock()
	owner := a.config.F7Owners[form.Root][bridgeID]
	a.mu.Unlock()
	return env, activation, owner, nil
}

func (a *App) finishModpackLaunch(ctx context.Context, form modpackLaunchForm, env packEnvironment, command modpackLaunchCommand, comparison *playAttempt) (string, string) {
	return a.finishModpackLaunchWithGuard(ctx, form, env, command, comparison, nil)
}

type modpackDispatchGuard func(context.Context, packEnvironment, packActivation, string) error

func (a *App) finishModpackLaunchWithGuard(ctx context.Context, form modpackLaunchForm, env packEnvironment, command modpackLaunchCommand, comparison *playAttempt, guard modpackDispatchGuard) (string, string) {
	return a.finishModpackLaunchWithTarget(ctx, form, env, command, comparison, guard,
		func() (packEnvironment, packActivation, string, error) { return a.readLaunchTargetLocked(form) }, nil, nil)
}

// readTarget executes under operations and can supply an already-reviewed
// manager-owned target instead of looking up an active saved ModPack.
func (a *App) finishModpackLaunchWithTarget(ctx context.Context, form modpackLaunchForm, env packEnvironment, command modpackLaunchCommand,
	comparison *playAttempt, guard modpackDispatchGuard, readTarget func() (packEnvironment, packActivation, string, error),
	recheck func() error, publish func(time.Time) error) (string, string) {
	a.operations.Lock()
	defer a.operations.Unlock()
	if a.sessionOwnsLaunch() {
		return "blocked", "A temporary session became active during launch review."
	}
	now, activation, owner, err := readTarget()
	if err != nil || !samePackEnvironment(env, now) {
		return "blocked", "The selected installation or active ModPack changed during launch review."
	}
	if form.DryRun {
		if form.Source == "manager" {
			if guard != nil {
				if err := guard(ctx, now, activation, owner); err != nil {
					return "blocked", err.Error()
				}
			}
			return "ready", "The manager profile, Player Sync bridge and Steam launch route passed the local launch check."
		}
		if form.Guest {
			return "ready", "The active ModPack, Player Sync bridge and Steam launch files passed preflight."
		}
		return "ready", "The active ModPack, bridge, Steam launch files and host invitation manifest passed preflight."
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil {
		return "blocked", "Player Sync could not verify that Planet Crafter is closed."
	}
	if running {
		return "running", "Planet Crafter opened during launch review."
	}
	if ctx.Err() != nil {
		return "blocked", "Launch review expired. Try again from the desktop."
	}
	if comparison != nil {
		if activation.Active.ID != comparison.profileID {
			return "blocked", "The active profile changed during Play review."
		}
		_, binding, _ := a.friendScope()
		comparison.priorSession = binding.Session
	}
	if guard != nil {
		if err := guard(ctx, now, activation, owner); err != nil {
			return "blocked", err.Error()
		}
	} else if err := checkVortexDispatchIdle(form.Root, now.manager); err != nil {
		return "blocked", err.Error()
	}
	var launchFailed atomic.Bool
	if err := a.dispatchGameLaunchWithReview(ctx, command, steamLaunchBaseline{}, recheck, func(now time.Time) error {
		if a.sessionOwnsLaunchLocked() || a.config.Root != form.Root ||
			selectedManager(a.config, form.Root) != env.manager {
			return errors.New("The selected installation or session changed before launch.")
		}
		if publish != nil {
			return publish(now)
		}
		return nil
	}, func(err error) {
		if err != nil {
			launchFailed.Store(true)
			if comparison != nil {
				a.finishPlay(comparison.id, "Steam reported that the launch failed.")
			}
			a.flag("ModPack Steam launcher exit failures", "warn", "The Steam launcher returned an error. Check the game and launch the selected profile from its manager if needed.")
		}
	}); err != nil {
		return modpackDispatchError(err)
	}
	a.play.mu.Lock()
	if launchFailed.Load() {
		a.play.attempt = nil
	} else {
		a.play.attempt = comparison
		if comparison != nil {
			comparison.started = a.lastLaunch
			comparison.deadline = comparison.started.Add(playDuration)
		}
	}
	armed := a.play.attempt != nil
	a.play.mu.Unlock()
	if armed {
		a.auditPlay("armed", "info", "Play is waiting for a matching Steam friend.")
	}
	return "requested", "Steam received a modded launch request. Check the game window and BepInEx startup."
}

func modpackDispatchError(err error) (string, string) {
	switch {
	case errors.Is(err, errGameLaunchPending), errors.Is(err, errGameLaunchOpen):
		return "running", err.Error()
	case errors.Is(err, errGameLaunchDispatch):
		return "manager", "Steam could not be started. Use the selected installation's normal modded launch."
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return "blocked", "Launch review expired. Try again from the desktop."
	default:
		return "blocked", err.Error()
	}
}

func checkVortexDispatchIdle(root, selected string) error {
	if selected == "vortex" || setupVortexMarkers(root) {
		return hostVortexLaunchGuard(root)
	}
	if selected == "modconfmenu" {
		if effective, err := hostReconcileManager(root, selected); err == nil && effective == "vortex" {
			return hostVortexLaunchGuard(root)
		}
	}
	return nil
}
