package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

const (
	hostR2MetadataCap = 512 << 10
	hostR2RepairCap   = 128 << 20
)

var hostR2PackageName = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}-[A-Za-z0-9_]{1,64}$`)

func hostR2ManagerProcess(name, manager string) bool {
	name = strings.NewReplacer(" ", "", "-", "").Replace(strings.ToLower(strings.TrimSpace(name)))
	if strings.HasPrefix(name, "r2modman") || strings.HasPrefix(name, "thunderstore") {
		return true
	}
	return manager == "thunderstore" && strings.HasPrefix(name, "overwolf")
}

type hostR2Package struct {
	ManifestVersion int                   `yaml:"manifestVersion" json:"manifestVersion"`
	Name            string                `yaml:"name" json:"name"`
	WebsiteURL      string                `yaml:"websiteUrl" json:"-"`
	Enabled         bool                  `yaml:"enabled" json:"enabled"`
	InstallMode     *string               `yaml:"installMode" json:"installMode"`
	OnlineSource    *bool                 `yaml:"onlineSource" json:"onlineSource"`
	InstalledAtTime *int64                `yaml:"installedAtTime" json:"installedAtTime"`
	Version         *hostR2PackageVersion `yaml:"versionNumber" json:"versionNumber"`
}

type hostR2PackageVersion struct {
	Major int `yaml:"major" json:"major"`
	Minor int `yaml:"minor" json:"minor"`
	Patch int `yaml:"patch" json:"patch"`
}

func (p hostR2Package) nativeImport() bool {
	if p.ManifestVersion != 1 || !p.Enabled || p.InstallMode == nil || *p.InstallMode != "" || p.Version == nil {
		return false
	}
	if p.OnlineSource != nil {
		return !*p.OnlineSource
	}
	// r2modman omits onlineSource when it rewrites a local bootstrap row.
	// Keep this recognition limited to known Player Sync dependencies.
	return p.InstalledAtTime != nil && *p.InstalledAtTime == 0 && knownR2BootstrapNativeName(p.Name, *p.Version)
}

type hostR2Profile struct {
	location     string
	profile      string
	bepinex      string
	metadata     string
	identity     os.FileInfo
	packages     []hostR2Package
	statePresent bool
}

type hostR2Repair struct {
	id           string
	source       string
	dest         string
	destinations []string
	expected     string
	prior        string
	contents     []byte
	attestations []hostR2Attestation
}

type hostR2Attestation struct {
	path   string
	digest string
}

func hostR2ReadProfile(ctx context.Context, root, manager string) (hostR2Profile, error) {
	if manager != "r2modman" && manager != "thunderstore" {
		return hostR2Profile{}, errors.New("Select a named r2modman or Thunderstore profile.")
	}
	if !filepath.IsAbs(root) || filepath.Clean(root) != root {
		return hostR2Profile{}, errors.New("The selected location is outside a named Planet Crafter manager profile.")
	}
	canonical, selectedIdentity, err := hostR2CanonicalRoot(root)
	if err != nil {
		return hostR2Profile{}, errors.New("The managed game directory could not be verified.")
	}
	profileDir := filepath.Dir(canonical)
	profilesDir := filepath.Dir(profileDir)
	gameDir := filepath.Dir(profilesDir)
	if !strings.EqualFold(filepath.Base(canonical), "BepInEx") ||
		!strings.EqualFold(filepath.Base(profilesDir), "profiles") ||
		!strings.EqualFold(filepath.Base(gameDir), "ThePlanetCrafter") ||
		!safeSteamLaunchArgument(filepath.Base(profileDir)) {
		return hostR2Profile{}, errors.New("The selected location is outside a named Planet Crafter manager profile.")
	}
	dir, err := openVortexAbsoluteDirectory(gameDir)
	if err != nil {
		return hostR2Profile{}, err
	}
	defer dir.Close()
	profile := hostR2Profile{location: gameDir, profile: path.Join(filepath.Base(profilesDir), filepath.Base(profileDir))}
	profile.bepinex = path.Join(profile.profile, filepath.Base(canonical))
	if err := verifySessionFolders(dir, profile.bepinex); err != nil {
		return hostR2Profile{}, err
	}
	profile.identity, err = dir.Lstat(profile.bepinex)
	if err != nil || !os.SameFile(selectedIdentity, profile.identity) {
		return hostR2Profile{}, errors.New("The managed profile changed during directory verification.")
	}
	mods, err := sessionSourceFile(ctx, dir, nil, path.Join(profile.profile, "mods.yml"), hostR2MetadataCap)
	if err != nil || yaml.Unmarshal(mods, &profile.packages) != nil || len(profile.packages) == 0 || len(profile.packages) > 512 {
		return hostR2Profile{}, errors.New("The manager could not confirm the selected profile's package records.")
	}
	seen := map[string]bool{}
	for _, pkg := range profile.packages {
		key := strings.ToLower(pkg.Name)
		if !hostR2PackageName.MatchString(pkg.Name) || seen[key] ||
			pkg.Version == nil ||
			pkg.Version.Major < 0 || pkg.Version.Minor < 0 || pkg.Version.Patch < 0 {
			return hostR2Profile{}, errors.New("The manager profile contains ambiguous package records.")
		}
		seen[key] = true
	}
	state, present, err := hostR2InstallationState(ctx, dir, profile.profile)
	if err != nil || (!present && !slices.ContainsFunc(profile.packages, hostR2Package.nativeImport)) {
		return hostR2Profile{}, errors.New("The manager installation state could not be verified as idle.")
	}
	profile.statePresent = present
	profile.metadata = syncDigest(mods) + ":state-absent"
	if present {
		profile.metadata = syncDigest(mods) + ":" + syncDigest(state)
	}
	return profile, nil
}

func hostR2InstallationState(ctx context.Context, dir *os.Root, profile string) ([]byte, bool, error) {
	stateDir := path.Join(profile, "_state")
	if info, err := dir.Lstat(stateDir); errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	} else if err != nil || !info.IsDir() || bridgeReparse(info) {
		return nil, false, errors.New("The manager state directory could not be verified.")
	}
	state := path.Join(stateDir, "installation_state.yml")
	data, err := sessionSourceFile(ctx, dir, nil, state, hostR2MetadataCap)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	var installation struct {
		Current *[]yaml.Node `yaml:"currentState"`
	}
	if err != nil || yaml.Unmarshal(data, &installation) != nil || installation.Current == nil || len(*installation.Current) != 0 {
		return nil, false, errors.New("The manager installation state could not be verified as idle.")
	}
	return data, true, nil
}

func readHostR2NativeAttestation(ctx context.Context, root *os.Root, name string, expected hostR2Package) (hostR2Attestation, error) {
	var manifest hostR2Package
	raw, err := sessionSourceFile(ctx, root, nil, name, hostR2MetadataCap)
	if err != nil || json.Unmarshal(raw, &manifest) != nil || !manifest.nativeImport() ||
		manifest.Name != expected.Name || *manifest.Version != *expected.Version {
		return hostR2Attestation{}, errors.New("The native package record does not match the manager profile.")
	}
	return hostR2Attestation{path: name, digest: syncDigest(raw)}, nil
}

func prepareR2HostReconcile(ctx context.Context, root, manager string, target []packItem, plan packPlan) (hostReconcileApply, error) {
	return prepareR2HostReconcileWithProcessCheck(ctx, root, manager, target, plan, hostR2ManagerRunning)
}

func prepareR2HostReconcileWithProcessCheck(ctx context.Context, root, manager string, target []packItem, plan packPlan, managerRunning func(context.Context, string) (bool, error)) (hostReconcileApply, error) {
	wanted := packItemsByID(target)
	needs := make(map[string]packPlanEntry)
	for _, entry := range plan.Entries {
		if entry.Status == "missing" && entry.Role == "optional" {
			continue
		}
		switch entry.Status {
		case "missing", "mismatch":
			item := wanted[entry.ID]
			if !packItemEnabled(item, false) || item.SHA256 != entry.SHA256 || !modpackSHA256Pattern.MatchString(entry.SHA256) {
				return nil, fmt.Errorf("The requested build for %s is not pinned to an exact hash.", entry.ID)
			}
			needs[entry.ID] = entry
		}
	}
	if len(needs) == 0 {
		return func(context.Context) error { return nil }, nil
	}
	profile, err := hostR2ReadProfile(ctx, root, manager)
	if err != nil {
		return nil, err
	}
	inventory, err := scanModpackWithLinks(root, nil, false)
	if err != nil || inventory.incomplete || len(inventory.warnings) != 0 {
		return nil, errors.New("The host's deployed files could not be fully verified.")
	}
	dir, err := os.OpenRoot(profile.location)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	bepinex, err := dir.OpenRoot(profile.bepinex)
	if err != nil {
		return nil, errors.New("The manager's BepInEx directory could not be opened.")
	}
	defer bepinex.Close()
	if info, err := bepinex.Stat("."); err != nil || !os.SameFile(info, profile.identity) {
		return nil, errors.New("The manager changed the selected BepInEx directory during preparation.")
	}
	working := make(map[string]hostR2Repair)
	cacheSources := make(map[string]int)
	total, objects := 0, 0
	for _, pkg := range profile.packages {
		native := pkg.nativeImport()
		if !pkg.Enabled || (!native && (!profile.statePresent || pkg.InstallMode == nil || *pkg.InstallMode != "managed")) {
			continue
		}
		v := pkg.Version
		version := fmt.Sprintf("%d.%d.%d", v.Major, v.Minor, v.Patch)
		cache := path.Join("cache", pkg.Name, version)
		manifestData, err := sessionSourceFile(ctx, dir, nil, path.Join(cache, "manifest.json"), hostR2MetadataCap)
		var manifest struct {
			Name    string `json:"name"`
			Version string `json:"version_number"`
		}
		_, name, _ := strings.Cut(pkg.Name, "-")
		if err != nil || json.Unmarshal(manifestData, &manifest) != nil ||
			(manifest.Name != name && manifest.Name != pkg.Name) || manifest.Version != version {
			continue
		}
		var attestations []hostR2Attestation
		if native {
			cached, cacheErr := readHostR2NativeAttestation(ctx, dir, path.Join(cache, "mm_v2_manifest.json"), pkg)
			deployed, deployedErr := readHostR2NativeAttestation(ctx, dir,
				path.Join(profile.bepinex, "plugins", pkg.Name, "mm_v2_manifest.json"), pkg)
			if cacheErr != nil || deployedErr != nil {
				continue
			}
			attestations = []hostR2Attestation{cached, deployed}
		}
		for _, prefix := range []string{path.Join(cache, "BepInEx/plugins"), path.Join(cache, "plugins")} {
			if err := verifySessionFolders(dir, prefix); err != nil {
				continue
			}
			err := fs.WalkDir(dir.FS(), prefix, func(candidate string, info fs.DirEntry, walkErr error) error {
				objects++
				if objects > 12000 {
					return errors.New("The manager cache scan exceeded its file count limit.")
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				if walkErr != nil {
					return walkErr
				}
				if info.IsDir() {
					return nil
				}
				id := modpackID(info.Name())
				entry, needed := needs[id]
				if !needed {
					return nil
				}
				cacheSources[id]++
				if cacheSources[id] > 1 {
					return fmt.Errorf("More than one enabled manager cache file has the plugin ID %s. Resolve the conflict in the manager.", id)
				}
				b, err := sessionSourceFile(ctx, dir, nil, candidate, addonDLLLimit)
				if err != nil || !managedLocalDLL(b) || syncDigest(b) != entry.SHA256 {
					return nil
				}
				rel := strings.TrimPrefix(candidate, prefix+"/")
				if !fs.ValidPath(rel) || strings.ContainsAny(rel, "\\:") || len(rel) > 176 {
					return errors.New("A pinned manager cache path is not supported.")
				}
				destinations := hostR2CacheDestinations(pkg.Name, rel)
				dest := destinations[0]
				current := inventory.files[id]
				if len(attestations) == 2 && prefix == path.Join(cache, "BepInEx/plugins") &&
					entry.Status == "mismatch" && entry.InstalledSHA256 == entry.SHA256 &&
					current.copies == 1 && current.digest == entry.SHA256 {
					flat := hostR2BootstrapFlatDestination(pkg, version, rel, id, entry.SHA256)
					if flat != "" && steamPathKey(flat) == steamPathKey(current.path) {
						destinations = append(destinations, flat)
					}
				}
				switch {
				case entry.Status == "mismatch" && current.copies == 1 && current.digest == entry.InstalledSHA256 &&
					slices.ContainsFunc(destinations, func(candidate string) bool {
						return steamPathKey(candidate) == steamPathKey(current.path)
					}):
					// Preserve the exact already-deployed location. r2modman
					// installs the subtree below plugins; some imports have
					// previously placed a self-named wrapper's DLL one level up.
					dest = current.path
				case entry.Status == "missing" && current.copies == 0:
					// For an absent DLL, use the manager's canonical layout.
				default:
					return fmt.Errorf("The manager cannot establish ownership of the deployed file for %s.", id)
				}
				if !slices.Contains(destinations, dest) {
					destinations = append(destinations, dest)
				}
				if err := verifyHostR2DisabledPaths(bepinex, destinations, id); err != nil {
					return err
				}
				total += len(b)
				if total > hostR2RepairCap {
					return errors.New("The host repair exceeds its verified byte limit.")
				}
				working[id] = hostR2Repair{id: id, source: candidate, dest: dest, destinations: destinations,
					expected: entry.SHA256, prior: current.digest, contents: b, attestations: attestations}
				return nil
			})
			if err != nil {
				return nil, err
			}
		}
	}
	var actions []hostR2Repair
	for _, id := range sortedHostR2IDs(needs) {
		repair, found := working[id]
		if !found {
			return nil, fmt.Errorf("The pinned build of %s is absent from the enabled package's declared version cache. Install that exact build with the manager.", id)
		}
		actions = append(actions, repair)
	}
	return func(ctx context.Context) error {
		return applyHostR2Repairs(ctx, root, manager, profile, actions, managerRunning)
	}, nil
}

// The startup importer removes these two reviewed wrappers on deployment.
// The caller admits the alternate only for a present, byte-identical file
// with both native package records verified. Keep normal repair routes intact.
func hostR2BootstrapFlatDestination(pkg hostR2Package, version, relative, id, digest string) string {
	if !pkg.nativeImport() {
		return ""
	}
	_, leaf, wrapped := strings.Cut(relative, "/")
	if !wrapped {
		return ""
	}
	switch {
	case strings.HasPrefix(pkg.Name, "PlayerSync-ModConfMenu_") &&
		relative == "ModConfMenu/ModConfMenu.Addon.dll" && id == "modconfmenu.addon":
	case strings.HasPrefix(pkg.Name, "PlayerSync-Bridge_") &&
		relative == "Local-PlayerSync/"+bridgeDLL && id == modpackID(bridgeDLL):
	default:
		return ""
	}
	if !knownPrunedR2Build(pkg, version, packItem{ID: id, SHA256: digest}, true) {
		return ""
	}
	return path.Join("plugins", pkg.Name, leaf)
}

// r2modmanPlus 3.2.22 PlanetCrafter uses the SUBDIR installer for plugins.
// Keep the directory descendants of the recognized plugins route. Only consider
// a flat alternate for an existing file below a single self-named wrapper.
func hostR2CacheDestinations(pkg, relative string) []string {
	destinations := []string{path.Join("plugins", pkg, relative)}
	wrapper, leaf, wrapped := strings.Cut(relative, "/")
	if wrapped && strings.EqualFold(wrapper, strings.TrimSuffix(path.Base(leaf), path.Ext(leaf))) &&
		!strings.Contains(leaf, "/") {
		destinations = append(destinations, path.Join("plugins", pkg, leaf))
	}
	return destinations
}

func verifyHostR2DisabledPaths(root *os.Root, destinations []string, id string) error {
	for _, candidate := range destinations {
		for _, suffix := range []string{".old", ".disabled"} {
			if _, err := root.Lstat(candidate + suffix); !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("The manager reports a disabled or ambiguous build of %s. Review the package in the manager.", id)
			}
		}
	}
	return nil
}

func sortedHostR2IDs(needs map[string]packPlanEntry) []string {
	ids := make([]string, 0, len(needs))
	for id := range needs {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}
