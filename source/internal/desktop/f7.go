package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	bridgeID   = "player-sync"
	bridgeDLL  = "PlayerSyncPlugin.dll"
	bridgeGUID = "local.planetcrafter.playersync"
)

type f7View struct {
	F7Ownership     string `json:"f7_ownership"`
	F7Path          string `json:"f7_path"`
	F7Disabled      bool   `json:"f7_disabled"`
	F7Pending       bool   `json:"f7_pending"`
	F7FlagsVerified bool   `json:"f7_flags_verified"`
	F7Problem       string `json:"f7_problem"`
	F7Loaded        bool   `json:"f7_loaded"`
	F7LogVersion    string `json:"f7_log_version"`
	F7Evidence      string `json:"f7_log_evidence"`
	F7LogError      bool   `json:"f7_log_error"`
	F7Export        bool   `json:"f7_export"`
	F7Claim         bool   `json:"f7_claim"`
	F7Release       bool   `json:"f7_release"`
	F7ClaimPath     string `json:"f7_claim_path"`
}

func (v *f7View) issue(message string) {
	if v.F7Problem != "" {
		v.F7Problem += " "
	}
	v.F7Problem += message
}

func inspectF7(root *os.Root, owner string, withLog bool) f7View {
	v := f7View{F7Ownership: "ambiguous", F7Release: owner != "", F7ClaimPath: owner}
	path, info, err := bridgeCandidate(root, nil)
	metadata, metadataErr := f7ExternalMetadata(root)
	v.F7Path = path
	switch {
	case err != nil || metadataErr != nil:
		v.issue("Could not establish who manages this bridge. Review the selected installation and deployed DLLs.")
	case metadata:
		v.F7Ownership = "external"
		v.issue("A mod manager tracks this bridge. Use that manager to update it.")
	case path == "":
		v.F7Ownership = "absent"
	case info == nil:
		v.F7Ownership = "external"
		v.issue("The deployed bridge is a link or uses a manager package directory.")
	case owner == path:
		v.F7Ownership = "modconfmenu"
	default:
		v.F7Ownership = "unclaimed"
	}
	flagsOK := true
	if disabled, err := bridgeDisabled(root); err == nil {
		v.F7Disabled = disabled
	} else {
		flagsOK = false
		v.issue("Could not verify ModConfMenu's disabled GUID list.")
	}
	if pending, err := bridgePending(root); err == nil {
		v.F7Pending = pending
	} else {
		flagsOK = false
		v.issue("Could not verify ModConfMenu's pending import list.")
	}
	if v.F7Disabled {
		v.issue("The Player Sync GUID is disabled in ModConfMenu.")
	}
	if v.F7Pending {
		v.issue("A Player Sync import is already pending. Restart modded and check the result before importing again.")
	}
	clear := flagsOK && !v.F7Pending && !v.F7Disabled
	v.F7FlagsVerified = flagsOK
	v.F7Export = clear && (v.F7Ownership == "absent" || v.F7Ownership == "modconfmenu")
	v.F7Claim = clear && v.F7Ownership == "unclaimed"
	if withLog {
		var installed time.Time
		if info != nil {
			installed = info.ModTime()
		}
		v.F7Loaded, v.F7LogError, v.F7Evidence, v.F7LogVersion = lastF7Log(root, installed)
	}
	return v
}

// bridgeCandidate returns a path with nil info for known external deployments.
func bridgeCandidate(root *os.Root, links *vortexLinkInventory) (string, fs.FileInfo, error) {
	if err := verifyDirectory(root, "plugins", false); err != nil {
		return "", nil, err
	}
	var copies []string
	count := 0
	err := fs.WalkDir(root.FS(), "plugins", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		count++
		if count > 12000 {
			return errors.New("profile inventory exceeds the scan limit")
		}
		if strings.EqualFold(entry.Name(), bridgeDLL) {
			copies = append(copies, path)
			return nil
		}
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil || bridgeReparse(info) {
				return errors.New("unverified redirected directory in plugin inventory")
			}
		} else if entry.Type()&fs.ModeSymlink != 0 {
			if link, err := entry.Info(); err == nil && links.knownLeaf(path, link) {
				return nil
			}
			info, err := root.Stat(path)
			if (err != nil && !strings.EqualFold(filepath.Ext(path), ".dll")) ||
				(err == nil && info.IsDir()) {
				return errors.New("unverified linked directory in plugin inventory")
			}
		}
		return nil
	})
	if err != nil || len(copies) > 1 {
		return "", nil, errors.New("bridge inventory is incomplete or contains duplicates")
	}
	if len(copies) == 0 {
		return "", nil, nil
	}
	path := copies[0]
	if !strings.EqualFold(filepath.ToSlash(path), "plugins/"+bridgeDLL) &&
		!strings.EqualFold(filepath.ToSlash(path), "plugins/Local-PlayerSync/"+bridgeDLL) {
		return path, nil, nil
	}
	if err := configDirectory(root, filepath.ToSlash(filepath.Dir(path))); err != nil {
		return path, nil, err
	}
	info, err := root.Lstat(path)
	if err != nil {
		return path, nil, err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 || bridgeReparse(info) {
		return path, nil, nil
	}
	f, err := root.Open(path)
	if err != nil {
		return path, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return path, nil, errors.New("bridge file changed during inspection")
	}
	linked, err := bridgeHardLink(f, opened)
	if err != nil || linked {
		return path, nil, err
	}
	return path, info, nil
}

func f7ExternalMetadata(root *os.Root) (bool, error) {
	game, err := os.OpenRoot(filepath.Dir(root.Name()))
	if err != nil {
		return false, err
	}
	defer game.Close()
	checks := []struct {
		root *os.Root
		file string
	}{
		{game, "mods.yml"}, {game, "mods.yaml"},
		{root, "mods.yml"}, {root, "mods.yaml"},
	}
	for _, dir := range []struct {
		root *os.Root
		path string
	}{{game, "."}, {root, "."}, {root, "plugins"}} {
		folder, err := openVortexDirectories(dir.root, dir.path)
		if err != nil {
			return false, err
		}
		names, err := vortexManifestNames(folder)
		folder.Close()
		if err != nil {
			return false, err
		}
		for _, name := range names {
			checks = append(checks, struct {
				root *os.Root
				file string
			}{dir.root, filepath.Join(dir.path, name)})
		}
	}
	for _, check := range checks {
		data, present, err := readF7File(check.root, check.file, 2<<20)
		if err != nil {
			return false, err
		}
		if present {
			s := normalized(string(data))
			if strings.Contains(s, "playersync") || strings.Contains(s, "localplanetcrafterplayersync") {
				return true, nil
			}
		}
	}
	return false, nil
}

func readF7File(root *os.Root, path string, limit int64) ([]byte, bool, error) {
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > limit {
		return nil, false, errors.New("unsupported ModConfMenu or manager metadata file")
	}
	f, err := root.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	current, err := f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return nil, false, errors.New("metadata file changed during inspection")
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		return nil, false, errors.New("ModConfMenu or manager metadata could not be read within its limit")
	}
	return bytes.TrimPrefix(b, []byte{0xef, 0xbb, 0xbf}), true, nil
}

func configDirectory(root *os.Root, path string) error {
	info, err := root.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || bridgeReparse(info) {
		return errors.New("unverified redirected configuration directory")
	}
	return nil
}

func bridgeDisabled(root *os.Root) (bool, error) {
	if err := configDirectory(root, "config"); err != nil {
		return false, err
	}
	data, present, err := readF7File(root, "config/modconfmenu.disabled.json", 128<<10)
	if err != nil || !present {
		return false, err
	}
	var disabled struct {
		Version int      `json:"version"`
		GUIDs   []string `json:"guids"`
	}
	if err := json.Unmarshal(data, &disabled); err != nil || disabled.Version != 1 || disabled.GUIDs == nil {
		return false, errors.New("invalid ModConfMenu disabled GUID list")
	}
	for _, guid := range disabled.GUIDs {
		if guid == "" || strings.TrimSpace(guid) != guid {
			return false, errors.New("invalid entry in ModConfMenu disabled GUID list")
		}
	}
	for _, guid := range disabled.GUIDs {
		if strings.EqualFold(guid, bridgeGUID) {
			return true, nil
		}
	}
	return false, nil
}

func bridgePending(root *os.Root) (bool, error) {
	imports := "config/modconfmenu-imports"
	if err := configDirectory(root, "config"); err != nil {
		return false, err
	}
	if err := configDirectory(root, imports); err != nil {
		return false, err
	}
	data, present, err := readF7File(root, imports+"/pending.json", 256<<10)
	if err != nil || !present {
		return false, err
	}
	var pending struct {
		Version int `json:"version"`
		Entries []struct {
			Staged string `json:"staged"`
			Target string `json:"target"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(data, &pending); err != nil || pending.Version != 1 || pending.Entries == nil {
		return false, errors.New("invalid pending ModConfMenu import list")
	}
	active := false
	for _, entry := range pending.Entries {
		target, valid := importBasename(entry.Target)
		if _, stagedValid := importBasename(entry.Staged); !valid || !stagedValid {
			return false, errors.New("invalid path in pending ModConfMenu import")
		}
		if strings.EqualFold(target, bridgeDLL) {
			active = true
		}
	}
	return active, nil
}

func importBasename(path string) (string, bool) {
	if path == "" || strings.ContainsAny(path, "\x00\n\r\t") || strings.TrimSpace(path) != path {
		return "", false
	}
	parts := strings.Split(strings.ReplaceAll(path, "\\", "/"), "/")
	for _, part := range parts {
		if part == ".." || part == "." {
			return "", false
		}
	}
	base := parts[len(parts)-1]
	return base, base != ""
}

func lastF7Log(root *os.Root, installed time.Time) (ready, loadError bool, evidence, version string) {
	info, err := root.Lstat("LogOutput.log")
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) {
		return false, false, "No readable BepInEx log yet.", ""
	}
	f, err := root.Open("LogOutput.log")
	if err != nil {
		return false, false, "The BepInEx log could not be opened.", ""
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return false, false, "The BepInEx log changed during inspection.", ""
	}
	const headWindow, tailWindow = 256 << 10, 128 << 10
	head, err := io.ReadAll(io.NewSectionReader(f, 0, headWindow))
	if err != nil {
		return false, false, "The BepInEx log could not be read.", ""
	}
	chunks := [][]byte{head}
	if opened.Size() > headWindow {
		start := max(headWindow, opened.Size()-tailWindow)
		recent, err := io.ReadAll(io.NewSectionReader(f, start, tailWindow))
		if err != nil {
			return false, false, "The recent BepInEx log could not be read.", ""
		}
		chunks = append(chunks, recent)
	}
	evidence = "No Player Sync startup marker found in the scanned log."
	for _, chunk := range chunks {
		for _, line := range bytes.Split(chunk, []byte{'\n'}) {
			m := logLine.FindStringSubmatch(strings.TrimSpace(string(line)))
			if len(m) == 0 {
				continue
			}
			level, source, msg := normalized(m[1]), normalized(m[2]), m[3]
			switch {
			case source == "bepinex" && strings.HasPrefix(msg, "BepInEx "):
				ready, loadError, evidence, version = false, false, "No Player Sync startup marker found after the most recent BepInEx startup.", ""
			case source == "bepinex" && strings.HasPrefix(msg, "Loading [PlanetCrafter Player Sync "):
				version = f7LoadingVersion(msg)
				ready, loadError, evidence = false, false, "BepInEx attempted to load Player Sync."
			case source == "modconfmenu" && strings.HasPrefix(msg, "dynamic load: loaded ["+bridgeGUID+"]"):
				ready, loadError, evidence, version = false, false, "ModConfMenu dynamically loaded the Player Sync bridge GUID.", ""
			case source == "planetcrafterplayersync" && (strings.HasPrefix(msg, "F7 report actions ready.") || strings.HasPrefix(msg, "ModConfMenu report actions ready.")):
				ready, loadError, evidence = true, false, "Player Sync registered its report actions in ModConfMenu."
			case (level == "error" || level == "fatal") && (source == "planetcrafterplayersync" ||
				((source == "bepinex" || source == "modconfmenu") && strings.Contains(normalized(msg), "playersync"))):
				ready, loadError, evidence = false, true, redact(msg)
				if len(evidence) > 512 {
					evidence = evidence[:512] + "…"
				}
			}
		}
	}
	if opened.ModTime().Before(installed) {
		return false, false, "The BepInEx log predates the installed bridge DLL.", version
	}
	return ready, loadError, evidence, version
}

func f7LoadingVersion(message string) string {
	raw := strings.TrimPrefix(message, "Loading [PlanetCrafter Player Sync ")
	version, _, valid := strings.Cut(raw, "]")
	if valid && sessionVersion.MatchString(version) {
		return version
	}
	return ""
}

func (a *App) claimF7(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID        string `json:"id"`
		Root      string `json:"root"`
		Path      string `json:"path"`
		Confirmed bool   `json:"confirmed"`
		Release   bool   `json:"release"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.ID != bridgeID || !req.Confirmed || req.Root == "" || req.Path == "" {
		writeError(w, 400, errors.New("confirm the reviewed Player Sync installation and DLL path"))
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	c := a.config
	a.mu.Unlock()
	if c.Root != req.Root {
		writeError(w, 409, errors.New("the selected installation changed since confirmation"))
		return
	}
	c.F7Owners = maps.Clone(c.F7Owners)
	if c.F7Owners == nil {
		c.F7Owners = make(map[string]map[string]string)
	}
	owners := maps.Clone(c.F7Owners[c.Root])
	if owners == nil {
		owners = make(map[string]string)
	}
	var view f7View
	if req.Release {
		if owners[bridgeID] != req.Path {
			writeError(w, 409, errors.New("the recorded ModConfMenu owner changed since confirmation"))
			return
		}
		delete(owners, bridgeID)
	} else {
		root, err := os.OpenRoot(c.Root)
		if err != nil {
			writeError(w, 409, err)
			return
		}
		defer root.Close()
		view = inspectF7(root, owners[bridgeID], true)
		if !view.F7Claim || view.F7Path != req.Path {
			writeError(w, 409, errors.New("cannot confirm ModConfMenu ownership for the current DLL. Refresh the installation and review its manager status."))
			return
		}
		owners[bridgeID] = req.Path
		view.F7Ownership, view.F7Claim, view.F7Export = "modconfmenu", false, true
		view.F7Release, view.F7ClaimPath = true, req.Path
	}
	c.F7Owners[c.Root] = owners
	if err := a.save(c); err != nil {
		writeError(w, 409, err)
		return
	}
	a.mu.Lock()
	a.config = c
	a.f7 = view
	a.mu.Unlock()
	if req.Release {
		a.flag("ModConfMenu ownership releases", "info", fmt.Sprintf("Released the ModConfMenu claim of %s", req.Path))
	} else {
		a.flag("ModConfMenu ownership confirmations", "info", fmt.Sprintf("Confirmed ModConfMenu ownership of %s", req.Path))
	}
	writeJSON(w, 200, result{OK: true})
}
