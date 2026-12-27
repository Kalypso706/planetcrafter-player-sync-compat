package desktop

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"
)

type guestSessionForm struct {
	Action        string   `json:"action"`
	Code          string   `json:"code,omitempty"`
	Generation    string   `json:"generation,omitempty"`
	UIIDs         []string `json:"uiIDs,omitempty"`
	ShareManifest bool     `json:"shareManifest,omitempty"`
}

func (a *App) guestSessionStatus(w http.ResponseWriter, _ *http.Request) {
	a.mu.Lock()
	v := a.guestSessionViewLocked(true)
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, v)
}

func (a *App) guestSessionHandler(h packExchangeHTTP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		var f guestSessionForm
		if !readJSON(w, r, &f) {
			a.sessionAudit("invalid request", "warn", "A temporary session request was invalid.")
			return
		}
		var view guestSessionView
		var err error
		if f.Action == "create" || f.Action == "join" {
			view, err = a.openGuestSession(h, f)
		} else {
			view, err = a.changeGuestSessionWithExchange(h, f)
		}
		if err != nil {
			a.sessionAudit("request denied", "warn", "A temporary session request could not proceed.")
			writeError(w, http.StatusConflict, err)
			return
		}
		writeJSON(w, http.StatusOK, view)
	}
}

func (a *App) openGuestSession(h packExchangeHTTP, f guestSessionForm) (guestSessionView, error) {
	if f.Generation != "" || len(f.UIIDs) != 0 || f.ShareManifest || (f.Action == "create" && f.Code != "") {
		return guestSessionView{}, errors.New("The session request has unexpected fields")
	}
	role, invite := "host", ""
	if f.Action == "join" {
		role = "guest"
		text := strings.ToUpper(strings.TrimSpace(f.Code))
		if strings.HasPrefix(text, "S-") {
			return guestSessionView{}, errors.New("This code is from an older Player Sync release. Update both desktops and ask for a new code.")
		}
		raw, ok := strings.CutPrefix(text, sessionCodePrefix)
		var err error
		invite, err = canonicalPackInvite(raw)
		if !ok || err != nil {
			return guestSessionView{}, errors.New("Enter a temporary session code beginning with " + sessionCodePrefix)
		}
	} else {
		invite = newPackInvite()
	}
	gen, err := newFriendID()
	if err != nil {
		return guestSessionView{}, errors.New("Could not create a temporary session")
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.sessionParent == nil || a.sessionParent.Err() != nil {
		return guestSessionView{}, errors.New("The desktop monitor is unavailable")
	}
	if a.sessionOwnsLaunchLocked() || (a.guestSession != nil &&
		(!a.guestSession.workerDone || a.guestSession.stage.Root != "" || a.guestSession.retainedStage.Root != "")) {
		return guestSessionView{}, errors.New("End the current temporary session and close the game before starting another")
	}
	root := a.config.Root
	manager := selectedManager(a.config, root)
	if root == "" || manager == "unknown" {
		return guestSessionView{}, errors.New("Choose a game installation and its mod manager first")
	}
	if err := a.suggestionWorkflowBlockedLocked("Temporary sessions", time.Now()); err != nil {
		return guestSessionView{}, err
	}
	ctx, cancel := context.WithTimeout(a.sessionParent, sessionLifetime)
	s := &guestSession{
		root: root, manager: manager, owner: a.config.F7Owners[root][bridgeID],
		approve: make(chan []string, 1), cancel: cancel, ctx: ctx,
		view: guestSessionView{OK: true, Role: role, Phase: "preparing", Generation: gen,
			Message: "Preparing the temporary session…"},
	}
	if role == "host" {
		s.invite = sessionCodePrefix + invite
	}
	a.replaceGuestSessionLocked(s)
	v := a.guestSessionViewLocked(false)
	v.Code = s.invite
	go a.runGuestSession(h, s, sessionCodePrefix+invite)
	return v, nil
}

func (a *App) changeGuestSession(f guestSessionForm) (guestSessionView, error) {
	return a.changeGuestSessionWithExchange(officialPackExchange(), f)
}

func (a *App) changeGuestSessionWithExchange(h packExchangeHTTP, f guestSessionForm) (guestSessionView, error) {
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	now := time.Now()
	a.expireSteamHostPresenceLocked(now)
	s := a.guestSession
	if s != nil && s.steam != nil && s.steam.host != nil && s.view.Generation != f.Generation {
		index := slices.IndexFunc(s.steam.host.peers, func(peer *guestSession) bool {
			return peer.view.Generation == f.Generation
		})
		if index >= 0 {
			s = s.steam.host.peers[index]
		}
	}
	if s == nil || f.Generation == "" || s.view.Generation != f.Generation || f.Code != "" || !a.sessionScopeLocked(s) {
		a.mu.Unlock()
		return guestSessionView{}, errGuestSessionChanged
	}
	var activity string
	switch f.Action {
	case "approve":
		if s.steam != nil && !now.Before(s.steam.deadline) {
			a.mu.Unlock()
			return guestSessionView{}, errors.New("Player Sync stopped waiting for the invitation. Use a fresh invitation from the loaded world")
		}
		if s.view.Role != "guest" || s.view.Phase != "reviewing" || !allowedSessionUI(s.view.UI, f.UIIDs) {
			a.mu.Unlock()
			return guestSessionView{}, errors.New("The review changed. Review the offered mods and select compatible UI mods again")
		}
		if s.steam != nil && s.steam.requiresShare && !f.ShareManifest {
			a.mu.Unlock()
			a.sessionAudit("required sharing approval refused", "warn", "A guest Steam review attempted to continue without required inventory-sharing approval.")
			return guestSessionView{}, errors.New("This host requires inventory sharing. Approve sharing for this temporary session or decline the invitation.")
		}
		s.view.Phase, s.view.Message = "syncing", "Preparing the approved session files…"
		s.shareManifest = f.ShareManifest
		s.approve <- slices.Clone(f.UIIDs)
		activity = "approved"
	case "end":
		if len(f.UIIDs) != 0 || f.ShareManifest {
			a.mu.Unlock()
			return guestSessionView{}, errors.New("An end request does not accept UI selections")
		}
		if s.steam != nil && s.steam.host != nil {
			a.stopSteamHostLocked(s, "You paused Player Sync invitations for this world.", now, true)
			activity = "cancelled"
			break
		}
		if s.steam != nil && s.steam.parent != nil {
			a.stopSteamHostPeerLocked(s, "You declined the guest’s Steam invitation request.", now)
			activity = "cancelled"
			break
		}
		s.view.Phase, s.view.Message = "ended", "You ended the temporary session."
		s.view.ReadyUntil = 0
		s.view.Admission = ""
		if s.steam != nil {
			s.steam.forget()
		}
		s.cancel()
		activity = "cancelled"
	default:
		a.mu.Unlock()
		return guestSessionView{}, errors.New("Choose a supported temporary session action")
	}
	view := a.guestSessionViewLocked(false)
	a.mu.Unlock()
	a.sessionAudit(activity, "info", "The player "+activity+" the temporary session.")
	return view, nil
}

// The caller holds a.mu. The game bridge receives the Steam-authenticated
// friend packet. The offer worker verifies the selected profile and every
// deployed file before an offer can be published.
func (a *App) startSteamHostOfferLocked(h packExchangeHTTP, child *guestSession, now time.Time) error {
	i, p := child.steam, a.steamInvitePresence
	parent := i.parent
	if parent == nil || !a.sessionScopeLocked(child) ||
		parent.view.Phase != "steamWaiting" || parent.steam.host.paused ||
		child.view.Phase != "steamConfirm" || !child.workerDone ||
		!now.Before(i.deadline) || i.heartbeat != p.polled || len(i.loaded) == 0 ||
		a.steamInviteBridgeStatusLocked(now) != "ready" ||
		p.root != child.root || p.self != i.self || p.session != i.originalGame ||
		p.context.World != "hosting" || p.context.Phase != "hosting" ||
		p.context.Epoch != i.hostEpoch || p.context.Target != i.target {
		return errors.New("The current host world could not be verified for this Steam invitation.")
	}
	child.view.Phase = "preparing"
	child.view.Message = "Verifying the selected host profile for the Steam guest."
	i.requiresShare = p.context.Enforce
	child.workerDone = false
	a.counters["Steam host peers automatically authorized"]++
	a.workflowCaptureLocked("Steam host peers automatically authorized", now)
	worker := a.steamHostOfferWorker
	if worker == nil {
		worker = a.runSteamInviteHost
	}
	go worker(h, child)
	return nil
}

func allowedSessionUI(offers []guestSessionFileView, requests []string) bool {
	if len(requests) > len(offers) {
		return false
	}
	seen := make(map[string]bool, len(requests))
	for _, id := range requests {
		if seen[id] || !slices.ContainsFunc(offers, func(offer guestSessionFileView) bool { return offer.ID == id }) {
			return false
		}
		seen[id] = true
	}
	return true
}
