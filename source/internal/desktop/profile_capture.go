package desktop

import (
	"cmp"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/assembly"
	"planetcrafter-player-sync/internal/liverepair"
	"planetcrafter-player-sync/internal/profilevault"
)

const vaultModReadLimit = 256 << 20

var (
	errVaultProfileChanged = errors.New("The selected profile changed during inventory.")
	vaultGUIDPattern       = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,159}$`)
	vaultVersionPattern    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+\-]{0,79}$`)
)

type vaultCaptureScope struct {
	profileInventoryScope
	session, captureRoot, game string
	recordManager, party       string
}

func (a *App) vaultCaptureScopeLocked(now time.Time) vaultCaptureScope {
	scope := vaultCaptureScope{
		profileInventoryScope: a.profileInventoryScopeLocked(),
		captureRoot:           a.runtimeRootLocked(),
		game:                  a.gameState,
	}
	scope.recordManager = scope.manager
	if scope.captureRoot != scope.root {
		scope.recordManager = "temporary"
		if s := a.guestSession; s != nil && s.root == scope.root && s.stage.Root == scope.captureRoot && s.view.Role == "guest" {
			scope.recordManager = "guest"
			if s.steam != nil {
				scope.party = s.steam.target
			}
		}
	}
	binding := bindingAge(a.bindings, now)
	if a.gameState == "running" && scope.captureRoot != "" &&
		binding.Status == "ready" && !binding.Stale && bindingSessionID.MatchString(binding.Session) &&
		!a.bindingRetiredLocked(binding.Session) {
		scope.session = binding.Session
	}
	return scope
}

func opaqueVaultID(key [32]byte, domain string, parts ...string) string {
	mac := hmac.New(sha256.New, key[:])
	mac.Write([]byte("playersync/profile-state/v1/" + domain + "\n"))
	encoded, _ := json.Marshal(parts)
	mac.Write(encoded)
	return hex.EncodeToString(mac.Sum(nil))
}

func (a *App) captureVaultProfile(ctx context.Context, key [32]byte) (vaultProfile, error) {
	return a.captureVaultProfileSource(ctx, key, false)
}

// A selected Managed copy is distinct from the installation it was prepared
// from. The pointer can advance without changing the profile's vault identity.
func (a *App) captureManagedVaultProfile(ctx context.Context, key [32]byte) (vaultProfile, error) {
	return a.captureVaultProfileSource(ctx, key, true)
}

func (a *App) captureVaultProfileSource(ctx context.Context, key [32]byte, wantManaged bool) (vaultProfile, error) {
	started := time.Now()
	a.mu.Lock()
	monitored := a.vaultCaptureScopeLocked(started)
	receipt, _ := a.liveRepairScopeAtLocked(started)
	a.mu.Unlock()
	scope := monitored
	var selected vaultManagedSelection
	if scope.root != "" && (wantManaged || scope.recordManager == "temporary") {
		pointer, err := a.readVaultManagedSelection(ctx, scope.profileInventoryScope)
		selected = pointer
		if wantManaged && (err != nil || selected.digest == "") {
			return vaultProfile{}, err
		}
	}
	if wantManaged && scope.root == "" {
		return vaultProfile{}, nil
	}

	if wantManaged {
		scope.recordManager, scope.captureRoot = "managed", selected.profile.Root
	} else if scope.recordManager == "temporary" && selected.profile.Root == scope.captureRoot {
		// The Managed scan records this runtime. The ordinary record still
		// describes the selected external installation and its actual files.
		scope.recordManager, scope.captureRoot = scope.manager, scope.root
	}
	if scope.captureRoot != monitored.captureRoot {
		scope.session = ""
	}
	a.mu.Lock()
	a.counters["Profile state inventories started"]++
	a.mu.Unlock()

	if scope.root == "" || !filepath.IsAbs(scope.captureRoot) {
		return vaultProfile{}, errors.New("Select a local BepInEx profile to save its state.")
	}
	if !wantManaged && scope.captureRoot != scope.root && scope.session == "" {
		return vaultProfile{}, errors.New("Waiting for the temporary game profile to verify its binding.")
	}
	root, err := openVortexAbsoluteDirectory(scope.captureRoot)
	if err != nil {
		return vaultProfile{}, errors.New("The selected BepInEx profile could not be opened safely.")
	}
	defer root.Close()
	initial, err := root.Stat(".")
	if err != nil {
		return vaultProfile{}, errVaultProfileChanged
	}
	managed := vaultManagerObservation{nativeID: "temporary", complete: true}
	switch {
	case wantManaged:
		managed, err = a.observeVaultManagedSelection(ctx, scope.profileInventoryScope, selected, started)
	case scope.captureRoot == scope.root:
		managed, err = readVaultManager(ctx, scope.profileInventoryScope, key, started)
	}
	if err != nil {
		return vaultProfile{}, err
	}
	profile := vaultProfile{
		ID:         opaqueVaultID(key, "profile", scope.manager, steamPathKey(scope.root), managed.nativeID, scope.recordManager, scope.party),
		Manager:    scope.recordManager,
		ObservedAt: started.UnixMilli(),
	}
	if wantManaged {
		profile.ID = managedVaultProfileID(key, scope.profileInventoryScope, selected.profile)
	}
	installed, fileSkips := observeVaultDLLs(ctx, root, scope.recordManager, managed, started)
	for id, mod := range managed.disabledMods {
		if _, deployed := installed[id]; !deployed {
			installed[id] = mod
		}
	}
	settings, configComplete := readVaultSettings(ctx, root)
	profile.filesComplete = fileSkips == 0
	profile.packagesComplete = managed.complete
	profile.settingsComplete = configComplete
	privateNames := append(managed.privateNames, filepath.Base(filepath.Dir(scope.root)))
	allowed, settingSkips := filterVaultSettings(settings, privateNames)
	profile.settingsByID = allowed
	for id, mod := range installed {
		if settings := allowed[id]; settings != nil {
			mod.Settings = settings
			installed[id] = mod
		}
	}
	for _, mod := range managed.packages {
		installed[mod.ID] = mod
	}
	var doc vaultRuntimeDocument
	var read snapshotReadObservation
	var runtimeErr error
	if scope.session != "" {
		doc, runtimeErr, read = readObservedSnapshot(root, vaultRuntimeFilename, vaultRuntimeLimit, func(raw []byte) (vaultRuntimeDocument, error) {
			return parseVaultRuntime(raw, scope.session, time.Now())
		})
	}
	if ctx.Err() != nil {
		return vaultProfile{}, ctx.Err()
	}
	if after, statErr := os.Lstat(scope.captureRoot); statErr != nil || bridgeReparse(after) || !os.SameFile(initial, after) ||
		!managed.stillCurrent(ctx) {
		return vaultProfile{}, errVaultProfileChanged
	}
	if err := ctx.Err(); err != nil {
		return vaultProfile{}, err
	}

	a.mu.Lock()
	now := time.Now()
	current := a.vaultCaptureScopeLocked(now)
	if current.profileInventoryScope != monitored.profileInventoryScope ||
		current.captureRoot != monitored.captureRoot || current.recordManager != monitored.recordManager ||
		current.party != monitored.party {
		a.counters["Profile state inventories superseded"]++
		a.mu.Unlock()
		return vaultProfile{}, errVaultProfileChanged
	}
	if scope.session != "" {
		a.recordSnapshotReadLocked("Profile state", read)
	}
	validRuntime := runtimeErr == nil && scope.session != "" && current == monitored &&
		now.Sub(time.UnixMilli(doc.Generated)) <= vaultRuntimeMaxAge
	if validRuntime {
		if receipt.Session != doc.Session {
			receipt = liverepair.Receipt{}
		}
		a.counters["Profile state runtime snapshots accepted"]++
		a.counters["Profile state runtime entries skipped"] += uint64(doc.Dropped)
	} else if scope.game == "running" && scope.captureRoot == monitored.captureRoot {
		a.counters["Profile state runtime snapshots unavailable"]++
	}
	a.mu.Unlock()
	profile.ObservedAt = now.UnixMilli()
	if validRuntime {
		observeVaultRuntime(installed, doc, receipt, &profile)
	}
	profile.Mods = sortedVaultMods(installed)
	a.mu.Lock()
	defer a.mu.Unlock()
	// The serialized identity is always the scope originally inspected. A
	// later selection must not make this observation replace another profile.
	a.counters["Profile state inventory rows observed"] += uint64(len(profile.Mods))
	a.counters["Profile state DLL observations skipped"] += uint64(fileSkips)
	a.counters["Profile state setting observations skipped"] += uint64(settingSkips)
	a.counters["Profile state inventories accepted"]++
	partial := !profile.filesComplete || !profile.packagesComplete || !profile.settingsComplete
	if partial {
		a.counters["Profile state inventories incomplete"]++
	}
	if len(installed) > len(profile.Mods) {
		a.counters["Profile state inventory rows omitted"] += uint64(len(installed) - len(profile.Mods))
		profile.filesComplete, profile.packagesComplete = false, false
	}
	return profile, nil
}

func readVaultSettings(ctx context.Context, root *os.Root) ([]managerSetting, bool) {
	var config *os.Root
	if _, err := root.Lstat("config"); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return nil, false
		}
		config, err = openVortexDirectories(root, "config")
		if err != nil {
			return nil, false
		}
		defer config.Close()
	}
	set, err := scanManagerConfig(ctx, config)
	if err != nil {
		return nil, false
	}
	rows := make([]managerSetting, 0, len(set.entries))
	for _, entry := range set.entries {
		rows = append(rows, entry.row)
	}
	// Unsupported types are excluded intentionally. A read failure or
	// ambiguous duplicate setting leaves old verified rows intact.
	complete := true
	for _, warning := range set.warnings {
		if !strings.Contains(warning, "unsupported or missing type") {
			complete = false
		}
	}
	return rows, complete
}

func observeVaultDLLs(ctx context.Context, root *os.Root, manager string, managed vaultManagerObservation, now time.Time) (map[string]vaultMod, int) {
	mods := make(map[string]vaultMod)
	if err := verifySessionFolders(root, "plugins"); err != nil {
		return mods, 1
	}
	var links *vortexLinkInventory
	if allowVortexRead(manager) {
		links = currentVortexLinks(root)
		defer links.close()
	}
	bytesLeft := int64(vaultModReadLimit)
	var visited, skips int
	ambiguous := make(map[string]bool)
	err := fs.WalkDir(root.FS(), "plugins", func(relative string, entry fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		visited++
		if visited > 12000 || bytesLeft <= 0 {
			return errors.New("plugin inventory limit reached")
		}
		if walkErr != nil {
			skips++
			return nil
		}
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil || bridgeReparse(info) {
				skips++
				return fs.SkipDir
			}
			return nil
		}
		if !strings.EqualFold(path.Ext(relative), ".dll") {
			if entry.Type()&fs.ModeSymlink != 0 {
				if info, err := root.Stat(relative); err == nil && info.IsDir() {
					skips++
				}
			}
			return nil
		}
		raw, err := sessionSourceFile(ctx, root, links, relative, min(addonDLLLimit, bytesLeft))
		if err != nil {
			skips++
			return nil
		}
		bytesLeft -= int64(len(raw))
		plugins, err := assembly.Metadata(raw)
		if err != nil {
			skips++
			return nil
		}
		digest := syncDigest(raw)
		owner := managed.owner(relative, digest, links)
		for _, plugin := range plugins {
			id := strings.ToLower(plugin.GUID)
			if !validVaultGUID(id) || !vaultVersionPattern.MatchString(plugin.Version) {
				skips++
				continue
			}
			if prior, exists := mods[id]; exists {
				if prior.SHA256 != digest || prior.ManagerPackage != owner.ID {
					ambiguous[id] = true
				}
				continue
			}
			if len(mods) == profilevault.MaxModsPerProfile {
				return errors.New("plugin inventory row limit reached")
			}
			mod := newVaultMod(id, now)
			mod.Version, mod.SHA256, mod.Installed = plugin.Version, digest, vaultYes
			mod.ManagerPackage, mod.ManagerEnabled = owner.ID, owner.ManagerEnabled
			mods[id] = mod
		}
		return nil
	})
	if err != nil {
		skips++
	}
	for id := range ambiguous {
		delete(mods, id)
		skips++
	}
	return mods, skips
}

func validVaultGUID(id string) bool {
	return vaultGUIDPattern.MatchString(id)
}

func sortedVaultMods(mods map[string]vaultMod) []vaultMod {
	result := make([]vaultMod, 0, len(mods))
	for _, mod := range mods {
		result = append(result, mod)
	}
	slices.SortFunc(result, func(a, b vaultMod) int { return cmp.Compare(a.ID, b.ID) })
	if len(result) > profilevault.MaxModsPerProfile {
		result = result[:profilevault.MaxModsPerProfile:profilevault.MaxModsPerProfile]
	}
	boundVaultSettings(result)
	return result
}

func filterVaultSettings(rows []managerSetting, privateNames []string) (map[string][]vaultSetting, int) {
	var omitted int
	type identity struct {
		guid, section, key string
	}
	values := make(map[identity]vaultSetting, len(rows))
	duplicates := make(map[identity]bool)
	for _, row := range rows {
		guid := strings.ToLower(row.GUID)
		kind := vaultSettingKind(row)
		if !validVaultGUID(guid) || kind == "" || !profilevault.AllowedSetting(row.Section, row.Key, kind, row.Value) ||
			privateVaultSetting(row, privateNames) {
			omitted++
			continue
		}
		key := identity{guid, strings.ToLower(row.Section), strings.ToLower(row.Key)}
		if _, exists := values[key]; exists {
			duplicates[key] = true
			continue
		}
		values[key] = vaultSetting{Section: row.Section, Key: row.Key, Type: kind, Value: row.Value}
	}
	byID := make(map[string][]vaultSetting, len(values))
	for key, entry := range values {
		if duplicates[key] {
			omitted++
			continue
		}
		byID[key.guid] = append(byID[key.guid], entry)
	}
	for _, settings := range byID {
		sortVaultSettings(settings)
	}
	return byID, omitted
}

func privateVaultSetting(row managerSetting, names []string) bool {
	for _, name := range names {
		// A path's basename can be a one-letter drive or common key.
		// Exact label matches cover those without removing every word.
		name = strings.ToLower(strings.TrimSpace(name))
		if name == "" || name == "." {
			continue
		}
		for _, field := range []string{row.Section, row.Key, row.Value} {
			field = strings.ToLower(field)
			if field == name || len(name) >= 4 && strings.Contains(field, name) {
				return true
			}
		}
	}
	return false
}

func vaultSettingKind(row managerSetting) string {
	if !safeManagerConfigValue(row.Value) {
		return ""
	}
	switch row.Kind {
	case "bool":
		if row.Value == "true" || row.Value == "false" {
			return "bool"
		}
	case "number":
		if _, ok := managerConfigNumber(row.ValueType, row.Value); ok {
			return "number"
		}
	case "choice":
		if !slices.Contains(row.Options, row.Value) || strings.EqualFold(row.ValueType, "String") {
			return ""
		}
		if row.Category != "binding" {
			return "choice"
		}
		chord := parseManagerChord(row)
		if chord.key != "" || chord.unbound {
			return "binding"
		}
	case "text":
		if row.Category == "binding" {
			chord := parseManagerChord(row)
			if chord.key != "" || chord.unbound {
				return "binding"
			}
		}
	}
	return ""
}
