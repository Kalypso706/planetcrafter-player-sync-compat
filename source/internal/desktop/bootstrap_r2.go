package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// Local packages use r2modman's native import records. Keep their names
// separate from online Thunderstore packages and from user imports.
type r2BootstrapRecord struct {
	ManifestVersion      int                `json:"manifestVersion" yaml:"manifestVersion"`
	Name                 string             `json:"name" yaml:"name"`
	Author               string             `json:"authorName" yaml:"authorName"`
	WebsiteURL           string             `json:"websiteUrl" yaml:"websiteUrl"`
	DisplayName          string             `json:"displayName" yaml:"displayName"`
	Description          string             `json:"description" yaml:"description"`
	GameVersion          string             `json:"gameVersion" yaml:"gameVersion"`
	NetworkMode          string             `json:"networkMode" yaml:"networkMode"`
	PackageType          string             `json:"packageType" yaml:"packageType"`
	InstallMode          string             `json:"installMode" yaml:"installMode"`
	Version              r2BootstrapVersion `json:"versionNumber" yaml:"versionNumber"`
	Enabled              bool               `json:"enabled" yaml:"enabled"`
	OnlineSource         bool               `json:"onlineSource" yaml:"onlineSource"`
	Loaders              []string           `json:"loaders" yaml:"loaders"`
	Dependencies         []string           `json:"dependencies" yaml:"dependencies"`
	Incompatibilities    []string           `json:"incompatibilities" yaml:"incompatibilities"`
	OptionalDependencies []string           `json:"optionalDependencies" yaml:"optionalDependencies"`
}

type r2BootstrapVersion struct {
	Major int `json:"major" yaml:"major"`
	Minor int `json:"minor" yaml:"minor"`
	Patch int `json:"patch" yaml:"patch"`
}

type r2BootstrapPlan struct {
	profile string
	files   map[string][]byte
	loader  map[string][]byte
	records []r2BootstrapRecord
	observe func(name, level, description string)
}

func bootstrapR2Profile(ctx context.Context, game steamGame, manager string, sources dependencySources) (string, error) {
	if err := verifyProvisionGameBinary(game.dir); err != nil {
		return "", err
	}
	if runtime.GOOS == "linux" {
		library, err := os.OpenRoot(game.library)
		if err != nil {
			return "", errors.New("The Proton Steam library could not be opened.")
		}
		configured := protonDoorstopConfigured(library)
		library.Close()
		if !configured {
			return "", errors.New("The Planet Crafter Proton prefix does not have its winhttp override. Launch the modded game once through the manager to initialize Proton.")
		}
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return "", errors.New("The mod manager settings directory is unavailable.")
	}
	directory, err := r2BootstrapDataDirectory(manager, config)
	if err != nil {
		return "", err
	}

	plan := r2BootstrapPlan{
		profile: "profiles/PlayerSync Startup " + DesktopVersion,
		files:   make(map[string][]byte),
		loader:  make(map[string][]byte),
		observe: sources.note,
	}
	for _, id := range provisionIDs {
		release, err := sources.ResolveForBootstrap(ctx, id)
		if err != nil {
			return "", fmt.Errorf("The manager profile could not resolve %s: %w", id, err)
		}
		raw, err := sources.Download(ctx, release)
		if err != nil {
			return "", fmt.Errorf("The manager profile could not download %s: %w", id, err)
		}
		files, err := unpackProvisionRelease(release, raw)
		if err != nil {
			return "", fmt.Errorf("The manager profile could not verify %s: %w", id, err)
		}
		if err := plan.add(release, files); err != nil {
			return "", err
		}
	}
	return installR2Bootstrap(ctx, game, config, directory, manager, plan, func(ctx context.Context) error {
		if open, err := hostR2ManagerRunning(ctx, manager); err != nil || open {
			if manager == "thunderstore" {
				return errors.New("Exit Thunderstore Mod Manager and Overwolf from the system tray before PlayerSync prepares the startup profile.")
			}
			return errors.New("Close the mod manager before PlayerSync creates its startup profile.")
		}
		ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		if open, err := gameRunning(ctx); err != nil || open {
			return errors.New("Close Planet Crafter before PlayerSync prepares the startup profile.")
		}
		return ctx.Err()
	})
}

func r2BootstrapDataDirectory(manager, config string) (string, error) {
	if !filepath.IsAbs(config) || !safeSteamLaunchArgument(config) {
		return "", errors.New("The mod manager data directory could not be verified.")
	}
	switch manager {
	case "r2modman":
		return filepath.Join(config, "r2modmanPlus-local", "ThePlanetCrafter"), nil
	case "thunderstore":
		return filepath.Join(config, "Thunderstore Mod Manager", "DataFolder", "ThePlanetCrafter"), nil
	default:
		return "", errors.New("The selected manager does not use r2modman profiles.")
	}
}

func (p *r2BootstrapPlan) add(release dependencyRelease, files map[string][]byte) error {
	var label string
	switch release.ID {
	case dependencyBepInEx:
		label = "BepInEx"
	case dependencyModConfMenu:
		label = "ModConfMenu"
	case dependencyBridge:
		label = "Bridge"
	default:
		return errors.New("The startup profile encountered an unsupported dependency.")
	}
	version, ok := dependencyVersion(release.Version)
	if !ok || !modpackSHA256Pattern.MatchString(release.SHA256) ||
		len(version) > 3 && (version[2] > 9999 || version[3] > 99) {
		return errors.New("The mod manager could not represent a dependency version.")
	}
	numbers := [3]int{}
	copy(numbers[:], version)
	if len(version) == 4 {
		// Thunderstore package versions have three components. Represent the
		// four-part BepInEx v5 upstream version as the manager's pack does.
		numbers[2] = version[2]*100 + version[3]
	}
	versionValue := fmt.Sprintf("%d.%d.%d", numbers[0], numbers[1], numbers[2])
	shortName := label + "_" + release.SHA256[:12]
	record := r2BootstrapRecord{
		ManifestVersion: 1, Name: "PlayerSync-" + shortName, Author: "PlayerSync", DisplayName: label,
		Description: "Verified dependency for PlayerSync startup (" + release.Version + ")",
		Version:     r2BootstrapVersion{Major: numbers[0], Minor: numbers[1], Patch: numbers[2]},
		Enabled:     true, GameVersion: "0", NetworkMode: "both", PackageType: "other",
		Loaders: []string{}, Dependencies: []string{}, Incompatibilities: []string{}, OptionalDependencies: []string{},
	}
	cache := path.Join("cache", record.Name, versionValue)
	recordBytes, err := json.Marshal(record)
	if err != nil {
		return err
	}
	manifest, err := json.Marshal(map[string]any{
		"name": shortName, "version_number": versionValue, "website_url": "",
		"description": record.Description, "dependencies": record.Dependencies,
	})
	if err != nil {
		return err
	}
	p.files[path.Join(cache, "manifest.json")] = manifest
	p.files[path.Join(cache, "mm_v2_manifest.json")] = recordBytes
	p.files[path.Join(p.profile, "BepInEx/plugins", record.Name, "mm_v2_manifest.json")] = recordBytes
	for member, data := range files {
		deployed := member
		if leaf, plugin := strings.CutPrefix(member, "BepInEx/plugins/"); plugin {
			// Preserve the associated sidecar files next to their DLLs.
			leaf = strings.TrimPrefix(leaf, "ModConfMenu/")
			if release.ID == dependencyBridge {
				leaf = bridgeDLL
			}
			deployed = path.Join("BepInEx/plugins", record.Name, leaf)
		}
		for _, dest := range []string{path.Join(p.profile, deployed), path.Join(cache, member)} {
			if previous, exists := p.files[dest]; exists && !bytes.Equal(previous, data) {
				return errors.New("The startup dependencies contain conflicting manager destinations.")
			}
			p.files[dest] = data
		}
		if release.ID == dependencyBepInEx && (member == "winhttp.dll" || member == steamDoorstopName || member == ".doorstop_version") {
			p.loader[member] = data
		}
	}
	p.records = append(p.records, record)
	return nil
}

func installR2Bootstrap(ctx context.Context, game steamGame, configPath, directory, manager string, plan r2BootstrapPlan, checkIdle func(context.Context) error) (_ string, result error) {
	if err := checkIdle(ctx); err != nil {
		return "", err
	}
	config, err := openVortexAbsoluteDirectory(configPath)
	if err != nil {
		return "", errors.New("The mod manager settings folder is missing or redirected.")
	}
	defer config.Close()
	gameRoot, err := openLocalInstallRoot(game.dir)
	if err != nil {
		return "", err
	}
	defer gameRoot.Close()
	relative, err := filepath.Rel(configPath, directory)
	if err != nil || !filepath.IsLocal(relative) {
		return "", errors.New("The manager data directory is outside its settings folder.")
	}
	base := filepath.ToSlash(relative)
	profile := path.Join(base, plan.profile)
	root := filepath.Join(directory, filepath.FromSlash(plan.profile), "BepInEx")
	reuseLoader, err := verifyR2BootstrapLoader(ctx, gameRoot, plan.loader)
	if err != nil {
		if plan.observe != nil {
			plan.observe("Manager startup loader rejected", "warn", err.Error())
		}
		return "", err
	}
	if _, err := config.Lstat(profile); err == nil {
		if !reuseLoader {
			return "", errors.New("The existing startup profile is missing its verified Steam loader.")
		}
		if err := verifyR2BootstrapRetry(ctx, config, base, plan, root, manager); err != nil {
			if plan.observe != nil {
				plan.observe("Manager startup profile retry rejected", "warn", err.Error())
			}
			return "", err
		}
		if err := checkIdle(ctx); err != nil {
			return "", err
		}
		if present, err := verifyR2BootstrapLoader(ctx, gameRoot, plan.loader); err != nil || !present {
			conflict := errors.New("The Steam loader changed during startup profile verification.")
			if plan.observe != nil {
				plan.observe("Manager startup loader changed", "warn", conflict.Error())
			}
			return "", conflict
		}
		if plan.observe != nil {
			plan.observe("Manager startup profile verified again", "info", "The existing startup profile and enabled packages passed verification.")
		}
		return root, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	records, err := yaml.Marshal(plan.records)
	if err != nil {
		return "", err
	}
	var managerFiles, loaderFiles []hostR2Applied
	var created []hostR2CreatedDir
	defer func() {
		if result != nil {
			result = errors.Join(result,
				rollbackHostR2Repairs(gameRoot, loaderFiles, nil),
				rollbackHostR2Repairs(config, managerFiles, created))
		}
	}()
	if err := ensureHostR2Parents(config, path.Dir(profile), &created); err != nil {
		return "", err
	}
	if err := config.Mkdir(profile, 0700); err != nil {
		return "", errors.New("A startup profile already uses this name. Select the existing profile in Game setup.")
	}
	info, err := config.Lstat(profile)
	if err != nil || bridgeReparse(info) || !info.IsDir() {
		return "", errors.New("The new manager profile changed during preparation.")
	}
	created = append(created, hostR2CreatedDir{path: profile, info: info})

	for _, name := range slices.Sorted(maps.Keys(plan.files)) {
		dest := path.Join(base, name)
		if err := ensureHostR2Parents(config, path.Dir(dest), &created); err != nil {
			return "", err
		}
		allowSame := !strings.HasPrefix(name, plan.profile+"/")
		if err := publishR2BootstrapFile(ctx, config, dest, plan.files[name], allowSame, &managerFiles); err != nil {
			return "", err
		}
	}
	if err := checkIdle(ctx); err != nil {
		return "", err
	}
	if current, err := verifyR2BootstrapLoader(ctx, gameRoot, plan.loader); err != nil || current != reuseLoader {
		conflict := errors.New("The Steam loader changed during startup profile preparation.")
		if plan.observe != nil {
			plan.observe("Manager startup loader changed", "warn", conflict.Error())
		}
		return "", conflict
	}
	if !reuseLoader {
		for _, name := range slices.Sorted(maps.Keys(plan.loader)) {
			if err := publishR2BootstrapFile(ctx, gameRoot, name, plan.loader[name], false, &loaderFiles); err != nil {
				return "", err
			}
		}
	}
	if err := checkIdle(ctx); err != nil {
		return "", err
	}
	if err := publishR2BootstrapFile(ctx, config, path.Join(profile, "mods.yml"), records, false, &managerFiles); err != nil {
		return "", err
	}

	if err := verifyR2BootstrapProfile(ctx, root, manager); err != nil {
		return "", err
	}
	if present, err := verifyR2BootstrapLoader(ctx, gameRoot, plan.loader); err != nil || !present {
		conflict := errors.New("The Steam loader failed verification after startup profile preparation.")
		if plan.observe != nil {
			plan.observe("Manager startup loader changed", "warn", conflict.Error())
		}
		return "", conflict
	}
	if reuseLoader && plan.observe != nil {
		plan.observe("Manager startup loader reused", "info", "The shared game loader matched all verified BepInEx loader files.")
	}
	return root, nil
}

// The Steam game directory may already have the shared Doorstop files from
// another r2-family profile. These are independent of each profile's core
// and plugins. Reuse a complete exact match, without adopting its ownership.
func verifyR2BootstrapLoader(ctx context.Context, root *os.Root, loader map[string][]byte) (bool, error) {
	conflict := errors.New("The Steam game has an incomplete, changed or managed loader. Review the existing deployment before initializing a startup profile.")
	if len(loader) != 3 || len(loader["winhttp.dll"]) == 0 ||
		len(loader[steamDoorstopName]) == 0 || len(loader[".doorstop_version"]) == 0 {
		return false, errors.New("The startup profile did not include all verified Doorstop files.")
	}
	if excludedProvisionGame(root.Name()) {
		return false, conflict
	}
	entries, err := readSteamLaunchDirectory(root, ".", 256)
	if err != nil {
		return false, conflict
	}
	for _, entry := range entries {
		if _, expected := loader[entry.Name()]; !expected &&
			(vanillaModMarker(entry.Name()) || vortexManifestName(entry.Name())) {
			return false, conflict
		}
	}
	matches := 0
	for name, data := range loader {
		current, found, err := readProvisionFile(ctx, root, name)
		if err != nil || found && !bytes.Equal(current, data) {
			return false, conflict
		}
		if found {
			matches++
		}
	}
	if matches != 0 && matches != len(loader) {
		return false, conflict
	}
	return matches == len(loader), nil
}

func verifyR2BootstrapProfile(ctx context.Context, root, manager string) error {
	if _, err := hostR2ReadProfile(ctx, root, manager); err != nil {
		return err
	}
	_, _, err := r2modmanLaunchProfile(root)
	return err
}

// Reuse a completed bootstrap, including profiles subsequently edited by the
// manager. Original dependency files and the loader must still match exactly.
func verifyR2BootstrapRetry(ctx context.Context, config *os.Root, base string, plan r2BootstrapPlan, root, manager string) error {
	conflict := errors.New("The existing startup profile differs from its verified dependency set. Review it in Game setup.")
	profile, err := hostR2ReadProfile(ctx, root, manager)
	if err != nil {
		return err
	}
	installed := make(map[string]hostR2Package, len(profile.packages))
	for _, record := range profile.packages {
		installed[record.Name] = record
	}
	original := make(map[string]bool, len(plan.records))
	for _, expected := range plan.records {
		current := installed[expected.Name]
		version := hostR2PackageVersion(expected.Version)
		if !current.nativeImport() || *current.Version != version {
			return conflict
		}
		original[expected.Name] = true
	}
	for name, data := range plan.files {
		current, found, err := readProvisionFile(ctx, config, path.Join(base, name))
		if err != nil || !found || !bytes.Equal(current, data) {
			return conflict
		}
	}
	if err := verifyR2BootstrapAddedFiles(ctx, config, base, plan, installed, original, profile.statePresent); err != nil {
		return err
	}
	inventory, err := scanModpackWithLinks(root, nil, false)
	if err != nil || inventory.incomplete || len(inventory.warnings) != 0 {
		return errors.New("The existing startup profile contains an unreadable or ambiguous plugin.")
	}
	next := inventoryPackRows(inventory)
	var previous []packItem
	for _, item := range next {
		if _, verified := plan.files[path.Join(plan.profile, "BepInEx", inventory.files[item.ID].path)]; verified {
			previous = append(previous, item)
		}
	}
	state := initializedDeployment{metadata: profile.metadata}
	if err := attestInitializedManagerFiles(ctx, root, manager, initializedManagerProfile{}, state, previous, next, inventory); err != nil {
		return err
	}
	current, err := hostR2ReadProfile(ctx, root, manager)
	if err != nil || !os.SameFile(current.identity, profile.identity) || current.metadata != profile.metadata {
		return errors.New("The mod manager changed the startup profile during verification.")
	}
	_, _, err = r2modmanLaunchProfile(root)
	return err
}

// The profile's plugin tree may contain metadata and sidecars alongside DLLs.
// Verify additions against the declaring package's version cache as well.
func verifyR2BootstrapAddedFiles(ctx context.Context, config *os.Root, base string, plan r2BootstrapPlan, installed map[string]hostR2Package, original map[string]bool, statePresent bool) error {
	pluginTree := path.Join(plan.profile, "BepInEx/plugins")
	deployed := path.Join(base, pluginTree)
	conflict := errors.New("The existing startup profile contains files outside the enabled manager packages. Review it in Game setup.")
	objects, total := 0, 0
	return fs.WalkDir(config.FS(), deployed, func(name string, entry fs.DirEntry, walkErr error) error {
		objects++
		if walkErr != nil || objects > 12000 {
			return conflict
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := entry.Info()
		if err != nil || bridgeReparse(info) {
			return conflict
		}
		if entry.IsDir() {
			return nil
		}
		if _, verified := plan.files[strings.TrimPrefix(name, base+"/")]; verified {
			return nil
		}
		pkgName, rel, ok := strings.Cut(strings.TrimPrefix(name, deployed+"/"), "/")
		pkg := installed[pkgName]
		native := pkg.nativeImport()
		if !ok || original[pkgName] || !pkg.Enabled ||
			(!native && (!statePresent || pkg.InstallMode == nil || *pkg.InstallMode != "managed")) {
			return conflict
		}
		version := fmt.Sprintf("%d.%d.%d", pkg.Version.Major, pkg.Version.Minor, pkg.Version.Patch)
		cache := path.Join(base, "cache", pkg.Name, version)
		if native && rel == "mm_v2_manifest.json" {
			_, cacheErr := readHostR2NativeAttestation(ctx, config, path.Join(cache, rel), pkg)
			_, deployedErr := readHostR2NativeAttestation(ctx, config, name, pkg)
			if cacheErr != nil || deployedErr != nil {
				return conflict
			}
			return nil
		}
		if !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > int64(hostR2RepairCap-total) {
			return conflict
		}
		data, found, err := readProvisionFile(ctx, config, name)
		if err != nil || !found || int64(len(data)) != info.Size() {
			return conflict
		}
		total += len(data)
		prefixes := []string{"BepInEx/plugins", "plugins"}
		switch strings.ToLower(rel) {
		case "manifest.json", "readme.md", "icon.png", "license", "license.txt", "changelog.md":
			prefixes = append(prefixes, "")
		}
		for _, prefix := range prefixes {
			for _, member := range r2BootstrapCacheMembers(rel) {
				raw, found, err := readProvisionFile(ctx, config, path.Join(cache, prefix, member))
				if err == nil && found && bytes.Equal(raw, data) {
					return nil
				}
			}
		}
		return conflict
	})
}

func r2BootstrapCacheMembers(relative string) []string {
	// The same self-named wrapper flattening allowed by the DLL cache proof.
	if !strings.Contains(relative, "/") {
		return []string{relative, path.Join(strings.TrimSuffix(relative, path.Ext(relative)), relative)}
	}
	return []string{relative}
}

func publishR2BootstrapFile(ctx context.Context, root *os.Root, name string, data []byte, allowSame bool, applied *[]hostR2Applied) error {
	current, found, err := readProvisionFile(ctx, root, name)
	if err != nil {
		return err
	}
	if found {
		if allowSame && bytes.Equal(current, data) {
			return nil
		}
		return fs.ErrExist
	}
	dir, err := openVortexDirectories(root, path.Dir(name))
	if err != nil {
		return err
	}
	defer dir.Close()
	leaf := path.Base(name)
	info, err := publishHostR2File(dir, leaf, data, 0600, nil)
	if err != nil {
		return err
	}
	*applied = append(*applied, hostR2Applied{dest: name, hash: syncDigest(data), info: info})
	actual, present, err := readProvisionFile(ctx, dir, leaf)
	if err != nil || !present || !bytes.Equal(actual, data) {
		return errors.New("A startup dependency failed verification after publishing.")
	}
	return nil
}
