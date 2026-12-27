package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const manualSetupPath = "plugins/Local-PlayerSync/" + bridgeDLL

type setupView struct {
	setupInspection
	LoaderTarget     string             `json:"loader_target,omitempty"`
	LoaderProblem    string             `json:"loader_problem,omitempty"`
	Edition          string             `json:"edition"`
	Available        bool               `json:"available"`
	Version          string             `json:"version"`
	BundleSHA256     string             `json:"bundle_sha256"`
	InstalledMatches bool               `json:"installed_matches"`
	Candidates       []setupCandidate   `json:"candidates"`
	Action           string             `json:"action"`
	Format           string             `json:"format"`
	Reason           string             `json:"reason"`
	Revision         string             `json:"revision"`
	Provision        provisionView      `json:"provision"`
	BridgeUpdate     bridgeUpdateView   `json:"bridge_update"`
	VortexUpdate     *vortexUpgradeView `json:"vortex_update,omitempty"`
	AutomaticRepair  bool               `json:"automatic_repair,omitempty"`
	upgradePlan      *vortexUpgradePlan
	vortexReview     bool
}

type setupForm struct {
	Action   string `json:"action"`
	Root     string `json:"root"`
	Manager  string `json:"manager"`
	Revision string `json:"revision"`
}

type setupResult struct {
	OK           bool               `json:"ok"`
	Message      string             `json:"message"`
	Path         string             `json:"path,omitempty"`
	VortexUpdate *vortexUpgradeView `json:"vortex_update,omitempty"`
}

func setupDigest(data []byte) string {
	hash := sha256.Sum256(data)
	return hex.EncodeToString(hash[:])
}

// setupPlan runs with operations held. The revision binds an action to the
// saved profile and observed deployment, without treating log updates as edits.
func (a *App) setupPlan(bundle setupBundle) setupView {
	a.mu.Lock()
	root := a.config.Root
	manager := selectedManager(a.config, root)
	owner := a.config.F7Owners[root][bridgeID]
	var upgrade *vortexUpgradeView
	if root == a.vortexUpgrade.root && a.vortexUpgrade.view.Phase != "" {
		view := a.vortexUpgrade.view
		upgrade = &view
	}
	a.mu.Unlock()
	view := setupView{
		setupInspection: inspectSetup(root, manager, owner),
		Edition:         "full-auto",
		Available:       true,
		Version:         bundle.Version,
		BundleSHA256:    bundle.DLLSHA,
		VortexUpdate:    upgrade,
	}
	view.InstalledMatches = bundle.DLLSHA != "" && view.InstalledSHA256 == bundle.DLLSHA
	view.Action, view.Format, view.Reason = setupAction(view)
	a.reviewVortexSetupAction(&view, bundle)
	view.AutomaticRepair = view.AutomaticRepair || r2BridgeRepairAvailable(view.setupInspection, bundle.Version)
	if view.Action == "" {
		return view
	}
	if err := a.verifySavedManager(root, manager); err != nil {
		view.Action, view.Format, view.Reason = "", "", err.Error()
		return view
	}
	fields := []string{
		root, manager, owner, view.F7Path, view.F7Ownership, view.InstalledSHA256,
		bundle.Version, bundle.DLLSHA, view.Action, view.Format,
		hex.EncodeToString(a.diskRevision.hash[:]),
	}
	if plan := view.upgradePlan; plan != nil {
		fields = append(fields,
			plan.source, plan.prior.manifest, plan.pins, plan.profile.HostScope, plan.profile.GameID, plan.profile.Instance,
			plan.profile.ActiveID, plan.profile.DeployedID, plan.profile.Path, plan.profile.StagingPath,
			plan.manager.Executable, strconv.FormatUint(uint64(plan.process.pid), 10),
			plan.process.started.UTC().Format(time.RFC3339Nano))
	}
	payload, _ := json.Marshal(fields)
	view.Revision = setupDigest(payload)
	return view
}

func setupAction(view setupView) (action, format, reason string) {
	if view.Root == "" {
		return "", "", "Select and save a BepInEx installation in Settings."
	}
	if view.Problem != "" {
		return "", "", view.Problem
	}
	if !view.BepInEx {
		return "", "", "Install BepInEx 5 for this profile, then check setup again."
	}
	if !view.ModConfMenu {
		return "", "", "Install ModConfMenu for this profile, then check setup again."
	}
	if view.F7Disabled || view.F7Pending || view.F7Ownership == "ambiguous" || !view.F7FlagsVerified {
		return "", "", view.F7Problem
	}
	if view.InstalledMatches {
		return "", "", "The matching Player Sync bridge is deployed."
	}
	if view.F7Ownership == "modconfmenu" || view.Manager == "modconfmenu" {
		if !view.F7Export {
			return "", "", "Review ModConfMenu ownership before importing a Player Sync update."
		}
		if view.F7Path != "" && !knownOlderSetupBridge(view.InstalledSHA256, view.Version) {
			return "", "", "The deployed Player Sync DLL could not be verified as an older release. Review it in ModConfMenu."
		}
		return "export", "modconfmenu", "Prepare the matching package to import in ModConfMenu."
	}
	if view.Manager == "manual" {
		if err := legacyPermission(view.Root, view.Manager); err != nil {
			return "", "", err.Error()
		}
		if view.F7ClaimPath != "" || !(view.F7Claim || view.F7Export) {
			return "", "", "Player Sync could not confirm this deployment is available for a manual install."
		}
		if view.F7Ownership != "absent" && !knownOlderSetupBridge(view.InstalledSHA256, view.Version) {
			return "", "", "The deployed Player Sync DLL could not be verified as an older release. Review the existing file before updating."
		}
		return "apply", "", "Install the matching bridge while The Planet Crafter is closed."
	}
	switch view.Manager {
	case "vortex", "r2modman", "thunderstore":
		if view.F7Ownership == "unclaimed" {
			return "", "", "Review the existing Player Sync DLL before importing another copy."
		}
		if view.F7Ownership == "absent" && !view.F7Export {
			return "", "", "Review the ModConfMenu import and disabled settings before preparing the package."
		}
		format := view.Manager
		if format != "vortex" {
			format = "thunderstore"
		}
		return "export", format, "Prepare the matching package to import in the selected manager."
	default:
		return "", "", "Choose the mod manager that deploys this profile in Settings."
	}
}

// The pinned known-release list is finite. Compare each numeric part so an
// edition cannot replace a matching or newer known bridge.
func knownOlderSetupBridge(digest, target string) bool {
	older := knownSetupBridgeVersion(digest)
	if older == "" {
		return false
	}
	var from, to [3]int
	_, fromErr := fmt.Sscanf(older, "%d.%d.%d", &from[0], &from[1], &from[2])
	_, toErr := fmt.Sscanf(target, "%d.%d.%d", &to[0], &to[1], &to[2])
	if fromErr != nil || toErr != nil {
		return false
	}
	for i := range from {
		if from[i] != to[i] {
			return from[i] < to[i]
		}
	}
	return false
}

func (a *App) getSetup(w http.ResponseWriter, _ *http.Request) {
	candidates, issues := discoverSetupCandidates()
	eligible := make(map[string]int)
	var uninitialized uint64
	for _, candidate := range candidates {
		if candidate.Uninitialized {
			uninitialized++
		}
		if candidate.GameFolder && candidate.Manager == "unknown" {
			eligible["vortex"]++
		} else {
			eligible[candidate.Manager]++
		}
	}
	ambiguous := false
	for _, count := range eligible {
		ambiguous = ambiguous || count > 1
	}
	a.noteOnce("Setup discovery incomplete", "warn", "Some Steam libraries could not be verified. Check the selected installation in Setup.", issues > 0)
	a.noteOnce("Setup discovery needs selection", "info", "More than one installation was found for a manager. Select the profile you use in Setup.", ambiguous)
	a.mu.Lock()
	a.counters["Setup checks"]++
	a.counters["Steam folders observed without BepInEx"] += uninitialized
	a.counters["Setup locations found"] += uint64(len(candidates))
	a.counters["Setup discovery issues"] += uint64(issues)
	a.mu.Unlock()

	if !bundledSetupAvailable() {
		a.mu.Lock()
		root := a.config.Root
		manager := selectedManager(a.config, root)
		owner := a.config.F7Owners[root][bridgeID]
		a.mu.Unlock()
		view := setupView{
			Edition: "standard", Candidates: candidates,
			setupInspection: inspectSetup(root, manager, owner),
			Provision:       a.provisionSnapshot(),
		}
		a.reportSetupLoader(&view, runtime.GOOS)
		writeJSON(w, http.StatusOK, view)
		return
	}
	bundle, err := verifiedBundledBridge()
	if err != nil {
		a.flag("Setup verification failed", "warn", err.Error())
		writeJSON(w, http.StatusOK, setupView{
			Edition: "full-auto", Candidates: candidates,
			Reason:    "The bundled bridge could not be verified. Re-extract the official Full-Auto download.",
			Provision: a.provisionSnapshot(),
		})
		return
	}
	a.operations.Lock()
	view := a.setupPlan(bundle)
	a.reportSetupLoader(&view, runtime.GOOS)
	a.operations.Unlock()
	view.Candidates = candidates
	view.Provision = a.provisionSnapshot()
	view.BridgeUpdate = a.bridgeUpdateStatus(view, bundle, time.Now())
	conflict := view.Problem != "" || view.F7Ownership == "ambiguous" ||
		(view.ModConfMenu && (!view.F7FlagsVerified || view.F7Disabled || view.F7Pending))
	a.noteOnce("Setup deployment needs review", "warn", "Setup found a conflict or could not verify the current deployment. Open Setup to review it.", conflict)
	writeJSON(w, http.StatusOK, view)
}

// Discovery must keep damaged profiles selectable for repair. Only check the
// selected profile here. Launch also verifies the native game and Doorstop.
func (a *App) reportSetupLoader(view *setupView, platform string) {
	view.LoaderTarget, view.LoaderProblem = "", ""
	if view.Root == "" || !view.BepInEx {
		a.noteOnce("Setup loader needs review", "warn", "", false)
		return
	}
	switch platform {
	case "windows":
		view.LoaderTarget = "Windows x64"
	case "linux":
		view.LoaderTarget = "Windows x64 via Proton"
	default:
		view.LoaderProblem = "This Steam launch requires Windows x64 or Linux with Proton."
	}
	if view.LoaderTarget != "" {
		root, err := openLocalInstallRoot(view.Root)
		if err != nil {
			view.LoaderProblem = "The selected loader folder could not be verified."
		} else {
			defer root.Close()
			for _, dll := range []string{"BepInEx.Preloader.dll", "BepInEx.dll"} {
				if err := verifySteamManagedFileScoped(root, "core/"+dll, allowVortexRead(view.Manager)); err != nil {
					view.LoaderProblem = "Could not verify " + dll + " for " + view.LoaderTarget + ". Check the selected profile and install the Windows x64 build of BepInEx 5."
					if errors.Is(err, errVortexLink) && allowVortexRead(view.Manager) {
						view.LoaderProblem = vortexLoaderProblem(view.Root, dll)
					}
					break
				}
			}
		}
	}
	a.mu.Lock()
	a.counters["Setup loader checks"]++
	if view.LoaderProblem == "" {
		a.counters["Setup loader checks passed"]++
	} else {
		a.counters["Setup loader checks failed"]++
	}
	a.mu.Unlock()
	a.noteOnce("Setup loader needs review", "warn", view.LoaderProblem, view.LoaderProblem != "")
}

func (a *App) runSetup(w http.ResponseWriter, r *http.Request) {
	var form setupForm
	if !readJSON(w, r, &form) {
		return
	}
	blocked := func(err error) {
		a.flag("Setup actions blocked", "warn", err.Error())
		writeError(w, http.StatusConflict, err)
	}
	if form.Action == "provision" {
		if !a.autoProvision || !bundledSetupAvailable() || form.Revision != "" || form.Manager != "" {
			blocked(errors.New("automatic dependency setup is unavailable"))
			return
		}
		if form.Root != "" {
			found := false
			for _, game := range discoverProvisionGames() {
				if steamPathKey(game.dir) == steamPathKey(form.Root) {
					found = true
					break
				}
			}
			if !found {
				blocked(errors.New("choose a verified Steam installation for automatic setup"))
				return
			}
		}
		a.chooseProvisionTarget(form.Root)
		writeJSON(w, http.StatusAccepted, setupResult{OK: true, Message: "Dependency verification queued."})
		return
	}
	if form.Root == "" || form.Revision == "" || (form.Action != "apply" && form.Action != "export" &&
		form.Action != "update-vortex" && form.Action != "confirm-vortex" && form.Action != "finish-vortex") {
		blocked(errors.New("review a setup action for the selected profile first"))
		return
	}
	bundle, err := verifiedBundledBridge()
	if err != nil {
		blocked(err)
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	recheck := func() (setupView, error) {
		view := a.setupPlan(bundle)
		if form.Root != view.Root || form.Manager != view.Manager || form.Action != view.Action || form.Revision != view.Revision {
			return view, errors.New("setup changed since review. Refresh setup and confirm the current action.")
		}
		return view, nil
	}
	view, err := recheck()
	if err != nil {
		blocked(err)
		return
	}
	if view.Action == "update-vortex" || view.Action == "confirm-vortex" || view.Action == "finish-vortex" {
		update, err := a.startVortexUpgrade(view, bundle)
		if err != nil {
			blocked(err)
			return
		}
		writeJSON(w, http.StatusAccepted, setupResult{OK: true, Message: update.Message, VortexUpdate: &update})
		return
	}
	confirm := func() error {
		_, err := recheck()
		return err
	}
	if form.Action == "export" {
		path, err := exportSetup(bundle, view.Format, confirm)
		if err != nil {
			blocked(err)
			return
		}
		a.flag("Setup archives prepared", "info", "Prepared the verified Player Sync "+bundle.Version+" package for "+view.Format+".")
		writeJSON(w, http.StatusOK, setupResult{OK: true, Path: path, Message: "Import the prepared ZIP in your mod manager, then refresh setup."})
		return
	}
	gameClosed := func() error {
		if !a.desktopProvisionAllowed() {
			return errors.New(provisionDesktopConfirmation)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		defer cancel()
		running, err := a.checkGame(ctx)
		if err != nil {
			return errors.New("could not confirm that The Planet Crafter is closed")
		}
		if running {
			return errors.New("save and exit The Planet Crafter before installing the bridge")
		}
		return nil
	}
	if err := gameClosed(); err != nil {
		blocked(err)
		return
	}
	if err := deploySetup(view, bundle, func() error {
		if err := gameClosed(); err != nil {
			return err
		}
		return confirm()
	}); err != nil {
		blocked(err)
		return
	}
	a.signalRefresh()
	a.flag("Setup bridges installed", "info", "Installed and verified the Player Sync "+bundle.Version+" DLL. Start the game modded to check startup.")
	writeJSON(w, http.StatusOK, setupResult{OK: true, Message: "The bridge is installed. Start Planet Crafter modded and check for the Player Sync startup entry."})
}

func exportSetup(bundle setupBundle, format string, confirm func() error) (string, error) {
	data := bundle.Archives[format]
	if len(data) == 0 {
		return "", errors.New("the selected manager package is missing from the verified bundle")
	}
	dir, err := downloadsDir()
	if err != nil {
		return "", err
	}
	defer dir.Close()
	prefix := strings.Join([]string{bridgeID, bundle.Version, format}, "-")
	return writeCheckedArchive(dir, prefix, setupDigest(data), bytes.NewReader(data), func(archive *zip.Reader) error {
		if format == "modconfmenu" {
			if err := checkF7Archive(archive, bundle.DLLSHA); err != nil {
				return err
			}
		}
		return confirm()
	})
}

func deploySetup(view setupView, bundle setupBundle, confirm func() error) error {
	if len(bundle.DLL) == 0 || setupDigest(bundle.DLL) != bundle.DLLSHA {
		return errors.New("the bundled bridge failed its install checksum")
	}
	root, err := os.OpenRoot(view.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	target := view.F7Path
	if target == "" {
		target = manualSetupPath
	}
	if !strings.EqualFold(target, manualSetupPath) && !strings.EqualFold(target, "plugins/"+bridgeDLL) {
		return errors.New("the bridge path is managed outside the manual installation")
	}
	folder := filepath.Dir(target)
	if err := verifyDirectory(root, "plugins", false); err != nil {
		return err
	}
	if err := verifyDirectory(root, folder, target == manualSetupPath && view.F7Path == ""); err != nil {
		return err
	}
	if err := configDirectory(root, folder); err != nil {
		return err
	}
	dir, err := root.OpenRoot(folder)
	if err != nil {
		return err
	}
	defer dir.Close()
	f, err := createUnique(dir, ".player-sync-install-", ".part")
	if err != nil {
		return err
	}
	temp := filepath.Base(f.Name())
	defer dir.Remove(temp)
	_, err = f.Write(bundle.DLL)
	if err == nil {
		err = f.Sync()
	}
	if err := errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err := confirm(); err != nil {
		return err
	}
	// Validate both retained directory handles before committing the file.
	if err := verifySetupDirectory(root, view.Root); err != nil {
		return err
	}
	if err := verifySetupDirectory(dir, filepath.Join(view.Root, folder)); err != nil {
		return err
	}
	if err := verifyManualSetupFile(dir, temp, bundle.DLLSHA); err != nil {
		return err
	}
	name := filepath.Base(target)
	if view.F7Path == "" {
		// Link is atomic and fails if another application created the target.
		err = dir.Link(temp, name)
	} else {
		if err := verifyManualSetupFile(dir, name, view.InstalledSHA256); err != nil {
			return err
		}
		err = dir.Rename(temp, name)
	}
	if err != nil {
		return err
	}
	if view.F7Path == "" {
		if err := dir.Remove(temp); err != nil {
			return errors.New("the bridge was installed but its staging entry could not be removed. Review the deployment in setup.")
		}
	}
	if err := verifyManualSetupFile(dir, name, bundle.DLLSHA); err != nil {
		return errors.New("the bridge file was written but could not be verified. Review the deployment in setup.")
	}
	return nil
}

func verifyManualSetupFile(dir *os.Root, name, expected string) error {
	conflict := errors.New("the bridge file changed or became linked during setup")
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) {
		return conflict
	}
	f, err := dir.Open(name)
	if err != nil {
		return conflict
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) || opened.Size() < 1 || opened.Size() > addonDLLLimit {
		return conflict
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, addonDLLLimit+1))
	if err != nil || n != opened.Size() || hex.EncodeToString(h.Sum(nil)) != expected {
		return conflict
	}
	afterRead, err := f.Stat()
	if err != nil || afterRead.Size() != info.Size() || !afterRead.ModTime().Equal(info.ModTime()) {
		return conflict
	}
	linked, err := bridgeHardLink(f, afterRead)
	if err != nil || linked {
		return conflict
	}
	latest, err := dir.Lstat(name)
	if err != nil || !os.SameFile(info, latest) || bridgeReparse(latest) ||
		latest.Size() != info.Size() || !latest.ModTime().Equal(info.ModTime()) {
		return conflict
	}
	return nil
}

func verifySetupDirectory(dir *os.Root, path string) error {
	current, err := os.Lstat(path)
	if err != nil {
		return err
	}
	opened, err := dir.Stat(".")
	if err != nil || !current.IsDir() || bridgeReparse(current) || !os.SameFile(current, opened) {
		return errors.New("the installation directory changed during setup")
	}
	return nil
}
