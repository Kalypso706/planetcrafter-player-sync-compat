package desktop

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode/utf8"
)

const r2ThunderstoreOverwolfOrigin = "overwolf-extension_ahpflogoookodlegojjphcjpjaejgghjnfcdjdmi_0.indexeddb.leveldb"

type r2ManagerLocation struct {
	db, data string
}

func discoverR2SelectionLocations(manager, config string) []r2ManagerLocation {
	switch manager {
	case "r2modman":
		if runtime.GOOS != "linux" && runtime.GOOS != "windows" {
			return nil
		}
		location := func(config string) r2ManagerLocation {
			return r2ManagerLocation{
				filepath.Join(config, "r2modman", "IndexedDB", "file__0.indexeddb.leveldb"),
				filepath.Join(config, "r2modmanPlus-local"),
			}
		}
		locations := []r2ManagerLocation{location(config)}
		if runtime.GOOS == "linux" {
			home, err := os.UserHomeDir()
			if err == nil && filepath.IsAbs(home) {
				flatpak := location(filepath.Join(home, ".var", "app", "io.github.ebkr.r2modman", "config"))
				if flatpak != locations[0] {
					locations = append(locations, flatpak)
				}
			}
		}
		return locations
	case "thunderstore":
		// Confirmed origin and data layout for Thunderstore Mod Manager 1.128.0
		// on Overwolf. Its LevelDB leaf is scoped to the Thunderstore extension.
		local := os.Getenv("LOCALAPPDATA")
		if runtime.GOOS != "windows" || !filepath.IsAbs(local) {
			return nil
		}
		return []r2ManagerLocation{{
			filepath.Join(local, "Overwolf", "CefBrowserCache", "Default", "IndexedDB", r2ThunderstoreOverwolfOrigin),
			filepath.Join(config, "Thunderstore Mod Manager", "DataFolder"),
		}}
	default:
		return nil
	}
}

func readR2ManagerSelection(ctx context.Context, hint, manager string) (managerSelection, error) {
	config, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(config) || !safeSteamLaunchArgument(config) {
		return managerSelection{}, errors.New("Player Sync could not locate the mod manager settings folder.")
	}
	locations := discoverR2SelectionLocations(manager, config)
	if len(locations) == 0 {
		return managerSelection{}, errors.New("Player Sync cannot read profile selection for this mod manager on this platform.")
	}
	return readR2ManagerSelectionAt(ctx, hint, manager, locations)
}

func readR2ManagerSelectionAt(ctx context.Context, hint, manager string, locations []r2ManagerLocation) (managerSelection, error) {
	var active r2ManagerLocation
	empty := true
	for _, location := range locations {
		info, err := os.Lstat(location.db)
		if errors.Is(err, fs.ErrNotExist) {
			empty = empty && r2NoProfiles(location.data)
			continue
		}
		if err != nil || !info.IsDir() || bridgeReparse(info) {
			return managerSelection{}, errors.New("Player Sync could not open the mod manager's profile selection.")
		}
		if active.db != "" {
			return managerSelection{}, errors.New("More than one mod manager installation has saved profile selections. Player Sync cannot tell which one you're using.")
		}
		active = location
	}
	if active.db == "" {
		if hint == "" && empty && manager == "r2modman" {
			return managerSelection{}, errManagerSelectionEmpty
		}
		return managerSelection{}, errors.New("Open The Planet Crafter in your mod manager and select the profile you want to use.")
	}
	state, err := readR2ProfileState(ctx, active.db)
	if err != nil {
		if errors.Is(err, errR2SelectionMoving) {
			return managerSelection{}, errR2SelectionMoving
		}
		return managerSelection{}, errors.New("Player Sync could not verify the selected profile from the mod manager's settings.")
	}
	if state.DataDir != "" {
		active.data = filepath.Clean(state.DataDir)
	}
	if state.Profile == "" && r2NoProfiles(active.data) {
		return managerSelection{}, errManagerSelectionEmpty
	}
	if state.Game != r2PlanetCrafterGame || !r2ValidProfileFolder(state.Profile) {
		return managerSelection{}, errors.New("Open The Planet Crafter in your mod manager and select the profile you want to use.")
	}
	target := filepath.Join(active.data, r2PlanetCrafterGame, "profiles", state.Profile, "BepInEx")
	selection := managerSelection{Manager: manager, Name: state.Profile, Status: managerSelectionDeploying}
	root, _, err := hostR2CanonicalRoot(target)
	if err != nil {
		selection.Message = "The selected profile needs BepInEx and the Player Sync game mod before it can start."
		return selection, nil
	}
	selection.Root = root
	profile, err := hostR2ReadProfile(ctx, root, manager)
	if err != nil {
		selection.Message = "Finish any mod changes in the selected profile and make sure BepInEx and the Player Sync game mod are installed."
		return selection, nil
	}
	current, err := readR2ProfileState(ctx, active.db)
	if err != nil || current != state || ctx.Err() != nil {
		return managerSelection{}, errR2SelectionMoving
	}
	selection.Status = managerSelectionReady
	selection.Selection = r2ManagerSelectionToken(active.db, selection, profile.metadata)
	return selection, nil
}

func r2ManagerSelectionToken(database string, selection managerSelection, metadata string) string {
	return syncDigest([]byte(strings.Join([]string{
		"playersync/manager-selection/r2/v1", selection.Manager, database, selection.Root, selection.Name, metadata,
	}, "\x00")))
}

func r2ValidProfileFolder(name string) bool {
	return utf8.ValidString(name) && len(name) <= 240 && name == strings.TrimSpace(name) &&
		name != "." && !strings.HasSuffix(name, ".") && !strings.ContainsAny(name, "\\/:*?") &&
		safeSteamLaunchArgument(name)
}

func r2NoProfiles(base string) bool {
	if !filepath.IsAbs(base) || !vortexLocalVolume(base) {
		return false
	}
	// Require proof that the ordinary path is empty even if its last
	// component has not been created. An inaccessible or redirected path
	// must not lead the caller to prepare a startup profile.
	dir, err := openVortexAbsoluteDirectory(filepath.Join(base, r2PlanetCrafterGame, "profiles"))
	if err == nil {
		defer dir.Close()
		f, err := dir.Open(".")
		if err != nil {
			return false
		}
		defer f.Close()
		names, err := f.Readdirnames(1)
		return len(names) == 0 && errors.Is(err, io.EOF)
	}
	for p := filepath.Join(base, r2PlanetCrafterGame, "profiles"); ; p = filepath.Dir(p) {
		info, err := os.Lstat(p)
		if err == nil {
			if !info.IsDir() || bridgeReparse(info) || p == filepath.Join(base, r2PlanetCrafterGame, "profiles") {
				return false
			}
			ancestor, err := openVortexAbsoluteDirectory(p)
			if err != nil {
				return false
			}
			ancestor.Close()
			return true
		}
		if !errors.Is(err, fs.ErrNotExist) || p == filepath.Dir(p) {
			return false
		}
	}
}
