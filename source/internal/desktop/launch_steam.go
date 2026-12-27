package desktop

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"
)

type modpackLaunchCommand struct {
	executable string
	args       []string
}

func resolveModpackLaunchCommand(root, manager string) (modpackLaunchCommand, error) {
	if !supportedSteamLaunchPlatform(runtime.GOOS) || runtime.GOARCH != "amd64" {
		return modpackLaunchCommand{}, errors.New("Player Sync Steam launch requires Windows x64 or Linux x64 with Proton")
	}
	var profile, directRoot string
	assembly := filepath.Join(root, "core", "BepInEx.Preloader.dll")
	switch manager {
	case "r2modman", "thunderstore":
		var err error
		profile, assembly, err = r2modmanLaunchProfile(root)
		if err != nil {
			return modpackLaunchCommand{}, err
		}
	case "vortex", "manual", "modconfmenu":
		if !filepath.IsAbs(root) || !safeSteamLaunchArgument(root) {
			return modpackLaunchCommand{}, errors.New("Player Sync could not verify the deployed preloader. Use the selected installation's normal modded launch.")
		}
		if err := verifySteamPreloaderScoped(root, allowVortexRead(manager)); err != nil {
			return modpackLaunchCommand{}, err
		}
		directRoot = root
		if manager == "manual" && isNativeProfile(root) {
			directRoot = ""
		}
	default:
		return modpackLaunchCommand{}, errors.New("Use the selected installation's normal modded launch. The verified ModPack plan is ready to review.")
	}
	var verificationErr error
	for _, candidate := range nativeSteamRoots() {
		steamRoot, err := filepath.EvalSymlinks(candidate)
		if err != nil || !filepath.IsAbs(steamRoot) || !safeSteamLaunchArgument(steamRoot) {
			continue
		}
		command, err := verifiedSteamLaunchScoped(steamRoot, profile, assembly, directRoot, runtime.GOOS, allowVortexRead(manager))
		if err == nil {
			return command, nil
		}
		if verificationErr == nil {
			verificationErr = err
		}
	}
	if verificationErr != nil {
		return modpackLaunchCommand{}, verificationErr
	}
	return modpackLaunchCommand{}, errors.New("Player Sync could not verify this Steam and Doorstop installation. Use the selected installation's normal modded launch.")
}

func verifiedLocalPreloader(root string) bool {
	return verifySteamPreloader(root) == nil
}

func verifySteamPreloader(root string) error {
	return verifySteamPreloaderScoped(root, false)
}

func verifySteamPreloaderScoped(root string, allowVortex bool) error {
	dir, err := os.OpenRoot(root)
	if err != nil {
		return errors.New("the selected BepInEx folder could not be opened")
	}
	defer dir.Close()
	if err := verifySessionFolders(dir, "core"); err != nil {
		return errors.New("the BepInEx core folder is missing or redirected")
	}
	if err := verifySteamManagedFileScoped(dir, "core/BepInEx.Preloader.dll", allowVortex); err != nil {
		return err
	}
	return verifySteamManagedFileScoped(dir, "core/BepInEx.dll", allowVortex)
}

func r2modmanLaunchProfile(root string) (profile, assembly string, err error) {
	review := errors.New("Player Sync could not verify the selected manager profile or BepInEx preloader. Check the profile in your mod manager.")
	profilePath := filepath.Dir(root)
	profilesPath := filepath.Dir(profilePath)
	if !filepath.IsAbs(root) || !safeSteamLaunchArgument(root) ||
		!strings.EqualFold(filepath.Base(root), "BepInEx") ||
		!strings.EqualFold(filepath.Base(profilesPath), "profiles") ||
		!strings.EqualFold(filepath.Base(filepath.Dir(profilesPath)), "ThePlanetCrafter") {
		return "", "", review
	}
	profile = filepath.Base(profilePath)
	if !safeSteamLaunchArgument(profile) || strings.HasPrefix(profile, "-") {
		return "", "", review
	}
	dir, err := os.OpenRoot(profilePath)
	if err != nil {
		return "", "", review
	}
	defer dir.Close()
	if !launchRegularFile(dir, "mods.yml", false) {
		return "", "", review
	}
	if err := verifySteamPreloader(root); err != nil {
		return "", "", err
	}
	assembly = filepath.Join(root, "core", "BepInEx.Preloader.dll")
	return profile, assembly, nil
}

func safeSteamLaunchArgument(value string) bool {
	return value != "" && !strings.ContainsAny(value, "\"'`;&|<>") &&
		strings.IndexFunc(value, unicode.IsControl) == -1
}

func verifiedSteamLaunch(steamRoot, profile, assembly, directRoot, platform string) (modpackLaunchCommand, error) {
	return verifiedSteamLaunchScoped(steamRoot, profile, assembly, directRoot, platform, false)
}

func verifiedSteamLaunchScoped(steamRoot, profile, assembly, directRoot, platform string, allowVortex bool) (modpackLaunchCommand, error) {
	if !supportedSteamLaunchPlatform(platform) {
		return modpackLaunchCommand{}, errors.New("Steam launch is only supported on Windows or Linux with Proton")
	}
	steam, err := os.OpenRoot(steamRoot)
	if err != nil {
		return modpackLaunchCommand{}, errors.New("the Steam client folder could not be opened")
	}
	defer steam.Close()
	launcher := "steam.exe"
	if platform == "linux" {
		launcher = "steam.sh"
	}
	if !launchRegularFile(steam, launcher, platform == "linux") {
		return modpackLaunchCommand{}, errors.New("Steam launcher unavailable")
	}
	games, _ := steamGames(steamRoot)
	if len(games) != 1 {
		return modpackLaunchCommand{}, errors.New("this Steam client must have one verified Planet Crafter installation")
	}
	game := games[0]
	if directRoot != "" {
		deployed, err := filepath.EvalSymlinks(filepath.Join(game.dir, "BepInEx"))
		if err != nil || !sameSteamFolder(deployed, directRoot, platform) {
			return modpackLaunchCommand{}, errors.New("the selected installation is outside the Steam game directory")
		}
	}
	gameRoot, err := os.OpenRoot(game.dir)
	if err != nil {
		return modpackLaunchCommand{}, errors.New("the Steam game folder could not be opened")
	}
	defer gameRoot.Close()
	if err := verifySteamNativeFile(gameRoot, "Planet Crafter.exe", false); err != nil {
		return modpackLaunchCommand{}, err
	}
	if err := verifySteamNativeFileScoped(gameRoot, "winhttp.dll", true, allowVortex); err != nil {
		return modpackLaunchCommand{}, err
	}
	preloaderRoot := filepath.Dir(filepath.Dir(assembly))
	if !filepath.IsAbs(assembly) || !safeSteamLaunchArgument(assembly) ||
		!sameSteamFolder(assembly, filepath.Join(preloaderRoot, "core", "BepInEx.Preloader.dll"), platform) ||
		directRoot != "" && !sameSteamFolder(directRoot, preloaderRoot, platform) {
		return modpackLaunchCommand{}, errors.New("the selected BepInEx preloader path could not be verified")
	}
	if err := verifySteamPreloaderScoped(preloaderRoot, allowVortex); err != nil {
		return modpackLaunchCommand{}, err
	}
	config, err := readSteamDoorstopConfig(gameRoot, allowVortex)
	if err != nil {
		return modpackLaunchCommand{}, err
	}
	if !doorstopGeneralConfigured(string(bytes.TrimPrefix(config, []byte{0xef, 0xbb, 0xbf}))) {
		return modpackLaunchCommand{}, errors.New("doorstop_config.ini must specify enabled and target_assembly in [General]")
	}
	if platform == "linux" {
		library, err := os.OpenRoot(game.library)
		if err != nil {
			return modpackLaunchCommand{}, errors.New("the Proton Steam library could not be opened")
		}
		defer library.Close()
		if !protonDoorstopConfigured(library) {
			return modpackLaunchCommand{}, errors.New("Proton Doorstop configuration unavailable")
		}
	}
	return makeModpackLaunchCommand(filepath.Join(steamRoot, launcher), profile, assembly, platform), nil
}

func readSteamDoorstopConfig(gameRoot *os.Root, allowVortex bool) ([]byte, error) {
	const name = "doorstop_config.ini"
	if allowVortex {
		if info, err := gameRoot.Lstat(name); err == nil && vortexFileSymlink(info) {
			raw, err := readVerifiedVortexBootstrap(gameRoot, name, 128<<10)
			if err != nil {
				return nil, errors.Join(errors.New("doorstop_config.ini has an unverified Vortex link; deploy the mod again in Vortex"), errVortexLink)
			}
			return raw, nil
		}
	}
	raw, present, err := readF7File(gameRoot, name, 128<<10)
	if err != nil || !present {
		return nil, errors.New("doorstop_config.ini is missing, redirected or unreadable")
	}
	return raw, nil
}

func supportedSteamLaunchPlatform(platform string) bool {
	return platform == "linux" || platform == "windows"
}

func sameSteamFolder(a, b, platform string) bool {
	if platform == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func launchRegularFile(dir *os.Root, path string, executable bool) bool {
	info, err := dir.Lstat(path)
	return err == nil && info.Mode().IsRegular() && !bridgeReparse(info) &&
		info.Size() > 0 && (!executable || info.Mode().Perm()&0111 != 0)
}

func doorstopGeneralConfigured(config string) bool {
	general := false
	enabled, target := false, false
	for _, line := range strings.Split(config, "\n") {
		line = strings.TrimSpace(strings.ToLower(line))
		if strings.HasPrefix(line, "[") {
			general = line == "[general]"
			continue
		}
		if !general {
			continue
		}
		key, value, found := strings.Cut(line, "=")
		if found && strings.TrimSpace(value) != "" {
			switch strings.TrimSpace(key) {
			case "enabled":
				enabled = true
			case "target_assembly":
				target = true
			}
		}
	}
	return enabled && target
}

func protonDoorstopConfigured(steam *os.Root) bool {
	const prefix = "steamapps/compatdata/" + planetCrafterAppID + "/pfx/"
	link, err := steam.Readlink(prefix + "dosdevices/z:")
	if err != nil || link != "/" {
		return false
	}
	reg, present, err := readF7File(steam, prefix+"user.reg", 8<<20)
	if err != nil || !present {
		return false
	}
	return protonWinHTTPOverride(string(reg))
}

func protonWinHTTPOverride(config string) bool {
	section := ""
	gameOverride := ""
	defaultOverride := ""
	for _, line := range strings.Split(config, "\n") {
		line = strings.TrimSpace(strings.ToLower(line))
		if strings.HasPrefix(line, "[") {
			section, _, _ = strings.Cut(line, "]")
			continue
		}
		value, found := strings.CutPrefix(line, `"winhttp"=`)
		if !found {
			continue
		}
		switch section {
		case `[software\\wine\\dlloverrides`:
			defaultOverride = value
		case `[software\\wine\\appdefaults\\planet crafter.exe\\dlloverrides`:
			gameOverride = value
		}
	}
	override := gameOverride
	if override == "" {
		override = defaultOverride
	}
	return override == `"native,builtin"` || override == `"native"`
}

func steamDoorstopAssembly(assembly, platform string) string {
	if platform == "linux" {
		return "Z:" + filepath.ToSlash(assembly)
	}
	return assembly
}

func makeModpackLaunchCommand(executable, profile, assembly, platform string) modpackLaunchCommand {
	assembly = steamDoorstopAssembly(assembly, platform)
	command := modpackLaunchCommand{executable, []string{
		"-applaunch", planetCrafterAppID, "--doorstop-enabled", "true", "--doorstop-target-assembly", assembly,
	}}
	if platform == "linux" && profile != "" {
		command.args = append(command.args, "--r2profile", profile)
	}
	return command
}

func startModpackLaunch(command modpackLaunchCommand, exited func(error)) error {
	cmd := exec.Command(command.executable, command.args...)
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { exited(cmd.Wait()) }()
	return nil
}
