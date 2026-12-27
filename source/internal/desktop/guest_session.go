package desktop

import (
	"context"
	"errors"
	"path"
	"slices"
	"time"
)

const guestSessionLaunchWait = 90 * time.Second

var errGuestSessionChanged = errors.New("The selected installation or session changed")

type guestSessionFileView struct {
	ID     string `json:"id"`
	Name   string `json:"name"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

type guestSessionSettingsView struct {
	Count           int    `json:"count"`
	Status          string `json:"status"`
	Stacking        bool   `json:"stacking,omitempty"`
	StandaloneCraft bool   `json:"standaloneCraft,omitempty"`
}

type guestSessionView struct {
	ParentGeneration string                    `json:"parentGeneration,omitempty"`
	Peers            []steamHostPeerView       `json:"peers,omitempty"`
	Admission        string                    `json:"admission,omitempty"`
	ReturnedToMenu   bool                      `json:"returnedToMenu,omitempty"`
	OK               bool                      `json:"ok"`
	SteamInvite      bool                      `json:"steamInvite,omitempty"`
	RequiresShare    bool                      `json:"requiresShare,omitempty"`
	SharingDefault   bool                      `json:"sharingDefault,omitempty"`
	Role             string                    `json:"role,omitempty"`
	Phase            string                    `json:"phase"`
	Generation       string                    `json:"generation,omitempty"`
	Message          string                    `json:"message,omitempty"`
	Code             string                    `json:"code,omitempty"`
	Expires          int64                     `json:"expires,omitempty"`
	ReadyUntil       int64                     `json:"readyUntil,omitempty"`
	Required         []guestSessionFileView    `json:"required,omitempty"`
	HostSettings     *guestSessionSettingsView `json:"hostSettings,omitempty"`
	UI               []guestSessionFileView    `json:"ui,omitempty"`
	CacheHits        int                       `json:"cacheHits,omitempty"`
	CacheBytes       int64                     `json:"cacheBytes,omitempty"`
	DownloadBytes    int64                     `json:"downloadBytes,omitempty"`
	RetryPending     bool                      `json:"retryPending,omitempty"`
	PackageRecovery  *guestPackageRecoveryView `json:"packageRecovery,omitempty"`
}

// App.mu protects all session state. A single worker owns the transfer,
// preflight and private staging. The game watcher reconciles launch outcomes.
type guestSession struct {
	view            guestSessionView
	steam           *steamInviteState
	preparation     *guestPreparationRuntime
	root            string
	manager         string
	owner           string
	invite          string
	approve         chan []string
	cancel          context.CancelFunc
	ctx             context.Context
	launch          sessionLaunch
	validate        func(context.Context) error
	stage           sessionStage
	retainedStage   sessionStage
	launchUntil     time.Time
	revalidating    bool
	inboxCapturing  bool
	inboxQueued     bool
	cleaning        bool
	retryTicket     string
	retryMessage    string
	workerDone      bool
	cleanupAfter    time.Time
	shareManifest   bool
	packages        *guestPackageRecovery
}

func (a *App) guestSessionViewLocked(includeCode bool) guestSessionView {
	s := a.guestSession
	if s == nil {
		return guestSessionView{OK: true, Phase: "idle"}
	}
	v := s.view
	if s.steam != nil && s.steam.host != nil {
		v = a.hostSteamViewLocked(s)
	}
	v.Required = slices.Clone(v.Required)
	v.UI = slices.Clone(v.UI)
	v.PackageRecovery = a.guestPackageRecoveryViewLocked(s)
	if includeCode && !v.SteamInvite && v.Phase == "waiting" && v.Expires > time.Now().Unix() {
		v.Code = s.invite
	}
	if v.Phase == "ready" && v.ReadyUntil <= time.Now().Unix() {
		v.Phase, v.Message = "ended", "The session expired."
	}
	if v.HostSettings != nil && (!steamInviteCurrentPhase(v.Phase) || !a.sessionScopeLocked(s)) {
		v.HostSettings = nil
	}
	if v.Admission == "connected" {
		if !steamInviteCurrentPhase(v.Phase) {
			v.Admission = ""
		} else if !a.currentSteamGuestAdmissionLocked(s, time.Now()) {
			v.Admission = "unverified"
			v.Message = "Waiting for a current report from Planet Crafter."
		}
	}
	return v
}

func guestSessionFiles(files []sessionFile, ui bool) []guestSessionFileView {
	result := make([]guestSessionFileView, 0, len(files))
	for _, f := range files {
		id := f.SHA256
		if ui {
			id = modpackID(path.Base(f.Path))
		}
		result = append(result, guestSessionFileView{ID: id, Name: path.Base(f.Path), SHA256: f.SHA256, Size: f.Size})
	}
	return result
}

func guestSessionSettings(files []sessionFile, status string) *guestSessionSettingsView {
	view := &guestSessionSettingsView{Status: status}
	for _, file := range files {
		if sessionConfigForPath(file.Path) != nil {
			view.Count++
			switch file.Path {
			case steamInviteStackingPath:
				view.Stacking = true
			case craftFromContainersConfig:
				view.StandaloneCraft = true
			}
		}
	}
	return view
}

func (a *App) sessionScopeLocked(s *guestSession) bool {
	return a.sessionMemberLocked(s) && s.ctx.Err() == nil && a.config.Root == s.root &&
		selectedManager(a.config, s.root) == s.manager
}

func (a *App) sessionMemberLocked(s *guestSession) bool {
	if a.guestSession == s {
		return true
	}
	if s.steam == nil || s.steam.parent == nil || a.guestSession != s.steam.parent {
		return false
	}
	return slices.Contains(s.steam.parent.steam.host.peers, s)
}

func (a *App) sessionUpdate(s *guestSession, change func(*guestSessionView)) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.sessionScopeLocked(s) {
		return false
	}
	change(&s.view)
	a.guestHistoryObserveLocked(s, time.Now())
	return true
}

func (a *App) sessionAudit(code, level, message string) {
	a.flag("Temporary session "+code, level, message)
}

func (a *App) sessionReady(s *guestSession, receipt sessionReceipt) {
	if a.sessionUpdate(s, func(v *guestSessionView) {
		v.Phase, v.Message = "ready", "Session verified. Select Play."
		v.Expires, v.ReadyUntil = receipt.Expires, receipt.Expires
		if v.Role == "guest" && v.HostSettings != nil {
			// Replace the snapshot to keep earlier views immutable.
			settings := *v.HostSettings
			settings.Status = "staged"
			v.HostSettings = &settings
		}
	}) {
		a.sessionAudit("receipt accepted", "info", "The paired session accepted the guest’s signed readiness receipt.")
	}
}

func (a *App) sessionOwnsLaunchLocked() bool {
	if a.runtimeRoot != "" {
		return true
	}
	if a.guestSession == nil {
		return false
	}
	if a.guestSession.cleaning || a.guestSession.view.RetryPending {
		return true
	}
	if time.Now().Before(a.guestSession.launchUntil) {
		return true
	}
	switch a.guestSession.view.Phase {
	case "ready", "preparing", "waiting", "reviewing", "syncing", "launching", "running",
		"steamWaiting", "steamConfirm", "joining":
		return true
	}
	return false
}

func (a *App) sessionOwnsLaunch() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.sessionOwnsLaunchLocked()
}

func (a *App) completeGuestSession(s *guestSession, err error) {
	a.operations.Lock()
	defer a.operations.Unlock()
	wasCanceled := s.ctx.Err() != nil || errors.Is(err, context.Canceled)
	a.mu.Lock()
	now := time.Now()
	currentGuest := s.view.Role == "guest" && a.sessionScopeLocked(s)
	var packageError *guestPackageRequirementsError
	if currentGuest && s.view.SteamInvite && !wasCanceled && errors.As(err, &packageError) {
		s.packages = newGuestPackageRecovery(packageError.Requirements)
	}
	notifyHostFailure := err != nil && !wasCanceled && s.steam != nil && s.steam.parent != nil &&
		s.view.Role == "host" && s.view.Phase == "preparing" && s.steam.offer == nil &&
		now.Before(s.steam.deadline) && a.sessionScopeLocked(s) &&
		s.steam.parent.view.Phase == "steamWaiting"
	s.cancel()
	s.workerDone = true
	if s.steam != nil {
		s.steam.forget()
		s.steam.drop = nil
	}
	if s.preparation != nil {
		s.preparation.connect = ""
	}
	if a.sessionMemberLocked(s) && s.view.Phase != "ended" && (s.steam == nil || s.view.Phase != "failed") {
		s.view.Phase, s.view.Message = "ended", "The session ended."
		if err != nil && !wasCanceled {
			s.view.Phase, s.view.Message = "failed", redact(err.Error())
			// Admission finishes the invitation timeline. A later integrity
			// failure is a new incident, even while the game stays connected.
			if code := workflowSettingsFailureCode(err, s.stage.launched); currentGuest && code != "" {
				a.workflowMarkLocked(workflowMark{workflowGuest, code, "failed"}, nil, now)
			} else if currentGuest && s.steam != nil && a.workflow.active[workflowGuest] != nil {
				a.workflowMarkLocked(workflowMark{workflowGuest, "session_worker_failed", "failed"}, nil, now)
			}
		}
		s.view.ReadyUntil = 0
		s.view.Admission = ""
	}
	a.guestHistoryObserveLocked(s, now)
	if notifyHostFailure {
		s.steam.hostUnavailable = true
		a.queueSteamHostUnavailableLocked(s, now)
	}
	a.mu.Unlock()
	if err != nil && !wasCanceled {
		a.sessionAudit("failed", "warn", "The temporary session could not remain available. Check its status for details.")
		return
	}
	a.sessionAudit("ended", "info", "The temporary session ended.")
}
