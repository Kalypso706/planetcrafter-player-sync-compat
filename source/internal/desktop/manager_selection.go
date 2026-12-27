package desktop

import (
	"bytes"
	"context"
	"errors"
	"io"
	"maps"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	managerSelectionReady       = "ready"
	managerSelectionDeploying   = "deploying"
	managerSelectionUnavailable = "unavailable"
	managerSelectionEmpty       = "empty"
	managerSelectionInterval    = 1500 * time.Millisecond
	managerObservationLifetime  = 8 * time.Second
)

var errManagerSelectionEmpty = errors.New("The mod manager has no Planet Crafter profile yet.")

// The connector or manager is the source of the observed selection. A ready
// selection identifies the deployed profile but does not attest its mod files.
// Launch and invitation workers must independently verify the actual files.
type managerSelection struct {
	Root             string `json:"root,omitempty"`
	Manager          string `json:"manager"`
	Selection        string `json:"selection,omitempty"`
	DeployIntent     string `json:"deploy_intent,omitempty"`
	Name             string `json:"name,omitempty"`
	Status           string `json:"status"`
	Message          string `json:"message,omitempty"`
	SteamRouteReview bool   `json:"steam_route_review,omitempty"`
}

type managerSelectionReader func(context.Context, string, string) (managerSelection, error)

type managerSelectionScope struct {
	root, manager string
	generation    uint64
}

// App.mu protects the observed selection, applied token and loaded proof.
// Selected can change while the game is running. Only verified runtime
// evidence may update loaded. Config.Root is the applied installation.
type managerSelectionTracker struct {
	scope      managerSelectionScope
	observed   managerSelection
	observedAt time.Time
	applied    string
	notice     string
	routeNote  string
	generation uint64
	loaded     managerSelection
	loadedGame string
	solo       *soloManagerLaunchProof
}

func followsManagerSelection(manager string) bool {
	switch manager {
	case "vortex", "r2modman", "thunderstore":
		return true
	default:
		return false
	}
}

func readManagerSelection(ctx context.Context, root, manager string) (managerSelection, error) {
	var selection managerSelection
	var err error
	switch manager {
	case "vortex":
		selection, err = readVortexManagerSelection(ctx, root)
	case "r2modman", "thunderstore":
		selection, err = readR2ManagerSelection(ctx, root, manager)
	default:
		err = errors.New("Choose a mod manager to follow its selected profile.")
	}
	if err != nil {
		return selection, err
	}
	if selection.Manager != manager || (selection.Status != managerSelectionReady &&
		selection.Status != managerSelectionDeploying) {
		return managerSelection{}, errors.New("Player Sync could not verify the manager selection.")
	}
	if selection.Status == managerSelectionReady && (!filepath.IsAbs(selection.Root) ||
		!strings.EqualFold(filepath.Base(selection.Root), "BepInEx") ||
		!safeSteamLaunchArgument(selection.Root) || selection.Name == "" ||
		!modpackSHA256Pattern.MatchString(selection.Selection)) {
		return managerSelection{}, errors.New("Player Sync could not verify the manager's selected game folder.")
	}
	if selection.DeployIntent != "" && (manager != "vortex" || selection.Status != managerSelectionDeploying ||
		selection.Selection != "" || !modpackSHA256Pattern.MatchString(selection.DeployIntent)) {
		return managerSelection{}, errors.New("Player Sync could not verify the selected Vortex deployment.")
	}
	if sameManagerSelectionRoot(selection.Root, root) {
		selection.Root = root
	}
	return selection, nil
}

func (a *App) selectedManagerScopeLocked() managerSelectionScope {
	root := a.config.Root
	return managerSelectionScope{root, selectedManager(a.config, root), a.managerFollow.generation}
}

func (a *App) managerSelectionLocked() managerSelection {
	state := a.managerFollow
	scope := a.selectedManagerScopeLocked()
	if !followsManagerSelection(scope.manager) {
		return managerSelection{}
	}
	if state.scope != scope || time.Since(state.observedAt) > managerObservationLifetime {
		return managerSelection{Root: scope.root, Manager: scope.manager, Status: managerSelectionUnavailable,
			Message: "Checking the mod manager's selected profile."}
	}
	selection := state.observed
	if selection.Status == managerSelectionReady {
		if state.notice != "" {
			selection.Message = state.notice
		}
		selection.SteamRouteReview = state.routeNote != ""
	}
	return selection
}

func (a *App) recordLoadedManagerSelectionLocked(selection managerSelection, game string) {
	state := &a.managerFollow
	if game == "" || selection.Status != managerSelectionReady ||
		!modpackSHA256Pattern.MatchString(selection.Selection) || selection.Root != a.config.Root ||
		selection.Manager != selectedManager(a.config, selection.Root) {
		return
	}
	if state.loaded != selection || state.loadedGame != game {
		state.loaded, state.loadedGame = selection, game
		a.counters["Manager profile load verified"]++
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Verified the mod manager profile loaded by Planet Crafter."})
	}
}

func (a *App) clearLoadedManagerSelectionLocked() {
	state := &a.managerFollow
	if state.solo != nil && !time.Now().Before(state.solo.deadline) {
		state.solo = nil
	}
	if state.loadedGame != "" {
		state.loaded, state.loadedGame = managerSelection{}, ""
		a.counters["Manager profile load retired"]++
	}
}

func (a *App) populateManagerSelectionLocked(view *stateView, now time.Time) {
	selection := a.managerSelectionLocked()
	if selection.Manager != "" {
		view.ManagerSelection = &selection
	}
	state := a.managerFollow
	if state.loadedGame != "" && state.loadedGame == a.bindings.Session &&
		state.loadedGame == a.steamInvitePresence.session && a.steamInviteBridgeStatusLocked(now) == "ready" {
		view.ManagerLoadedSelection = &state.loaded
	}
}

func (a *App) watchManagerSelection(ctx context.Context) {
	ticker := time.NewTicker(managerSelectionInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		a.scanManagerSelection(ctx, readManagerSelection)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) scanManagerSelection(ctx context.Context, read managerSelectionReader) {
	a.mu.Lock()
	scope := a.selectedManagerScopeLocked()
	a.mu.Unlock()
	if !followsManagerSelection(scope.manager) {
		return
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	selection, err := read(probe, scope.root, scope.manager)
	if ctx.Err() != nil {
		return
	}
	if err == nil && probe.Err() != nil {
		err = probe.Err()
	}
	if err != nil {
		selection.Manager = scope.manager
		selection.Selection, selection.DeployIntent = "", ""
		selection.Status = managerSelectionUnavailable
		selection.Message = redact(err.Error())
		if errors.Is(err, errManagerSelectionEmpty) {
			selection.Status = managerSelectionEmpty
		}
	}
	a.mu.Lock()
	a.counters["Manager selection checks"]++
	if a.selectedManagerScopeLocked() != scope {
		a.counters["Manager selection checks superseded"]++
		a.mu.Unlock()
		return
	}
	state := &a.managerFollow
	changed := state.observed != selection || state.scope != scope
	state.observed, state.observedAt, state.scope = selection, time.Now(), scope
	if changed {
		a.counters["Manager selection "+selection.Status]++
		level, message := "info", "The mod manager reported its selected Planet Crafter profile."
		if selection.Status == managerSelectionUnavailable {
			level, message = "warn", "Player Sync could not confirm which profile is selected in the mod manager."
		}
		a.record(event{time.Now().UTC(), level, "Player Sync", message})
		state.notice = ""
	}
	needsApply := selection.Status == managerSelectionReady && (state.applied != selection.Selection ||
		!sameManagerSelectionRoot(selection.Root, scope.root))
	blocked := needsApply && a.managerFollowBusyLocked()
	a.mu.Unlock()
	if changed {
		a.signalRefresh()
	}
	if blocked {
		a.setManagerFollowNotice(scope, selection, "Player Sync will use the selected profile after the game and current tasks finish.")
		return
	}
	if needsApply {
		a.followManagerSelection(probe, scope, selection, read)
	}
}

func sameManagerSelectionRoot(a, b string) bool {
	return a != "" && b != "" && steamPathKey(filepath.Clean(a)) == steamPathKey(filepath.Clean(b))
}

func sameReadyManagerSelection(a, b managerSelection) bool {
	return a.Status == managerSelectionReady && b.Status == managerSelectionReady &&
		a.Selection == b.Selection && a.Manager == b.Manager && sameManagerSelectionRoot(a.Root, b.Root)
}

func (a *App) managerFollowBusyLocked() bool {
	return a.suggestionDeploymentBlockedLocked() || a.suggestionDeploymentActiveLocked() ||
		a.guestPackageRecoveryActiveLocked() || a.vortexUpgrade.view.Phase == "pending" ||
		a.managerFollow.solo != nil && time.Now().Before(a.managerFollow.solo.deadline)
}

func (a *App) setManagerFollowNotice(scope managerSelectionScope, observed managerSelection, message string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state := &a.managerFollow
	if a.selectedManagerScopeLocked() != scope || !sameReadyManagerSelection(state.observed, observed) ||
		state.notice == message {
		return
	}
	state.notice = message
	a.counters["Manager selection follow deferred"]++
	a.record(event{time.Now().UTC(), "info", "Player Sync", message})
	a.signalRefresh()
}

func (a *App) followManagerSelection(ctx context.Context, scope managerSelectionScope,
	observed managerSelection, read managerSelectionReader) {
	a.followManagerSelectionWithSteamRoots(ctx, scope, observed, read, nativeSteamRoots(), runtime.GOOS)
}

func (a *App) followManagerSelectionWithSteamRoots(ctx context.Context, scope managerSelectionScope,
	observed managerSelection, read managerSelectionReader, steamRoots []string, platform string) {
	if ctx.Err() != nil {
		return
	}
	release, ok := a.beginDesktopOperation()
	if !ok {
		a.setManagerFollowNotice(scope, observed, "Player Sync will follow the selected profile after the desktop update.")
		return
	}
	defer release()
	if !a.launchMu.TryLock() {
		a.setManagerFollowNotice(scope, observed, "Waiting for the current launch before following the selected profile.")
		return
	}
	defer a.launchMu.Unlock()
	if !a.operations.TryLock() {
		a.setManagerFollowNotice(scope, observed, "Waiting for the current task before following the selected profile.")
		return
	}
	defer a.operations.Unlock()

	rootChanges := !sameManagerSelectionRoot(scope.root, observed.Root)
	routeNote := ""
	if rootChanges {
		if err := a.verifySavedManager(scope.root, scope.manager); err != nil {
			a.setManagerFollowNotice(scope, observed, "The saved installation changed. Reopen Player Sync before switching profiles.")
			return
		}
		var blocked string
		routeNote, blocked = a.reviewManagerFollowSteamRoute(ctx, steamRoots, platform)
		if blocked != "" {
			a.setManagerFollowNotice(scope, observed, blocked)
			return
		}
	}
	current, err := read(ctx, scope.root, scope.manager)
	if err != nil || !sameReadyManagerSelection(current, observed) {
		a.setManagerFollowNotice(scope, observed, "The mod manager is still changing profiles. Checking again.")
		return
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		a.setManagerFollowNotice(scope, observed, "Close Planet Crafter to use the mod manager's newly selected profile.")
		return
	}
	a.mu.Lock()
	blocked := ctx.Err() != nil || a.selectedManagerScopeLocked() != scope || a.managerFollowBusyLocked()
	next := a.config
	a.mu.Unlock()
	if blocked {
		a.setManagerFollowNotice(scope, observed, "Player Sync will use the selected profile after the game and current tasks finish.")
		return
	}
	if rootChanges {
		owner := selectedManager(next, current.Root)
		if owner != "unknown" && owner != scope.manager {
			a.setManagerFollowNotice(scope, observed, "Another mod manager is assigned to this profile. Review its installation in Game setup.")
			return
		}
		next.Root = current.Root
		next.Managers = maps.Clone(next.Managers)
		if next.Managers == nil {
			next.Managers = make(map[string]string)
		}
		next.Managers[next.Root] = scope.manager
		if err := a.save(next); err != nil {
			a.setManagerFollowNotice(scope, observed, "Player Sync could not save the selected game folder. Review Game setup.")
			return
		}
	}

	a.mu.Lock()
	a.config = next
	a.recordAppliedManagerSelectionLocked(current, routeNote)
	a.invalidateManagerDeploymentLocked()
	a.counters["Manager profile selections followed"]++
	a.record(event{time.Now().UTC(), "info", "Player Sync", "Player Sync is following the profile selected in the mod manager."})
	a.mu.Unlock()
	if rootChanges {
		a.friends.mu.Lock()
		outcome := a.friends.maintain(time.Now(), next.Root)
		a.friends.mu.Unlock()
		a.auditFriend(outcome)
		if a.autoProvision {
			a.chooseProvisionTarget("")
		}
	}
	a.signalRefresh()
}

// Call with mu held after applying the verified installation selection. This
// makes that selection visible without waiting for the next manager poll.
func (a *App) recordAppliedManagerSelectionLocked(selection managerSelection, routeNote string) {
	state := &a.managerFollow
	if !sameManagerSelectionRoot(state.scope.root, a.config.Root) || routeNote != "" {
		state.routeNote = routeNote
	}
	state.applied, state.notice = selection.Selection, ""
	state.observed, state.observedAt = selection, time.Now()
	state.generation++
	state.scope = a.selectedManagerScopeLocked()
}

// An owned route still points at the previous profile after the manager
// selection changes. Follow the manager if the restore remains available in
// the new view. The explicit Join workflow owns updating Steam launch options.
// Caller holds operations.
func (a *App) reviewManagerFollowSteamRoute(ctx context.Context, steamRoots []string, platform string) (note, block string) {
	const inaccessible = "Steam Play settings could not be verified. Review the launch options before changing profiles."
	const restore = "Review the previous Steam launch options under Join through Steam before changing profiles."
	const pending = "Update Steam launch options in Join through Steam before accepting an invitation with this profile."
	base, err := openLocalInstallRoot(a.dir)
	if err != nil {
		return "", inaccessible
	}
	defer base.Close()
	// Usually there is no receipt. Check a bounded set of names before
	// resolving Steam to avoid requiring a Steam install just to follow a list.
	dir, err := base.Open(".")
	if err != nil {
		return "", inaccessible
	}
	defer dir.Close()
	entries, err := dir.ReadDir(1024)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", inaccessible
	}
	hasReceipt := false
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "steam-route-") && strings.HasSuffix(entry.Name(), ".json") {
			hasReceipt = true
			break
		}
	}
	if !hasReceipt && len(entries) < 1024 {
		return "", ""
	}
	if ctx.Err() != nil {
		return "", inaccessible
	}
	game, _, err := findSteamRouteGame(steamRoots)
	if err != nil {
		return "", inaccessible
	}
	receipt, raw, present, err := readSteamRouteReceiptRecord(ctx, base, game.dir)
	if err != nil {
		return "", inaccessible
	}
	if !present {
		return "", ""
	}
	plan := a.planSteamRoute(ctx, steamRoots, platform)
	if !plan.CanRestore || !plan.hasReceipt || plan.rawReceipt != receipt || !bytes.Equal(plan.receiptBytes, raw) ||
		plan.game.dir != game.dir {
		return "", restore
	}
	return pending, ""
}

// Caller holds mu and has verified Steam's current route for the supplied
// installation. This clears the notice when the player finishes updating it.
func (a *App) clearManagerRouteNoticeLocked(root, manager string) {
	if a.config.Root == root && selectedManager(a.config, root) == manager && a.managerFollow.routeNote != "" {
		a.managerFollow.routeNote = ""
		a.counters["Manager profile Steam routes updated"]++
	}
}

// Invalidate every local report derived from a deployment as a unit. For
// Vortex a different profile can appear at the same BepInEx path.
func (a *App) invalidateManagerDeploymentLocked() {
	if a.guestSession != nil {
		a.clearGuestPackageRecoveryLocked(a.guestSession)
	}
	a.invalidateSuggestionsLocked()
	a.supportShortcut.generation++
	a.supportShortcut.configured = false
	a.invalidateWorkflowReportsLocked()
	a.resetAssistantLocked()
	a.syncProfileInventoryLocked()
	a.invalidateLiveRepairScopeLocked()
	a.mods, a.drafts, a.repairs, a.addons = nil, nil, nil, nil
	a.f7, a.bindings = f7View{}, bindingView{}
	a.clearSteamInvitePresenceLocked()
	a.friendDiagnostics = friendDiagnostics{}
	a.sessionCompatibility = sessionCompatibilityView{}
	a.clearLoadedManagerSelectionLocked()
}
