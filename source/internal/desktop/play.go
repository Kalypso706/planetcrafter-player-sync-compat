package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"
)

const (
	playDuration    = 3 * time.Minute
	playRosterBytes = 48 << 10
)

type playChoice struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type playView struct {
	OK       bool         `json:"ok"`
	Status   string       `json:"status"`
	Attempt  string       `json:"attempt,omitempty"`
	Guest    bool         `json:"guest"`
	Choices  []playChoice `json:"choices,omitempty"`
	PeerName string       `json:"peer_name,omitempty"`
	Plan     *packPlan    `json:"plan,omitempty"`
	Message  string       `json:"message"`
}

type playSelectForm struct {
	Peer    string `json:"peer"`
	Attempt string `json:"attempt"`
}

type playBridgeView struct {
	OK    bool           `json:"ok"`
	Armed bool           `json:"armed"`
	TX    []friendPacket `json:"tx"`
}

type playCoordinator struct {
	mu      sync.Mutex
	attempt *playAttempt
}

type playAttempt struct {
	id, root, revision, profileID string
	guest                         bool
	env                           packEnvironment
	started, deadline, heartbeat  time.Time
	priorSession, session, self   string
	roster                        []modpackRecord
	friends                       []steamFriend
	selected, peer, peerName      string
	nonce, remoteNonce            string
	stage                         string
	nextHello                     time.Time
	drainUntil                    time.Time
	pending                       *friendPacket
	offered                       bool
	plan                          *packPlan
	finished                      bool
	ended                         string
}

func preparePlay(form modpackLaunchForm, env packEnvironment, profileID string, items []packItem) (*playAttempt, error) {
	if len(items) == 0 || len(items) > modpackMaxEntries {
		return nil, errors.New("Play requires a complete inventory of 1 to 256 deployed mods.")
	}
	roster := make([]modpackRecord, len(items))
	for i, item := range items {
		if !shareableFriendID(item.ID) || !safePlayText(form.Root, item.ID) || !safePlayText(form.Root, item.Version) {
			return nil, errors.New("A deployed mod identifier or version contains private profile information. Review the installation before using Play.")
		}
		roster[i] = modpackRecord{ID: item.ID, Version: item.Version, SHA256: item.SHA256}
	}
	if err := validateModpackRecords(roster); err != nil {
		return nil, errors.New("Play could not verify all deployed mod identifiers and checksums.")
	}
	if raw, err := json.Marshal(roster); err != nil || len(raw) > playRosterBytes {
		return nil, errors.New("The deployed mod inventory exceeds the Play comparison limit.")
	}
	id, err := newFriendID()
	if err != nil {
		return nil, errors.New("Player Sync could not initialize the Play session.")
	}
	nonce, err := newFriendID()
	if err != nil {
		return nil, errors.New("Player Sync could not initialize the Play session.")
	}
	return &playAttempt{id: id, root: form.Root, revision: form.Revision, profileID: profileID,
		guest: form.Guest, env: env, roster: roster, nonce: nonce}, nil
}

func safePlayText(root, value string) bool {
	return redact(value) == value && !friendAccountID.MatchString(value) &&
		!containsFriendProfileName(root, value)
}

func (p *playAttempt) view() playView {
	if p == nil {
		return playView{OK: true, Status: "idle", Message: "Play compares deployed mods with a Steam friend who also chose Play."}
	}
	v := playView{OK: true, Attempt: p.id, Guest: p.guest, PeerName: p.peerName}
	switch {
	case p.ended != "":
		v.Status, v.Message = "ended", p.ended
	case p.finished && p.plan != nil:
		v.Status, v.Message, v.Plan = "matched", "Your deployed mods match.", p.plan
		if !p.plan.Ready {
			v.Status, v.Message = "review", "Your deployed mods differ. Review the comparison before joining."
		}
	case p.peer != "" && p.remoteNonce != "":
		v.Status, v.Message = "comparing", "Comparing the deployed mod lists."
	case p.peer == "" && len(p.friends) > 1 && p.selected == "":
		v.Status, v.Message = "choose", "Choose the Steam friend you are playing with."
		for _, peer := range p.friends {
			v.Choices = append(v.Choices, playChoice{ID: peer.ID, Name: peer.Name})
		}
	default:
		v.Status, v.Message = "waiting", "Waiting for a Steam friend who chose Play in the other role."
	}
	return v
}

func (p *playAttempt) end(reason string) {
	p.ended = reason
	p.roster, p.friends, p.pending, p.plan = nil, nil, nil, nil
	p.peer, p.peerName, p.remoteNonce = "", "", ""
}

func (p *playAttempt) transporting(now time.Time) bool {
	return p != nil && p.ended == "" && (!p.finished || now.Before(p.drainUntil))
}

func (a *App) auditPlay(event, level, message string) {
	a.flag("Play "+event, level, message)
}

func (a *App) finishPlay(id, reason string) {
	a.play.mu.Lock()
	p := a.play.attempt
	changed := p != nil && p.id == id && p.ended == ""
	if changed {
		p.end(reason)
	}
	a.play.mu.Unlock()
	if changed {
		a.auditPlay("ended", "info", reason)
	}
}

func (a *App) watchPlay(ctx context.Context) {
	timer := time.NewTicker(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-timer.C:
			root, binding, running := a.friendScope()
			a.play.mu.Lock()
			p := a.play.attempt
			reason := playEndReason(p, now, root, binding, running)
			a.play.mu.Unlock()
			if reason != "" {
				a.finishPlay(p.id, reason)
			}
		}
	}
}

func playEndReason(p *playAttempt, now time.Time, root string, binding bindingView, running bool) string {
	switch {
	case p == nil || p.ended != "":
		return ""
	case root != p.root:
		return "The selected installation changed. Start another Play session when ready."
	case p.session != "" && (!running || (binding.Status == "ready" && !binding.Stale && binding.Session != p.session)):
		return "The game session ended or changed."
	case !p.finished && !now.Before(p.deadline):
		return "The Steam friend comparison timed out."
	case !p.finished && !p.heartbeat.IsZero() && now.Sub(p.heartbeat) > friendHeartbeat:
		return "The game bridge disconnected during the comparison."
	default:
		return ""
	}
}

// The operations lock serializes configuration and profile changes with a
// bridge tick. Disk checks run in a request goroutine outside the Play lock.
func (a *App) verifyPlayTarget(p *playAttempt) bool {
	env, err := a.packEnvironment(p.root, true)
	if err != nil || !samePackEnvironment(p.env, env) {
		return false
	}
	library, revision, err := loadPackLibrary(a.dir)
	if err != nil || revision != p.revision {
		return false
	}
	active := library.Activations[p.root].Active
	return active != nil && active.ID == p.profileID
}

func (a *App) checkedPlay(now time.Time) *playAttempt {
	root, binding, running := a.friendScope()
	a.play.mu.Lock()
	p := a.play.attempt
	reason := playEndReason(p, now, root, binding, running)
	active := p != nil && p.ended == ""
	a.play.mu.Unlock()
	if reason == "" && active && !a.verifyPlayTarget(p) {
		reason = "The installation or active profile changed. Review the profile and start Play again."
	}
	if reason != "" {
		a.finishPlay(p.id, reason)
	}
	return p
}

func (a *App) getPlay(w http.ResponseWriter, _ *http.Request) {
	a.operations.Lock()
	p := a.checkedPlay(time.Now())
	a.play.mu.Lock()
	view := p.view()
	a.play.mu.Unlock()
	a.operations.Unlock()
	writeJSON(w, http.StatusOK, view)
}

func (a *App) selectPlayFriend(w http.ResponseWriter, r *http.Request) {
	var form playSelectForm
	if !readJSON(w, r, &form) {
		return
	}
	a.operations.Lock()
	p := a.checkedPlay(time.Now())
	a.play.mu.Lock()
	valid := p != nil && p.id == form.Attempt && p.ended == "" && p.selected == "" &&
		p.peer == "" && len(p.friends) > 1 && p.hasPeer(form.Peer)
	if valid {
		p.selected = form.Peer
	}
	view := p.view()
	a.play.mu.Unlock()
	a.operations.Unlock()
	if !valid {
		a.auditPlay("selection rejected", "warn", "The Play friend selection no longer matched the active request.")
		writeError(w, http.StatusConflict, errors.New("the matching Steam friends changed. Refresh Play and try again"))
		return
	}
	a.auditPlay("friend selected", "info", "A Steam friend was selected for the mod comparison.")
	writeJSON(w, http.StatusOK, view)
}

func (a *App) handlePlayBridge(w http.ResponseWriter, r *http.Request) {
	var request struct {
		friendBridgeForm
		Protocol int `json:"protocol"`
	}
	if !readJSON(w, r, &request) {
		a.auditPlay("bridge request rejected", "warn", "An invalid Play bridge request was rejected.")
		return
	}
	if request.Protocol != DesktopProtocol {
		a.auditPlay("bridge protocol rejected", "warn", "The Play bridge uses a different Player Sync protocol.")
		writeError(w, http.StatusConflict, errors.New("Install the Player Sync bridge bundled with this desktop."))
		return
	}
	form := request.friendBridgeForm
	bootstrap := form.Self == ""
	badBootstrap := bootstrap && (len(form.Friends) != 0 || len(form.RX) != 0 || len(form.Ack) != 0)
	if !bindingSessionID.MatchString(form.Session) || form.Enabled || form.Decision != nil || badBootstrap ||
		(!bootstrap && validateFriendBridge(&form) != nil) {
		a.auditPlay("bridge request rejected", "warn", "An invalid Play bridge request was rejected.")
		writeError(w, http.StatusBadRequest, errors.New("invalid Play bridge request"))
		return
	}
	a.operations.Lock()
	now := time.Now()
	p := a.checkedPlay(now)
	root, binding, running := a.friendScope()
	a.play.mu.Lock()
	view := playBridgeView{OK: true, TX: []friendPacket{}}
	var events []playAudit
	if p.transporting(now) && p.root == root && running && !binding.Stale &&
		binding.Status == "ready" && binding.Session == form.Session && binding.Session != p.priorSession &&
		(p.session == "" || p.session == form.Session) && binding.Generated >= p.started.Unix() &&
		now.Sub(time.Unix(binding.Generated, 0)) <= bindingMaxAge {
		view.Armed = true
		if !bootstrap {
			events = p.bridge(now, form, &view)
		}
	} else if !bootstrap && p != nil && p.ended == "" && !p.finished {
		events = append(events, playAudit{"unverified bridge", "warn", "A Play bridge request did not match the launched game session."})
	}
	a.play.mu.Unlock()
	a.operations.Unlock()
	for _, audit := range events {
		a.auditPlay(audit.event, audit.level, audit.message)
	}
	writeJSON(w, http.StatusOK, view)
}
