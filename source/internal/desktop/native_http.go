package desktop

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sort"
)

type templateView struct {
	Profiles   []nativeProfile
	Assigned   string
	Vortex     string
	Captured   string
	Deployment string
}

func (a *App) libraryRequest(w http.ResponseWriter, r *http.Request) {
	var view templateView
	a.mu.Lock()
	root := a.config.Root
	for candidate, owner := range a.config.StartupProfiles {
		if owner.Manager == "vortex" && (candidate == root || view.Vortex == "") {
			view.Vortex = candidate
			view.Assigned = owner.ManagerProfile
		}
	}
	a.mu.Unlock()
	if root == view.Vortex && view.Assigned != "" {
		if source, _, e := readTemplateSource(a.dir, root, view.Assigned); e == nil {
			view.Deployment = setupDigest([]byte(source.Scope + source.Profile))
		}
	}
	if r.Method == "POST" {
		var req struct{ Root, Profile string }
		if !readJSON(w, r, &req) {
			return
		}
		if req.Root != root || req.Profile != view.Assigned || root != view.Vortex {
			writeError(w, 409, errors.New("The assigned Vortex profile changed. Refresh Game setup"))
			return
		}
		bin, err := os.Executable()
		if err != nil {
			writeError(w, 500, err)
			return
		}
		err = a.changeLocalMod(r, func() error { return r.Context().Err() }, func() error {
			p, e := a.captureTemplate(r.Context(), root, filepath.Join(filepath.Dir(bin), "library-tools"))
			view.Captured = p.Root
			return e
		})
		if err != nil {
			writeError(w, 409, err)
			return
		}
	}
	a.operations.Lock()
	c, err := nativeList(filepath.Join(a.dir, "Managed"))
	a.operations.Unlock()
	if err != nil {
		writeError(w, 500, err)
		return
	}
	view.Profiles = []nativeProfile{}
	for _, p := range c.Profiles {
		if p.SourceID == view.Assigned && p.SourceID != "" {
			view.Profiles = append(view.Profiles, p)
		}
	}
	sort.Slice(view.Profiles, func(i, j int) bool { return view.Profiles[i].Created > view.Profiles[j].Created })
	writeJSON(w, 200, view)
}
