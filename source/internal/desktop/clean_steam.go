package desktop

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Discovery is read-only. The initialization worker owns process checks and
// launch dispatch and records its result through the existing monitor status.
func discoverInstalledSteamGame(ctx context.Context, requestedGame string) (steamGame, error) {
	game, _, err := findInstalledSteamGame(ctx, nativeSteamRoots(), requestedGame, runtime.GOOS)
	return game, err
}

func discoverCleanSteamLaunch(ctx context.Context, requestedGame string) (steamGame, modpackLaunchCommand, error) {
	game, launcher, err := findInstalledSteamGame(ctx, nativeSteamRoots(), requestedGame, runtime.GOOS)
	if err != nil {
		return steamGame{}, modpackLaunchCommand{}, err
	}
	if err := verifyVanillaSteamGame(ctx, game, filepath.Dir(launcher)); err != nil {
		return steamGame{}, modpackLaunchCommand{}, err
	}
	return game, modpackLaunchCommand{launcher, []string{"-applaunch", planetCrafterAppID}}, nil
}

func findInstalledSteamGame(ctx context.Context, roots []string, requested, platform string) (steamGame, string, error) {
	launcherName := "steam.exe"
	if platform == "linux" {
		launcherName = "steam.sh"
	}
	if !supportedSteamLaunchPlatform(platform) || runtime.GOARCH != "amd64" {
		return steamGame{}, "", errors.New("Player Sync requires native Steam on Windows x64 or Linux x64 with Proton.")
	}
	if requested != "" {
		resolved, err := filepath.EvalSymlinks(requested)
		if err != nil || !filepath.IsAbs(resolved) {
			return steamGame{}, "", errors.New("The selected Steam game folder could not be verified.")
		}
		requested = resolved
	}

	seen := make(map[string]bool)
	var game steamGame
	var launcher string
	for _, candidate := range roots {
		if err := ctx.Err(); err != nil {
			return steamGame{}, "", err
		}
		root, err := filepath.EvalSymlinks(candidate)
		if err != nil || !filepath.IsAbs(root) || !safeSteamLaunchArgument(root) || seen[steamPathKey(root)] {
			continue
		}
		seen[steamPathKey(root)] = true
		client, err := os.OpenRoot(root)
		if err != nil {
			continue
		}
		launcherOK := launchRegularFile(client, launcherName, platform == "linux")
		client.Close()
		if !launcherOK {
			continue
		}
		games, _ := steamGames(root)
		for _, installed := range games {
			if !safeSteamLaunchArgument(installed.dir) ||
				(requested != "" && !sameSteamFolder(requested, installed.dir, platform)) {
				continue
			}
			if launcher != "" {
				return steamGame{}, "", errors.New("Multiple Steam installations match. Choose one verified Planet Crafter installation.")
			}
			game, launcher = installed, filepath.Join(root, launcherName)
		}
	}
	if launcher == "" {
		return steamGame{}, "", errors.New("Player Sync could not find an installed copy of Planet Crafter in native Steam.")
	}
	if err := verifyProvisionGameBinary(game.dir); err != nil {
		return steamGame{}, "", err
	}
	return game, launcher, ctx.Err()
}

func verifyVanillaSteamGame(ctx context.Context, game steamGame, steamRoot string) error {
	if !cleanProvisionGame(game.dir) {
		return errors.New("Steam's Planet Crafter folder has mod loader or deployment files. Use the managed launch or remove the deployment through its manager.")
	}
	root, err := openLocalInstallRoot(game.dir)
	if err != nil {
		return errors.New("The Steam game folder could not be checked for mods.")
	}
	defer root.Close()
	entries, err := readSteamLaunchDirectory(root, ".", 256)
	if err != nil {
		return errors.New("The Steam game folder could not be checked for mods.")
	}
	for _, entry := range entries {
		if vanillaModMarker(entry.Name()) {
			return errors.New("Steam's Planet Crafter folder contains a mod loader, plugin folder or proxy DLL. Use an unmodified installation for unmodded play.")
		}
	}
	if err := verifyVanillaSteamOptions(ctx, steamRoot); err != nil {
		return err
	}
	return ctx.Err()
}

func vanillaModMarker(name string) bool {
	switch strings.ToLower(name) {
	case "bepinex", "doorstop_config.ini", ".doorstop_version", "winhttp.dll",
		"melonloader", "mods", "plugins", "modloader", "reshade-shaders", "ue4ss",
		"dxgi.dll", "d3d11.dll", "d3d12.dll", "dinput8.dll", "version.dll", "winmm.dll",
		"xinput1_3.dll", "xinput1_4.dll", "doorstop_libs", "run_bepinex.sh":
		return true
	default:
		return false
	}
}

func readSteamLaunchDirectory(root *os.Root, path string, limit int) ([]os.DirEntry, error) {
	dir, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(limit + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(entries) > limit {
		return nil, errors.New("Steam directory has too many entries to verify.")
	}
	return entries, nil
}

func verifyVanillaSteamOptions(ctx context.Context, steamRoot string) error {
	unavailable := errors.New("Player Sync could not verify Steam's Planet Crafter launch options.")
	root, err := os.OpenRoot(steamRoot)
	if err != nil {
		return unavailable
	}
	defer root.Close()
	if err := configDirectory(root, "userdata"); err != nil {
		return unavailable
	}
	accounts, err := readSteamLaunchDirectory(root, "userdata", 256)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return unavailable
	}
	active, connectedID := "", ""
	client, connected := steamPresenceClient()
	if connected && sameSteamFolder(client.root, steamRoot, runtime.GOOS) {
		connectedID = readSteamConnectedAccount(client, time.Now())
		id, err := strconv.ParseUint(connectedID, 10, 64)
		if err == nil && id > steamID64Individual {
			active = strconv.FormatUint(id-steamID64Individual, 10)
		}
	}
	bundled, stable := installedSteamOptions(), defaultStableSteamOptions()
	for _, account := range accounts {
		if err := ctx.Err(); err != nil {
			return err
		}
		id, err := strconv.ParseUint(account.Name(), 10, 32)
		if err != nil || id == 0 || strconv.FormatUint(id, 10) != account.Name() {
			continue
		}
		if active != "" && account.Name() != active {
			continue
		}
		base := filepath.Join("userdata", account.Name())
		if configDirectory(root, base) != nil || configDirectory(root, filepath.Join(base, "config")) != nil {
			return unavailable
		}
		raw, present, err := readF7File(root, filepath.Join(base, "config", "localconfig.vdf"), 8<<20)
		if err != nil {
			return unavailable
		}
		if !present {
			continue
		}
		custom, valid := steamHasOtherOptions(string(raw), bundled, stable)
		if !valid {
			return unavailable
		}
		if custom {
			return errors.New("Clear Planet Crafter's custom launch options in Steam before starting an unmodded session.")
		}
	}
	if active != "" {
		after, ok := steamPresenceClient()
		if !ok || after != client || readSteamConnectedAccount(after, time.Now()) != connectedID {
			return unavailable
		}
	}
	return ctx.Err()
}

func steamHasPlanetCrafterOptions(raw string) (custom bool, valid bool) {
	return steamHasOtherOptions(raw, installedSteamOptions(), defaultStableSteamOptions())
}

func steamHasOtherOptions(raw string, owned ...string) (custom bool, valid bool) {
	vdf := steamVDF(strings.TrimPrefix(raw, "\uFEFF"))
	if name := vdf.next(); name.kind != 's' || !strings.EqualFold(name.value, "UserLocalConfigStore") || vdf.next().kind != '{' {
		return false, false
	}
	app := []string{"software", "valve", "steam", "apps", planetCrafterAppID}
	var folders []string
	for {
		key := vdf.next()
		if key.kind == '}' {
			if len(folders) == 0 {
				return custom, vdf.next().kind == 0
			}
			folders = folders[:len(folders)-1]
			continue
		}
		if key.kind != 's' {
			return false, false
		}
		value := vdf.next()
		isOptions := slices.Equal(folders, app) && strings.EqualFold(key.value, "LaunchOptions")
		switch value.kind {
		case '{':
			if len(folders) >= 32 || isOptions {
				return false, false
			}
			folders = append(folders, strings.ToLower(key.value))
		case 's':
			custom = custom || (isOptions && strings.TrimSpace(value.value) != "" && !slices.Contains(owned, value.value))
		default:
			return false, false
		}
	}
}
