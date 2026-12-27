package desktop

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"slices"
	"time"
)

const (
	hostLaunchReviewWait          = 3 * time.Minute
	hostLaunchVerifyWait          = 90 * time.Second
	hostLaunchManifestUnavailable = "Player Sync could not verify the files required for Steam invitations."
	hostLaunchManifestChanged     = "The files required for Steam invitations changed or could not be verified before launch. Finish deploying the active profile and retry Host."
)

func (a *App) reviewHostInvitationManifest(ctx context.Context, root, manager string, items []packItem) (sessionManifest, error) {
	// The snapshot validates all entries before returning. Its diagnostics
	// contain reviewed IDs and asset names and redact underlying IO errors.
	manifest, _, err := snapshotSessionManifestWithPackages(ctx, root, manager, items, false, a.dir)
	if err == nil {
		_, err = sessionManifestDigest(manifest)
	}
	return manifest, err
}

func hostManifestBlocker(err error) string {
	return hostLaunchManifestUnavailable + " " + err.Error() + "."
}

type hostLaunchForm struct {
	Action     string `json:"action"`
	Root       string `json:"root,omitempty"`
	Revision   string `json:"revision,omitempty"`
	Profile    string `json:"profile,omitempty"`
	Generation string `json:"generation,omitempty"`
	Source     string `json:"source,omitempty"`
	Manager    string `json:"manager,omitempty"`
	Selection  string `json:"selection,omitempty"`
}

type hostLaunchView struct {
	Phase      string    `json:"phase"`
	Generation string    `json:"generation,omitempty"`
	Message    string    `json:"message,omitempty"`
	Manager    string    `json:"manager,omitempty"`
	Source     string    `json:"source,omitempty"`
	Repair     string    `json:"repair,omitempty"`
	CanCancel  bool      `json:"can_cancel"`
	Plan       *packPlan `json:"plan,omitempty"`
}

// App.mu guards observations and updates. Launch uses the same launchMu
// and operations lock order as Play. The job never occupies a guest session.
type hostLaunchJob struct {
	prepared           *preflightJob
	form               hostLaunchForm
	view               hostLaunchView
	selected           string
	ctx                context.Context
	cancel             context.CancelFunc
	expected           map[string]bool
	priorSession       string
	observedSession    string
	closedUnbound      bool
	game               string
	sawMismatch        bool
	dispatched         time.Time
	verifyWait         time.Duration
	assistantFiles     map[string]modpackLocal
	assistantLoaded    []string
	assistantInventory *assistantHostInventory
	managerSource      bool
	managerReview      *managerHostTarget
	managerSteamSelf   string
	legacyReview       *hostDispatchReview
}

func (j *hostLaunchJob) verificationTimeout() time.Duration {
	if j.verifyWait != 0 {
		return j.verifyWait
	}
	return hostLaunchVerifyWait
}

func (a *App) getHostLaunch(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.hostLaunchSnapshotLocked(time.Now())
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, view)
}

func (a *App) postHostLaunch(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 8192)
	var form hostLaunchForm
	if !readJSON(w, r, &form) {
		return
	}
	var view hostLaunchView
	var err error
	switch form.Action {
	case "start":
		view, err = a.startHostLaunch(form)
	case "cancel":
		view, err = a.cancelHostLaunch(form)
	default:
		err = errors.New("Choose a supported Host launch action.")
	}
	if err != nil {
		a.flag("Host launch requests rejected", "warn", err.Error())
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) startHostLaunch(form hostLaunchForm) (hostLaunchView, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.startHostLaunchLocked(form, nil)
}

func (a *App) startHostLaunchLocked(form hostLaunchForm, prepared *preflightJob) (hostLaunchView, error) {
	return a.startHostLaunchWithVerifyWaitLocked(form, prepared, hostLaunchVerifyWait)
}

func (a *App) startHostLaunchWithVerifyWaitLocked(form hostLaunchForm, prepared *preflightJob, verifyWait time.Duration) (hostLaunchView, error) {
	managerSource := form.Source == "manager"
	if managerSource {
		if !validManagerHostForm(form) {
			return hostLaunchView{}, errors.New("Select a verified manager profile and refresh its selection before hosting.")
		}
	} else if form.Source != "" || form.Manager != "" || form.Selection != "" ||
		form.Root == "" || form.Revision == "" || len(form.Revision) > 128 ||
		!packProfileIDPattern.MatchString(form.Profile) || form.Generation != "" {
		return hostLaunchView{}, errors.New("Select an active ModPack and refresh its review before hosting.")
	}
	if a.sessionParent == nil || a.sessionParent.Err() != nil {
		return hostLaunchView{}, errors.New("The desktop monitor is unavailable.")
	}
	manager := selectedManager(a.config, form.Root)
	if a.config.Root != form.Root || manager == "unknown" {
		return hostLaunchView{}, errors.New("The selected installation changed. Refresh Game setup before hosting.")
	}
	if managerSource && manager != form.Manager {
		return hostLaunchView{}, errors.New("The selected manager changed. Refresh Game setup before hosting.")
	}
	if a.pendingSteamLaunchLocked(time.Now()) {
		a.counters["Host launches deferred for Steam invitation"]++
		return hostLaunchView{}, errors.New(steamLaunchInProgress)
	}
	if a.hostLaunchActiveLocked() {
		return hostLaunchView{}, errors.New("A Host launch is already in progress.")
	}
	if current := a.preparation; !preflightFinished(current) {
		switch current.view.Phase {
		case "preparing", "launching":
			return hostLaunchView{}, errors.New("Wait for the guest’s preparation to finish before launching Host.")
		case "hostReady":
			if prepared == nil {
				prepared = current
			}
		}
	}
	if prepared != nil && (!a.preflightCurrentLocked(prepared) || prepared.target != form || prepared.view.Phase != "hostReady") {
		return hostLaunchView{}, errors.New("The prepared host profile changed. Start a new preparation before launching.")
	}
	if managerSource && prepared != nil && prepared.review == nil {
		return hostLaunchView{}, errors.New("Share the selected manager profile before starting this prepared session.")
	}
	if a.sessionOwnsLaunchLocked() {
		return hostLaunchView{}, errors.New("End the current temporary session before starting Host.")
	}
	if err := a.suggestionWorkflowBlockedLocked("Host launches", time.Now()); err != nil {
		return hostLaunchView{}, err
	}
	generation, err := newFriendID()
	if err != nil {
		return hostLaunchView{}, errors.New("Could not identify the Host request.")
	}
	if a.hostLaunch != nil {
		a.hostLaunch.cancel()
	}
	ctx, cancel := context.WithCancel(a.sessionParent)
	job := &hostLaunchJob{
		prepared: prepared,
		ctx:      ctx, cancel: cancel, form: form, selected: manager,
		view:          hostLaunchView{Generation: generation, Manager: manager, Source: form.Source},
		verifyWait:    verifyWait,
		managerSource: managerSource,
	}
	a.hostLaunch = job
	a.hostLaunchPhaseLocked(job, "checking", "Checking the selected host profile and Steam launch route.")
	go a.runHostLaunch(job)
	return job.view, nil
}

func (a *App) cancelHostLaunch(form hostLaunchForm) (hostLaunchView, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	j := a.hostLaunch
	if j == nil || form.Generation == "" || j.view.Generation != form.Generation ||
		form.Root != "" || form.Revision != "" || form.Profile != "" || form.Source != "" ||
		form.Manager != "" || form.Selection != "" || !j.view.CanCancel {
		return hostLaunchView{}, errors.New("This Host request is no longer available to cancel.")
	}
	message := "Host launch was cancelled."
	if !j.dispatched.IsZero() {
		message = "Host verification was cancelled. Close Planet Crafter in the game if needed."
	} else if j.view.Manager == "vortex" {
		message = "Host launch was cancelled. A deployment that Vortex already accepted may still finish."
	}
	a.hostLaunchPhaseLocked(j, "cancelled", message)
	j.cancel()
	return j.view, nil
}

func (a *App) hostLaunchActiveLocked() bool {
	if a.hostLaunch == nil {
		return false
	}
	switch a.hostLaunch.view.Phase {
	case "checking", "starting", "verifying":
		return true
	}
	return false
}

// Caller holds a.mu and has fresh authenticated bridge evidence. A previous
// failed or closed Host attempt must never claim the new game.
func (a *App) retirePriorHostLaunchLocked(now time.Time) {
	if j := a.hostLaunch; j != nil && (j.closedUnbound || a.bindingRetiredLocked(j.hostObservedBinding())) {
		a.retireHostLaunchLocked(j, now)
	}
}

// The caller sampled the Host job before checking the game process. A check
// that started before dispatch cannot expire an in-flight Steam launch.
func (a *App) retireClosedHostLaunchLocked(j *hostLaunchJob, checkStarted, now time.Time) {
	if j == nil || a.hostLaunch != j || j.dispatched.After(checkStarted) ||
		a.gameLaunchAwaitingStartupLocked(a.runtimeRootLocked(), now) {
		return
	}
	if j.hostObservedBinding() == "" {
		// Retain the original failure and repair action on the desktop.
		// Only a later authenticated process supersedes this closed attempt.
		if !a.hostLaunchActiveLocked() {
			j.closedUnbound = true
		}
		return
	}
	a.retireHostLaunchLocked(j, now)
}

func (j *hostLaunchJob) hostObservedBinding() string {
	if j.game != "" {
		return j.game
	}
	return j.observedSession
}

func (a *App) retireHostLaunchLocked(j *hostLaunchJob, now time.Time) {
	binding := j.hostObservedBinding()
	a.retireBindingLocked(binding)
	if s := a.guestSession; binding != "" && s != nil && s.steam != nil && s.steam.host != nil &&
		s.steam.originalGame == binding && s.view.Phase == "steamWaiting" {
		a.stopSteamHostLocked(s, "Planet Crafter closed. The previous Steam invitations ended.", now, false)
	}
	j.cancel()
	a.hostLaunch = nil
	a.counters["Host launch proofs retired"]++
	a.record(event{now.UTC(), "info", "Player Sync", "Retired the previous Host launch after Planet Crafter closed."})
}

func (a *App) hostLaunchScopeLocked(j *hostLaunchJob) bool {
	return a.hostLaunch == j && j.ctx.Err() == nil && a.config.Root == j.form.Root &&
		selectedManager(a.config, j.form.Root) == j.selected && a.runtimeRoot == "" &&
		(j.prepared == nil || !j.dispatched.IsZero() || a.preflightCurrentLocked(j.prepared))
}

func (a *App) hostLaunchSnapshotLocked(now time.Time) hostLaunchView {
	j := a.hostLaunch
	if j == nil || a.config.Root != j.form.Root || selectedManager(a.config, j.form.Root) != j.selected {
		return hostLaunchView{Phase: "idle"}
	}
	v := j.view
	if v.Phase == "ready" || v.Phase == "hosting" {
		if !a.hostLaunchScopeLocked(j) || j.game != a.steamInvitePresence.session ||
			a.steamInviteBridgeStatusLocked(now) != "ready" {
			return hostLaunchView{Phase: "idle"}
		}
	}
	return v
}

func (a *App) hostLaunchPhaseLocked(j *hostLaunchJob, phase, message string) {
	a.hostLaunchObservationLocked(j, phase, message, workflowMarks["Host launch "+phase])
}

func (a *App) hostLaunchObservationLocked(j *hostLaunchJob, phase, message string, mark workflowMark) {
	message = redact(message)
	if phase == j.view.Phase && message == j.view.Message {
		return
	}
	j.view.Phase, j.view.Message = phase, message
	j.view.CanCancel = phase == "checking" || phase == "verifying"
	level := "info"
	if phase == "failed" {
		level = "warn"
	}
	a.counters["Host launch "+phase]++
	now := time.Now().UTC()
	a.record(event{now, level, "Player Sync", message})
	if mark.code != "" {
		a.workflowMarkLocked(mark, nil, now)
	}
}

func (a *App) failHostLaunch(j *hostLaunchJob, message string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hostLaunch != j || j.ctx.Err() != nil {
		return
	}
	a.hostLaunchPhaseLocked(j, "failed", message)
	j.cancel()
}

func (a *App) noteManagerHostRepair(job *hostLaunchJob, err error) {
	repair := managerLaunchRepair(err)
	if repair == "" {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hostLaunchScopeLocked(job) && job.view.Repair != repair {
		job.view.Repair = repair
		a.counters["Manager Host dependency repair "+repair]++
	}
}

func (a *App) runHostLaunch(j *hostLaunchJob) {
	review, stop := context.WithTimeout(j.ctx, hostLaunchReviewWait)
	status, message := a.dispatchHostLaunch(review, j)
	stop()
	if status != "requested" {
		a.failHostLaunch(j, message)
		return
	}
	a.mu.Lock()
	if a.hostLaunchScopeLocked(j) && j.view.Phase == "starting" {
		a.hostLaunchPhaseLocked(j, "verifying", "Steam received the Host launch. Waiting for the game and its loaded plugins.")
	}
	a.mu.Unlock()
	a.waitHostLaunchProof(j)
}

func (a *App) dispatchHostLaunch(ctx context.Context, j *hostLaunchJob) (string, string) {
	if j.managerSource {
		return a.dispatchManagerHostLaunch(ctx, j)
	}
	form := modpackLaunchForm{Root: j.form.Root, Revision: j.form.Revision}
	if j.selected == "manual" && j.prepared == nil && isNativeProfile(form.Root) {
		if err := a.nativeRepair(ctx, form, j.form.Profile); err != nil {
			return "blocked", err.Error()
		}
	}
	if runtime.GOOS == "windows" && j.prepared == nil &&
		(j.selected == "vortex" || j.selected == "modconfmenu" && setupVortexMarkers(form.Root)) {
		_, activation, _, err := a.readLaunchTarget(form)
		if err != nil {
			return "blocked", err.Error()
		}
		a.mu.Lock()
		current := a.hostLaunchScopeLocked(j) && !a.sessionOwnsLaunchLocked()
		owner := a.config.StartupProfiles[form.Root]
		a.mu.Unlock()
		if !current || activation.Active.ID != j.form.Profile {
			return "blocked", "The requested Host profile changed before Vortex deployment."
		}
		if running, err := a.launchGameRunning(ctx); err != nil || running {
			return "blocked", "Close Planet Crafter before starting Host from the selected profile."
		}
		var expected string
		if owner.Profile == j.form.Profile && owner.Manager == "vortex" {
			expected = owner.ManagerProfile
		}
		if err := a.restoreVortexHostDeployment(ctx, form.Root, expected); err != nil {
			return "blocked", err.Error()
		}
		if err := a.healVortexDuplicates(ctx, form.Root, expected, activation.Active.Items); err != nil {
			return "blocked", err.Error()
		}
	}
	if j.prepared == nil {
		revision, err := a.refreshInitializedManagerProfile(ctx, form, j.form.Profile)
		if err != nil {
			return "blocked", err.Error()
		}
		form.Revision = revision
	}
	env, activation, _, err := a.readLaunchTarget(form)
	if err != nil {
		return "blocked", err.Error()
	}
	if activation.Active.ID != j.form.Profile {
		return "blocked", "The requested profile is no longer active. Refresh the ModPack review."
	}
	if j.prepared != nil {
		if err := a.verifyPreflightHost(ctx, j.form.Root, j.prepared.effective, activation.Active, j.prepared.offer); err != nil {
			return "blocked", err.Error()
		}
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return "blocked", "Close Planet Crafter before starting Host from the selected profile."
	}
	effectiveManager, err := hostReconcileManager(form.Root, env.manager)
	if err != nil {
		return "blocked", err.Error()
	}
	a.mu.Lock()
	if a.hostLaunchScopeLocked(j) {
		j.view.Manager = effectiveManager
	}
	a.mu.Unlock()
	prepare := func(ctx context.Context, root, manager string, target []packItem, inventory hostReconcileInventory) (hostReconcileApply, error) {
		if manager != effectiveManager {
			return nil, errors.New("The deployment manager changed. Check the selected profile before hosting.")
		}
		a.mu.Lock()
		if a.hostLaunchScopeLocked(j) {
			j.view.Plan = &inventory.plan
			message := "Preparing the required builds from verified local files."
			switch manager {
			case "vortex":
				message = "Waiting for Vortex to deploy the active profile."
			case "r2modman", "thunderstore":
				message = "Checking the manager cache for the required builds and restoring the selected profile."
			}
			a.hostLaunchPhaseLocked(j, "checking", message)
		}
		a.mu.Unlock()
		return a.prepareHostReconcile(ctx, root, manager, target, inventory)
	}
	var review hostDispatchReview
	reconciled, reconciledActivation, _, err := a.reconcileHostWithDispatchReview(ctx, form, prepare, &review)
	if err != nil {
		return "blocked", err.Error()
	}
	if reconciledActivation.Active == nil || reconciledActivation.Active.ID != j.form.Profile ||
		!samePackEnvironment(env, reconciled) {
		return "blocked", "The host installation or profile changed during dependency reconciliation."
	}
	if review.manager != effectiveManager {
		return "blocked", "The deployment manager changed during host setup."
	}
	if ctx.Err() != nil {
		return "blocked", "The Host profile review expired. Try again from Game setup."
	}
	if !a.launchMu.TryLock() {
		return "blocked", "A Steam launch or deployment is already in progress. Retry Host when it finishes."
	}
	defer a.launchMu.Unlock()
	if !a.lastLaunch.IsZero() && time.Since(a.lastLaunch) < modpackLaunchCooldown {
		return "blocked", "Steam recently received a launch. Wait for Planet Crafter to open."
	}
	current, activation, owner, err := a.readLaunchTarget(form)
	if err != nil || activation.Active == nil || activation.Active.ID != j.form.Profile || !samePackEnvironment(reconciled, current) {
		return "blocked", "The selected installation or host profile changed during review."
	}
	if err := a.checkProvisionLaunch(form.Root, current.manager); err != nil {
		return "blocked", err.Error()
	}
	items, warnings, err := inventoryPackItems(form.Root)
	if err != nil {
		return "blocked", "Player Sync could not recheck the deployed host profile."
	}
	plan := withPackScanWarnings(packPlanForMode(activation.Active.Items, items, "host", effectiveManager, current.bindings), warnings)
	a.setHostLaunchPlan(j, plan)
	if !plan.Ready {
		return "blocked", "The deployed host profile needs review. Resolve the listed ModPack differences before hosting."
	}
	// The on-disk files guests need go beyond the DLLs Unity reports loaded.
	// Review them locally without retaining or publishing any file contents.
	manifest, err := a.reviewHostInvitationManifest(ctx, form.Root, effectiveManager, activation.Active.Items)
	if err != nil {
		message := hostManifestBlocker(err)
		a.flag("Host invitation manifest rejected", "warn", message)
		return "blocked", message
	}
	a.flag("Host invitation manifest verified", "info", fmt.Sprintf("Verified %d file entries for Steam invitations.", len(manifest.Files)))
	proof, err := proveHostRuntime(ctx, form.Root, effectiveManager, review.profile.Items, review.files)
	if err != nil {
		a.sessionAudit("Host runtime inventory blocked", "warn", "The reviewed host DLLs did not pass runtime inventory verification.")
		return "blocked", err.Error()
	}
	hashes := proof.expected
	a.auditRuntimeInventory("The reviewed Host launch", proof)
	inspection := a.launchInspect(form.Root, current.manager, owner)
	if !compatibleLaunchBridge(inspection) {
		_, message := launchRepair(inspection)
		return "blocked", message
	}
	command, err := a.launchCommand(form.Root, current.manager)
	if err != nil {
		return "blocked", err.Error()
	}
	return a.finishModpackLaunchWithGuard(ctx, form, current, command, nil, func(ctx context.Context, env packEnvironment, active packActivation, owner string) error {
		if inspection := a.launchInspect(form.Root, env.manager, owner); !compatibleLaunchBridge(inspection) {
			_, message := launchRepair(inspection)
			return errors.New(message)
		}
		if running, err := a.launchGameRunning(ctx); err != nil || running {
			return errors.New("Planet Crafter opened during the final Host checks. Close the game before retrying.")
		}
		// Steam discovery, bridge inspection and process checks can span a
		// redeploy. Re-read the complete manager and inventory proof last.
		if err := review.verify(ctx, form.Root, env, active, owner); err != nil {
			return err
		}
		if err := a.verifyHostSession(ctx, form.Root, effectiveManager, active.Active.Items, manifest); err != nil {
			a.flag("Host invitation manifest recheck rejected", "warn", hostLaunchManifestChanged+" "+err.Error()+".")
			return errors.New(hostLaunchManifestChanged)
		}
		a.flag("Host invitation manifest rechecked", "info", "The Steam invitation files still match the reviewed host deployment.")
		if j.prepared != nil {
			if err := a.verifyPreflightHost(ctx, form.Root, effectiveManager, active.Active, j.prepared.offer); err != nil {
				return err
			}
		}
		if effectiveManager == "vortex" {
			if err := hostVortexLaunchGuard(form.Root); err != nil {
				return err
			}
		}
		a.mu.Lock()
		defer a.mu.Unlock()
		if !a.hostLaunchScopeLocked(j) || ctx.Err() != nil || a.sessionOwnsLaunchLocked() {
			return errors.New("The selected installation or session changed before dispatch.")
		}
		j.expected, j.priorSession, j.dispatched = hashes, a.bindings.Session, time.Now()
		j.assistantFiles = review.files
		j.legacyReview = &review
		j.view.Manager = effectiveManager
		a.hostLaunchPhaseLocked(j, "starting", fmt.Sprintf("Verified %d expected host plugin hashes. Starting Planet Crafter through Steam.", len(hashes)))
		return nil
	})
}

func (a *App) setHostLaunchPlan(j *hostLaunchJob, p packPlan) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.hostLaunchScopeLocked(j) {
		j.view.Plan = &p
	}
}

func (a *App) waitHostLaunchProof(j *hostLaunchJob) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-j.ctx.Done():
			return
		case now := <-tick.C:
			a.mu.Lock()
			if a.hostLaunch != j || j.view.Phase != "verifying" {
				a.mu.Unlock()
				return
			}
			inScope, timedOut := a.hostLaunchScopeLocked(j), now.Sub(j.dispatched) >= j.verificationTimeout()
			a.mu.Unlock()
			if !inScope {
				a.failHostLaunch(j, "The selected installation changed before Host could be verified.")
				return
			}
			if timedOut {
				a.finishHostLaunchVerification(j)
				return
			}
		}
	}
}

func (a *App) finishHostLaunchVerification(j *hostLaunchJob) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.hostLaunchScopeLocked(j) || j.view.Phase != "verifying" {
		return
	}
	switch {
	case j.sawMismatch:
		a.hostLaunchObservationLocked(j, "failed", "Planet Crafter reported a different loaded mod inventory. Check the selected profile and restart with its exact mods.",
			workflowMark{workflowHost, "host_inventory_unmatched", "failed"})
		a.queueAssistantHostInventoryLocked(j)
	case a.gameOpen && a.gameState == "running":
		a.hostLaunchPhaseLocked(j, "unverified", "Planet Crafter opened. Player Sync could not verify its multiplayer state. Enable Steam invitations in the bridge before using managed invitations.")
	default:
		a.hostLaunchObservationLocked(j, "failed", "Planet Crafter did not confirm startup. Check Steam and the BepInEx launch configuration.",
			workflowMark{workflowHost, "host_startup_missing", "failed"})
	}
	j.cancel()
}

// Called after the invitation endpoint verifies fresh bindings and this
// installation's local game identity. A loaded menu verifies the launch.
// Only a current online-world epoch establishes hosting.
func (a *App) observeHostLaunchBridgeLocked(f steamInviteBridgeForm, now time.Time) {
	a.retirePriorHostLaunchLocked(now)
	j := a.hostLaunch
	if j == nil || !a.hostLaunchScopeLocked(j) || f.Session == j.priorSession ||
		j.dispatched.IsZero() || now.Before(j.dispatched) || len(j.expected) == 0 ||
		(j.view.Phase != "verifying" && j.view.Phase != "ready" && j.view.Phase != "hosting") ||
		(j.game == "" && now.Sub(j.dispatched) >= j.verificationTimeout()) {
		return
	}
	if bound := j.hostObservedBinding(); bound != "" && (bound != f.Session ||
		j.game != "" && j.managerSource && j.managerSteamSelf != f.Self) {
		a.hostLaunchObservationLocked(j, "failed", "The running game changed after the host profile was verified.",
			workflowMark{workflowHost, "host_game_changed", "failed"})
		j.cancel()
		return
	}
	j.observedSession = f.Session
	if len(f.Loaded) == 0 {
		return
	}
	if !steamInviteMatches(f.Loaded, j.expected) {
		// Record each observation before duplicate UI messages are suppressed.
		a.workflowMarkLocked(workflowMark{workflowHost, "host_loaded_mismatch", ""}, nil, now)
		if a.config.Assistant && !slices.Equal(j.assistantLoaded, f.Loaded) {
			j.assistantLoaded = slices.Clone(f.Loaded)
			j.assistantInventory = captureAssistantHostInventory(j.view.Manager, j.expected, j.assistantFiles, f.Loaded)
		}
		if j.game != "" {
			a.hostLaunchObservationLocked(j, "failed", "The running game no longer reports the verified host profile.",
				workflowMark{workflowHost, "host_profile_changed", "failed"})
			a.queueAssistantHostInventoryLocked(j)
			j.cancel()
		} else if j.view.Message != "The bridge is running. Waiting for the expected host plugins to load." {
			j.sawMismatch = true
			a.counters["Host launch inventory mismatches"]++
			a.hostLaunchPhaseLocked(j, "verifying", "The bridge is running. Waiting for the expected host plugins to load.")
		}
		return
	}
	if j.game == "" && j.managerReview != nil {
		j.managerSteamSelf = f.Self
		a.recordLoadedManagerSelectionLocked(j.managerReview.selection, f.Session)
	}
	j.game = f.Session
	if f.Context.Phase == "hosting" && f.Context.Epoch != "" && f.Context.Target != "" {
		a.hostLaunchPhaseLocked(j, "hosting", "In Planet Crafter, choose Invite friends to send a Steam invitation.")
	} else {
		a.hostLaunchPhaseLocked(j, "ready", "Open a multiplayer world in Planet Crafter, then choose Invite friends.")
	}
}
