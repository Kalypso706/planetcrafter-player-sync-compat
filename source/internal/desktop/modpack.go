package desktop

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type modpackForm struct {
	Action string `json:"action"`
	Root   string `json:"root"`
	Code   string `json:"code"`
}

type modpackResult struct {
	modpackPlan
	OK   bool   `json:"ok"`
	Code string `json:"code,omitempty"`
}

func (a *App) modpack(w http.ResponseWriter, r *http.Request) {
	var form modpackForm
	if !readJSON(w, r, &form) {
		return
	}
	if form.Action == "compare" {
		form.Code = strings.TrimSpace(form.Code)
	}
	if (form.Action != "generate" && form.Action != "compare" && form.Action != "save") ||
		(form.Action == "generate" && form.Code != "") ||
		(form.Action != "generate" && form.Code == "") ||
		len(form.Code) > modpackMaxCode {
		a.flag("Modpack requests rejected", "warn", "A modpack request had an invalid action or code.")
		writeError(w, http.StatusBadRequest, errors.New("choose a share-code action and include the code when saving or comparing"))
		return
	}
	manager, revision, directory, err := a.modpackSelection(form.Root)
	if err != nil {
		a.flag("Modpack profile conflicts", "warn", "Select and save a profile before sharing or comparing its mods.")
		writeError(w, http.StatusConflict, err)
		return
	}
	var response modpackResult
	switch form.Action {
	case "generate", "save":
		response.Code, response.modpackPlan, err = generateModpack(form.Root)
	case "compare":
		response.modpackPlan, err = compareModpack(form.Root, form.Code)
	}
	if err != nil {
		a.flag("Modpack reviews failed", "warn", "The share code or profile inventory could not be verified.")
		writeError(w, http.StatusUnprocessableEntity, err)
		return
	}
	confirmSelection := func() error {
		currentManager, currentRevision, currentDirectory, err := a.modpackSelection(form.Root)
		if err != nil || currentManager != manager || currentRevision != revision || !os.SameFile(directory, currentDirectory) {
			return errors.New("the saved profile changed during review. Refresh and try again.")
		}
		return nil
	}
	if err := confirmSelection(); err != nil {
		a.flag("Modpack profile conflicts", "warn", "The saved profile changed during a share-code review.")
		writeError(w, http.StatusConflict, err)
		return
	}
	if form.Action == "save" {
		if response.Code != form.Code {
			a.flag("Modpack saves blocked", "warn", "The selected profile no longer matches the reviewed share code.")
			writeError(w, http.StatusConflict, errors.New("the selected profile does not match this code. Generate and review a fresh code before saving."))
			return
		}
		path, err := saveModpackFile(response.Code, confirmSelection)
		if err != nil {
			a.flag("Modpack saves failed", "warn", "The reviewed share code could not be saved to Downloads.")
			writeError(w, http.StatusConflict, err)
			return
		}
		a.flag("Modpack files saved", "info", "Saved the reviewed share code as a portable ModPack file.")
		writeJSON(w, http.StatusOK, result{OK: true, Path: path})
		return
	}
	resolveModpackSources(&response.modpackPlan, manager)
	response.OK = true
	if len(response.Warnings) != 0 {
		a.flag("Modpack inventory warnings", "warn", "The share-code review identified inventory entries that need attention.")
	}
	if form.Action == "generate" {
		a.flag("Modpack codes generated", "info", "Generated a local share code for the selected profile.")
	} else {
		a.flag("Modpack codes compared", "info", "Compared a share code with the selected profile.")
	}
	writeJSON(w, http.StatusOK, response)
}

func saveModpackFile(code string, confirmSelection func() error) (string, error) {
	dir, err := downloadsDir()
	if err != nil {
		return "", err
	}
	defer dir.Close()
	file, err := createUnique(dir, ".modpack-", ".part")
	if err != nil {
		return "", err
	}
	temp := filepath.Base(file.Name())
	defer dir.Remove(temp)
	if _, err = io.WriteString(file, code+"\n"); err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return "", err
	}
	if err := confirmSelection(); err != nil {
		return "", err
	}
	suffix := strings.TrimSuffix(strings.TrimPrefix(temp, ".modpack-"), ".part")
	name := "PlanetCrafter-ModPack-" + suffix + ".pcmodpack"
	if err := dir.Rename(temp, name); err != nil {
		return "", err
	}
	return filepath.Join(dir.Name(), name), nil
}

// Keep the operation lock out of inventory scans. Check the saved settings
// revision and directory identity before and after every scan.
func (a *App) modpackSelection(requested string) (string, configRevision, os.FileInfo, error) {
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	root := a.config.Root
	manager := selectedManager(a.config, root)
	a.mu.Unlock()
	if requested == "" || requested != root {
		return "", configRevision{}, nil, errors.New("select and save the profile to review first")
	}
	if err := a.verifySavedManager(root, manager); err != nil {
		return "", configRevision{}, nil, err
	}
	current, err := resolveRoot(root)
	if err != nil || current != root {
		return "", configRevision{}, nil, errors.New("the saved profile directory moved or is unavailable")
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || bridgeReparse(info) {
		return "", configRevision{}, nil, errors.New("the saved profile directory could not be verified")
	}
	return manager, a.diskRevision, info, nil
}

type modpackRelease struct {
	dll        string
	sha256     string
	version    string
	releases   string
	bundleName string
}

const playerSyncReleases = "https://github.com/supere989/planetcrafter-player-sync/releases"

// A download link requires the name and digest of a reviewed release.
var modpackReleases = []modpackRelease{
	{bridgeDLL, "04dda57cff03146c99a8413eb98b9aa8a7034c72b3b436ea18a40763dde4c688", "0.4.0", playerSyncReleases, "PlanetCrafterPlayerSync"},
	{bridgeDLL, "17aec2624955a3608b2352710fc51525de9a6d841304e71db92df1fa9fc2fd11", "0.3.2", playerSyncReleases, "PlanetCrafterPlayerSync"},
	{"RoverGears.dll", "a145ed0673e60d2c190159d8e854ea7b70204a60e217f72169237c8eb9e87fa7", "1.2.0", "https://github.com/supere989/RoverGears/releases", ""},
	{bridgeDLL, "7434c9a2134d7124eb0846f36fb51e910e393d3d78fefc0a982ac584e6ea880c", "0.5.0", playerSyncReleases, "PlanetCrafterPlayerSync"},
	{bridgeDLL, "118813708eb71e5f6b3c35664b3539e23667519e87ac4862a8f0c8d445cfb26d", "0.5.1", playerSyncReleases, "PlanetCrafterPlayerSync"},
	{bridgeDLL, "3ea542bb83e6aadfac725b52796b34fba225fa577f44a7c66a8f5d0bc62146d4", "0.5.2", playerSyncReleases, "PlanetCrafterPlayerSync"},
}

func resolveModpackSources(plan *modpackPlan, manager string) {
	if plan.Entries == nil {
		plan.Entries = []modpackEntry{}
	}
	if plan.Warnings == nil {
		plan.Warnings = []string{}
	}
	unverified := 0
	for i := range plan.Entries {
		entry := &plan.Entries[i]
		entry.Source, entry.ReleaseURL, entry.ManagerURL = "manual", "", ""
		if release, ok := findModpackRelease(entry.ID, entry.SHA256); ok {
			entry.Version = release.version
			entry.Source = "github"
			entry.ReleaseURL = release.releases + "/tag/v" + release.version
			format := modpackArchiveFormat(manager)
			if release.bundleName != "" && format != "" {
				entry.Source = "manager"
				entry.ManagerURL = release.releases + "/download/v" + release.version + "/" +
					release.bundleName + "-" + release.version + "-" + format + ".zip"
			}
		}
		if entry.Source == "manual" && entry.Status != "installed" {
			unverified++
		}
	}
	if unverified > 0 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf("No verified download is available for %d package(s) that need review.", unverified))
	}
}

func modpackArchiveFormat(manager string) string {
	switch manager {
	case "r2modman", "thunderstore":
		return "thunderstore"
	case "vortex", "modconfmenu":
		return manager
	default:
		return ""
	}
}
