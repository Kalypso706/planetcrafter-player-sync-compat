package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const vortexProfileInventoryFile = "vortex-profile-inventory.json"

type vortexProfileInventorySnapshot struct {
	Schema            int                          `json:"schema"`
	UpdatedMS         int64                        `json:"updated_ms"`
	Instance          string                       `json:"instance"`
	OmittedProfiles   int                          `json:"omitted_profiles"`
	OmittedPackages   int                          `json:"omitted_packages"`
	OmittedSelections int                          `json:"omitted_selections"`
	MissingMetadata   int                          `json:"missing_metadata"`
	Games             []vortexProfileInventoryGame `json:"games"`
}

type vortexProfileInventoryGame struct {
	GameID      string                          `json:"game_id"`
	Path        string                          `json:"path"`
	StagingPath string                          `json:"staging_path"`
	Packages    []vortexProfileInventoryPackage `json:"packages"`
	Profiles    []vortexProfileInventoryProfile `json:"profiles"`
}

type vortexProfileInventoryProfile struct {
	ID      string                         `json:"id"`
	Name    string                         `json:"name"`
	Mods    []vortexProfileInventoryChoice `json:"mods"`
	Omitted int                            `json:"omitted"`
}

type vortexProfileInventoryChoice struct {
	ID      string `json:"id"`
	Enabled *bool  `json:"enabled"`
}

type vortexProfileInventoryPackage struct {
	ID               string `json:"id"`
	InstallationPath string `json:"installation_path"`
	Version          string `json:"version"`
	Source           string `json:"source"`
	ModID            string `json:"mod_id"`
	FileID           string `json:"file_id"`
	SourceGameID     string `json:"source_game_id"`
	ArchiveID        string `json:"archive_id"`
}

func (a *App) scanVortexProfileInventory(ctx context.Context, scope profileInventoryScope) ([]profileInventoryEntry, []string) {
	config, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(config) {
		if scope.manager != "vortex" {
			return nil, nil
		}
		return nil, []string{"Player Sync could not locate the Vortex connector snapshots."}
	}
	directory := filepath.Join(config, "PlanetCrafterPlayerSync")
	raw, err := readVortexProfiles(directory)
	if errors.Is(err, os.ErrNotExist) && scope.manager != "vortex" {
		return nil, nil
	}
	if err != nil {
		return nil, vortexInventoryNotes("Open Vortex with the Player Sync extension to refresh its profile list.")
	}
	return readVortexProfileInventories(ctx, directory, raw, time.Now())
}

func readVortexProfileInventories(ctx context.Context, directory string, raw []byte, now time.Time) ([]profileInventoryEntry, []string) {
	snapshot, err := decodeVortexProfiles(raw, now)
	if err != nil {
		return nil, vortexInventoryNotes("The Vortex profile list could not be verified.")
	}
	var entries []profileInventoryEntry
	var notes []string
	for _, discovered := range snapshot.Games {
		if ctx.Err() != nil {
			break
		}
		if !isVortexInventoryInstallation(discovered) {
			continue
		}
		game, view := vortexProfileGameFromJSON(raw, discovered.Path, now)
		if !view.Fresh {
			notes = append(notes, vortexInventoryNotes(view.Problem)...)
			// A stale list can still give names and stable profile identities.
			game.Instance = discovered.Instance
		}
		profiles, problems := readVortexProfileInventory(ctx, directory, filepath.Join(discovered.Path, "BepInEx"), game, view)
		entries = append(entries, profiles...)
		notes = append(notes, problems...)
	}
	return entries, notes
}

func isVortexInventoryInstallation(game vortexGameProfiles) bool {
	if game.GameID != "" && game.GameID != "planetcrafter" || !vortexInventoryAbsolute(game.Path) {
		return false
	}
	dir, err := openVortexAbsoluteDirectory(game.Path)
	if err != nil {
		return false
	}
	defer dir.Close()
	info, err := dir.Lstat("Planet Crafter.exe")
	return err == nil && info.Mode().IsRegular() && !bridgeReparse(info)
}

func readVortexProfileInventory(ctx context.Context, directory, root string, game vortexGameProfiles,
	view vortexProfilesView) ([]profileInventoryEntry, []string) {
	entries := make([]profileInventoryEntry, 0, len(view.Profiles))
	for _, profile := range view.Profiles {
		entries = append(entries, profileInventoryEntry{
			profileInventoryProfile: profileInventoryProfile{
				Name: profile.Name, Source: "vortex", Manager: "vortex", Evidence: "manager",
				Status: "unverified", Active: profile.ID == view.ActiveID, Deployed: profile.ID == view.DeployedID,
			},
			root: root, nativeID: vortexInventoryIdentity(game.Instance, profile.ID),
		})
	}
	if !view.Fresh || len(entries) == 0 {
		return entries, nil
	}
	if game.HostBusy {
		return entries, vortexInventoryNotes("Wait for the current Vortex operation to finish before verifying staged packages.")
	}
	sidecar, err := readVortexInventorySnapshot(ctx, directory, game, view)
	if err != nil {
		return entries, vortexInventoryNotes("Vortex listed its profiles. Open an updated connector to refresh their package inventory.")
	}
	return scanVortexInventoryStaging(ctx, game, sidecar, entries)
}

func vortexInventoryIdentity(instance, profile string) string {
	if instance == "" {
		return profile
	}
	return instance + "/" + profile
}

func vortexInventoryNotes(note string) []string {
	if note == "" {
		return nil
	}
	return []string{note}
}

func readVortexInventorySnapshot(ctx context.Context, directory string, game vortexGameProfiles,
	view vortexProfilesView) (vortexProfileInventorySnapshot, error) {
	var snapshot vortexProfileInventorySnapshot
	if err := ctx.Err(); err != nil {
		return snapshot, err
	}
	dir, err := openVortexAbsoluteDirectory(directory)
	if err != nil {
		return snapshot, err
	}
	defer dir.Close()
	info, err := dir.Lstat(vortexProfileInventoryFile)
	if err != nil {
		return snapshot, err
	}
	invalid := errors.New("unverified Vortex inventory snapshot")
	if !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() <= 0 || info.Size() > vortexProfilesLimit {
		return snapshot, invalid
	}
	file, err := setupOpenDLL(dir, vortexProfileInventoryFile, info)
	if err != nil {
		return snapshot, err
	}
	defer file.Close()
	if linked, err := bridgeHardLink(file, info); err != nil || linked {
		return snapshot, invalid
	}
	data, err := io.ReadAll(io.LimitReader(file, vortexProfilesLimit+1))
	after, statErr := dir.Lstat(vortexProfileInventoryFile)
	if err != nil || statErr != nil || !sameVortexFile(info, after) || bridgeReparse(after) ||
		int64(len(data)) != info.Size() || !utf8.Valid(data) {
		return snapshot, invalid
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&snapshot) != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) ||
		snapshot.Schema != 1 || snapshot.UpdatedMS != view.UpdatedMS || snapshot.Instance != game.Instance ||
		!vortexProfileIDPattern.MatchString(snapshot.Instance) || len(snapshot.Games) == 0 || len(snapshot.Games) > 32 ||
		snapshot.OmittedProfiles < 0 || snapshot.OmittedPackages < 0 || snapshot.OmittedSelections < 0 || snapshot.MissingMetadata < 0 {
		return snapshot, invalid
	}
	return snapshot, nil
}

func scopedVortexInventoryGame(game vortexGameProfiles, snapshot vortexProfileInventorySnapshot) (vortexProfileInventoryGame, bool) {
	var match vortexProfileInventoryGame
	if game.GameID != "planetcrafter" || !vortexInventoryAbsolute(game.StagingPath) {
		return match, false
	}
	found := false
	for _, item := range snapshot.Games {
		if item.GameID != game.GameID || !vortexInventoryAbsolute(item.Path) || !sameVortexDirectory(item.Path, game.Path) {
			continue
		}
		if found || !vortexInventoryAbsolute(item.StagingPath) || !sameVortexDirectory(item.StagingPath, game.StagingPath) ||
			item.Profiles == nil || len(item.Profiles) > 256 || item.Packages == nil || len(item.Packages) > 4096 {
			return vortexProfileInventoryGame{}, false
		}
		match, found = item, true
	}
	return match, found
}

func vortexInventoryAbsolute(path string) bool {
	return len(path) <= 4096 && validPackText(path, false) &&
		filepath.IsAbs(path) && filepath.Clean(path) == path
}

func vortexInventoryPackageID(id string) bool {
	return id != "" && len(id) <= 240 && validPackText(id, false)
}

func scanVortexInventoryStaging(ctx context.Context, game vortexGameProfiles, snapshot vortexProfileInventorySnapshot,
	entries []profileInventoryEntry) ([]profileInventoryEntry, []string) {
	scoped, ok := scopedVortexInventoryGame(game, snapshot)
	if !ok {
		return entries, vortexInventoryNotes("The Vortex package inventory does not match the selected game and staging folder.")
	}
	packages := make(map[string]vortexProfileInventoryPackage, len(scoped.Packages))
	folders := make(map[string]int)
	for _, row := range scoped.Packages {
		if !vortexInventoryPackageID(row.ID) {
			return entries, vortexInventoryNotes("The Vortex package inventory contains an invalid package ID.")
		}
		key := strings.ToLower(row.ID)
		if _, duplicate := packages[key]; duplicate {
			return entries, vortexInventoryNotes("The Vortex package inventory contains duplicate package IDs.")
		}
		packages[key] = row
		folders[strings.ToLower(row.InstallationPath)]++
	}
	profiles := make(map[string]vortexProfileInventoryProfile, len(scoped.Profiles))
	for _, row := range scoped.Profiles {
		key := strings.ToLower(row.ID)
		if _, duplicate := profiles[key]; duplicate || !vortexProfileIDPattern.MatchString(row.ID) ||
			row.Omitted < 0 || row.Mods == nil || len(row.Mods) > 4096 {
			return entries, vortexInventoryNotes("The Vortex package inventory contains an invalid profile.")
		}
		profiles[key] = row
	}
	staging, err := openVortexAbsoluteDirectory(game.StagingPath)
	if err != nil {
		return entries, vortexInventoryNotes("The Vortex staging folder could not be opened safely.")
	}
	defer staging.Close()
	budget := vortexStagedBudget{}
	results := make(map[string]vortexStagedPackage)
	for id, row := range packages {
		if folders[strings.ToLower(row.InstallationPath)] > 1 {
			results[id] = vortexStagedPackage{status: "unresolved"}
		}
	}
	var incomplete int
	for i := range entries {
		if ctx.Err() != nil {
			return entries, vortexInventoryNotes("Verification of the Vortex staging folder was cancelled.")
		}
		entry := &entries[i]
		_, id, _ := strings.Cut(entry.nativeID, "/")
		profile := profiles[strings.ToLower(id)]
		if profile.ID != id || profile.Name != entry.Name {
			incomplete++
			continue
		}
		if !buildVortexInventoryEntry(ctx, staging, entry, profile, packages, results, &budget) {
			incomplete++
		}
	}
	notes := make([]string, 0, 2)
	if incomplete != 0 {
		notes = append(notes, fmt.Sprintf("%d Vortex profile inventories have missing, ambiguous, or unreadable package selections.", incomplete))
	}
	if snapshot.OmittedProfiles != 0 || snapshot.OmittedPackages != 0 || snapshot.OmittedSelections != 0 || snapshot.MissingMetadata != 0 {
		notes = append(notes, "The Vortex connector reported omitted entries or unavailable release metadata.")
	}
	return entries, notes
}

func buildVortexInventoryEntry(ctx context.Context, staging *os.Root, entry *profileInventoryEntry,
	profile vortexProfileInventoryProfile, packages map[string]vortexProfileInventoryPackage,
	results map[string]vortexStagedPackage, budget *vortexStagedBudget) bool {
	complete := profile.Omitted == 0
	omittedFiles, unrepresented := false, false
	seenPackages := make(map[string]bool, len(profile.Mods))
	pins := make(map[string]packItem)
	ambiguousPins := make(map[string]bool)
	for _, selected := range profile.Mods {
		if ctx.Err() != nil {
			complete = false
			break
		}
		key := strings.ToLower(selected.ID)
		if !vortexInventoryPackageID(selected.ID) || seenPackages[key] || selected.Enabled == nil {
			complete = false
			continue
		}
		seenPackages[key] = true
		pkg := packages[key]
		row := profileInventoryPackage{
			ID: selected.ID, Name: selected.ID, Status: "disabled", Disabled: !*selected.Enabled, ManagerRecord: true,
			Version: safeVortexInventoryText(pkg.Version), Source: safeVortexInventoryText(pkg.Source),
			ModID: safeVortexInventoryText(pkg.ModID), FileID: safeVortexInventoryText(pkg.FileID),
		}
		if *selected.Enabled {
			if pkg.ID == "" || pkg.InstallationPath == "" {
				row.Status = "missing"
			} else {
				result, cached := results[key]
				if !cached {
					result = inspectVortexStagedPackage(ctx, staging, pkg, budget)
					results[key] = result
				}
				row.SHA256, row.Status = result.digest, result.status
				omittedFiles = omittedFiles || result.omittedFiles
				unrepresented = unrepresented || result.unrepresented
				for _, item := range result.items {
					if _, exists := pins[item.ID]; exists {
						complete = false
						ambiguousPins[item.ID] = true
					}
					pins[item.ID] = item
				}
			}
			complete = complete && row.Status == "verified"
		}
		entry.Packages = append(entry.Packages, row)
	}
	entry.Status = "incomplete"
	if len(pins) <= modpackMaxEntries {
		items := make([]packItem, 0, len(pins))
		for _, item := range pins {
			if !ambiguousPins[item.ID] {
				items = append(items, item)
			}
		}
		entry.items, _ = normalizePackItems(items)
	} else {
		unrepresented = true
	}
	if !complete {
		entry.Note = "The package selection could not be fully verified. Comparisons include only unambiguous DLL pins."
		return false
	}
	entry.Status, entry.Evidence = "ready", "staged"
	entry.cloneable = !unrepresented && len(entry.items) != 0
	switch {
	case unrepresented:
		entry.Note = "Staged packages were verified. Some enabled packages have no portable DLL pins, or the selection exceeds the draft limit."
	case omittedFiles:
		entry.Note = "A DLL-pin draft omits loader files, patchers, assets, and configuration. Keep the original mod packages installed."
	}
	return true
}

func safeVortexInventoryText(value string) string {
	if len(value) > 240 || !validPackText(value, false) {
		return ""
	}
	return value
}
