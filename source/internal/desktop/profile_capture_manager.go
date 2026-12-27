package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/profilevault"
)

type vaultManagerObservation struct {
	nativeID     string
	packages     map[string]vaultMod
	owners       map[string]string
	digest       string
	complete     bool
	vortex       bool
	recheck      func(context.Context) (string, string, bool, error)
	privateNames []string
	managedFiles map[string]vaultManagedFile
	disabledMods map[string]vaultMod
}

type vaultManagedFile struct {
	owner, digest string
}

type vaultManagedSelection struct {
	record  modManagerRecord
	profile nativeProfile
	digest  string
}

func (m vaultManagerObservation) stillCurrent(ctx context.Context) bool {
	if m.recheck == nil {
		return true
	}
	id, digest, complete, err := m.recheck(ctx)
	return err == nil && id == m.nativeID && digest == m.digest && complete == m.complete
}

func managedVaultProfileID(key [32]byte, scope profileInventoryScope, profile nativeProfile) string {
	return opaqueVaultID(key, "managed-profile", scope.manager, steamPathKey(scope.root), profile.Instance, profile.SourceID)
}

func (a *App) readVaultManagedSelection(ctx context.Context, scope profileInventoryScope) (vaultManagedSelection, error) {
	record, digest, err := a.readModManagerPointer(ctx, scope)
	if err != nil || digest == "" {
		return vaultManagedSelection{}, err
	}
	profile, err := a.openModManagerProfile(ctx, record)
	if err != nil {
		return vaultManagedSelection{}, err
	}
	return vaultManagedSelection{record: record, profile: profile, digest: digest}, nil
}

func (a *App) observeVaultManagedSelection(ctx context.Context, scope profileInventoryScope,
	selected vaultManagedSelection, now time.Time) (vaultManagerObservation, error) {
	observation := vaultManagerObservation{
		nativeID: "managed", digest: selected.digest, complete: true,
		packages:     make(map[string]vaultMod, len(selected.record.Packages)),
		managedFiles: make(map[string]vaultManagedFile), disabledMods: make(map[string]vaultMod),
		privateNames: []string{selected.profile.Name},
	}
	root, err := openVortexAbsoluteDirectory(filepath.Join(a.dir, "Managed"))
	if err != nil {
		return vaultManagerObservation{}, errVaultProfileChanged
	}
	defer root.Close()
	ambiguous := make(map[string]bool)
	for _, selection := range selected.record.Packages {
		if err := ctx.Err(); err != nil {
			return vaultManagerObservation{}, err
		}
		pkg := readManagedInventoryPackage(ctx, root, selection.Key)
		if pkg.Key == "" {
			return vaultManagerObservation{}, errVaultProfileChanged
		}
		id := "package:" + pkg.Key
		observation.packages[id] = newVaultPackage(id, managedInventoryPackageVersion(pkg.Plugins), selection.Enabled, now)
		if selection.Enabled {
			for member, digest := range pkg.Files {
				file := strings.ToLower(member)
				if !runtimePluginPath(file) || !validLocalArchivePath(member) || !modpackSHA256Pattern.MatchString(digest) {
					continue
				}
				if _, duplicate := observation.managedFiles[file]; duplicate {
					// More than one selected package can claim identical bytes.
					// Such a file has no unambiguous owner for support updates.
					observation.managedFiles[file] = vaultManagedFile{}
				} else {
					observation.managedFiles[file] = vaultManagedFile{owner: id, digest: digest}
				}
			}
			continue
		}
		for _, plugin := range pkg.Plugins {
			guid := strings.ToLower(plugin.ID)
			digest := pkg.Files[plugin.File]
			if !validVaultGUID(guid) || !runtimePluginPath(strings.ToLower(plugin.File)) ||
				!validLocalArchivePath(plugin.File) || !modpackSHA256Pattern.MatchString(digest) ||
				!vaultVersionPattern.MatchString(plugin.Version) {
				continue
			}
			if _, duplicate := observation.disabledMods[guid]; duplicate {
				ambiguous[guid] = true
				continue
			}
			mod := newVaultMod(guid, now)
			mod.ManagerPackage, mod.ManagerEnabled, mod.Installed = id, vaultNo, vaultNo
			mod.Version, mod.SHA256 = plugin.Version, digest
			observation.disabledMods[guid] = mod
		}
	}
	for guid := range ambiguous {
		delete(observation.disabledMods, guid)
	}
	observation.recheck = func(ctx context.Context) (string, string, bool, error) {
		current, err := a.readVaultManagedSelection(ctx, scope)
		if err != nil || current.profile.Root != selected.profile.Root ||
			current.profile.SourceID != selected.profile.SourceID || current.profile.Instance != selected.profile.Instance {
			return "", "", false, errVaultProfileChanged
		}
		return "managed", current.digest, true, nil
	}
	return observation, nil
}

func (m vaultManagerObservation) owner(relative, digest string, links *vortexLinkInventory) vaultMod {
	if m.managedFiles != nil {
		file := m.managedFiles[strings.ToLower(path.Clean(relative))]
		if file.digest != digest {
			return vaultMod{}
		}
		return m.packages[file.owner]
	}
	var file string
	switch {
	case m.vortex && links != nil:
		file = filepath.ToSlash(links.files[steamPathKey(filepath.FromSlash(relative))])
	case !m.vortex:
		file = strings.TrimPrefix(relative, "plugins/")
	}
	dir, _, nested := strings.Cut(file, "/")
	if !nested {
		return vaultMod{}
	}
	return m.packages[m.owners[strings.ToLower(dir)]]
}

func readVaultManager(ctx context.Context, scope profileInventoryScope, key [32]byte, now time.Time) (vaultManagerObservation, error) {
	if scope.manager == "r2modman" || scope.manager == "thunderstore" {
		read := func(ctx context.Context, at time.Time) (vaultManagerObservation, error) {
			return readVaultR2Manager(ctx, filepath.Dir(scope.root), key, at)
		}
		return withVaultManagerRecheck(ctx, now, read)
	}
	if scope.manager == "vortex" || (scope.manager == "modconfmenu" && setupVortexMarkers(scope.root)) {
		read := func(ctx context.Context, at time.Time) (vaultManagerObservation, error) {
			return readVaultVortexManager(ctx, scope.root, key, at)
		}
		return withVaultManagerRecheck(ctx, now, read)
	}
	return vaultManagerObservation{nativeID: "local", complete: true}, nil
}

func withVaultManagerRecheck(ctx context.Context, now time.Time,
	read func(context.Context, time.Time) (vaultManagerObservation, error)) (vaultManagerObservation, error) {
	observation, err := read(ctx, now)
	if err != nil {
		return vaultManagerObservation{}, err
	}
	observation.recheck = func(ctx context.Context) (string, string, bool, error) {
		current, err := read(ctx, time.Now())
		return current.nativeID, current.digest, current.complete, err
	}
	return observation, nil
}

func readVaultR2Manager(ctx context.Context, profile string, key [32]byte, now time.Time) (vaultManagerObservation, error) {
	observation := vaultManagerObservation{
		nativeID: "manager-profile", packages: make(map[string]vaultMod), owners: make(map[string]string),
	}
	dir, err := openVortexAbsoluteDirectory(profile)
	if err != nil {
		return observation, errors.New("The selected mod manager could not verify its profile.")
	}
	defer dir.Close()
	raw, err := sessionSourceFile(ctx, dir, nil, "mods.yml", hostR2MetadataCap)
	if err != nil {
		// Existing or externally managed profiles may lack readable metadata.
		// Record only verified deployed bytes until the roster becomes available.
		return observation, ctx.Err()
	}
	state, statePresent, stateErr := hostR2InstallationState(ctx, dir, ".")
	if stateErr != nil {
		return observation, errors.New("The mod manager is changing its profile. Profile state will retry.")
	}
	records, err := r2InventoryRecords(raw)
	if err != nil {
		return observation, ctx.Err()
	}
	identity, _ := json.Marshal([]any{syncDigest(raw), syncDigest(state), statePresent})
	observation.digest = syncDigest(identity)
	observation.complete = true
	for _, record := range records {
		owner := strings.ToLower(record.Name)
		id := vaultManagerPackageID(key, "r2", owner, "")
		observation.owners[owner] = id
		mod := newVaultPackage(id, r2InventoryVersion(record), record.Enabled, now)
		observation.packages[id] = mod
	}
	return observation, nil
}

func readVaultVortexManager(ctx context.Context, root string, key [32]byte, now time.Time) (vaultManagerObservation, error) {
	observation := vaultManagerObservation{
		vortex: true, packages: make(map[string]vaultMod), owners: make(map[string]string),
	}
	game, view := currentVortexProfileGame(filepath.Dir(root))
	if !view.Fresh || game.HostBusy || view.ActiveID == "" || view.DeployedID != view.ActiveID || game.Instance == "" {
		return observation, errors.New("Open Vortex and deploy the selected profile to verify its state.")
	}
	observation.nativeID = vortexInventoryIdentity(game.Instance, view.ActiveID)
	for _, listedProfile := range view.Profiles {
		observation.privateNames = append(observation.privateNames, listedProfile.Name)
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return observation, ctx.Err()
	}
	snapshot, err := readVortexInventorySnapshot(ctx, filepath.Join(config, "PlanetCrafterPlayerSync"), game, view)
	if err != nil {
		return observation, ctx.Err()
	}
	scoped, ok := scopedVortexInventoryGame(game, snapshot)
	if !ok {
		return observation, nil
	}
	observation.complete = snapshot.OmittedProfiles == 0 && snapshot.OmittedPackages == 0 &&
		snapshot.OmittedSelections == 0 && snapshot.MissingMetadata == 0
	var profiles []vortexProfileInventoryProfile
	for _, row := range scoped.Profiles {
		if row.ID == view.ActiveID {
			profiles = append(profiles, row)
		}
	}
	if len(profiles) != 1 || profiles[0].Mods == nil || len(profiles[0].Mods) > profilevault.MaxModsPerProfile {
		observation.complete = false
		return observation, nil
	}
	selected := profiles[0]
	observation.complete = observation.complete && selected.Omitted == 0
	metadata := make(map[string]vortexProfileInventoryPackage, len(scoped.Packages))
	duplicatePackages := make(map[string]bool)
	for _, pkg := range scoped.Packages {
		id := strings.ToLower(pkg.ID)
		if _, exists := metadata[id]; exists {
			duplicatePackages[id] = true
		}
		metadata[id] = pkg
	}
	seen := make(map[string]bool, len(selected.Mods))
	for _, choice := range selected.Mods {
		id := strings.ToLower(choice.ID)
		pkg := metadata[id]
		if !vortexInventoryPackageID(choice.ID) || choice.Enabled == nil || seen[id] || duplicatePackages[id] || pkg.ID == "" {
			// An ambiguous selection cannot prove either enabled state.
			return vaultManagerObservation{vortex: true, nativeID: observation.nativeID}, nil
		}
		seen[id] = true
		keyID := vaultManagerPackageID(key, "vortex", id, pkg.ModID)
		if _, duplicate := observation.packages[keyID]; duplicate {
			// Different archive versions may share a Nexus listing.
			keyID = vaultManagerPackageID(key, "vortex", id, "")
		}
		observation.packages[keyID] = newVaultPackage(keyID, pkg.Version, *choice.Enabled, now)
		folder := strings.ToLower(pkg.InstallationPath)
		if vortexRelative(pkg.InstallationPath) && !strings.ContainsAny(folder, "/\\") {
			if _, exists := observation.owners[folder]; exists {
				observation.owners[folder] = ""
				observation.complete = false
			} else {
				observation.owners[folder] = keyID
			}
		}
	}
	// Digest only the selected roster and related package metadata. Vortex
	// refreshes a snapshot's publication timestamp even when the data agrees.
	local, _ := json.Marshal(struct {
		Choices  []vortexProfileInventoryChoice
		Metadata map[string]vortexProfileInventoryPackage
	}{selected.Mods, metadata})
	observation.digest = syncDigest(local)
	return observation, nil
}

func vaultManagerPackageID(key [32]byte, manager, localID, nexusID string) string {
	if manager == "r2" && validVaultGUID(localID) && hostR2PackageName.MatchString(localID) {
		return "package:" + localID
	}
	if number, err := strconv.ParseUint(nexusID, 10, 32); err == nil && number != 0 {
		return "package:nexus-" + strconv.FormatUint(number, 10) + "-" + opaqueVaultID(key, "package", manager, localID)[:16]
	}
	return "package:" + opaqueVaultID(key, "package", manager, localID)
}

func newVaultPackage(id, version string, enabled bool, now time.Time) vaultMod {
	mod := newVaultMod(id, now)
	mod.Package, mod.Installed, mod.ManagerEnabled = true, vaultYes, vaultNo
	if vaultVersionPattern.MatchString(version) {
		mod.Version = version
	}
	if enabled {
		mod.ManagerEnabled = vaultYes
	}
	return mod
}
