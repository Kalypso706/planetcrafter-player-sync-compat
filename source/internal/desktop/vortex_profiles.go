package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	vortexProfilesFile  = "vortex-profiles.json"
	vortexProfilesLimit = 512 << 10
	vortexProfilesAge   = 60 * time.Second
)

var vortexProfileIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

type vortexProfile struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type vortexGameProfiles struct {
	Path        string          `json:"path"`
	Profiles    []vortexProfile `json:"profiles"`
	ActiveID    string          `json:"active_id"`
	DeployedID  string          `json:"deployed_id"`
	GameID      string          `json:"game_id,omitempty"`
	StagingPath string          `json:"staging_path,omitempty"`
	Instance    string          `json:"instance,omitempty"`
	HostScope   string          `json:"host_scope,omitempty"`
	HostBusy    bool            `json:"host_busy,omitempty"`
}

type vortexProfilesSnapshot struct {
	Schema    int                  `json:"schema"`
	UpdatedMS int64                `json:"updated_ms"`
	Games     []vortexGameProfiles `json:"games"`
}

type vortexProfilesView struct {
	Profiles   []vortexProfile `json:"profiles"`
	ActiveID   string          `json:"active_id"`
	DeployedID string          `json:"deployed_id"`
	Fresh      bool            `json:"fresh"`
	Problem    string          `json:"problem"`
	UpdatedMS  int64           `json:"updated_ms"`
}

func (a *App) getVortexProfiles(w http.ResponseWriter, r *http.Request) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil || !net.ParseIP(host).IsLoopback() {
		writeError(w, http.StatusForbidden, errors.New("Vortex profile discovery requires a local connection"))
		return
	}
	view := vortexProfilesView{Profiles: []vortexProfile{}}
	a.operations.Lock()
	a.mu.Lock()
	root := a.config.Root
	manager := selectedManager(a.config, root)
	a.mu.Unlock()
	var selectionErr error
	if root != "" && manager == "vortex" {
		selectionErr = a.verifySavedManager(root, manager)
	}
	a.operations.Unlock()
	if root == "" || manager != "vortex" {
		view.Problem = "Select a Vortex installation to see its profiles."
	} else if selectionErr != nil {
		view.Problem = "The selected Vortex installation changed. Review your selection in Settings."
	} else {
		_, view = currentVortexProfileGame(filepath.Dir(root))
		a.mu.Lock()
		unchanged := a.config.Root == root && selectedManager(a.config, root) == manager
		a.mu.Unlock()
		if !unchanged {
			view = vortexProfilesView{Profiles: []vortexProfile{}, Problem: "The selected installation changed. Refresh the Vortex profile list."}
		}
	}
	a.noteOnce("Vortex profiles discovered", "info", "Read the selected installation's local Vortex profile list.", view.Fresh)
	a.noteOnce("Vortex profiles unavailable", "warn", view.Problem, manager == "vortex" && root != "" && !view.Fresh)
	writeJSON(w, http.StatusOK, view)
}

func currentVortexProfileGame(gameDir string) (vortexGameProfiles, vortexProfilesView) {
	dir, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(dir) {
		return vortexGameProfiles{}, vortexProfilesView{
			Profiles: []vortexProfile{},
			Problem:  "Player Sync could not find the local Vortex profile snapshot.",
		}
	}
	return loadVortexProfileGame(filepath.Join(dir, "PlanetCrafterPlayerSync"), gameDir, time.Now())
}

func readVortexProfileGame(gameDir string) (vortexGameProfiles, error) {
	game, view := currentVortexProfileGame(gameDir)
	if !view.Fresh {
		return vortexGameProfiles{}, errors.New(view.Problem)
	}
	return game, nil
}

func readVortexManagerSelection(ctx context.Context, root string) (managerSelection, error) {
	if err := ctx.Err(); err != nil {
		return managerSelection{}, err
	}
	if !filepath.IsAbs(root) || !strings.EqualFold(filepath.Base(root), "BepInEx") {
		return managerSelection{}, errors.New("Select the Vortex-managed Planet Crafter game folder.")
	}
	game, view := currentVortexProfileGame(filepath.Dir(root))
	return vortexManagerSelection(root, game, view)
}

func vortexManagerSelection(root string, game vortexGameProfiles, view vortexProfilesView) (managerSelection, error) {
	selection := managerSelection{Root: root, Manager: "vortex"}
	if !view.Fresh {
		problem := view.Problem
		if problem == "" {
			problem = "Open Vortex to refresh its selected profile."
		}
		return selection, errors.New(problem)
	}
	if game.ActiveID == "" && len(game.Profiles) == 0 {
		return selection, errManagerSelectionEmpty
	}
	for _, profile := range game.Profiles {
		if profile.ID == game.ActiveID {
			selection.Name = vortexManagerSelectionName(profile, game.Profiles)
			break
		}
	}
	if selection.Name == "" || !sameHostVortexProfile(game, game) || !vortexHostNonce.MatchString(game.HostScope) {
		return selection, errors.New("Select Planet Crafter and its profile in Vortex, then refresh Game setup.")
	}
	if game.HostBusy || game.DeployedID != game.ActiveID {
		selection.Status = managerSelectionDeploying
		selection.Message = "Waiting for Vortex to deploy this profile. In Vortex, open Mods, then choose Manual apply (Deploy) from the … menu. Some versions call it Deploy Mods."
		if !game.HostBusy && game.DeployedID == "" && game.GameID == "planetcrafter" {
			selection.DeployIntent = vortexDeploymentIntent(root, game)
		}
		return selection, nil
	}
	// The connector updates its timestamp on each heartbeat. Only the
	// deployment identity belongs in the token that authorizes a launch.
	selection.Selection = setupDigest([]byte(strings.Join([]string{
		"vortex", steamPathKey(root), game.GameID, game.Instance,
		game.ActiveID, game.DeployedID, steamPathKey(game.StagingPath), game.HostScope,
	}, "\x00")))
	selection.Status = managerSelectionReady
	return selection, nil
}

// A request to confirm deployment identifies the active profile without
// certifying deployed files. Keep it distinct from a launch selection.
func vortexDeploymentIntent(root string, game vortexGameProfiles) string {
	return setupDigest([]byte(strings.Join([]string{
		"vortex-confirm-deployment", steamPathKey(root), game.GameID, game.Instance,
		game.ActiveID, steamPathKey(game.StagingPath), game.HostScope,
	}, "\x00")))
}

func vortexManagerSelectionName(selected vortexProfile, profiles []vortexProfile) string {
	var peers []string
	trimPrefix := strings.HasPrefix(selected.ID, "ps-") && len(selected.ID) > len("ps-")
	for _, profile := range profiles {
		if profile.ID != selected.ID && profile.Name == selected.Name {
			peers = append(peers, profile.ID)
			trimPrefix = trimPrefix && strings.HasPrefix(profile.ID, "ps-") && len(profile.ID) > len("ps-")
		}
	}
	if len(peers) == 0 {
		return selected.Name
	}
	id := selected.ID
	if trimPrefix {
		id = strings.TrimPrefix(id, "ps-")
	}
	for length := min(len(id), 6); length < len(id); length++ {
		candidate := id[:length]
		unique := true
		for _, peer := range peers {
			if trimPrefix {
				peer = strings.TrimPrefix(peer, "ps-")
			}
			if strings.HasPrefix(peer, candidate) {
				unique = false
				break
			}
		}
		if unique {
			return selected.Name + " · " + candidate
		}
	}
	return selected.Name + " · " + id
}

func loadVortexProfileGame(dir, gameDir string, now time.Time) (vortexGameProfiles, vortexProfilesView) {
	view := vortexProfilesView{Profiles: []vortexProfile{}}
	raw, err := readVortexProfiles(dir)
	if errors.Is(err, os.ErrNotExist) {
		view.Problem = "Install the Player Sync extension in Vortex and open Vortex to see its profiles."
		return vortexGameProfiles{}, view
	}
	if err != nil {
		view.Problem = "Player Sync could not read the local Vortex profile list. Reopen Vortex."
		return vortexGameProfiles{}, view
	}
	return vortexProfileGameFromJSON(raw, gameDir, now)
}

func vortexProfileGameFromJSON(raw []byte, gameDir string, now time.Time) (vortexGameProfiles, vortexProfilesView) {
	view := vortexProfilesView{Profiles: []vortexProfile{}}
	snapshot, err := decodeVortexProfiles(raw, now)
	if err != nil {
		view.Problem = "The local Vortex profile list could not be verified. Update or reopen Vortex."
		return vortexGameProfiles{}, view
	}
	view.UpdatedMS = snapshot.UpdatedMS
	var matches []vortexGameProfiles
	for _, game := range snapshot.Games {
		if sameVortexDirectory(game.Path, gameDir) {
			matches = append(matches, game)
		}
	}
	if len(matches) > 1 {
		view.Problem = "Multiple Vortex entries refer to the same game folder. Check the selected installation."
		return vortexGameProfiles{}, view
	}
	if len(matches) == 1 {
		game := matches[0]
		view.Profiles = game.Profiles
		if now.Sub(time.UnixMilli(snapshot.UpdatedMS)) > vortexProfilesAge {
			view.Problem = "Vortex profile information is out of date. Open Vortex to refresh the list."
			return vortexGameProfiles{}, view
		}
		view.Fresh = true
		view.ActiveID, view.DeployedID = game.ActiveID, game.DeployedID
		return game, view
	}
	view.Problem = "Vortex did not report profiles for the selected game folder. Check its game location in Vortex."
	return vortexGameProfiles{}, view
}

func readVortexProfiles(dir string) ([]byte, error) {
	root, err := openLocalInstallRoot(dir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	info, err := root.Lstat(vortexProfilesFile)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > vortexProfilesLimit {
		return nil, errors.New("unsupported Vortex profile snapshot")
	}
	f, err := setupOpenDLL(root, vortexProfilesFile, info)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if linked, err := bridgeHardLink(f, info); err != nil || linked {
		return nil, errors.New("the Vortex profile snapshot must be a private regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, vortexProfilesLimit+1))
	if err != nil || int64(len(raw)) != info.Size() {
		return nil, errors.New("the Vortex profile snapshot changed during inspection")
	}
	return raw, nil
}

func decodeVortexProfiles(raw []byte, now time.Time) (vortexProfilesSnapshot, error) {
	var snapshot vortexProfilesSnapshot
	invalid := errors.New("invalid Vortex profile snapshot")
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(raw) || decoder.Decode(&snapshot) != nil ||
		!errors.Is(decoder.Decode(new(any)), io.EOF) ||
		snapshot.Schema != 1 || snapshot.UpdatedMS <= 0 ||
		snapshot.UpdatedMS > now.Add(5*time.Second).UnixMilli() ||
		snapshot.Games == nil || len(snapshot.Games) > 32 {
		return snapshot, invalid
	}
	paths := make(map[string]bool, len(snapshot.Games))
	for _, game := range snapshot.Games {
		path := steamPathKey(filepath.Clean(game.Path))
		if !filepath.IsAbs(game.Path) || len(game.Path) > 4096 || !validPackText(game.Path, false) ||
			paths[path] || game.Profiles == nil || len(game.Profiles) > 256 ||
			(game.GameID != "" && !vortexProfileIDPattern.MatchString(game.GameID)) ||
			(game.Instance != "" && !vortexProfileIDPattern.MatchString(game.Instance)) ||
			(game.HostScope != "" && (!vortexHostNonce.MatchString(game.HostScope) ||
				game.ActiveID == "" || game.GameID == "" || game.Instance == "" || game.StagingPath == "")) ||
			(game.StagingPath != "" && (!filepath.IsAbs(game.StagingPath) ||
				len(game.StagingPath) > 4096 || !validPackText(game.StagingPath, false))) {
			return snapshot, invalid
		}
		paths[path] = true
		ids := make(map[string]bool, len(game.Profiles))
		for _, profile := range game.Profiles {
			if !vortexProfileIDPattern.MatchString(profile.ID) || ids[profile.ID] ||
				strings.TrimSpace(profile.Name) == "" || !validPackText(profile.Name, false) ||
				utf8.RuneCountInString(profile.Name) > 240 {
				return snapshot, invalid
			}
			ids[profile.ID] = true
		}
		if (game.ActiveID != "" && !ids[game.ActiveID]) ||
			(game.DeployedID != "" && game.DeployedID != game.ActiveID) {
			return snapshot, invalid
		}
	}
	return snapshot, nil
}
