package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	vortexHostRequestFile = "vortex-host-request.json"
	vortexHostClaimFile   = "vortex-host-claim.json"
	vortexHostResultFile  = "vortex-host-result.json"
	vortexHostMaxFile     = 4096
	vortexHostExpiry      = 12 * time.Second
	vortexHostTimeout     = 85 * time.Second
)

var vortexHostNonce = regexp.MustCompile(`^[a-f0-9]{32}$`)

type vortexHostRequest struct {
	Schema  int    `json:"schema"`
	ID      string `json:"id"`
	Scope   string `json:"scope"`
	Game    string `json:"game_id"`
	Profile string `json:"profile_id"`
	Manager string `json:"instance"`
	Repair  string `json:"repair,omitempty"`
	Expires int64  `json:"expires_ms"`
}

type vortexHostResult struct {
	Schema    int    `json:"schema"`
	ID        string `json:"id"`
	Status    string `json:"status"`
	NewScope  string `json:"new_scope,omitempty"`
	UpdatedMS int64  `json:"updated_ms"`
}

func vortexHostFolder() (*os.Root, error) {
	conf, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(conf) {
		return nil, errors.New("Vortex Host deployment requires a local profile extension")
	}
	return openLocalInstallRoot(filepath.Join(conf, "PlanetCrafterPlayerSync"))
}

func readVortexHostJSON(root *os.Root, name string, destination any) error {
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() <= 0 || info.Size() > vortexHostMaxFile {
		return errors.New("Vortex Host confirmation file is not a bounded regular file")
	}
	f, err := setupOpenDLL(root, name, info)
	if err != nil {
		return err
	}
	defer f.Close()
	if linked, err := bridgeHardLink(f, info); err != nil || linked {
		return errors.New("Vortex Host confirmation file must be private")
	}
	raw, err := io.ReadAll(io.LimitReader(f, vortexHostMaxFile+1))
	if err != nil || int64(len(raw)) != info.Size() {
		return errors.New("Vortex Host confirmation file changed during read")
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(destination) != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		return errors.New("Vortex Host confirmation file is invalid")
	}
	return nil
}

func writeVortexHostRequest(root *os.Root, request vortexHostRequest, now time.Time) error {
	var old vortexHostRequest
	err := readVortexHostJSON(root, vortexHostRequestFile, &old)
	if !errors.Is(err, os.ErrNotExist) {
		if err != nil || old.Schema != 1 || !vortexHostNonce.MatchString(old.ID) ||
			old.Expires <= 0 || old.Expires > now.UnixMilli() {
			return errors.New("Vortex has a pending Host deployment request")
		}
		if err := root.Remove(vortexHostRequestFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	temporary := ".vortex-host-" + request.ID + ".tmp"
	f, err := root.OpenFile(temporary, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer root.Remove(temporary)
	writeErr := json.NewEncoder(f).Encode(request)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return root.Rename(temporary, vortexHostRequestFile)
}

func withdrawVortexHostFile(dir *os.Root, filename, id string) bool {
	var active vortexHostRequest
	return readVortexHostJSON(dir, filename, &active) == nil && active.ID == id && dir.Remove(filename) == nil
}

func removeVortexHostRequest(dir *os.Root, id string) {
	withdrawVortexHostFile(dir, vortexHostRequestFile, id)
}

func vortexHostResultForClaim(dir *os.Root, claim vortexHostRequest, now time.Time) (vortexHostResult, bool) {
	var result vortexHostResult
	if err := readVortexHostJSON(dir, vortexHostResultFile, &result); err != nil || result.Schema != 1 ||
		result.ID != claim.ID || result.UpdatedMS < claim.Expires-vortexHostExpiry.Milliseconds() ||
		result.UpdatedMS > now.Add(5*time.Second).UnixMilli() {
		return vortexHostResult{}, false
	}
	return result, result.Status == "settled" || result.Status == "failed" || result.Status == "refused"
}

func vortexHostManagerSettled(game vortexGameProfiles, view vortexProfilesView, request vortexHostRequest, result vortexHostResult) bool {
	return view.Fresh && !game.HostBusy && game.Instance == request.Manager && game.GameID == request.Game &&
		view.UpdatedMS >= result.UpdatedMS
}

// Check before launch even if a prior Host job returned. Vortex can continue
// deploying after the desktop withdraws its launch authorization.
func hostVortexLaunchGuard(root string) error {
	game, view := currentVortexProfileGame(filepath.Dir(root))
	busy := errors.New("Vortex is still preparing its deployment. Wait for it to finish before launching")
	if view.Fresh && game.HostBusy {
		return busy
	}
	dir, err := vortexHostFolder()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	now := time.Now()
	if err := vortexUpgradeIdle(dir, now); err != nil {
		return err
	}
	if vortexViewerPending(dir, game, view, now) {
		return busy
	}
	var pending vortexHostRequest
	if err := readVortexHostJSON(dir, vortexHostRequestFile, &pending); err == nil {
		if pending.Expires > now.UnixMilli() {
			return busy
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var claimed vortexHostRequest
	if err := readVortexHostJSON(dir, vortexHostClaimFile, &claimed); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if result, terminal := vortexHostResultForClaim(dir, claimed, now); terminal &&
		vortexHostManagerSettled(game, view, claimed, result) {
		return nil
	}
	if claimed.Expires+vortexHostTimeout.Milliseconds() > now.UnixMilli() {
		return busy
	}
	// A terminated extension may have left a claim. Do not infer ongoing
	// deployment solely from a claim beyond the bounded manager wait.
	return nil
}

// The Windows installation can be shared by Steam's normal, isolated and
// guest-session launch modes. A surviving connector claim is process-global.
func durableVortexUpgradeLaunchGuard() error {
	if runtime.GOOS != "windows" {
		return nil
	}
	dir, err := vortexHostFolder()
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer dir.Close()
	return vortexUpgradeIdle(dir, time.Now())
}

func clearSettledVortexHostClaim(dir *os.Root, game vortexGameProfiles, view vortexProfilesView, now time.Time) error {
	var claim vortexHostRequest
	if err := readVortexHostJSON(dir, vortexHostClaimFile, &claim); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	if result, terminal := vortexHostResultForClaim(dir, claim, now); terminal && vortexHostManagerSettled(game, view, claim, result) {
		if withdrawVortexHostFile(dir, vortexHostClaimFile, claim.ID) {
			return nil
		}
	}
	if view.Fresh && !game.HostBusy && claim.Expires+vortexHostTimeout.Milliseconds() <= now.UnixMilli() &&
		withdrawVortexHostFile(dir, vortexHostClaimFile, claim.ID) {
		return nil
	}
	return errors.New("Vortex is still completing an earlier Host deployment")
}

func sameHostVortexProfile(a, b vortexGameProfiles) bool {
	return a.ActiveID != "" && a.ActiveID == b.ActiveID &&
		a.GameID != "" && a.GameID == b.GameID && a.Instance != "" && a.Instance == b.Instance &&
		a.StagingPath != "" && sameVortexDirectory(a.StagingPath, b.StagingPath) && sameVortexDirectory(a.Path, b.Path)
}

func (a *App) prepareVortexHostReconcile(ctx context.Context, root string, _ []packItem, plan packPlan) (hostReconcileApply, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !filepath.IsAbs(root) || !strings.EqualFold(filepath.Base(root), "BepInEx") {
		return nil, errors.New("select the Vortex-managed Planet Crafter BepInEx folder")
	}
	original, err := readVortexProfileGame(filepath.Dir(root))
	if err != nil {
		return nil, err
	}
	if !sameHostVortexProfile(original, original) {
		return nil, errors.New("Vortex has no verified active Planet Crafter profile")
	}
	ready := plan.Ready && original.DeployedID == original.ActiveID
	if !ready && !vortexHostNonce.MatchString(original.HostScope) {
		return nil, errors.New("update or open the Player Sync Vortex extension to deploy the active profile")
	}
	return func(run context.Context) error {
		if err := run.Err(); err != nil {
			return err
		}
		current, err := readVortexProfileGame(filepath.Dir(root))
		if err != nil || !sameHostVortexProfile(original, current) ||
			original.HostScope != current.HostScope {
			return errors.New("the active Vortex profile changed before Host deployment")
		}
		if ready {
			if current.DeployedID != current.ActiveID {
				return errors.New("the Vortex deployment changed before Host staging")
			}
			a.flag("Host Vortex already deployed", "info", "The selected active Vortex profile is already deployed.")
			return nil
		}
		dir, err := vortexHostFolder()
		if err != nil {
			return errors.New("the Player Sync Vortex deployment channel is unavailable")
		}
		defer dir.Close()
		if err := a.dispatchVortexHost(run, dir, root, current); err != nil {
			a.flag("Host Vortex deployment failed", "warn", "Vortex did not confirm the requested Host deployment.")
			return err
		}
		a.flag("Host Vortex deployment confirmed", "info", "Vortex confirmed deployment of the selected active profile.")
		return nil
	}, nil
}

func (a *App) dispatchVortexHost(ctx context.Context, dir *os.Root, root string, game vortexGameProfiles) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return a.dispatchVortexRequest(ctx, dir, root, game, "")
}

func (a *App) dispatchVortexRequest(ctx context.Context, dir *os.Root, root string, game vortexGameProfiles, repair string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var random [16]byte
	if _, err := rand.Read(random[:]); err != nil {
		return err
	}
	now := time.Now()
	current, initial := currentVortexProfileGame(filepath.Dir(root))
	if !initial.Fresh || !sameHostVortexProfile(current, game) || current.HostScope != game.HostScope || current.HostBusy {
		return errors.New("Vortex is busy or the active profile changed before deployment")
	}
	if err := clearSettledVortexHostClaim(dir, current, initial, now); err != nil {
		return err
	}
	request := vortexHostRequest{
		Repair: repair, Schema: 1, ID: hex.EncodeToString(random[:]), Scope: game.HostScope,
		Game: game.GameID, Profile: game.ActiveID, Manager: game.Instance,
		Expires: now.Add(vortexHostExpiry).UnixMilli(),
	}
	if err := writeVortexHostRequest(dir, request, now); err != nil {
		return err
	}
	defer removeVortexHostRequest(dir, request.ID)
	a.flag("Host Vortex deployment requested", "info", "Requested deployment of the selected active Vortex profile.")
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(vortexHostTimeout)
	defer timeout.Stop()
	cancellation := ctx.Done()
	var stopErr error
	stop := func(err error) bool {
		cancellation = nil
		stopErr = err
		if withdrawVortexHostFile(dir, vortexHostRequestFile, request.ID) {
			a.flag("Host Vortex request withdrawn", "info", "Withdrew the Host deployment before Vortex accepted it.")
			return true
		}
		a.flag("Host Vortex settlement waiting", "warn", "Waiting for an accepted Vortex deployment to settle before another launch.")
		return false
	}
	for {
		select {
		case <-cancellation:
			if stop(ctx.Err()) {
				return stopErr
			}
		case <-timeout.C:
			a.flag("Host Vortex settlement timed out", "warn", "Vortex has not confirmed that deployment finished. Later launches will check its status again.")
			return errors.Join(stopErr, errors.New("Vortex did not confirm Host deployment before the deadline"))
		case <-ticker.C:
		}
		current, view := currentVortexProfileGame(filepath.Dir(root))
		scoped := view.Fresh && sameHostVortexProfile(current, game) && current.HostScope == request.Scope
		if !scoped && !(repair != "" && view.Fresh && sameHostVortexProfile(current, game)) && stopErr == nil &&
			stop(errors.New("the active Vortex profile changed during Host deployment")) {
			return stopErr
		}
		result, terminal := vortexHostResultForClaim(dir, request, time.Now())
		if terminal && vortexHostManagerSettled(current, view, request, result) {
			if stopErr == nil {
				stopErr = ctx.Err()
			}
			withdrawVortexHostFile(dir, vortexHostClaimFile, request.ID)
			if stopErr != nil {
				a.flag("Host Vortex deployment settled after cancellation", "info", "Vortex finished processing the cancelled Host request.")
				return stopErr
			}
			if repair != "" {
				scoped = view.Fresh && sameHostVortexProfile(current, game) && vortexHostNonce.MatchString(result.NewScope) && current.HostScope == result.NewScope
			}
			if result.Status == "settled" && scoped {
				if current.DeployedID == game.ActiveID && view.UpdatedMS >= result.UpdatedMS {
					return nil
				}
			}
			return errors.New("Vortex did not deploy the selected profile. Check Vortex for conflicts or another operation")
		}
		if time.Now().UnixMilli() >= request.Expires {
			var pending vortexHostRequest
			if readVortexHostJSON(dir, vortexHostRequestFile, &pending) == nil && pending.ID == request.ID {
				return errors.New("the Vortex extension did not pick up the Host deployment request")
			}
		}
	}
}
