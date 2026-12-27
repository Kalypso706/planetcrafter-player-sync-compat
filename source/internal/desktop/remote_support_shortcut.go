package desktop

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"net/http"
	"time"
)

type remoteSupportShortcutState struct {
	scope      workflowScope
	generation uint64
	configured bool
	failed     bool
}

type remoteSupportShortcutView struct {
	Configured bool `json:"configured"`
	Hidden     bool `json:"hidden"`
}

const supportShortcutCheckInterval = 5 * time.Second

func (a *App) watchRemoteSupportShortcut(ctx context.Context) {
	ticker := time.NewTicker(supportShortcutCheckInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		a.refreshRemoteSupportShortcut(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) remoteSupportShortcutLocked() remoteSupportShortcutView {
	return remoteSupportShortcutView{
		Configured: a.supportShortcut.scope == a.workflowScopeLocked() && a.supportShortcut.configured,
		Hidden:     a.config.HideSupportShortcut[a.config.Root],
	}
}

func readLocalSupportSetting(ctx context.Context, rootPath string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	root, err := openVortexAbsoluteDirectory(rootPath)
	if err != nil {
		return false, err
	}
	if root == nil {
		return false, errors.New("the local support profile is redirected")
	}
	defer root.Close()
	data, err := readLocalDiagnosticConfig(ctx, root, localReportingConfig)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	fields := []localDiagnosticField{{"Research", "Enabled"}, {"Reporting", "AutoReportErrors"}}
	values, err := localDiagnosticValues(data, fields)
	return values[fields[0]] == "true" && values[fields[1]] == "true", err
}

// The worker reads bounded local configuration outside a.mu.
// The view is only a discoverability preference and never grants support access.
func (a *App) refreshRemoteSupportShortcut(ctx context.Context, now time.Time) {
	a.mu.Lock()
	scope, previous := a.workflowScopeLocked(), a.supportShortcut
	a.mu.Unlock()
	if scope.root == "" || ctx.Err() != nil {
		return
	}
	configured, err := readLocalSupportSetting(ctx, scope.root)
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || scope != a.workflowScopeLocked() || previous.generation != a.supportShortcut.generation {
		a.counters["Remote support settings checks superseded"]++
		return
	}
	a.counters["Remote support settings checked"]++
	failed := err != nil
	if failed {
		a.counters["Remote support settings checks failed"]++
		if !previous.failed || scope != previous.scope {
			a.record(event{now.UTC(), "warn", "Player Sync", "Could not verify the local settings for the Remote support shortcut."})
		}
	}
	if configured && !previous.configured {
		a.counters["Remote support shortcut configured"]++
	}
	a.supportShortcut = remoteSupportShortcutState{scope, previous.generation, configured, failed}
}

func (a *App) changeRemoteSupportShortcut(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action string `json:"action"`
		Root   string `json:"root"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if !readJSON(w, r, &req) {
		return
	}
	if req.Action != "hide" && req.Action != "auto" && req.Action != "open" {
		writeError(w, http.StatusBadRequest, errors.New("choose a Remote support shortcut action"))
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	c, view := a.config, a.remoteSupportShortcutLocked()
	if req.Root == "" || req.Root != c.Root {
		a.counters["Remote support shortcut actions superseded"]++
		a.mu.Unlock()
		writeError(w, http.StatusConflict, errors.New("the selected profile changed. Refresh Diagnostics"))
		return
	}
	if req.Action == "open" {
		if !view.Configured || view.Hidden {
			a.counters["Remote support shortcuts unavailable"]++
			a.mu.Unlock()
			writeError(w, http.StatusConflict, errors.New("the Remote support shortcut is unavailable"))
			return
		}
		a.counters["Remote support shortcuts opened"]++
		a.mu.Unlock()
		writeJSON(w, http.StatusOK, result{OK: true})
		return
	}
	a.mu.Unlock()

	hide := req.Action == "hide"
	if view.Hidden != hide {
		c.HideSupportShortcut = maps.Clone(c.HideSupportShortcut)
		if hide {
			if c.HideSupportShortcut == nil {
				c.HideSupportShortcut = make(map[string]bool)
			}
			c.HideSupportShortcut[req.Root] = true
		} else {
			delete(c.HideSupportShortcut, req.Root)
		}
		if err := a.save(c); err != nil {
			a.flag("Remote support shortcut save failures", "warn", "Could not save the local Remote support shortcut preference.")
			writeError(w, http.StatusInternalServerError, err)
			return
		}
		a.mu.Lock()
		a.config.HideSupportShortcut = c.HideSupportShortcut
		a.counters["Remote support shortcut preferences saved"]++
		a.mu.Unlock()
	}
	writeJSON(w, http.StatusOK, result{OK: true})
}
