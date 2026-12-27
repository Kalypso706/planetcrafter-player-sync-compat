package desktop

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"planetcrafter-player-sync/internal/desktopupdate"
)

const (
	desktopRestartLease  = 12 * time.Second
	desktopApplyWindow   = 30 * time.Second
	desktopInboxInterval = 15 * time.Second
	desktopFeedInterval  = 6 * time.Hour
	desktopFeedRetry     = 5 * time.Minute
	desktopFeedTimeout   = 10 * time.Second
)

// Set by private packaging only. The updater and bridge still compare the
// signed desktop version, never this display label.
var privateBuildNumber string

type desktopUpdateView struct {
	Supported      bool   `json:"supported"`
	Enabled        bool   `json:"enabled"`
	Current        string `json:"current"`
	Build          string `json:"build,omitempty"`
	Target         string `json:"target,omitempty"`
	Inbox          string `json:"inbox,omitempty"`
	Status         string `json:"status"`
	Message        string `json:"message"`
	ApplyRequested bool   `json:"apply_requested,omitempty"`
}

type desktopUpdater struct {
	root, inbox  string
	wake         chan struct{}
	stop         func()
	gate         sync.RWMutex // excludes new mutating requests during restart handoff
	mu           sync.Mutex
	view         desktopUpdateView
	cancel       context.CancelFunc
	restartUntil time.Time
	committed    bool
	applyVersion string
	applyUntil   time.Time

	// These fields belong to the update worker. Only explicit checks reset
	// the network retry timer before the next scheduled check.
	fetchRelease     func(context.Context) (desktopupdate.Feed, error)
	remote           desktopupdate.Feed
	remoteErr        error
	nextReleaseCheck time.Time
	failedDownload   string
	nextDownload     time.Time
}

func newDesktopUpdater(root string, stop func()) *desktopUpdater {
	if !filepath.IsAbs(root) || filepath.Base(root) != ".player-sync-public" || stop == nil {
		return nil
	}
	inbox := filepath.Join(root, "inbox")
	for _, dir := range []string{root, inbox} {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() || bridgeReparse(info) {
			return nil
		}
	}
	return &desktopUpdater{
		root: root, inbox: inbox, wake: make(chan struct{}, 1), stop: stop,
		fetchRelease: desktopupdate.FetchSession,
		view: desktopUpdateView{
			Supported: true, Enabled: true, Current: DesktopVersion, Inbox: inbox,
			Status: "waiting", Message: "Waiting to check for updates.",
		},
	}
}

func GameRunning(ctx context.Context) (bool, error) {
	return gameRunning(ctx)
}

func (a *App) desktopProvisionAllowed() bool {
	u := a.desktopUpdater
	if u == nil {
		return true
	}
	activation, err := desktopupdate.LoadActivation(u.root)
	return err == nil && activation.Trial == "" && !desktopupdate.Newer(activation.Current, DesktopVersion)
}

func (u *desktopUpdater) restartingLocked(now time.Time) bool {
	return u.committed || now.Before(u.restartUntil)
}

// Caller holds App.mu so the staged status and session deferral come from one snapshot.
func (a *App) desktopUpdateSnapshot() desktopUpdateView {
	u := a.desktopUpdater
	if u == nil {
		return desktopUpdateView{
			Current: DesktopVersion, Build: privateBuildNumber, Status: "unavailable",
			Message: "Open Player Sync with its desktop launcher to enable automatic updates.",
		}
	}
	u.mu.Lock()
	view := u.view
	view.Build = privateBuildNumber
	now := time.Now()
	restarting := u.restartingLocked(now)
	view.ApplyRequested = view.Status == "ready" && view.Enabled &&
		u.applyVersion == view.Target && now.Before(u.applyUntil)
	u.mu.Unlock()
	if restarting {
		view.Status, view.Message = "restarting", "The Player Sync desktop is restarting."
	} else if view.Status == "ready" {
		if why := a.desktopRestartBlockedLocked(now); why != "" {
			view.Status, view.Message = "deferred", why
		} else if view.ApplyRequested {
			view.Message = "Update requested. Player Sync will restart once the desktop is ready."
		}
	}
	return view
}

func (u *desktopUpdater) request() {
	select {
	case u.wake <- struct{}{}:
	default:
	}
}

func (u *desktopUpdater) enabled() (bool, error) {
	info, err := os.Lstat(filepath.Join(u.root, "disabled"))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Size() != 0 || bridgeReparse(info) {
		return false, errors.New("could not verify the desktop update setting")
	}
	return false, nil
}

func (u *desktopUpdater) setEnabled(enable bool) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	on, err := u.enabled()
	if err != nil {
		return err
	}
	file := filepath.Join(u.root, "disabled")
	switch {
	case on && !enable:
		f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		if err := f.Close(); err != nil {
			return err
		}
	case !on && enable:
		if err := os.Remove(file); err != nil {
			return err
		}
	}
	u.view.Enabled = enable
	u.applyVersion, u.applyUntil = "", time.Time{}
	if enable {
		u.view.Status, u.view.Message = "waiting", "Waiting to check for updates."
	} else {
		if u.cancel != nil {
			u.cancel()
		}
		u.view.Status, u.view.Message = "paused", "Automatic desktop updates are paused."
	}
	u.request()
	return nil
}

func (a *App) watchDesktopUpdates(parent context.Context) {
	u := a.desktopUpdater
	timer := time.NewTicker(desktopInboxInterval)
	defer timer.Stop()
	force := true
	for parent.Err() == nil {
		a.checkDesktopUpdate(parent, u, force)
		select {
		case <-parent.Done():
			return
		case <-u.wake:
			force = true
		case <-timer.C:
			force = false
		}
	}
}

func (a *App) checkDesktopUpdate(parent context.Context, u *desktopUpdater, force bool) {
	ctx, cancel := context.WithTimeout(parent, 12*time.Minute)
	defer cancel()
	u.mu.Lock()
	on, markerErr := u.enabled()
	if u.restartingLocked(time.Now()) {
		u.mu.Unlock()
		return
	}
	previous := u.view
	u.view.Enabled = on
	if markerErr != nil {
		u.view.Status, u.view.Message = "blocked", "The update pause setting cannot be read."
	} else if !on {
		u.view.Status, u.view.Message = "paused", "Automatic desktop updates are paused."
	}
	if !on {
		status, message := u.view.Status, u.view.Message
		u.mu.Unlock()
		if previous.Status != status && markerErr != nil {
			a.flag("Desktop update settings rejected", "warn", message)
		}
		return
	}
	u.cancel = cancel
	u.mu.Unlock()

	now := time.Now()
	if force {
		u.failedDownload = ""
		u.nextDownload = time.Time{}
	}
	if force || !now.Before(u.nextReleaseCheck) {
		u.mu.Lock()
		if ctx.Err() == nil && u.view.Enabled && !u.restartingLocked(time.Now()) && u.view.Status != "ready" {
			u.view.Status, u.view.Target, u.view.Message = "checking", "", "Checking for desktop updates."
		}
		u.mu.Unlock()
		checkCtx, endCheck := context.WithTimeout(ctx, desktopFeedTimeout)
		feed, err := u.fetchRelease(checkCtx)
		endCheck()
		if ctx.Err() == nil {
			u.remoteErr = err
			u.nextReleaseCheck = now.Add(desktopFeedInterval)
			if err == nil || errors.Is(err, fs.ErrNotExist) {
				u.remote = feed
			} else {
				u.nextReleaseCheck = now.Add(desktopFeedRetry)
			}
			a.mu.Lock()
			a.counters["Desktop release feed checks"]++
			a.mu.Unlock()
			a.noteOnce("Desktop release feed unavailable", "warn", "Player Sync could not verify the latest release feed. You can still use a signed offline kit.", err != nil && !errors.Is(err, fs.ErrNotExist))
		}
	}
	status, version, message := a.stageDesktopUpdate(ctx, u, previous)
	u.mu.Lock()
	u.cancel = nil
	if (ctx.Err() != nil && (!errors.Is(ctx.Err(), context.DeadlineExceeded) || !u.view.Enabled)) ||
		u.restartingLocked(time.Now()) {
		u.mu.Unlock()
		return
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		status, version, message = "blocked", "", "Desktop update verification timed out. Try checking again."
	}
	u.view.Status, u.view.Target, u.view.Message = status, version, message
	if status != "ready" || u.applyVersion != version {
		u.applyVersion, u.applyUntil = "", time.Time{}
	}
	u.mu.Unlock()
	a.mu.Lock()
	a.counters["Desktop update checks"]++
	a.mu.Unlock()
	if previous.Status != status || previous.Target != version || previous.Message != message {
		switch status {
		case "ready":
			a.flag("Desktop updates staged", "info", message)
		case "blocked", "rollback":
			a.flag("Desktop update "+status, "warn", message)
		}
	}
}

type desktopUpdateOffer struct {
	feed  desktopupdate.Feed
	local bool
}

func desktopUpdateOffers(local, remote desktopupdate.Feed) [2]desktopUpdateOffer {
	offers := [2]desktopUpdateOffer{{feed: local, local: true}, {feed: remote}}
	if desktopupdate.Newer(remote.Version, local.Version) {
		offers[0], offers[1] = offers[1], offers[0]
	}
	return offers
}

func (a *App) stageDesktopUpdate(ctx context.Context, u *desktopUpdater, previous desktopUpdateView) (status, version, message string) {
	activation, err := desktopupdate.LoadActivation(u.root)
	if err != nil {
		return "blocked", "", "The desktop launcher could not read the activation record."
	}
	current := DesktopVersion
	if desktopupdate.Newer(activation.Current, current) {
		current = activation.Current
	}

	stagePath := filepath.Join(u.root, "stage")
	staged, stageErr := desktopupdate.ReadStageFeed(stagePath)
	stagedVersion := ""
	if stageErr == nil && staged.Channel == desktopupdate.SessionChannel && desktopupdate.Newer(staged.Version, current) &&
		staged.Version != activation.Failed {
		if previous.Status == "ready" && previous.Target == staged.Version {
			stagedVersion = staged.Version
		} else if _, err := desktopupdate.VerifyStage(ctx, stagePath, runtime.GOOS, runtime.GOARCH, desktopupdate.EditionSession, current); err == nil {
			stagedVersion = staged.Version
		}
	}

	local, localErr := desktopupdate.ReadSessionFeed(u.inbox)
	badLocal := localErr != nil && !errors.Is(localErr, fs.ErrNotExist)
	if localErr != nil {
		local = desktopupdate.Feed{}
	}
	a.noteOnce("Offline desktop update feed rejected", "warn", "The offline update signature or manifest could not be verified.", badLocal)

	var failed desktopUpdateOffer
	var rollback string
	for _, offer := range desktopUpdateOffers(local, u.remote) {
		v := offer.feed.Version
		if !desktopupdate.Newer(v, current) {
			continue
		}
		if v == activation.Failed {
			rollback = v
			continue
		}
		if stagedVersion != "" && !desktopupdate.Newer(v, stagedVersion) {
			break
		}
		if !offer.local && u.failedDownload == v && time.Now().Before(u.nextDownload) {
			failed = offer
			continue
		}
		if ctx.Err() != nil {
			break
		}
		if err := stageSessionRelease(ctx, u, offer); err == nil {
			a.noteOnce("Desktop release download rejected", "info", "", false)
			a.noteOnce("Offline desktop package rejected", "info", "", false)
			return desktopUpdateReady(v)
		}
		if ctx.Err() != nil {
			break
		}
		if failed.feed.Version == "" {
			failed = offer
		}
		if offer.local {
			a.noteOnce("Offline desktop package rejected", "warn", "The offline update ZIP is incomplete or could not be verified.", true)
		} else {
			u.failedDownload, u.nextDownload = v, time.Now().Add(desktopFeedRetry)
			a.noteOnce("Desktop release download rejected", "warn", "The release archive could not be downloaded, verified or staged.", true)
		}
	}

	switch {
	case stagedVersion != "":
		return desktopUpdateReady(stagedVersion)
	case failed.feed.Version != "" && failed.local:
		return "blocked", failed.feed.Version, "The offline update ZIP could not be staged. Check that the complete ZIP and signed desktop-session.json are in the update folder."
	case failed.feed.Version != "":
		return "blocked", failed.feed.Version, "The desktop update could not be downloaded, verified or staged. Try checking again."
	case rollback != "":
		return "rollback", rollback, "The newer desktop did not start successfully. Player Sync returned to the previous version."
	case badLocal:
		return "blocked", "", "The offline update signature or manifest could not be verified."
	case u.remoteErr == nil:
		return "current", "", "Player Sync is up to date."
	case errors.Is(u.remoteErr, fs.ErrNotExist):
		return "waiting", "", "No desktop update is available yet."
	default:
		return "offline", "", "The online update check is unavailable. You can still use a signed offline kit."
	}
}

func stageSessionRelease(ctx context.Context, u *desktopUpdater, offer desktopUpdateOffer) error {
	feed := offer.feed
	asset, err := feed.Select(runtime.GOOS, runtime.GOARCH, desktopupdate.EditionSession)
	if err != nil {
		return err
	}
	temp, err := os.MkdirTemp(u.root, "incoming-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(temp) // scratch directory created by this worker
	u.mu.Lock()
	if ctx.Err() != nil || !u.view.Enabled || u.restartingLocked(time.Now()) {
		u.mu.Unlock()
		return errors.New("desktop staging paused or superseded")
	}
	u.view.Status, u.view.Target, u.view.Message = "staging", feed.Version, "Verifying and staging the desktop update."
	u.mu.Unlock()

	if offer.local {
		err = desktopupdate.StageLocal(ctx, temp, u.inbox, feed, asset)
	} else {
		err = desktopupdate.Stage(ctx, temp, feed, asset)
	}
	if err != nil {
		return err
	}

	u.mu.Lock()
	defer u.mu.Unlock()
	if ctx.Err() != nil || !u.view.Enabled || u.restartingLocked(time.Now()) {
		return errors.New("desktop staging paused or superseded")
	}
	if err := desktopupdate.QuarantineStage(u.root); err != nil {
		return err
	}
	return os.Rename(temp, filepath.Join(u.root, "stage"))
}

func desktopUpdateReady(version string) (status, target, message string) {
	return "ready", version, "A verified desktop update is staged. Player Sync restarts when the game and desktop are idle."
}

func (a *App) beginDesktopOperation() (func(), bool) {
	u := a.desktopUpdater
	if u == nil {
		return func() {}, true
	}
	if !u.gate.TryRLock() {
		return nil, false
	}
	u.mu.Lock()
	restarting := u.restartingLocked(time.Now())
	u.mu.Unlock()
	if restarting {
		u.gate.RUnlock()
		return nil, false
	}
	return u.gate.RUnlock, true
}

func (a *App) getDesktopUpdate(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	view := a.desktopUpdateSnapshot()
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, view)
}

func (a *App) postDesktopUpdate(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	var form struct {
		Action  string `json:"action"`
		Version string `json:"version,omitempty"`
	}
	if !readJSON(w, r, &form) {
		return
	}
	u := a.desktopUpdater
	if u == nil {
		writeError(w, http.StatusConflict, errors.New("start Player Sync with its desktop launcher to enable automatic updates"))
		return
	}
	if form.Action == "claim-restart" || form.Action == "commit-restart" {
		if err := a.desktopRestart(r.Context(), form.Version, form.Action == "commit-restart"); err != nil {
			a.noteOnce("Desktop restart deferred", "info", err.Error(), true)
			writeError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusOK, struct {
			OK      bool   `json:"ok"`
			Restart bool   `json:"restart"`
			Version string `json:"version"`
		}{true, true, form.Version})
		if form.Action == "commit-restart" {
			_ = http.NewResponseController(w).Flush()
			u.stop()
		}
		return
	}
	done, ok := a.beginDesktopOperation()
	if !ok {
		writeError(w, http.StatusConflict, errors.New("Player Sync is preparing to restart"))
		return
	}
	defer done()
	switch form.Action {
	case "check":
		u.request()
	case "apply":
		if err := a.requestDesktopApply(form.Version); err != nil {
			a.flag("Desktop update apply rejected", "warn", err.Error())
			writeError(w, http.StatusConflict, err)
			return
		}
	case "pause", "resume":
		if err := u.setEnabled(form.Action == "resume"); err != nil {
			a.flag("Desktop update settings rejected", "warn", "Could not save the desktop update setting.")
			writeError(w, http.StatusConflict, errors.New("could not save the desktop update setting"))
			return
		}
	default:
		writeError(w, http.StatusBadRequest, errors.New("unknown desktop update action"))
		return
	}
	a.getDesktopUpdate(w, r)
}

func (a *App) requestDesktopApply(version string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if blocked := a.desktopRestartBlockedLocked(now); blocked != "" {
		return errors.New(blocked)
	}
	u := a.desktopUpdater
	u.mu.Lock()
	defer u.mu.Unlock()
	if !u.view.Enabled || u.restartingLocked(now) || u.view.Status != "ready" ||
		!desktopupdate.IsVersion(version) || version != u.view.Target {
		return errors.New("The verified desktop update is no longer ready. Check for updates again.")
	}
	if u.applyVersion == version && now.Before(u.applyUntil) {
		return nil
	}
	u.applyVersion, u.applyUntil = version, now.Add(desktopApplyWindow)
	a.counters["Desktop update apply requests"]++
	a.record(event{now.UTC(), "info", "Player Sync", "Apply requested for the staged desktop update."})
	return nil
}

func (a *App) desktopRestart(ctx context.Context, version string, commit bool) error {
	u := a.desktopUpdater
	if !u.gate.TryLock() {
		return errors.New("The desktop is finishing a request.")
	}
	defer u.gate.Unlock()
	if !a.modManagerMu.TryLock() {
		return errors.New("A mod manager operation is still running.")
	}
	defer a.modManagerMu.Unlock()
	if !a.launchMu.TryLock() {
		return errors.New("A game launch is still in progress.")
	}
	defer a.launchMu.Unlock()
	if !a.operations.TryLock() {
		return errors.New("An installation operation is still running.")
	}
	defer a.operations.Unlock()

	a.mu.Lock()
	blocked := a.desktopRestartBlockedLocked(time.Now())
	a.mu.Unlock()
	if blocked != "" {
		return errors.New(blocked)
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil || running || ctx.Err() != nil {
		return errors.New("Waiting for Planet Crafter to close before restarting Player Sync.")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	if blocked := a.desktopRestartBlockedLocked(now); blocked != "" {
		return errors.New(blocked)
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if on, err := u.enabled(); err != nil || !on || !u.view.Enabled ||
		u.view.Status != "ready" || version == "" || version != u.view.Target ||
		commit != u.restartingLocked(now) || u.committed {
		return errors.New("The staged update or restart permission changed.")
	}
	if commit {
		u.committed = true
		a.counters["Desktop restarts committed"]++
		a.record(event{now.UTC(), "info", "Player Sync", "Player Sync is restarting to apply a verified desktop update."})
	} else {
		u.restartUntil = now.Add(desktopRestartLease)
		a.counters["Desktop restart grants"]++
	}
	return nil
}

func (a *App) desktopRestartBlockedLocked(now time.Time) string {
	switch {
	case a.gameOpen || a.gameState != "closed":
		return "Waiting for Planet Crafter to close before restarting Player Sync."
	case a.gameLaunch != nil || a.pendingSteamLaunchLocked(now) ||
		a.steamRestartCompetingLaunchLocked(steamLaunchBaseline{}, now):
		return "Waiting for the pending Steam launch."
	case a.sessionOwnsLaunchLocked() || a.hostLaunchActiveLocked() ||
		a.guestSession != nil && !a.guestSession.workerDone ||
		a.isolatedPlay != nil || !preflightFinished(a.preparation):
		return "Waiting for the multiplayer session to finish."
	case a.initializationActiveLocked() || a.profileInventory.view.Busy || a.assistant.active != 0:
		return "Waiting for the desktop to finish its work."
	case a.guestPackageRecoveryActiveLocked():
		return "Waiting for Player Sync to finish checking the guest packages."
	case a.friendDrop != nil && a.friendDrop.pending():
		return "Finish the mod delivery or clear the mod inbox before restarting Player Sync."
	case a.repairPeer.busy ||
		a.repairPeer.session != nil && a.repairPeer.session.phase != "closed" ||
		len(a.liveRepairs.pending) != 0 || a.workflow.cancel != nil || len(a.workflow.queue) != 0 ||
		a.startupMod.capture != nil || a.startupMod.delivery != nil:
		return "Waiting for live repairs or reports to finish."
	}
	return ""
}
