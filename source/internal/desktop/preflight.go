package desktop

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/preflight"
)

type preflightTransport interface {
	Publish(context.Context, []byte, map[string][]byte) (string, time.Time, error)
	Review(context.Context, string) ([]byte, time.Time, error)
	Fetch(context.Context, string, []string) (map[string][]byte, error)
	Ready(context.Context, string, string) error
	Count(context.Context, string, string) (int, error)
	Cancel(context.Context, string) error
}

type preflightForm struct {
	Action        string   `json:"action"`
	Root          string   `json:"root,omitempty"`
	Revision      string   `json:"revision,omitempty"`
	Profile       string   `json:"profile,omitempty"`
	Source        string   `json:"source,omitempty"`
	Manager       string   `json:"manager,omitempty"`
	Selection     string   `json:"selection,omitempty"`
	AutoJoin      bool     `json:"autoJoin,omitempty"`
	Generation    string   `json:"generation,omitempty"`
	Link          string   `json:"link,omitempty"`
	ShareManifest bool     `json:"shareManifest,omitempty"`
	PrivateSHA256 []string `json:"privateSHA256,omitempty"`
}

type preflightFile struct {
	Path    string `json:"path"`
	SHA256  string `json:"sha256"`
	Size    int64  `json:"size"`
	Private bool   `json:"private"`
	Local   bool   `json:"local,omitempty"`
}

type preflightView struct {
	OK             bool                 `json:"ok"`
	Phase          string               `json:"phase"`
	Role           string               `json:"role,omitempty"`
	Message        string               `json:"message,omitempty"`
	Generation     string               `json:"generation,omitempty"`
	Expires        int64                `json:"expires,omitempty"`
	Link           string               `json:"link,omitempty"`
	ReadyCount     int                  `json:"readyCount"`
	AutoJoin       bool                 `json:"autoJoin,omitempty"`
	CanShareLive   bool                 `json:"canShareLive,omitempty"`
	RequiresShare  bool                 `json:"requiresShare"`
	SharingDefault bool                 `json:"sharingDefault,omitempty"`
	Packages       []preparationPackage `json:"packages,omitempty"`
	Required       []preflightFile      `json:"required,omitempty"`
	CacheBytes     int64                `json:"cacheBytes"`
	DownloadBytes  int64                `json:"downloadBytes"`
	TimingMS       map[string]int64     `json:"timingMs,omitempty"`
}

// App.mu protects a job's view, phase and references. Snapshot contents are
// immutable once installed. Workers copy inputs out before performing I/O.
type preflightJob struct {
	ctx       context.Context
	cancel    context.CancelFunc
	view      preflightView
	started   time.Time
	phaseAt   time.Time
	root      string
	manager   string
	effective string
	target    hostLaunchForm
	review    *managerHostTarget
	epoch     string
	targetKey string
	link      string
	digest    string
	expires   time.Time
	client    preflightTransport
	offer     preflightOffer
	private   map[string][]byte

	nativeRelease chan nativeGuestRelease
	nativeSent    bool
}

func (a *App) getPreflight(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.preflightViewLocked()
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, view)
}

func (a *App) preflightViewLocked() preflightView {
	view := preflightView{OK: true, Phase: "idle"}
	if a.preparation != nil {
		view = a.preparation.view
		view.TimingMS = maps.Clone(view.TimingMS)
	}
	if _, _, err := a.preflightHostConnectLocked(a.config.Root, time.Now()); err == nil {
		view.CanShareLive = true
	}
	return view
}

func (a *App) postPreflight(w http.ResponseWriter, r *http.Request) {
	if !a.sessionLocalOnly {
		writeError(w, http.StatusGone, errors.New("Use the Steam invitation to prepare a multiplayer session."))
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 32<<10)
	var form preflightForm
	if !readJSON(w, r, &form) {
		return
	}
	view, err := a.changePreflight(form)
	if err != nil {
		a.flag("Session preparation requests rejected", "warn", err.Error())
		writeError(w, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func (a *App) changePreflight(form preflightForm) (preflightView, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if form.Action == "host" || form.Action == "scan" || form.Action == "review" {
		if err := a.beginPreflightLocked(form); err != nil {
			return preflightView{}, err
		}
		return a.preflightViewLocked(), nil
	}
	job := a.preparation
	if job == nil || form.Generation == "" || form.Generation != job.view.Generation || !a.preflightCurrentLocked(job) {
		return preflightView{}, errors.New("This session preparation expired or the installation changed. Start a new preparation.")
	}
	switch form.Action {
	case "publish":
		if job.view.Phase != "hostReview" || !preflightApproved(job.private, form.PrivateSHA256) {
			return preflightView{}, errors.New("Approve every private file from the reviewed host profile before publishing.")
		}
		if err := a.suggestionWorkflowBlockedLocked("Session preparations", time.Now()); err != nil {
			return preflightView{}, err
		}
		offer, private := job.offer, job.private
		a.preflightPhaseLocked(job, "publishing", "Publishing the verified session and approved private files.")
		go a.publishPreflight(job, offer, private, job.digest)
	case "reveal":
		if job.view.Phase != "hostReady" {
			return preflightView{}, errors.New("Wait for preparation to finish before sharing the link.")
		}
		view := a.preflightViewLocked()
		view.Link = job.link
		return view, nil
	case "approve":
		if job.view.Phase != "guestReview" || job.offer.RequiresShare && !form.ShareManifest {
			return preflightView{}, errors.New("Review the current files and approve the host’s sharing requirement.")
		}
		if a.gameOpen || a.hostLaunchActiveLocked() || a.sessionOwnsLaunchLocked() || a.pendingSteamLaunchLocked(time.Now()) {
			return preflightView{}, errors.New("Close Planet Crafter and finish any active launch before starting preparation.")
		}
		if err := a.suggestionWorkflowBlockedLocked("Session preparations", time.Now()); err != nil {
			return preflightView{}, err
		}
		a.preflightPhaseLocked(job, "preparing", "Verifying cached files and obtaining the remaining packages.")
		go a.preparePreflightGuest(job, job.offer, job.link, job.digest, form.ShareManifest, job.expires)
	case "host-launch":
		if job.view.AutoJoin || job.view.Phase != "hostReady" || job.view.ReadyCount < 1 {
			return preflightView{}, errors.New("Wait for a guest to complete preparation before launching the reviewed host profile.")
		}
		if _, err := a.startHostLaunchLocked(job.target, job); err != nil {
			return preflightView{}, err
		}
	case "cancel":
		a.endPreflightLocked(job, "canceled", "Session preparation was canceled.")
	default:
		return preflightView{}, errors.New("Choose a supported session preparation action.")
	}
	return a.preflightViewLocked(), nil
}

func (a *App) beginPreflightLocked(form preflightForm) error {
	if a.sessionParent == nil || a.sessionParent.Err() != nil {
		return errors.New("The desktop monitor is unavailable.")
	}
	root := a.config.Root
	manager := selectedManager(a.config, root)
	if root == "" || manager == "unknown" {
		return errors.New("Select your Planet Crafter installation before preparing a session.")
	}
	if !preflightFinished(a.preparation) {
		return errors.New("Finish or cancel the current session preparation first.")
	}
	now := time.Now()
	var epoch, targetKey string
	if form.AutoJoin && form.Action != "review" {
		code, currentEpoch, err := a.preflightHostConnectLocked(root, now)
		if err != nil {
			return errors.New("Open your online world before inviting guests through Steam.")
		}
		epoch, targetKey = currentEpoch, syncDigest([]byte(code))
	}
	if (epoch == "" && a.sessionOwnsLaunchLocked()) || a.hostLaunchActiveLocked() || a.pendingSteamLaunchLocked(now) {
		return errors.New("Finish the active Planet Crafter session or launch before starting preparation.")
	}
	if err := a.suggestionWorkflowBlockedLocked("Session preparations", time.Now()); err != nil {
		return err
	}
	target := hostLaunchForm{Action: "start", Root: form.Root, Revision: form.Revision, Profile: form.Profile,
		Source: form.Source, Manager: form.Manager, Selection: form.Selection}
	if form.Action != "review" {
		if target.Source == "manager" {
			if !validManagerHostForm(target) || target.Root != root || target.Manager != manager {
				return errors.New("Refresh the selected manager profile before sharing its mods.")
			}
		} else if target.Source != "" || target.Manager != "" || target.Selection != "" || target.Root != root ||
			target.Revision == "" || len(target.Revision) > 128 || !packProfileIDPattern.MatchString(target.Profile) {
			return errors.New("Select an active ModPack profile and refresh the host review.")
		}
	}
	if form.Action == "review" && (form.Link == "" || len(form.Link) > 4096) {
		return errors.New("Open a Player Sync preparation invitation.")
	}
	generation, err := newFriendID()
	if err != nil {
		return errors.New("Could not identify this preparation request.")
	}
	client := a.preparationClient
	if client == nil {
		client = preflight.NewClient(defaultService)
	}
	ctx, cancel := context.WithCancel(a.sessionParent)
	job := &preflightJob{
		ctx: ctx, cancel: cancel, client: client, root: root, manager: manager,
		epoch: epoch, targetKey: targetKey,
		started: now, phaseAt: now, expires: now.Add(20 * time.Minute),
		view: preflightView{OK: true, Generation: generation, TimingMS: make(map[string]int64)},
	}
	job.view.Expires = job.expires.Unix()
	a.preparation = job
	if form.Action == "review" {
		job.link = strings.TrimSpace(form.Link)
		job.view.Role = "guest"
		a.preflightPhaseLocked(job, "reviewing", "Opening the host’s preparation invitation.")
		go a.reviewPreflightGuest(job, job.link)
	} else {
		job.target = target
		job.view.Role = "host"
		job.view.AutoJoin = epoch != ""
		a.preflightPhaseLocked(job, "scanning", "Reviewing the active profile and published package versions.")
		go a.scanPreflightHost(job)
	}
	return nil
}

func preflightFinished(job *preflightJob) bool {
	return job == nil || job.view.Phase == "failed" || job.view.Phase == "canceled" || job.view.Phase == "expired" ||
		job.view.AutoJoin && job.view.Phase == "guestReady"
}

// Caller holds a.mu. The encrypted offer may contain the native target only
// while this exact world is still hosting.
func (a *App) preflightHostTargetLocked(job *preflightJob, now time.Time) (string, bool) {
	code, epoch, err := a.preflightHostConnectLocked(job.root, now)
	return code, err == nil && epoch == job.epoch && syncDigest([]byte(code)) == job.targetKey
}

func (a *App) preflightCurrentLocked(job *preflightJob) bool {
	return a.preparation == job && !preflightFinished(job) && job.ctx.Err() == nil && time.Now().Before(job.expires) &&
		a.config.Root == job.root && selectedManager(a.config, a.config.Root) == job.manager
}

func (a *App) preflightPhaseLocked(job *preflightJob, phase, message string) {
	now := time.Now()
	if old := job.view.Phase; old != "" {
		job.view.TimingMS[old] += now.Sub(job.phaseAt).Milliseconds()
	}
	job.phaseAt = now
	job.view.TimingMS["total"] = now.Sub(job.started).Milliseconds()
	job.view.Phase, job.view.Message = phase, redact(message)
	level := "info"
	if phase == "failed" || phase == "expired" {
		level = "warn"
	}
	a.counters["Session preparation "+phase]++
	a.record(event{now.UTC(), level, "Player Sync", job.view.Message})
	a.capturePreparationWorkflowLocked(job.view.Role, phase, now)
}

func preflightApproved(private map[string][]byte, approvals []string) bool {
	if len(approvals) != len(private) {
		return false
	}
	for i, digest := range approvals {
		if private[digest] == nil || slices.Contains(approvals[:i], digest) {
			return false
		}
	}
	return true
}

func (a *App) endPreflightLocked(job *preflightJob, phase, message string) {
	a.preflightPhaseLocked(job, phase, message)
	a.finishNativeGuestReleaseLocked(job, nativeGuestRelease{Err: errors.New(job.view.Message)})
	job.cancel()
	job.private = nil
	if job.view.Role == "host" && job.link != "" {
		go a.revokePreflight(job.client, job.link)
	}
	if job.view.Role == "guest" && job.digest != "" {
		go a.cancelPreparationGuest(job.root, job.digest, job.ctx.Done())
	}
	job.link = ""
}

func (a *App) revokePreflight(client preflightTransport, link string) {
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	if err := client.Cancel(ctx, link); err != nil {
		a.flag("Session preparation revocation failed", "warn", "Could not revoke the guest preparation immediately. It will expire automatically.")
	}
}

func (a *App) failPreflight(job *preflightJob, message string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.preflightCurrentLocked(job) {
		a.endPreflightLocked(job, "failed", message)
	}
}

func (a *App) watchPreflight(ctx context.Context) {
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			a.mu.Lock()
			if job := a.preparation; !preflightFinished(job) {
				a.endPreflightLocked(job, "canceled", "The desktop monitor ended preparation.")
			}
			a.mu.Unlock()
			return
		case now := <-ticker.C:
			a.mu.Lock()
			if job := a.preparation; !preflightFinished(job) {
				switch {
				case !now.Before(job.expires):
					a.endPreflightLocked(job, "expired", "The preparation invitation expired.")
				case a.config.Root != job.root || selectedManager(a.config, a.config.Root) != job.manager:
					a.endPreflightLocked(job, "canceled", "The selected installation changed during preparation.")
				case job.epoch != "":
					if _, ok := a.preflightHostTargetLocked(job, now); !ok {
						a.endPreflightLocked(job, "canceled", "The online world ended. Send a fresh Steam invitation after hosting again.")
					}
				}
			}
			a.mu.Unlock()
		}
	}
}
