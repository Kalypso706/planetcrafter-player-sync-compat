package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	steamDoorstopName      = "doorstop_config.ini"
	steamDoorstopLimit     = 128 << 10
	steamRouteReceiptLimit = 8 << 10
)

type steamRouteView struct {
	State           string `json:"state"`
	Message         string `json:"message"`
	Revision        string `json:"revision,omitempty"`
	CanEnable       bool   `json:"can_enable"`
	CanRestore      bool   `json:"can_restore"`
	CanSwitch       bool   `json:"can_switch"`
	CurrentProfile  string `json:"current_profile,omitempty"`
	SelectedProfile string `json:"selected_profile,omitempty"`
	Manager         string `json:"manager,omitempty"`
}

type doorstopValue struct {
	start, end int
	text       string
}

type doorstopOptions struct {
	enabled, target doorstopValue
}

type steamRouteReceipt struct {
	RootHash        string `json:"root_hash"`
	Manager         string `json:"manager,omitempty"`
	Before          string `json:"before_sha256"`
	After           string `json:"after_sha256"`
	Enabled         string `json:"original_enabled"`
	Target          string `json:"original_target"`
	PendingRootHash string `json:"pending_root_hash,omitempty"`
	PendingAfter    string `json:"pending_after_sha256,omitempty"`
}

func steamRouteManagerName(manager string) string {
	switch manager {
	case "r2modman":
		return "r2modman"
	case "thunderstore":
		return "Thunderstore Mod Manager"
	default:
		return ""
	}
}

func (r steamRouteReceipt) manager() string {
	if r.Manager == "" {
		// Existing receipts predate Thunderstore support.
		return "r2modman"
	}
	return r.Manager
}

func (r steamRouteReceipt) equivalent(other steamRouteReceipt) bool {
	r.Manager, other.Manager = r.manager(), other.manager()
	return r == other
}

type steamRoutePlan struct {
	steamRouteView
	game         steamGame
	root         string
	manager      string
	config       []byte
	options      doorstopOptions
	target       string
	receipt      steamRouteReceipt
	rawReceipt   steamRouteReceipt
	receiptBytes []byte
	selection    string
	hasReceipt   bool
	restore      []byte
}

func readDoorstopOptions(raw []byte) (doorstopOptions, error) {
	var result doorstopOptions
	invalid := errors.New("The Doorstop configuration has missing, duplicate or unsupported General settings.")
	if len(raw) == 0 || len(raw) > steamDoorstopLimit || !utf8.Valid(raw) || bytes.IndexByte(raw, 0) >= 0 {
		return result, invalid
	}
	var general, sawGeneral bool
	offset := 0
	for _, line := range bytes.SplitAfter(raw, []byte{'\n'}) {
		current := strings.TrimSpace(strings.TrimPrefix(string(line), "\ufeff"))
		switch {
		case strings.HasPrefix(current, "["):
			if !strings.HasSuffix(current, "]") {
				return result, invalid
			}
			general = strings.EqualFold(current, "[General]")
			if general && sawGeneral {
				return result, invalid
			}
			sawGeneral = sawGeneral || general
		case general && current != "" && !strings.HasPrefix(current, ";") && !strings.HasPrefix(current, "#"):
			if equal := bytes.IndexByte(line, '='); equal >= 0 {
				key := strings.TrimSpace(string(line[:equal]))
				var option *doorstopValue
				switch strings.ToLower(key) {
				case "enabled":
					option = &result.enabled
				case "target_assembly":
					option = &result.target
				}
				if option != nil {
					value := strings.TrimSpace(string(line[equal+1:]))
					if option.text != "" || value == "" {
						return result, invalid
					}
					start := offset + equal + 1 + bytes.Index(line[equal+1:], []byte(value))
					*option = doorstopValue{start, start + len(value), value}
				}
			}
		}
		offset += len(line)
	}
	if !sawGeneral || !doorstopBoolean(result.enabled.text) || result.target.text == "" {
		return result, invalid
	}
	return result, nil
}

func doorstopBoolean(value string) bool {
	return strings.EqualFold(value, "true") || strings.EqualFold(value, "false")
}

func (o doorstopOptions) withValues(raw []byte, enabled, target string) []byte {
	first, second := o.enabled, o.target
	firstValue, secondValue := enabled, target
	if first.start > second.start {
		first, second = second, first
		firstValue, secondValue = secondValue, firstValue
	}
	result := make([]byte, 0, len(raw)+len(target))
	result = append(result, raw[:first.start]...)
	result = append(result, firstValue...)
	result = append(result, raw[first.end:second.start]...)
	result = append(result, secondValue...)
	return append(result, raw[second.end:]...)
}

func defaultDoorstopTarget(value string) bool {
	value = strings.ReplaceAll(value, "\\", "/")
	return strings.EqualFold(value, "BepInEx/core/BepInEx.Preloader.dll")
}

func sameDoorstopTarget(actual, expected string) bool {
	return strings.ReplaceAll(actual, "\\", "/") == strings.ReplaceAll(expected, "\\", "/")
}

func findSteamRouteGame(starts []string) (steamGame, string, error) {
	type candidate struct {
		game  steamGame
		steam string
	}
	games := make(map[string]candidate)
	for _, start := range starts {
		steam, err := filepath.EvalSymlinks(start)
		if err != nil || !filepath.IsAbs(steam) || !safeSteamLaunchArgument(steam) {
			continue
		}
		found, _ := steamGames(steam)
		for _, game := range found {
			games[steamPathKey(game.dir)] = candidate{game, steam}
		}
	}
	if len(games) == 1 {
		for _, entry := range games {
			return entry.game, entry.steam, nil
		}
	}
	return steamGame{}, "", errors.New("Select a system with one verifiable Steam installation of Planet Crafter.")
}

func steamRouteReceiptName(game string) string {
	return "steam-route-" + setupDigest([]byte(steamPathKey(game))) + ".json"
}

func readSteamRouteReceipt(app *os.Root, game string) (steamRouteReceipt, bool, error) {
	receipt, _, present, err := readSteamRouteReceiptRecord(context.Background(), app, game)
	return receipt, present, err
}

func readSteamDoorstop(ctx context.Context, game *os.Root) ([]byte, fs.FileInfo, error) {
	info, err := game.Lstat(steamDoorstopName)
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() <= 0 || info.Size() > steamDoorstopLimit {
		return nil, nil, errors.New("Doorstop is missing or its configuration could not be verified.")
	}
	raw, found, err := readProvisionFile(ctx, game, steamDoorstopName)
	after, statErr := game.Lstat(steamDoorstopName)
	if err != nil || !found || statErr != nil || !sameVortexFile(info, after) {
		return nil, nil, errors.New("The Doorstop configuration changed during review.")
	}
	return raw, info, nil
}

const unverifiedVortexSteamRoute = "Player Sync could not verify the hard-linked Doorstop configuration. Open Vortex and deploy the active profile again."

// This exception is only for checking an existing Vortex Steam route.
// readSteamDoorstop still refuses hard links before any mutation.
func readVortexSteamRouteHardLink(ctx context.Context, game *os.Root, info fs.FileInfo) ([]byte, bool, error) {
	if !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() <= 0 || info.Size() > steamDoorstopLimit {
		return nil, false, nil
	}
	file, err := setupOpenDLL(game, steamDoorstopName, info)
	if err != nil {
		return nil, false, nil
	}
	defer file.Close()
	hardLink, err := bridgeHardLink(file, info)
	if err != nil {
		return nil, true, errors.New(unverifiedVortexSteamRoute)
	}
	if !hardLink {
		return nil, false, nil
	}
	reject := func() ([]byte, bool, error) {
		return nil, true, errors.New(unverifiedVortexSteamRoute)
	}
	if err := ctx.Err(); err != nil {
		return nil, true, err
	}
	profile, err := readVortexProfileGame(game.Name())
	if err != nil || !sameHostVortexProfile(profile, profile) ||
		profile.GameID != "planetcrafter" || profile.ActiveID != profile.DeployedID || profile.HostBusy {
		return reject()
	}
	raw, err := io.ReadAll(io.LimitReader(file, info.Size()+1))
	if err != nil || int64(len(raw)) != info.Size() {
		return reject()
	}
	if _, err := verifyVortexBootstrapFiles(game, profile, map[string][]byte{steamDoorstopName: raw}); err != nil {
		return reject()
	}
	latest, err := readVortexProfileGame(game.Name())
	if err != nil || !sameHostVortexProfile(profile, latest) ||
		latest.DeployedID != profile.DeployedID || latest.HostScope != profile.HostScope || latest.HostBusy {
		return reject()
	}
	current, err := game.Lstat(steamDoorstopName)
	if err != nil || !sameVortexFile(info, current) || bridgeReparse(current) ||
		verifySetupDirectory(game, game.Name()) != nil {
		return reject()
	}
	if linked, err := bridgeHardLink(file, current); err != nil || !linked {
		return reject()
	}
	return raw, true, ctx.Err()
}

func checkedSteamRouteTarget(steam, root, manager, platform string) (string, error) {
	assembly := filepath.Join(root, "core", "BepInEx.Preloader.dll")
	var profile, directRoot string
	switch manager {
	case "r2modman", "thunderstore":
		managerRoot, _, err := hostR2CanonicalRoot(root)
		if err != nil {
			return "", errors.New("The selected manager profile could not be verified as a local, ordinary path.")
		}
		profile, assembly, err = r2modmanLaunchProfile(managerRoot)
		if err != nil {
			return "", err
		}
	case "manual", "vortex", "modconfmenu":
		directRoot = root
		if !filepath.IsAbs(root) || !safeSteamLaunchArgument(root) {
			return "", errors.New("The game-local preloader could not be verified.")
		}
		if err := verifySteamPreloaderScoped(root, allowVortexRead(manager)); err != nil {
			return "", err
		}
	default:
		return "", errors.New("Steam routing is unavailable for the selected manager.")
	}
	if _, err := verifiedSteamLaunchScoped(steam, profile, assembly, directRoot, platform, allowVortexRead(manager)); err != nil {
		return "", err
	}
	if platform == "linux" {
		assembly = "Z:" + filepath.ToSlash(assembly)
	}
	return assembly, nil
}

// Caller holds operations during selection and filesystem review. The UI only
// receives the result and a revision bound to the verified local files.
func (a *App) planSteamRoute(ctx context.Context, starts []string, platform string) steamRoutePlan {
	return a.planSteamRouteWithSelection(ctx, starts, platform, readManagerSelection)
}

func (a *App) planSteamRouteWithSelection(ctx context.Context, starts []string, platform string, readManager managerSelectionReader) steamRoutePlan {
	plan := steamRoutePlan{}
	mark := func(state, message string) steamRoutePlan {
		plan.State, plan.Message = state, message
		if plan.config != nil && plan.game.dir != "" && plan.options.target.text != "" {
			revision, _ := json.Marshal([]string{plan.root, plan.manager, plan.game.dir,
				setupDigest(plan.config), setupDigest(plan.receiptBytes), setupDigest(a.diskRevision.hash[:]), plan.selection})
			plan.Revision = setupDigest(revision)
		}
		return plan
	}
	if !supportedSteamLaunchPlatform(platform) {
		return mark("unavailable", "Steam routing requires Windows or Linux with Proton.")
	}
	a.mu.Lock()
	plan.root = a.config.Root
	plan.manager = selectedManager(a.config, plan.root)
	owner := a.config.F7Owners[plan.root][bridgeID]
	a.mu.Unlock()
	if plan.root == "" || a.verifySavedManager(plan.root, plan.manager) != nil {
		return mark("unavailable", "Select a verified Planet Crafter installation to check Steam routing.")
	}
	direct := false
	switch plan.manager {
	case "r2modman", "thunderstore":
	case "manual", "vortex", "modconfmenu":
		direct = true
		if !safeSteamLaunchArgument(plan.root) {
			return mark("unavailable", "The game-local preloader could not be verified.")
		}
		if err := verifySteamPreloaderScoped(plan.root, allowVortexRead(plan.manager)); err != nil {
			return mark("unavailable", err.Error())
		}
	default:
		return mark("unavailable", "Steam routing is unavailable for the selected manager.")
	}
	game, steam, err := findSteamRouteGame(starts)
	if err != nil {
		return mark("unavailable", err.Error())
	}
	if direct {
		root, err := filepath.EvalSymlinks(filepath.Join(game.dir, "BepInEx"))
		if err != nil || !sameSteamFolder(root, plan.root, platform) {
			return mark("unavailable", "The selected installation is outside the Steam game directory.")
		}
	}
	plan.game = game
	dir, err := openLocalInstallRoot(game.dir)
	if err != nil {
		return mark("unavailable", "The Steam game folder could not be verified.")
	}
	defer dir.Close()
	linked := false
	if info, statErr := dir.Lstat(steamDoorstopName); allowVortexRead(plan.manager) && statErr == nil {
		if vortexFileSymlink(info) {
			linked = true
			plan.config, err = readSteamDoorstopConfig(dir, true)
		} else {
			plan.config, linked, err = readVortexSteamRouteHardLink(ctx, dir, info)
			if linked {
				a.mu.Lock()
				a.counters["Vortex Steam hard link checks"]++
				if err == nil {
					a.counters["Vortex Steam hard links verified"]++
				} else {
					a.counters["Vortex Steam hard links rejected"]++
				}
				a.mu.Unlock()
			}
			a.noteOnce("Vortex Steam hard link review", "warn", unverifiedVortexSteamRoute, linked && err != nil)
		}
	}
	if !linked {
		plan.config, _, err = readSteamDoorstop(ctx, dir)
	}
	if err != nil {
		return mark("unavailable", err.Error())
	}
	plan.options, err = readDoorstopOptions(plan.config)
	if err != nil {
		return mark("conflict", err.Error())
	}
	app, err := openLocalInstallRoot(a.dir)
	if err != nil {
		return mark("unavailable", "Player Sync could not open its Steam route records.")
	}
	defer app.Close()
	plan.rawReceipt, plan.receiptBytes, plan.hasReceipt, err = readSteamRouteReceiptRecord(ctx, app, game.dir)
	if err != nil {
		return mark("conflict", "The saved Steam route could not be verified.")
	}
	digest := setupDigest(plan.config)
	plan.receipt = plan.rawReceipt.effective(digest)
	if plan.hasReceipt {
		if linked && digest != plan.receipt.Before {
			return mark("conflict", "Steam Play settings are now linked by Vortex. Review the current configuration in Vortex.")
		}
		switch digest {
		case plan.receipt.After:
			if direct {
				return mark("conflict", "Steam Play still uses a previously configured profile. Select that manager profile to review the route.")
			}
			plan.restore = plan.options.withValues(plan.config, plan.receipt.Enabled, plan.receipt.Target)
			if setupDigest(plan.restore) != plan.receipt.Before {
				return mark("conflict", "The original Doorstop settings could not be verified.")
			}
			if block := steamRouteWriteBlock(dir, game); block != "" {
				return mark("conflict", block)
			}
			plan.CanRestore = true
			if plan.receipt.RootHash == setupDigest([]byte(steamPathKey(plan.root))) && plan.receipt.manager() == plan.manager {
				assembly, err := checkedSteamRouteTarget(steam, plan.root, plan.manager, platform)
				if err != nil {
					return mark("conflict", "Steam Play is configured, but its launch requirements changed. "+err.Error())
				}
				if sameDoorstopTarget(plan.options.target.text, assembly) &&
					compatibleLaunchBridge(inspectSetup(plan.root, plan.manager, owner)) {
					return mark("enabled", "Steam Play is configured for the selected Player Sync profile.")
				}
			}
			if prepareSteamRouteSwitch(ctx, &plan, steam, platform, owner, readManager) {
				plan.CanSwitch = true
				return mark("switch", "Steam Play still points to the previous profile. Use the selected profile to join through Steam.")
			}
			return mark("conflict", "Steam Play points to the previous Player Sync profile. Restore Steam Play before changing its route.")
		case plan.receipt.Before:
			if plan.options.enabled.text != plan.receipt.Enabled || plan.options.target.text != plan.receipt.Target {
				return mark("conflict", "The original Doorstop settings could not be verified.")
			}
			// An interrupted enable or completed restore can leave a receipt
			// behind. Explicit restore clears it without touching Doorstop.
			if !direct {
				plan.restore = plan.config
				plan.CanRestore = true
			}
		default:
			return mark("conflict", "Doorstop was changed outside Player Sync. Automatic changes are paused.")
		}
	}
	plan.target, err = checkedSteamRouteTarget(steam, plan.root, plan.manager, platform)
	if err != nil {
		return mark("unavailable", err.Error())
	}
	if !compatibleLaunchBridge(inspectSetup(plan.root, plan.manager, owner)) {
		return mark("unavailable", "The selected profile needs a verified matching Player Sync bridge.")
	}
	enabled := strings.EqualFold(plan.options.enabled.text, "true")
	if enabled && (sameDoorstopTarget(plan.options.target.text, plan.target) ||
		direct && defaultDoorstopTarget(plan.options.target.text)) {
		return mark("ready", "Steam Play already points to the selected Player Sync installation.")
	}
	if direct || !defaultDoorstopTarget(plan.options.target.text) {
		return mark("conflict", "Doorstop has a different launch route. Review that configuration in the manager that installed it.")
	}
	if block := steamRouteWriteBlock(dir, game); block != "" {
		return mark("conflict", block)
	}
	if plan.hasReceipt && !plan.enableReceipt().equivalent(plan.receipt) {
		return mark("conflict", "Restore the prior Steam Play record before configuring this profile.")
	}
	plan.CanEnable = true
	return mark("disabled", "Steam Play uses its default route. You can direct it to the selected "+steamRouteManagerName(plan.manager)+" profile.")
}

func steamRouteWriteBlock(dir *os.Root, game steamGame) string {
	if _, err := dir.Lstat("BepInEx"); !errors.Is(err, os.ErrNotExist) {
		return "The Steam game folder already has a BepInEx deployment. It will keep its current launch route."
	}
	if checkManagerEvidence(filepath.Join(game.dir, "BepInEx")) != nil {
		return "A mod manager tracks the Steam game folder. Review its launch configuration in that manager."
	}
	return ""
}

func (plan steamRoutePlan) enableReceipt() steamRouteReceipt {
	after := plan.options.withValues(plan.config, "true", plan.target)
	return steamRouteReceipt{
		RootHash: setupDigest([]byte(steamPathKey(plan.root))), Manager: plan.manager,
		Before: setupDigest(plan.config), After: setupDigest(after),
		Enabled: plan.options.enabled.text, Target: plan.options.target.text,
	}
}

func (a *App) steamRouteView(ctx context.Context) steamRouteView {
	if !a.operations.TryLock() {
		return steamRouteView{State: "unavailable", Message: "Waiting for the current game setup operation."}
	}
	defer a.operations.Unlock()
	view := a.planSteamRoute(ctx, nativeSteamRoots(), runtime.GOOS).steamRouteView
	a.mu.Lock()
	a.counters["Steam route checks"]++
	busy := a.gameOpen || a.sessionOwnsLaunchLocked() || a.pendingSteamLaunchLocked(time.Now())
	switchBusy := a.initializationActiveLocked() || a.hostLaunchActiveLocked() ||
		a.gameLaunch != nil || !preflightFinished(a.preparation) || a.suggestionDeploymentActiveLocked()
	a.mu.Unlock()
	if busy {
		view.CanEnable, view.CanRestore = false, false
	}
	if busy || switchBusy {
		view.CanSwitch = false
	}
	return view
}

func (a *App) changeSteamRoute(ctx context.Context, action, revision string) (steamRouteView, error) {
	return a.changeSteamRouteFor(ctx, action, revision, nativeSteamRoots(), runtime.GOOS)
}

func (a *App) changeSteamRouteFor(ctx context.Context, action, revision string, starts []string, platform string) (view steamRouteView, result error) {
	return a.changeSteamRouteWithSelection(ctx, action, revision, starts, platform, readManagerSelection)
}

func (a *App) changeSteamRouteWithSelection(ctx context.Context, action, revision string, starts []string, platform string,
	readManager managerSelectionReader) (view steamRouteView, result error) {
	defer func() {
		if result != nil {
			a.flag("Steam route changes deferred", "warn", result.Error())
		}
	}()
	if !a.launchMu.TryLock() {
		return view, errors.New("A launch is already being checked. Try again after it completes.")
	}
	defer a.launchMu.Unlock()
	a.operations.Lock()
	defer a.operations.Unlock()
	review := func() steamRoutePlan { return a.planSteamRouteWithSelection(ctx, starts, platform, readManager) }
	plan := review()
	view = plan.steamRouteView
	if revision == "" || revision != plan.Revision {
		return view, errors.New("The Steam route changed since review. Check the current route before retrying.")
	}
	if !(action == "enable" && plan.CanEnable || action == "restore" && plan.CanRestore ||
		action == "switch" && plan.CanSwitch) {
		return view, errors.New("The requested Steam route change is unavailable.")
	}
	closed := func() error {
		a.mu.Lock()
		active, pending := a.sessionOwnsLaunchLocked(), a.pendingSteamLaunchLocked(time.Now())
		switchBusy := action == "switch" && (a.initializationActiveLocked() || a.hostLaunchActiveLocked() ||
			a.gameLaunch != nil || !preflightFinished(a.preparation) || a.suggestionDeploymentActiveLocked())
		a.mu.Unlock()
		if pending {
			return errors.New(steamLaunchInProgress)
		}
		if active || switchBusy || !a.lastLaunch.IsZero() && time.Since(a.lastLaunch) < modpackLaunchCooldown {
			return errors.New("Finish the current launch or temporary session before changing Steam Play.")
		}
		running, err := a.launchGameRunning(ctx)
		if err != nil || running {
			return errors.New("Close Planet Crafter before changing Steam Play.")
		}
		return ctx.Err()
	}
	if err := closed(); err != nil {
		return view, err
	}
	app, err := openLocalInstallRoot(a.dir)
	if err != nil {
		return view, errors.New("Player Sync could not open its Steam route records.")
	}
	defer app.Close()
	game, err := openLocalInstallRoot(plan.game.dir)
	if err != nil {
		return view, errors.New("The Steam game folder changed during review.")
	}
	defer game.Close()
	name := steamRouteReceiptName(plan.game.dir)
	next := plan.restore
	receiptBytes := plan.receiptBytes
	var switched steamRouteReceipt
	if action == "enable" {
		next = plan.options.withValues(plan.config, "true", plan.target)
		receipt := plan.enableReceipt()
		if plan.hasReceipt {
			if !receipt.equivalent(plan.receipt) {
				return view, errors.New("A prior route change needs review before configuring a different profile.")
			}
		} else {
			data, _ := json.Marshal(receipt)
			if err := replaceProvisionFile(ctx, app, name, nil, data); err != nil {
				return view, errors.New("The Steam route reversal record could not be written.")
			}
			receiptBytes = data
		}
	} else if action == "switch" {
		next = plan.options.withValues(plan.config, "true", plan.target)
		pending := plan.receipt
		pending.PendingRootHash = setupDigest([]byte(steamPathKey(plan.root)))
		pending.PendingAfter = setupDigest(next)
		if !pending.validPending() {
			return view, errors.New("The reviewed Steam profiles do not have distinct launch routes.")
		}
		receiptBytes, _ = json.Marshal(pending)
		if err := replaceProvisionFile(ctx, app, name, plan.receiptBytes, receiptBytes); err != nil {
			return view, errors.New("The Steam profile change could not record how to restore the original route.")
		}
		switched = pending.effective(pending.PendingAfter)
		a.flag("Steam route switches staged", "info", "Recorded the two verified Steam profiles and retained the original launch settings.")
	}
	confirm := func() error {
		current := review()
		if current.root != plan.root || current.manager != plan.manager || current.game != plan.game ||
			!bytes.Equal(current.config, plan.config) ||
			!bytes.Equal(current.receiptBytes, receiptBytes) ||
			action == "enable" && (!current.CanEnable || current.target != plan.target) ||
			action == "restore" && (!current.CanRestore || current.receipt != plan.receipt) ||
			action == "switch" && (!current.CanSwitch || current.target != plan.target ||
				current.selection != plan.selection || current.receipt != plan.receipt) {
			return errors.New("The verified Steam route changed before it could be written.")
		}
		if err := verifySetupDirectory(game, plan.game.dir); err != nil {
			return err
		}
		return closed()
	}
	if action == "restore" && bytes.Equal(plan.config, next) {
		if err := confirm(); err != nil {
			return view, err
		}
	} else if err := replaceSteamDoorstop(ctx, game, plan.config, next, confirm); err != nil {
		// The prior or newly recorded receipt lets a retry distinguish a
		// completed replacement from a config file that still has its old hash.
		return view, err
	}
	if action == "restore" {
		if err := replaceProvisionFile(context.WithoutCancel(ctx), app, name, receiptBytes, nil); err != nil {
			a.flag("Steam route restored with retained record", "warn", "Steam Play was restored. Its completed route record could not be removed.")
		} else {
			a.flag("Steam route restored", "info", "Restored and verified the original Steam Play settings.")
		}
	} else if action == "switch" {
		data, _ := json.Marshal(switched)
		if err := replaceProvisionFile(context.WithoutCancel(ctx), app, name, receiptBytes, data); err != nil {
			a.flag("Steam route switch record retained", "warn", "Steam Play changed. The retained transition record will verify the active route on the next check.")
		}
		a.flag("Steam routes switched", "info", "Steam Play now uses the selected profile. The original settings can still be restored.")
	} else {
		a.flag("Steam route enabled", "info", "Configured and verified Steam Play for the selected Player Sync profile.")
	}
	current := review()
	if action != "restore" && (current.State == "enabled" || current.State == "ready") {
		a.mu.Lock()
		a.clearManagerRouteNoticeLocked(current.root, current.manager)
		a.mu.Unlock()
	}
	return current.steamRouteView, nil
}

func replaceSteamDoorstop(ctx context.Context, root *os.Root, before, after []byte, confirm func() error) error {
	original, info, err := readSteamDoorstop(ctx, root)
	if err != nil || !bytes.Equal(original, before) {
		return errors.New("Doorstop changed during review. Player Sync did not replace it.")
	}
	file, err := createUnique(root, ".playersync-doorstop-", ".part")
	if err != nil {
		return errors.New("Could not stage the Steam Play configuration.")
	}
	temp := filepath.Base(file.Name())
	defer root.Remove(temp)
	if err := file.Chmod(info.Mode().Perm()); err == nil {
		_, err = file.Write(after)
		if err == nil {
			err = file.Sync()
		}
		if err = errors.Join(err, file.Close()); err != nil {
			return errors.New("Could not stage the Steam Play configuration.")
		}
	} else {
		file.Close()
		return errors.New("Could not preserve Doorstop file permissions.")
	}
	if err := confirm(); err != nil {
		return err
	}
	latest, current, err := readSteamDoorstop(ctx, root)
	if err != nil || !sameVortexFile(info, current) || !bytes.Equal(latest, before) {
		return errors.New("Doorstop changed during review. Player Sync did not replace it.")
	}
	if err := root.Rename(temp, steamDoorstopName); err != nil {
		return errors.New("Could not replace the Steam Play configuration.")
	}
	actual, _, err := readSteamDoorstop(context.WithoutCancel(ctx), root)
	if err != nil || !bytes.Equal(actual, after) {
		return errors.New("Steam Play changed, but the new configuration could not be read back.")
	}
	return nil
}
