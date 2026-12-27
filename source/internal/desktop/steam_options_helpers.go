package desktop

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

const (
	steamHelperFolder  = "steam-launch"
	steamHelperPrior   = ".steam-launch-retired"
	steamHelperReceipt = "helpers.json"
	steamHelperLimit   = 32 << 20
)

var (
	steamHelperInstallMu sync.Mutex
	errSteamHelperBundle = errors.New("The bundled Steam helpers are missing or invalid. Open Player Sync from the complete desktop package.")
	errSteamHelperLocal  = errors.New("The Steam helper installation could not be verified or updated. Review the Player Sync state folder.")
)

func steamHelperNames(platform string) []string {
	switch platform {
	case "windows":
		return []string{"player-sync-steam.exe"}
	case "linux":
		return []string{"player-sync-steam", "player-sync-steam.exe"}
	default:
		return nil
	}
}

// The setup worker calls this only after desktopProvisionAllowed. The source
// is the bundle currently running the monitor, including a confirmed update.
func installSteamHelpers(ctx context.Context, dir string) (string, error) {
	exe, err := os.Executable()
	if err != nil || (filepath.Base(exe) != "player-sync-monitor" && filepath.Base(exe) != "player-sync-monitor.exe") {
		return "", errSteamHelperBundle
	}
	return installSteamHelpersFrom(ctx, dir, filepath.Dir(exe), runtime.GOOS)
}

func installSteamHelpersFrom(ctx context.Context, dir, resources, platform string) (string, error) {
	target := filepath.Join(dir, steamHelperFolder)
	base := filepath.Join(target, "player-sync-steam")
	names := steamHelperNames(platform)
	if len(names) == 0 || !filepath.IsAbs(dir) || !safeSteamLaunchArgument(base) || strings.ContainsAny(base, "$%") {
		return "", errSteamHelperLocal
	}
	source, err := openLocalInstallRoot(resources)
	if err != nil {
		return "", errSteamHelperBundle
	}
	defer source.Close()
	files := make(map[string][]byte, len(names))
	hashes := make(map[string]string, len(names))
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		data, err := readSteamHelperFile(ctx, source, name, steamHelperLimit)
		if err != nil {
			return "", errSteamHelperBundle
		}
		files[name], hashes[name] = data, setupDigest(data)
	}
	receipt, err := json.Marshal(hashes)
	if err != nil {
		return "", errSteamHelperLocal
	}
	files[steamHelperReceipt] = receipt

	steamHelperInstallMu.Lock()
	defer steamHelperInstallMu.Unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if os.MkdirAll(dir, 0700) != nil {
		return "", errSteamHelperLocal
	}
	state, err := openLocalInstallRoot(dir)
	if err != nil {
		return "", errSteamHelperLocal
	}
	defer state.Close()
	current, err := readSteamHelperSet(ctx, state, steamHelperFolder, names)
	if err != nil {
		return "", errSteamHelperLocal
	}
	if err := publishSteamHelpers(ctx, state, names, files, hashes, current); err != nil {
		return "", err
	}
	if options := steamOptionsFor(target, platform); options != "" {
		return options, nil
	}
	return "", errSteamHelperLocal
}

// Only a complete, checked directory is visible at the stable path. A
// retired set left by an interrupted rename can be restored on the next run.
func publishSteamHelpers(ctx context.Context, state *os.Root, names []string, files map[string][]byte, hashes, current map[string]string) (result error) {
	prior, err := readSteamHelperSet(ctx, state, steamHelperPrior, names)
	if err != nil {
		return errSteamHelperLocal
	}
	if prior != nil && current == nil {
		if state.Rename(steamHelperPrior, steamHelperFolder) != nil {
			return errSteamHelperLocal
		}
		current, prior = prior, nil
	}
	if prior != nil && removeSteamHelperSet(state, steamHelperPrior, names) != nil {
		return errSteamHelperLocal
	}
	if maps.Equal(current, hashes) {
		return nil
	}
	staging := ".steam-launch-" + rand.Text()
	if state.Mkdir(staging, 0700) != nil {
		return errSteamHelperLocal
	}
	defer func() {
		if err := removeSteamHelperSet(state, staging, names); err != nil && result == nil {
			result = errSteamHelperLocal
		}
	}()
	staged, err := openSteamHelperFolder(state, staging)
	if err != nil {
		return errSteamHelperLocal
	}
	for name, data := range files {
		if err := ctx.Err(); err != nil {
			staged.Close()
			return err
		}
		if !writeSteamHelper(staged, name, data) {
			staged.Close()
			return errSteamHelperLocal
		}
	}
	if staged.Close() != nil {
		return errSteamHelperLocal
	}
	verified, err := readSteamHelperSet(ctx, state, staging, names)
	if err != nil || !maps.Equal(verified, hashes) {
		return errSteamHelperLocal
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if current != nil {
		latest, err := readSteamHelperSet(ctx, state, steamHelperFolder, names)
		if err != nil || !maps.Equal(latest, current) || state.Rename(steamHelperFolder, steamHelperPrior) != nil {
			return errSteamHelperLocal
		}
	}
	if state.Rename(staging, steamHelperFolder) != nil {
		if current != nil {
			// If the original name is occupied, preserve the checked retired
			// set so the next attempt can recover it without altering the occupant.
			if _, err := state.Lstat(steamHelperFolder); errors.Is(err, os.ErrNotExist) {
				_ = state.Rename(steamHelperPrior, steamHelperFolder)
			}
		}
		return errSteamHelperLocal
	}
	if current != nil && removeSteamHelperSet(state, steamHelperPrior, names) != nil {
		return errSteamHelperLocal
	}
	return nil
}

func openSteamHelperFolder(base *os.Root, name string) (*os.Root, error) {
	info, err := base.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || bridgeReparse(info) {
		return nil, errSteamHelperLocal
	}
	folder, err := base.OpenRoot(name)
	if err != nil {
		return nil, err
	}
	opened, err := folder.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		folder.Close()
		return nil, errSteamHelperLocal
	}
	return folder, nil
}

func readSteamHelperFile(ctx context.Context, dir *os.Root, name string, limit int64) ([]byte, error) {
	data, info, err := readSteamOptionsFile(ctx, dir, name, limit)
	if err != nil || info == nil || len(data) == 0 ||
		name == "player-sync-steam" && runtime.GOOS != "windows" && info.Mode().Perm()&0100 == 0 {
		return nil, errSteamHelperLocal
	}
	return data, nil
}

// Only a matching receipt for the entire platform pair authorizes replacing
// a stable installation. An absent folder is distinct from a partial one.
func readSteamHelperSet(ctx context.Context, state *os.Root, leaf string, names []string) (map[string]string, error) {
	dir, err := openSteamHelperFolder(state, leaf)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, errSteamHelperLocal
	}
	defer dir.Close()
	entries, err := readSteamLaunchDirectory(dir, ".", len(names)+1)
	if err != nil || len(entries) != len(names)+1 {
		return nil, errSteamHelperLocal
	}
	raw, err := readSteamHelperFile(ctx, dir, steamHelperReceipt, 1024)
	var hashes map[string]string
	if err != nil || json.Unmarshal(raw, &hashes) != nil || len(hashes) != len(names) {
		return nil, errSteamHelperLocal
	}
	for _, name := range names {
		data, err := readSteamHelperFile(ctx, dir, name, steamHelperLimit)
		if err != nil || setupDigest(data) != hashes[name] {
			return nil, errSteamHelperLocal
		}
	}
	return hashes, nil
}

func writeSteamHelper(dir *os.Root, name string, data []byte) bool {
	mode := os.FileMode(0700)
	if name == steamHelperReceipt {
		mode = 0600
	}
	f, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return false
	}
	_, writeErr := f.Write(data)
	return errors.Join(writeErr, f.Sync(), f.Close()) == nil
}

// Remove the known files only. An unexpected entry remains untouched and
// prevents removing the directory.
func removeSteamHelperSet(state *os.Root, leaf string, names []string) error {
	dir, err := openSteamHelperFolder(state, leaf)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var result error
	for _, name := range names {
		if err := dir.Remove(name); err != nil && !errors.Is(err, os.ErrNotExist) {
			result = errors.Join(result, err)
		}
	}
	if result != nil {
		return errors.Join(result, dir.Close())
	}
	if err := dir.Remove(steamHelperReceipt); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(err, dir.Close())
	}
	return errors.Join(dir.Close(), state.Remove(leaf))
}

func steamOptionsFromStateDir(dir, platform string) string {
	names := steamHelperNames(platform)
	if len(names) == 0 || !filepath.IsAbs(dir) {
		return ""
	}
	steamHelperInstallMu.Lock()
	defer steamHelperInstallMu.Unlock()
	state, err := openLocalInstallRoot(dir)
	if err != nil {
		return ""
	}
	defer state.Close()
	if hashes, err := readSteamHelperSet(context.Background(), state, steamHelperFolder, names); err != nil || hashes == nil {
		return ""
	}
	return steamOptionsFor(filepath.Join(dir, steamHelperFolder), platform)
}

func defaultStableSteamOptions() string {
	config, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return steamOptionsFromStateDir(filepath.Join(config, "PlanetCrafterPlayerSync"), runtime.GOOS)
}
