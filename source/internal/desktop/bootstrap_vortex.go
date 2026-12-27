package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"time"
)

const (
	vortexBootstrapRequestFile = "vortex-bootstrap-request.json"
	vortexBootstrapResultFile  = "vortex-bootstrap-result.json"
	vortexBootstrapVersionFile = "vortex-bootstrap-support.json"
	vortexBootstrapPrefix      = "playersync-prerequisites/"
	vortexBootstrapWait        = 150 * time.Second
)

var vortexBootstrapLoaderID = regexp.MustCompile(`^[a-zA-Z0-9_-][a-zA-Z0-9_. -]{0,127}$`)

type vortexBootstrapRequest struct {
	vortexHostRequest
	SHA256   string `json:"sha256"`
	Size     int    `json:"size"`
	LoaderID string `json:"loader_id,omitempty"`
}

type vortexBootstrapResult struct {
	vortexHostResult
	Profile string `json:"profile_id,omitempty"`
}

type vortexBootstrapProcess struct {
	pid     uint32
	started time.Time
}

type vortexBootstrapSupport struct {
	Schema    int   `json:"schema"`
	UpdatedMS int64 `json:"updated_ms"`
}

func vortexBootstrapStamp(now time.Time, process vortexBootstrapProcess, updatedMS int64) bool {
	return process.pid > 0 && !process.started.IsZero() &&
		updatedMS >= process.started.UnixMilli() &&
		updatedMS >= now.Add(-vortexProfilesAge).UnixMilli() &&
		updatedMS <= now.Add(5*time.Second).UnixMilli()
}

func installedVortexManager() (installedManager, error) {
	for _, installed := range discoverInstalledManagers() {
		if installed.ID == "vortex" {
			return installed, nil
		}
	}
	return installedManager{}, errors.New("Player Sync could not find the Vortex installation")
}

func (a *App) bootstrapVortexProfile(ctx context.Context, game steamGame, sources dependencySources) (string, error) {
	if runtime.GOOS != "windows" {
		return "", errors.New("Vortex setup is available on Windows")
	}
	if err := verifyProvisionGameBinary(game.dir); err != nil {
		return "", err
	}
	manager, err := installedVortexManager()
	if err != nil {
		return "", reviewVortexDeployment(err)
	}
	dir, original, process, err := openVortexBootstrapProfile(ctx, game.dir, manager)
	if err != nil {
		return "", reviewVortexDeployment(err)
	}
	defer dir.Close()
	root := filepath.Join(game.dir, "BepInEx")
	// Do not migrate or replace pre-existing dependencies. An enabled,
	// already-verified Vortex deployment can enter the normal setup flow.
	current := inspectSetup(root, "vortex", "")
	compatible := compatibleLaunchBridge(current)
	// With a closed connector the inventory scanner cannot follow Vortex
	// symlinks. Existing loader files and deployment markers permit an
	// active-profile redeploy. They do not permit a launch.
	_, coreErr := os.Lstat(filepath.Join(root, "core", "BepInEx.dll"))
	if vortexMustConfirmDeployment(original) && (compatible || coreErr == nil && setupVortexMarkers(root)) {
		original, err = a.confirmVortexDeployment(ctx, dir, root, manager, original, process)
		if err != nil {
			return "", reviewVortexDeployment(err)
		}
		current = inspectSetup(root, "vortex", "")
		if compatible && !compatibleLaunchBridge(current) {
			_, message := launchRepair(current)
			return "", reviewVortexDeployment(errors.New(message))
		}
	}
	if compatibleLaunchBridge(current) && original.DeployedID == original.ActiveID {
		return root, nil
	}
	if current.BepInEx {
		bundle, _ := checkCompiledBridge()
		if err := reviewVortexDependencies(current, bundle.Version, original); err != nil {
			return "", err
		}
	} else if !errors.Is(coreErr, os.ErrNotExist) {
		return "", reviewVortexDeployment(errors.New("Player Sync could not verify BepInEx.dll. Deploy the active profile in Vortex, then check dependencies again."))
	}
	files, loader, err := bootstrapVortexFiles(ctx, sources)
	if err != nil {
		return "", err
	}
	active, view := currentVortexProfileGame(game.dir)
	if !view.Fresh || !sameHostVortexProfile(original, active) || original.HostScope != active.HostScope || active.HostBusy {
		return "", reviewVortexDeployment(errors.New("The active Vortex profile changed during dependency verification. Check the active profile in Vortex and try again."))
	}
	gameRoot, err := openVortexAbsoluteDirectory(game.dir)
	if err != nil {
		return "", err
	}
	defer gameRoot.Close()
	loaderID, err := selectVortexBootstrapLoader(gameRoot, active, files, loader)
	if err != nil {
		sources.note("Vortex prerequisites ownership conflict", "warn", err.Error())
		return "", err
	}
	if loaderID != "" {
		sources.note("Vortex prerequisites loader verified", "info", "Reusing the verified loader deployed by the active Vortex profile.")
		for name := range loader {
			delete(files, name)
		}
	} else {
		for name, content := range loader {
			files[name] = content
		}
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(nonce[:])
	archive, err := encodeVortexBootstrapArchive(files)
	if err != nil {
		return "", err
	}
	archiveName := vortexBootstrapArchiveName(id)
	if err := writeVortexBootstrapFile(dir, archiveName, archive); err != nil {
		return "", err
	}
	defer dir.Remove(archiveName)
	request := vortexBootstrapRequest{
		vortexHostRequest: vortexHostRequest{Schema: 1, ID: id, Scope: original.HostScope,
			Game: original.GameID, Profile: original.ActiveID, Manager: original.Instance,
			Expires: time.Now().Add(vortexHostExpiry).UnixMilli()},
		Size: len(archive), SHA256: setupDigest(archive), LoaderID: loaderID,
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return "", err
	}
	checkCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
	running, err := gameRunning(checkCtx)
	cancel()
	if err != nil || running {
		return "", errors.New("Close Planet Crafter before letting Vortex install dependencies")
	}
	active, view = currentVortexProfileGame(game.dir)
	if current := runningVortexBootstrapProcess(manager.Executable); current != process ||
		!view.Fresh || !vortexBootstrapStamp(time.Now(), current, view.UpdatedMS) ||
		!sameHostVortexProfile(original, active) || original.HostScope != active.HostScope || active.HostBusy {
		sources.note("Vortex prerequisite manager changed", "warn", "Vortex closed, restarted or changed profiles during setup.")
		return "", errors.New("Vortex closed, restarted or changed profiles during setup. Try again with its profile open")
	}
	// Vortex atomically moves the request when it accepts responsibility.
	// Never truncate or replace a previous request.
	if err := writeVortexBootstrapFile(dir, vortexBootstrapRequestFile, payload); err != nil {
		return "", errors.New("Vortex already has a pending dependency setup request")
	}
	defer func() {
		var pending vortexBootstrapRequest
		if readVortexHostJSON(dir, vortexBootstrapRequestFile, &pending) == nil && pending.ID == request.ID {
			_ = dir.Remove(vortexBootstrapRequestFile)
		}
	}()
	return awaitVortexBootstrap(ctx, dir, gameRoot, request, files, loader)
}

func reviewVortexDeployment(err error) error {
	return &initializationRecovery{error: err, action: recoveryReviewDeployment}
}

// Reuse the Setup export rules before handing an existing install to the
// bootstrap importer. That importer creates a profile with both packages.
func reviewVortexDependencies(view setupInspection, bundleVersion string, profile vortexGameProfiles) error {
	if view.ModConfMenu {
		if bundleVersion != "" {
			action, _, reason := setupAction(setupView{setupInspection: view, Version: bundleVersion})
			if action == "export" {
				combined, err := vortexCombinedPrerequisites(filepath.Dir(view.Root), profile, view.F7Path)
				if err != nil {
					return reviewVortexDeployment(err)
				}
				if combined {
					return &initializationRecovery{
						error:  errors.New("Vortex deploys Player Sync with its other prerequisites. Use the Vortex installation in Game setup and check dependencies to review the bridge update."),
						action: recoveryReviewBridge,
					}
				}
				message := "PlayerSyncPlugin.dll is missing. Prepare the matching bridge ZIP in Game setup, import it in Vortex, then Deploy Mods."
				if view.F7Path != "" {
					message = "The deployed PlayerSyncPlugin.dll does not match this desktop. Prepare the matching bridge ZIP in Game setup, update the existing bridge in Vortex, then Deploy Mods."
				}
				return &initializationRecovery{error: errors.New(message), action: recoveryReviewBridge}
			}
			if reason != "" {
				return reviewVortexDeployment(errors.New(reason))
			}
		}
		_, message := launchRepair(view)
		return reviewVortexDeployment(errors.New(message))
	}
	if view.Problem != "" || view.F7Path != "" || view.F7Disabled || view.F7Pending || !view.F7FlagsVerified || view.F7Ownership == "ambiguous" {
		_, message := launchRepair(view)
		return reviewVortexDeployment(errors.New(message))
	}
	// A verified loader alone can still be reused by bootstrap.
	return nil
}

func vortexCombinedPrerequisites(game string, profile vortexGameProfiles, bridgePath string) (bool, error) {
	if profile.ActiveID == "" || profile.DeployedID != profile.ActiveID {
		return false, errors.New("Deploy the active profile in Vortex before reviewing its Player Sync bridge.")
	}
	conflict := errors.New("Player Sync could not verify which Vortex package supplies PlayerSyncPlugin.dll. Review the deployment in Vortex.")
	root, err := openVortexAbsoluteDirectory(game)
	if err != nil {
		return false, conflict
	}
	defer root.Close()
	const loader = "BepInEx/core/BepInEx.dll"
	const menu = "BepInEx/plugins/ModConfMenu/ModConfMenu.dll"
	files := map[string][]byte{loader: nil, menu: nil}
	bridge := ""
	if bridgePath != "" {
		bridge = "BepInEx/" + filepath.ToSlash(bridgePath)
		files[bridge] = nil
	}
	members, err := vortexBootstrapManifestMembers(root, profile, profile.StagingPath, files)
	if err != nil {
		return false, conflict
	}
	source := func(name string) string { return members[steamPathKey(filepath.FromSlash(name))].source }
	for _, member := range members {
		if strings.HasPrefix(strings.ToLower(member.source), "playersync-prerequisites-") {
			return true, nil
		}
	}
	if bridge == "" {
		return false, nil
	}
	owner := source(bridge)
	if owner == "" {
		return false, conflict
	}
	return owner == source(loader) || owner == source(menu), nil
}

func vortexMustConfirmDeployment(profile vortexGameProfiles) bool {
	return profile.ActiveID != "" && profile.DeployedID != profile.ActiveID
}

func (a *App) confirmVortexDeployment(ctx context.Context, dir *os.Root, root string, manager installedManager, profile vortexGameProfiles, process vortexBootstrapProcess) (vortexGameProfiles, error) {
	if !vortexMustConfirmDeployment(profile) {
		return profile, nil
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		return vortexGameProfiles{}, errors.New("Close Planet Crafter before asking Vortex to confirm deployment")
	}
	if live := runningVortexBootstrapProcess(manager.Executable); live != process || live.pid == 0 {
		return vortexGameProfiles{}, errors.New("Vortex closed or restarted before confirming the existing deployment")
	}
	a.flag("Vortex deployment restoration requested", "info", "Confirming the existing Vortex profile without reinstalling dependencies.")
	if err := a.dispatchVortexHost(ctx, dir, root, profile); err != nil {
		a.flag("Vortex deployment restoration failed", "warn", err.Error())
		return vortexGameProfiles{}, err
	}
	confirmed, view := currentVortexProfileGame(filepath.Dir(root))
	if !view.Fresh || !sameHostVortexProfile(profile, confirmed) || profile.HostScope != confirmed.HostScope ||
		confirmed.HostBusy || confirmed.DeployedID != profile.ActiveID || runningVortexBootstrapProcess(manager.Executable) != process {
		return vortexGameProfiles{}, errors.New("The Vortex process or profile changed while confirming deployment")
	}
	a.flag("Vortex deployment restored", "info", "Vortex confirmed the existing profile deployment.")
	return confirmed, nil
}

func (a *App) restoreVortexHostDeployment(ctx context.Context, root, expected string) error {
	manager, err := installedVortexManager()
	if err != nil {
		return err
	}
	dir, profile, process, err := openVortexBootstrapProfile(ctx, filepath.Dir(root), manager)
	if err != nil {
		return err
	}
	defer dir.Close()
	if expected != "" && profile.ActiveID != expected {
		return errors.New("The active Vortex profile changed. Capture and select the new profile before hosting.")
	}
	_, err = a.confirmVortexDeployment(ctx, dir, root, manager, profile, process)
	return err
}

func openVortexBootstrapProfile(ctx context.Context, game string, manager installedManager) (*os.Root, vortexGameProfiles, vortexBootstrapProcess, error) {
	var supported bool
	state := func() (*os.Root, vortexGameProfiles, vortexBootstrapProcess) {
		process := runningVortexBootstrapProcess(manager.Executable)
		if process.pid == 0 {
			supported = false
			return nil, vortexGameProfiles{}, process
		}
		dir, err := vortexHostFolder()
		if err != nil {
			return nil, vortexGameProfiles{}, process
		}
		var support vortexBootstrapSupport
		now := time.Now()
		supported = readVortexHostJSON(dir, vortexBootstrapVersionFile, &support) == nil && support.Schema == 1 &&
			vortexBootstrapStamp(now, process, support.UpdatedMS)
		active, view := currentVortexProfileGame(game)
		if supported && view.Fresh && vortexBootstrapStamp(now, process, view.UpdatedMS) &&
			active.GameID == "planetcrafter" && sameHostVortexProfile(active, active) &&
			vortexHostNonce.MatchString(active.HostScope) && !active.HostBusy {
			return dir, active, process
		}
		dir.Close()
		return nil, vortexGameProfiles{}, process
	}
	if dir, active, process := state(); dir != nil {
		return dir, active, process, nil
	}
	// Use Vortex's documented game activation arguments so Vortex performs
	// first-use discovery, staging initialization and its own safety checks.
	if err := ctx.Err(); err != nil {
		return nil, vortexGameProfiles{}, vortexBootstrapProcess{}, err
	}
	command := modpackLaunchCommand{executable: manager.Executable,
		args: append(slices.Clone(manager.Args), "--game", "planetcrafter", "--game-store", "steam")}
	if err := startModpackLaunch(command, func(error) {}); err != nil {
		return nil, vortexGameProfiles{}, vortexBootstrapProcess{}, errors.New("Player Sync could not open Vortex")
	}
	ticker := time.NewTicker(350 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(45 * time.Second)
	defer timeout.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil, vortexGameProfiles{}, vortexBootstrapProcess{}, ctx.Err()
		case <-timeout.C:
			if !supported {
				return nil, vortexGameProfiles{}, vortexBootstrapProcess{}, errors.New("Install and open the current Player Sync Profiles extension in Vortex")
			}
			return nil, vortexGameProfiles{}, vortexBootstrapProcess{}, errors.New("Vortex has not opened the Steam Planet Crafter installation. Review the game extension and any setup prompts in Vortex")
		case <-ticker.C:
			if dir, active, process := state(); dir != nil {
				return dir, active, process, nil
			}
		}
	}
}

func bootstrapVortexFiles(ctx context.Context, sources dependencySources) (map[string][]byte, map[string][]byte, error) {
	mods := make(map[string][]byte)
	var loader map[string][]byte
	for _, id := range []string{dependencyBepInEx, dependencyModConfMenu, dependencyBridge} {
		release, err := sources.ResolveForBootstrap(ctx, id)
		if err != nil {
			return nil, nil, err
		}
		raw, err := sources.Download(ctx, release)
		if err != nil {
			return nil, nil, err
		}
		files, err := unpackProvisionRelease(release, raw)
		if err != nil {
			return nil, nil, err
		}
		if id == dependencyBepInEx {
			loader = files
			continue
		}
		for name, data := range files {
			if _, present := mods[name]; present || loader[name] != nil {
				return nil, nil, errors.New("Vortex dependencies contain conflicting paths")
			}
			mods[name] = data
		}
	}
	return mods, loader, nil
}

func selectVortexBootstrapLoader(gameRoot *os.Root, profile vortexGameProfiles, mods, loader map[string][]byte) (string, error) {
	for _, name := range slices.Sorted(maps.Keys(mods)) {
		component := "ModConfMenu"
		if strings.EqualFold(filepath.Base(name), bridgeDLL) {
			component = bridgeDLL
		}
		if !vortexBootstrapParentsSafe(gameRoot, name) {
			return "", reviewVortexDeployment(fmt.Errorf("Player Sync could not verify the folder for %s. Review the active deployment in Vortex.", component))
		}
		if _, err := gameRoot.Lstat(filepath.FromSlash(name)); !errors.Is(err, os.ErrNotExist) {
			return "", reviewVortexDeployment(fmt.Errorf("Player Sync found an existing or unreadable %s file. Review that dependency in Vortex and Deploy Mods.", component))
		}
	}
	found := 0
	for _, name := range slices.Sorted(maps.Keys(loader)) {
		if !vortexBootstrapParentsSafe(gameRoot, name) {
			return "", reviewVortexDeployment(errors.New("Player Sync could not verify a BepInEx loader folder. Check the active deployment in Vortex."))
		}
		if _, err := gameRoot.Lstat(filepath.FromSlash(name)); err == nil {
			found++
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", reviewVortexDeployment(errors.New("Player Sync could not read a BepInEx loader file. Check the active deployment in Vortex."))
		}
	}
	if found == 0 {
		return "", nil
	}
	if found != len(loader) {
		return "", reviewVortexDeployment(errors.New("Only part of the BepInEx loader is deployed. Enable BepInEx in the active Vortex profile and Deploy Mods."))
	}
	if profile.DeployedID != profile.ActiveID {
		return "", reviewVortexDeployment(errors.New("The deployed Vortex profile differs from the active profile. Deploy the active profile in Vortex and try again."))
	}
	source, err := verifyVortexBootstrapFiles(gameRoot, profile, loader)
	if err != nil {
		return "", reviewVortexDeployment(errors.New("Player Sync could not verify the BepInEx loader against the active Vortex profile. Review its version and deployment in Vortex."))
	}
	return source, nil
}

func vortexBootstrapParentsSafe(root *os.Root, name string) bool {
	for parent := filepath.Dir(filepath.FromSlash(name)); parent != "."; parent = filepath.Dir(parent) {
		info, err := root.Lstat(parent)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() || bridgeReparse(info) {
			return false
		}
	}
	return true
}

func encodeVortexBootstrapArchive(files map[string][]byte) ([]byte, error) {
	var archive bytes.Buffer
	w := zip.NewWriter(&archive)
	keys := make([]string, 0, len(files))
	for key := range files {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	for _, key := range keys {
		entry, err := w.Create(vortexBootstrapPrefix + key)
		if err != nil {
			return nil, err
		}
		if _, err := entry.Write(files[key]); err != nil {
			return nil, err
		}
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return archive.Bytes(), nil
}

func vortexBootstrapArchiveName(id string) string {
	return "PlayerSync-Prerequisites-" + id + ".zip"
}

func writeVortexBootstrapFile(dir *os.Root, name string, data []byte) error {
	f, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, writeErr := f.Write(data)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		_ = dir.Remove(name)
		return err
	}
	return nil
}

func awaitVortexBootstrap(ctx context.Context, dir, gameRoot *os.Root, request vortexBootstrapRequest, files, loader map[string][]byte) (string, error) {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(vortexBootstrapWait)
	defer timeout.Stop()
	claimTimeout := time.NewTimer(vortexHostExpiry)
	defer claimTimeout.Stop()
	claimTimer := claimTimeout.C
	for {
		var result vortexBootstrapResult
		if readVortexHostJSON(dir, vortexBootstrapResultFile, &result) == nil && result.Schema == 1 && result.ID == request.ID &&
			result.UpdatedMS >= request.Expires-vortexHostExpiry.Milliseconds() && result.UpdatedMS <= time.Now().Add(5*time.Second).UnixMilli() {
			switch result.Status {
			case "accepted":
				claimTimer = nil
			case "refused":
				return "", errors.New("Vortex declined setup because the active profile, game or manager state changed")
			case "failed":
				return "", errors.New("Vortex could not import or deploy Player Sync prerequisites. Open Vortex to review its status")
			case "settled":
				claimTimer = nil
				profile, view := currentVortexProfileGame(gameRoot.Name())
				if view.Fresh && view.UpdatedMS >= result.UpdatedMS && !profile.HostBusy &&
					result.Profile == "ps-"+request.ID && profile.ActiveID == result.Profile && profile.DeployedID == result.Profile &&
					profile.Instance == request.Manager && profile.GameID == request.Game {
					if _, err := verifyVortexBootstrapFiles(gameRoot, profile, files); err != nil {
						return "", err
					}
					if request.LoaderID != "" {
						source, err := verifyVortexBootstrapFiles(gameRoot, profile, loader)
						if err != nil || source != request.LoaderID {
							return "", errors.New("The verified Vortex loader changed during Player Sync setup")
						}
					}
					current, err := readVortexProfileGame(gameRoot.Name())
					if err != nil || !sameHostVortexProfile(profile, current) || current.DeployedID != profile.DeployedID ||
						current.HostScope != profile.HostScope || current.HostBusy {
						return "", errors.New("The deployed Vortex profile changed during Player Sync setup")
					}
					return filepath.Join(gameRoot.Name(), "BepInEx"), nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-claimTimer:
			return "", errors.New("Vortex did not accept dependency setup. Check that the Player Sync Profiles extension is enabled")
		case <-timeout.C:
			return "", errors.New("Vortex did not finish dependency deployment in time. Review its profile before launching")
		case <-ticker.C:
		}
	}
}

type vortexBootstrapMember struct {
	source, staging, method string
}

func verifyVortexBootstrapFiles(gameRoot *os.Root, profile vortexGameProfiles, files map[string][]byte) (string, error) {
	conflict := errors.New("The deployed Vortex dependency files could not be verified")
	staging, err := openVortexAbsoluteDirectory(profile.StagingPath)
	if err != nil {
		return "", conflict
	}
	defer staging.Close()
	linkScope := &vortexLinkInventory{root: gameRoot, staging: staging, files: make(map[string]string), gameBootstrap: true}
	members, err := vortexBootstrapManifestMembers(gameRoot, profile, staging.Name(), files)
	if err != nil || len(members) != len(files) || len(members) == 0 {
		return "", conflict
	}
	source := ""
	for relative, expected := range files {
		member := filepath.FromSlash(relative)
		key := steamPathKey(member)
		entry := members[key]
		if source == "" {
			source = entry.source
		}
		if entry.source == "" || source != entry.source ||
			verifySessionFolders(gameRoot, filepath.ToSlash(filepath.Dir(member))) != nil ||
			verifySessionFolders(staging, filepath.ToSlash(filepath.Dir(entry.staging))) != nil {
			return "", conflict
		}
		staged, err := staging.Lstat(entry.staging)
		if err != nil || !staged.Mode().IsRegular() || bridgeReparse(staged) || staged.Size() != int64(len(expected)) {
			return "", conflict
		}
		digest, err := modpackFileDigest(staging, entry.staging, staged)
		if err != nil || digest != setupDigest(expected) {
			return "", conflict
		}
		deployed, err := gameRoot.Lstat(member)
		if err != nil {
			return "", conflict
		}
		if entry.method == "hardlink_activator" {
			if !deployed.Mode().IsRegular() || bridgeReparse(deployed) || !sameVortexFile(staged, deployed) {
				return "", conflict
			}
			now, err := staging.Lstat(entry.staging)
			if err != nil || !sameVortexFile(staged, now) || bridgeReparse(now) {
				return "", conflict
			}
			continue
		}
		linkScope.files[key] = entry.staging
		_, err = linkScope.read(member, int64(len(expected)), func(r io.Reader, size int64) error {
			content, err := io.ReadAll(io.LimitReader(r, size+1))
			if err != nil || !bytes.Equal(content, expected) {
				return conflict
			}
			return nil
		})
		if err != nil {
			return "", conflict
		}
	}
	now, err := vortexBootstrapManifestMembers(gameRoot, profile, staging.Name(), files)
	if err != nil || !maps.Equal(members, now) {
		return "", conflict
	}
	return source, nil
}

func vortexBootstrapManifestMembers(gameRoot *os.Root, profile vortexGameProfiles, staging string, files map[string][]byte) (map[string]vortexBootstrapMember, error) {
	result := make(map[string]vortexBootstrapMember)
	wanted := make(map[string]bool, len(files))
	for name := range files {
		wanted[steamPathKey(filepath.FromSlash(name))] = true
	}
	for _, folder := range []string{".", "BepInEx", "BepInEx/plugins", "BepInEx/core", "BepInEx/patchers"} {
		if _, err := gameRoot.Lstat(filepath.FromSlash(folder)); errors.Is(err, os.ErrNotExist) {
			continue
		}
		dir, err := openVortexDirectories(gameRoot, filepath.FromSlash(folder))
		if err != nil {
			return nil, err
		}
		err = collectVortexBootstrapManifest(dir, folder, profile, staging, wanted, result)
		dir.Close()
		if err != nil {
			return nil, err
		}
	}
	return result, nil
}

func collectVortexBootstrapManifest(dir *os.Root, folder string, profile vortexGameProfiles, staging string, wanted map[string]bool, result map[string]vortexBootstrapMember) error {
	names, err := vortexManifestNames(dir)
	if err != nil {
		return err
	}
	for _, name := range names {
		manifest, err := readVortexDeployment(dir, name)
		if err != nil || manifest.GameID != profile.GameID || manifest.Instance != profile.Instance ||
			!sameVortexDirectory(manifest.StagingPath, staging) {
			return errVortexLink
		}
		for _, entry := range manifest.Files {
			if !vortexRelative(entry.RelPath) || entry.Target != "" && !vortexRelative(entry.Target) {
				return errVortexLink
			}
			key := steamPathKey(filepath.Join(filepath.FromSlash(folder), entry.Target, entry.RelPath))
			if !wanted[key] {
				continue
			}
			if result[key].source != "" || !vortexRelative(entry.Source) || filepath.Base(entry.Source) != entry.Source ||
				!vortexBootstrapLoaderID.MatchString(entry.Source) || strings.TrimRight(entry.Source, " .") != entry.Source ||
				(!manifest.symlinkDeployment() && manifest.DeploymentMethod != "hardlink_activator") {
				return errVortexLink
			}
			result[key] = vortexBootstrapMember{entry.Source, filepath.Join(entry.Source, entry.RelPath), manifest.DeploymentMethod}
		}
	}
	return nil
}
