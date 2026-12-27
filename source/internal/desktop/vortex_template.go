package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

type templateMod struct{ ID, Folder, Version string }
type templateSource struct {
	Schema                   int
	Updated                  int64 `json:"updated_ms"`
	Instance, Profile, Scope string
	Mods                     []templateMod
}

func readTemplateSource(dir, root, assigned string) (templateSource, vortexGameProfiles, error) {
	var s templateSource
	game, view := currentVortexProfileGame(filepath.Dir(root))
	if assigned == "" || !view.Fresh || game.HostBusy || game.ActiveID != assigned || game.DeployedID != assigned || game.GameID != "planetcrafter" {
		return s, game, errors.New("Activate and deploy the assigned Planet Crafter profile in Vortex first")
	}
	d, e := os.OpenRoot(dir)
	if e != nil {
		return s, game, e
	}
	defer d.Close()
	raw, ok, e := readF7File(d, "vortex-template.json", 512<<10)
	if e != nil || !ok || json.Unmarshal(raw, &s) != nil || s.Schema != 1 || s.Instance != game.Instance || s.Profile != assigned || s.Scope == "" || s.Scope != game.HostScope || time.Since(time.UnixMilli(s.Updated)) > vortexProfilesAge || s.Updated > time.Now().Add(5*time.Second).UnixMilli() || len(s.Mods) == 0 {
		return s, game, errors.New("Waiting for a fresh enabled-mod list from the Player Sync Vortex extension")
	}
	seen := map[string]bool{}
	for _, m := range s.Mods {
		k := strings.ToLower(m.Folder)
		if m.ID == "" || !vortexRelative(m.Folder) || filepath.Base(m.Folder) != m.Folder || seen[k] {
			return s, game, errors.New("Ambiguous enabled package in Vortex")
		}
		seen[k] = true
	}
	return s, game, nil
}

// Capture and isolated preparation share the manifest and ownership checks.
func templateFiles(ctx context.Context, root string, s templateSource, game vortexGameProfiles) (map[string]nativeFiles, []string, error) {
	prepared, err := reconcileVortexFiles(ctx, root, s, game, nil, nil)
	return prepared.groups, prepared.recovered, err
}

func (a *App) captureTemplate(ctx context.Context, root, tools string) (nativeProfile, error) {
	var empty nativeProfile
	a.mu.Lock()
	owner := a.config.StartupProfiles[root]
	selected := a.config.Root == root && selectedManager(a.config, root) == "vortex"
	a.mu.Unlock()
	if !selected || owner.Manager != "vortex" {
		return empty, errors.New("Select the assigned Vortex installation to capture its template")
	}
	if e := a.verifySavedManager(root, "vortex"); e != nil {
		return empty, e
	}
	s, game, e := readTemplateSource(a.dir, root, owner.ManagerProfile)
	if e != nil {
		return empty, e
	}
	home := filepath.Join(a.dir, "Managed")
	groups, extra, e := templateFiles(ctx, root, s, game)
	if e != nil {
		return empty, e
	}
	var keys []string
	for label, files := range groups {
		p, e := nativeStore(ctx, home, tools, label, true, files)
		if e != nil {
			return empty, e
		}
		keys = append(keys, p.Key)
	}
	slices.Sort(keys)
	now, current, e := readTemplateSource(a.dir, root, owner.ManagerProfile)
	if e != nil || !sameHostVortexProfile(game, current) || now.Scope != s.Scope || !slices.Equal(s.Mods, now.Mods) {
		return empty, errors.New("Vortex changed during capture. Try again after deployment")
	}
	c, e := nativeList(home)
	if e != nil {
		return empty, e
	}
	for _, p := range c.Profiles {
		if p.SourceID == s.Profile && p.Instance == s.Instance && slices.Equal(p.Keys, keys) && slices.Equal(p.Mods, s.Mods) {
			if _, e := os.Stat(p.Root); e == nil {
				return p, nil
			}
		}
	}
	label := "Vortex"
	for _, profile := range game.Profiles {
		if profile.ID == s.Profile {
			label = profile.Name
		}
	}
	runes := []rune(label)
	if len(runes) > 38 {
		label = string(runes[:38])
	}
	stamp := time.Now()
	name := label + " · " + stamp.Format("2006-01-02 15:04:05")
	info := nativeProfile{SourceID: s.Profile, Instance: s.Instance, Mods: s.Mods, Recovered: extra, Created: stamp.Unix()}
	return a.nativeDeploy(ctx, root, name, keys, info)
}
