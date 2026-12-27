package desktop

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/suggestions"
)

const (
	vortexViewerSupportFile = "vortex-viewer-support.json"
	vortexViewerRequestFile = "vortex-viewer-request.json"
	vortexViewerClaimFile   = "vortex-viewer-claim.json"
	vortexViewerResultFile  = "vortex-viewer-result.json"
	vortexViewerDLL         = "BepInEx/plugins/InterplanetaryInventoryViewer.dll"
)

type vortexViewerRequest struct {
	vortexHostRequest
	Size int `json:"size"`
}

type vortexViewerResult struct {
	vortexHostResult
	Source string `json:"source,omitempty"`
}

// The caller holds the desktop launch and deployment gates. Vortex owns all
// staging and installation writes. Player Sync supplies the verified input and
// confirms that the selected profile deployed it.
func (a *App) deploySuggestedViewerVortex(ctx context.Context, root string, data []byte, confirmScope func() error) (err error) {
	a.flag("Vortex Viewer deployments requested", "info", "Preparing the verified Viewer for the active Vortex profile.")
	defer func() {
		if err != nil {
			a.flag("Vortex Viewer deployments failed", "warn", err.Error())
		}
	}()
	if runtime.GOOS != "windows" || !filepath.IsAbs(root) || !strings.EqualFold(filepath.Base(root), "BepInEx") {
		return errors.New("select a Windows Vortex Planet Crafter installation")
	}
	if len(data) == 0 || len(data) > 64<<10 || setupDigest(data) != suggestions.ViewerArchiveSHA256 {
		return errors.New("the Viewer ZIP does not match Nexus #288 version 1.0.0")
	}
	archive, err := parseLocalArchive(data)
	if err != nil || archive.ID != suggestions.ViewerID || archive.SHA256 != suggestions.ViewerSHA256 ||
		len(archive.Files) != 1 || setupDigest(archive.Files[filepath.Base(vortexViewerDLL)]) != suggestions.ViewerSHA256 {
		return errors.New("the ZIP does not contain the verified Viewer DLL")
	}
	game := filepath.Dir(root)
	if err := verifyProvisionGameBinary(game); err != nil {
		return err
	}
	manager, err := installedVortexManager()
	if err != nil {
		return err
	}
	dir, original, process, err := openVortexBootstrapProfile(ctx, game, manager)
	if err != nil {
		return err
	}
	defer dir.Close()
	var support vortexBootstrapSupport
	if err := readVortexHostJSON(dir, vortexViewerSupportFile, &support); err != nil ||
		support.Schema != 1 || !vortexBootstrapStamp(time.Now(), process, support.UpdatedMS) {
		return errors.New("enable the current Player Sync Profiles extension in Vortex and restart Vortex")
	}
	if err := hostVortexLaunchGuard(root); err != nil {
		return err
	}
	if err := clearExpiredViewerRequest(dir, time.Now()); err != nil {
		return err
	}
	// A new Vortex process has not observed a deployment yet. Confirm the
	// selected profile through its existing Vortex deploy route first.
	if original.DeployedID != original.ActiveID {
		if err := confirmScope(); err != nil {
			return err
		}
		original, err = a.confirmVortexDeployment(ctx, dir, root, manager, original, process)
		if err != nil {
			return err
		}
	}
	gameRoot, err := openVortexAbsoluteDirectory(game)
	if err != nil {
		return err
	}
	defer gameRoot.Close()
	if !vortexBootstrapParentsSafe(gameRoot, vortexViewerDLL) {
		return errors.New("the Vortex deployment target could not be verified")
	}
	if _, err := gameRoot.Lstat(filepath.FromSlash(vortexViewerDLL)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("the Vortex deployment would replace an existing Viewer file")
	}
	inventory, err := scanModpackWithLinks(root, map[string]bool{suggestions.ViewerID: true}, true)
	if err != nil || inventory.incomplete || inventory.files[suggestions.ViewerID].copies != 0 {
		return errors.New("review the existing Viewer files in the active Vortex profile")
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return err
	}
	id := hex.EncodeToString(nonce[:])
	archiveName := "PlayerSync-Viewer-" + id + ".zip"
	if err := writeVortexBootstrapFile(dir, archiveName, data); err != nil {
		return errors.New("could not stage the verified Viewer ZIP for Vortex")
	}
	defer dir.Remove(archiveName)
	gameCheck, cancel := context.WithTimeout(ctx, 4*time.Second)
	running, err := a.launchGameRunning(gameCheck)
	cancel()
	if err != nil || running {
		return errors.New("close Planet Crafter before deploying the Viewer")
	}
	if err := confirmScope(); err != nil {
		return err
	}
	current, view := currentVortexProfileGame(game)
	if runningVortexBootstrapProcess(manager.Executable) != process ||
		!vortexViewerProfileCurrent(original, current, view, process, time.Now()) ||
		original.HostScope != current.HostScope || ctx.Err() != nil {
		return errors.New("Vortex changed its active profile or stopped before Viewer deployment")
	}
	now := time.Now()
	request := vortexViewerRequest{
		vortexHostRequest: vortexHostRequest{
			Schema: 1, ID: id, Scope: current.HostScope, Game: current.GameID,
			Profile: current.ActiveID, Manager: current.Instance, Expires: now.Add(vortexHostExpiry).UnixMilli(),
		},
		Size: len(data),
	}
	payload, err := json.Marshal(request)
	if err != nil {
		return err
	}
	if err := writeVortexBootstrapFile(dir, vortexViewerRequestFile, payload); err != nil {
		return errors.New("Vortex has a pending Viewer request")
	}
	defer func() {
		var pending vortexViewerRequest
		if readVortexHostJSON(dir, vortexViewerRequestFile, &pending) == nil && pending.ID == request.ID {
			_ = dir.Remove(vortexViewerRequestFile)
		}
	}()
	files := map[string][]byte{vortexViewerDLL: archive.Files[filepath.Base(vortexViewerDLL)]}
	if err := a.awaitVortexViewer(ctx, dir, gameRoot, original, manager, process, request, files); err != nil {
		return err
	}
	a.flag("Vortex Viewer deployments verified", "info", "Verified the Viewer DLL deployed by the selected Vortex profile.")
	return nil
}

func vortexViewerProfileCurrent(original, current vortexGameProfiles, view vortexProfilesView, process vortexBootstrapProcess, now time.Time) bool {
	return view.Fresh && vortexBootstrapStamp(now, process, view.UpdatedMS) &&
		sameHostVortexProfile(original, current) && current.DeployedID == current.ActiveID &&
		!current.HostBusy && vortexHostNonce.MatchString(current.HostScope)
}

func vortexViewerResultFresh(request vortexViewerRequest, result vortexViewerResult, now time.Time) bool {
	return result.Schema == 1 && result.ID == request.ID &&
		result.UpdatedMS >= request.Expires-vortexHostExpiry.Milliseconds() &&
		result.UpdatedMS <= now.Add(5*time.Second).UnixMilli()
}

func (a *App) awaitVortexViewer(ctx context.Context, dir, game *os.Root, original vortexGameProfiles,
	manager installedManager, process vortexBootstrapProcess, request vortexViewerRequest, files map[string][]byte) error {
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(vortexBootstrapWait)
	defer timeout.Stop()
	claim := time.NewTimer(time.Until(time.UnixMilli(request.Expires)) + time.Second)
	defer claim.Stop()
	claimTimer := claim.C
	for {
		now := time.Now()
		var result vortexViewerResult
		if readVortexHostJSON(dir, vortexViewerResultFile, &result) == nil && vortexViewerResultFresh(request, result, now) {
			switch result.Status {
			case "accepted":
				if claimTimer != nil {
					a.flag("Vortex Viewer deployments accepted", "info", "Vortex accepted the verified Viewer package.")
				}
				claimTimer = nil
			case "refused":
				return errors.New("Vortex declined the Viewer because its active profile or deployment state changed")
			case "failed":
				return errors.New("Vortex could not install or deploy the Viewer. Review the Mods screen in Vortex")
			case "settled":
				claimTimer = nil
				current, view := currentVortexProfileGame(game.Name())
				if view.UpdatedMS >= result.UpdatedMS && !current.HostBusy {
					if !vortexViewerProfileCurrent(original, current, view, process, now) ||
						runningVortexBootstrapProcess(manager.Executable) != process || result.Source == "" {
						return errors.New("Vortex changed profiles before the Viewer deployment could be verified")
					}
					source, err := verifyVortexBootstrapFiles(game, current, files)
					if err != nil || source != result.Source {
						return errors.New("the Viewer DLL could not be verified against the Vortex deployment")
					}
					rechecked, err := readVortexProfileGame(game.Name())
					if err != nil || !sameHostVortexProfile(current, rechecked) ||
						rechecked.HostScope != current.HostScope || rechecked.HostBusy ||
						rechecked.DeployedID != current.DeployedID || runningVortexBootstrapProcess(manager.Executable) != process {
						return errors.New("the Vortex deployment changed while verifying the Viewer")
					}
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-claimTimer:
			return errors.New("Vortex did not accept the Viewer request. Check that the current Player Sync Profiles extension is enabled")
		case <-timeout.C:
			return errors.New("Vortex did not finish deploying the Viewer. Review the Mods screen in Vortex")
		case <-ticker.C:
		}
	}
}

// Keep launches gated after cancellation while Vortex may still be working.
// An expired claim with a fresh idle manager is recoverable after a crash.
func vortexViewerPending(dir *os.Root, game vortexGameProfiles, view vortexProfilesView, now time.Time) bool {
	var request vortexViewerRequest
	err := readVortexHostJSON(dir, vortexViewerRequestFile, &request)
	if !errors.Is(err, os.ErrNotExist) && (err != nil || request.Expires > now.UnixMilli()) {
		return true
	}
	err = readVortexHostJSON(dir, vortexViewerClaimFile, &request)
	if err != nil {
		return !errors.Is(err, os.ErrNotExist)
	}
	var result vortexViewerResult
	terminal := readVortexHostJSON(dir, vortexViewerResultFile, &result) == nil &&
		vortexViewerResultFresh(request, result, now) &&
		(result.Status == "settled" || result.Status == "refused" || result.Status == "failed")
	if terminal && vortexHostManagerSettled(game, view, request.vortexHostRequest, result.vortexHostResult) {
		return false
	}
	return !view.Fresh || game.HostBusy || request.Expires+vortexBootstrapWait.Milliseconds() > now.UnixMilli()
}

// A terminated monitor can leave an unclaimed request, and a terminated
// extension can leave a claim. Retire only expired requests once the normal
// launch guard and the live manager snapshot have both been checked.
func clearExpiredViewerRequest(dir *os.Root, now time.Time) error {
	for _, name := range []string{vortexViewerClaimFile, vortexViewerRequestFile} {
		var request vortexViewerRequest
		err := readVortexHostJSON(dir, name, &request)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || request.Schema != 1 || !vortexHostNonce.MatchString(request.ID) ||
			request.Expires <= 0 || request.Expires > now.UnixMilli() {
			return errors.New("Vortex is completing an earlier Viewer request")
		}
		var current vortexViewerRequest
		err = readVortexHostJSON(dir, name, &current)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || current != request {
			return errors.New("the pending Vortex Viewer request changed. Try again")
		}
		if err := dir.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			return errors.New("could not retire the expired Vortex Viewer request")
		}
	}
	return nil
}
