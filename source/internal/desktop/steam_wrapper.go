package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// The setting belongs to Planet Crafter alone. Steam substitutes its own
// command, including the original Proton launcher and any invitation.
func installedSteamOptions() string {
	exe, err := os.Executable()
	if err != nil {
		return ""
	}
	return steamOptionsFor(filepath.Dir(exe), runtime.GOOS)
}

func steamOptionsFor(dir, platform string) string {
	base := filepath.Join(dir, "player-sync-steam")
	if !filepath.IsAbs(dir) || !safeSteamLaunchArgument(base) || strings.ContainsAny(base, "$%") {
		return ""
	}
	windows := base + ".exe"
	for _, file := range []string{windows, base} {
		if file == base && platform != "linux" {
			continue
		}
		fi, err := os.Lstat(file)
		if err != nil || !fi.Mode().IsRegular() || fi.Size() == 0 || file == base && fi.Mode().Perm()&0111 == 0 {
			return ""
		}
	}
	switch platform {
	case "windows":
		return "\"" + windows + "\" %command%"
	case "linux":
		return "\"" + base + "\" %command%"
	}
	return ""
}

func (a *App) getSteamLaunchOptions(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.steamOptions.view
	a.mu.Unlock()
	if view.State == "" {
		view = newSteamOptionsView("unavailable", "Steam setup is available in the installed Player Sync desktop.", "")
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) postSteamLaunchOptions(w http.ResponseWriter, r *http.Request) {
	var form struct {
		Action string `json:"action"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if !readJSON(w, r, &form) {
		return
	}
	if form.Action != "restore" && form.Action != "enable" {
		writeError(w, http.StatusBadRequest, errors.New("Choose restore or enable."))
		return
	}
	a.mu.Lock()
	setup := &a.steamOptions
	wake := setup.wake
	allowed := form.Action == "restore" && setup.view.CanRestore || form.Action == "enable" && setup.view.CanEnable
	if wake == nil || !allowed || setup.account == "" || setup.action.kind != "" {
		a.mu.Unlock()
		writeError(w, http.StatusConflict, errors.New("This Steam launch options action is no longer available."))
		return
	}
	setup.action = steamOptionsAction{kind: form.Action, account: setup.account}
	setup.view.CanRestore, setup.view.CanEnable = false, false
	view := setup.view
	a.counters["Steam launch setup actions queued"]++
	a.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
	writeJSON(w, http.StatusOK, view)
}

// One accepted invitation owns this short-lived handoff. No join codes,
// peer information, transfer capabilities or helper IDs go in snapshots.
type steamWrapperRequest struct {
	id, target, root string
	expires          time.Time
}

type steamWrapperForm struct {
	Action  string
	ID      string
	Connect string
	Offer   string
}

func (a *App) steamGuestHandoff(w http.ResponseWriter, r *http.Request) {
	var req steamWrapperForm
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if !readJSON(w, r, &req) {
		return
	}
	if !validSteamInviteConnect(req.Connect) {
		writeError(w, 400, errors.New("Invalid Steam invitation"))
		return
	}
	now := time.Now()
	digest := syncDigest([]byte(req.Connect))
	if req.Action == "begin" && req.ID == "" && req.Offer == "" {
		id, err := newFriendID()
		if err != nil {
			writeError(w, 500, errors.New("Could not receive this invitation"))
			return
		}
		a.mu.Lock()
		current := a.steamWrapper
		busy := a.gameOpen || a.sessionOwnsLaunchLocked() || a.hostLaunchActiveLocked() ||
			current.id != "" && now.Before(current.expires)
		if !busy {
			a.steamWrapper = steamWrapperRequest{id, digest, a.config.Root, now.Add(4 * time.Minute)}
		}
		a.mu.Unlock()
		if busy {
			a.sessionAudit("Steam helper busy", "warn", "Another launch or invitation is already active.")
			writeError(w, 409, errors.New("Another launch or invitation is already active"))
			return
		}
		if current.id != "" {
			a.sessionAudit("Steam helper expired", "warn", "The previous invitation expired while waiting for its host.")
		}
		a.sessionAudit("Steam helper waiting", "info", "Steam invitation accepted. Getting the host’s mods before launch.")
		writeJSON(w, 200, result{OK: true, ID: id})
		return
	}
	if (req.Action != "stage" && req.Action != "failed") || req.ID == "" {
		writeError(w, 400, errors.New("Invalid Steam handoff"))
		return
	}
	a.mu.Lock()
	current := a.steamWrapper
	valid := req.ID == current.id && current.target == digest && now.Before(current.expires) && current.root == a.config.Root
	if current.id == req.ID {
		a.steamWrapper = steamWrapperRequest{}
	}
	a.mu.Unlock()
	if !valid {
		a.sessionAudit("Steam helper stale", "warn", "This Steam invitation ended or changed before its files arrived.")
		writeError(w, 409, errors.New("Steam invitation changed or expired"))
		return
	}
	if req.Action == "failed" {
		a.sessionAudit("Steam helper host unavailable", "warn", "Could not get the host’s mods. Keep Player Sync open on both computers and try the Steam invitation again.")
		writeJSON(w, 200, result{OK: true})
		return
	}
	if !strings.HasPrefix(req.Offer, defaultService+"/prepare#") || len(req.Offer) > 512 {
		a.sessionAudit("Steam helper offer invalid", "warn", "The host did not return a valid preparation.")
		writeError(w, 400, errors.New("Invalid host response"))
		return
	}
	// This request is the original Steam launch. Wait on its own goroutine
	// and cancel staging if Steam closes it. Never make a second launch.
	deadline := time.Now().Add(5 * time.Minute)
	_ = http.NewResponseController(w).SetWriteDeadline(deadline.Add(5 * time.Second))
	ctx, cancel := context.WithDeadline(r.Context(), deadline)
	defer cancel()
	ch, abort, err := a.startNativeGuest(req.Connect, req.Offer)
	if err != nil {
		a.sessionAudit("Steam helper preparation refused", "warn", "Could not start guest preparation. Check the selected mod manager and the active session.")
		writeError(w, 409, errors.New("Could not prepare the guest installation"))
		return
	}
	select {
	case <-ctx.Done():
		abort()
		a.sessionAudit("Steam helper interrupted", "warn", "Steam canceled the invitation or the transfer timed out. The game stayed closed.")
		writeError(w, 408, errors.New("Steam invitation canceled or timed out"))
	case stage, ok := <-ch:
		if !ok || stage.Err != nil || stage.Assembly == "" || stage.Generation == "" || ctx.Err() != nil {
			abort()
			a.sessionAudit("Steam helper stage failure", "warn", "The host’s files could not be prepared. The game stayed closed.")
			writeError(w, 409, errors.New("Host files unavailable"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		err = json.NewEncoder(w).Encode(map[string]string{"assembly": stage.Assembly, "generation": stage.Generation})
		if err != nil {
			abort()
			a.sessionAudit("Steam helper release failed", "warn", "Steam disconnected before the prepared profile could be handed over.")
			return
		}
		a.sessionAudit("Steam helper released", "info", "The host’s mods are in place. Continuing the original Steam launch.")
	}
}
