package desktop

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"
)

const profileVaultPollInterval = 30 * time.Second

type profileVaultRemote interface {
	Get(context.Context) ([]byte, string, error)
	Put(context.Context, []byte, string) (string, error)
	Delete(context.Context, string) error
	Reference() string
	Close()
}

type profileVaultReasonTarget struct {
	profile string
	mod     string
}

type profileVaultState struct {
	binding    profileVaultKeyBinding
	owner      [32]byte
	hasOwner   bool
	wake       chan struct{}
	cancel     context.CancelFunc
	generation uint64
	forcePull  bool
	status     string
	doc        vaultDocument
	etag       string
	reference  string
	pulledAt   time.Time
	updatedAt  time.Time
	lastWrite  time.Time
	observed   map[string]vaultProfile
	reasons    map[profileVaultReasonTarget]string
}

type profileVaultView struct {
	Available      bool           `json:"available"`
	Enabled        bool           `json:"enabled"`
	Unlocked       bool           `json:"unlocked"`
	NeedsDesktop   bool           `json:"needsDesktop"`
	Busy           bool           `json:"busy"`
	DeletePending  bool           `json:"deletePending"`
	SupportPatches bool           `json:"supportPatches"`
	Status         string         `json:"status"`
	UpdatedAt      int64          `json:"updatedAt"`
	Reference      string         `json:"reference,omitempty"`
	Profiles       []vaultProfile `json:"profiles"`
}

func (a *App) profileVaultViewLocked() profileVaultView {
	v := &a.profileVault
	view := profileVaultView{
		Available: a.config.Server == defaultService, Enabled: a.config.ProfileVaultEnabled,
		Unlocked: v.hasOwner, NeedsDesktop: !v.binding.ready && !v.hasOwner,
		DeletePending: a.config.ProfileVaultDelete, SupportPatches: a.config.SupportPatches, Busy: v.cancel != nil,
		Status: v.status, Reference: v.reference, Profiles: []vaultProfile{},
	}
	switch {
	case !view.Available && (view.Enabled || view.DeletePending):
		view.Status = "paused"
	case !view.Enabled && !view.DeletePending && view.Status != "deleted":
		view.Status = "disabled"
	case !v.hasOwner && (view.Enabled || view.DeletePending) && view.Status != "unavailable":
		view.Status = "locked"
	case view.Status == "":
		view.Status = "waiting-for-profile"
	}
	if view.Enabled && view.Available && v.hasOwner {
		view.Profiles = slices.Clone(v.doc.Profiles)
		if view.Profiles == nil {
			view.Profiles = []vaultProfile{}
		}
	}
	if !v.updatedAt.IsZero() {
		view.UpdatedAt = v.updatedAt.UnixMilli()
	}
	return view
}

func (a *App) vaultCountLocked(name string) {
	if a.counters == nil {
		a.counters = make(map[string]uint64)
	}
	a.counters["Profile vault "+name]++
}

func (a *App) noteProfileVaultLocked(status, message string) {
	if status != a.profileVault.status && message != "" {
		a.record(event{time.Now().UTC(), "warn", "Player Sync", message})
	}
	a.profileVault.status = status
}

func (a *App) wakeProfileVaultLocked() {
	select {
	case a.profileVault.wake <- struct{}{}:
	default:
	}
}

func (a *App) invalidateProfileVaultLocked() {
	v := &a.profileVault
	v.generation++
	v.binding.challenge = ""
	if v.cancel != nil {
		v.cancel()
	}
	a.wakeProfileVaultLocked()
}

func (a *App) clearProfileVaultLocked(keepReference bool) {
	v := &a.profileVault
	clear(v.owner[:])
	v.hasOwner = false
	v.doc = vaultDocument{}
	v.etag = ""
	v.pulledAt = time.Time{}
	v.lastWrite = time.Time{}
	v.binding.retryAt = time.Time{}
	v.observed = nil
	v.reasons = nil
	if !keepReference {
		v.reference = ""
		v.updatedAt = time.Time{}
	}
}

func (a *App) getProfileVault(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.profileVaultViewLocked()
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, view)
}

type profileVaultForm struct {
	Action    string `json:"action"`
	ProfileID string `json:"profileId,omitempty"`
	ModID     string `json:"modId,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

func (a *App) postProfileVault(w http.ResponseWriter, r *http.Request) {
	var form profileVaultForm
	r.Body = http.MaxBytesReader(w, r.Body, 2048)
	if !readJSON(w, r, &form) {
		return
	}
	if form.Action != "reason" && (form.ProfileID != "" || form.ModID != "" || form.Reason != "") {
		writeError(w, http.StatusBadRequest, errors.New("unexpected profile record fields"))
		return
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	code, err := a.changeProfileVaultLocked(form)
	view := a.profileVaultViewLocked()
	a.mu.Unlock()
	if err != nil {
		writeError(w, code, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

// Changing the persisted preference takes the same operation lock as the
// other desktop settings. Network requests are always owned by the worker.
func (a *App) changeProfileVaultLocked(form profileVaultForm) (int, error) {
	v := &a.profileVault
	c := a.config
	switch form.Action {
	case "enable":
		if c.ProfileVaultDelete {
			return http.StatusConflict, errors.New("finish deleting the saved profile record before enabling sync")
		}
		if c.Server != defaultService {
			return http.StatusConflict, errors.New("profile record sync requires the official Player Sync service")
		}
		if c.ProfileVaultEnabled {
			return http.StatusOK, nil
		}
		c.ProfileVaultEnabled = true
	case "disable":
		if c.ProfileVaultDelete || !c.ProfileVaultEnabled {
			return http.StatusOK, nil
		}
		c.ProfileVaultEnabled = false
		c.SupportPatches = false
	case "delete":
		if c.ProfileVaultDelete {
			v.binding.retryAt = time.Time{}
			v.forcePull = true
			a.wakeProfileVaultLocked()
			return http.StatusOK, nil
		}
		if c.Server != defaultService {
			return http.StatusConflict, errors.New("select the official Player Sync service to delete the profile record")
		}
		c.ProfileVaultEnabled = false
		c.ProfileVaultDelete = true
		c.SupportPatches = false
	case "support-patches-on", "support-patches-off":
		enabled := form.Action == "support-patches-on"
		if enabled && (!c.ProfileVaultEnabled || c.ProfileVaultDelete || c.Server != defaultService) {
			return http.StatusConflict, errors.New("enable profile records on the official Player Sync service first")
		}
		if enabled == c.SupportPatches {
			return http.StatusOK, nil
		}
		c.SupportPatches = enabled
	case "refresh":
		if !c.ProfileVaultEnabled && !c.ProfileVaultDelete {
			return http.StatusConflict, errors.New("enable profile record sync before refreshing")
		}
		v.binding.retryAt = time.Time{}
		v.forcePull = true
		a.wakeProfileVaultLocked()
		return http.StatusOK, nil
	case "reason":
		if !c.ProfileVaultEnabled || !v.hasOwner || c.Server != defaultService {
			return http.StatusConflict, errors.New("open the online profile record before noting a reason")
		}
		index := profileVaultIndex(v.doc, form.ProfileID)
		if index < 0 {
			return http.StatusBadRequest, errors.New("choose a mod in the saved profile record")
		}
		profile := v.doc.Profiles[index]
		profile.Mods = slices.Clone(profile.Mods)
		if !annotateVaultMod(&profile, form.ModID, form.Reason) {
			return http.StatusBadRequest, errors.New("choose a reason for a mod recorded as disabled")
		}
		target := profileVaultReasonTarget{profile: form.ProfileID, mod: form.ModID}
		if v.reasons == nil {
			v.reasons = make(map[profileVaultReasonTarget]string)
		}
		if _, pending := v.reasons[target]; !pending && len(v.reasons) >= 32 {
			return http.StatusConflict, errors.New("profile record updates are waiting to be saved")
		}
		v.reasons[target] = form.Reason
		a.vaultCountLocked("reasons queued")
		a.wakeProfileVaultLocked()
		return http.StatusOK, nil
	default:
		return http.StatusBadRequest, errors.New("unknown profile record action")
	}
	if err := a.save(c); err != nil {
		a.vaultCountLocked("preference saves failed")
		return http.StatusInternalServerError, errors.New("could not save the profile record preference")
	}
	a.config = c
	a.invalidateProfileVaultLocked()
	switch form.Action {
	case "enable":
		v.status = "locked"
		a.vaultCountLocked("enabled")
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Profile records enabled for the player and authorized support staff."})
	case "disable":
		a.clearProfileVaultLocked(true)
		v.status = "disabled"
		a.vaultCountLocked("disabled")
	case "delete":
		v.status = "deleting"
		v.doc = vaultDocument{}
		v.observed = nil
		v.reasons = nil
		a.vaultCountLocked("deletions requested")
	case "support-patches-on":
		a.vaultCountLocked("automatic support patches authorized")
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Automatic signed support patches enabled for the selected shared Managed profile."})
	case "support-patches-off":
		a.vaultCountLocked("automatic support patches disabled")
		a.record(event{time.Now().UTC(), "info", "Player Sync", "Automatic support patches disabled."})
	}
	return http.StatusOK, nil
}

func profileVaultIndex(doc vaultDocument, id string) int {
	return slices.IndexFunc(doc.Profiles, func(p vaultProfile) bool { return p.ID == id })
}
