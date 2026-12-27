package desktop

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const (
	steamInviteBridgeProtocol = DesktopProtocol
	steamInviteFrameVersion   = 4
	steamInviteUpgrade        = "Install the current Player Sync desktop and bridge on both computers, then restart Planet Crafter and send a fresh Steam invitation."
	steamInviteHostFailed     = "Player Sync could not prepare the host’s temporary session. Ask the host to check the Player Sync desktop and send a fresh Steam invitation."
	steamInviteMenuFailure    = "Planet Crafter returned to the menu without joining. Ask the host for a fresh Steam invitation and accept it at the main menu."
	steamInviteLifetime       = 10 * time.Minute
	steamInvitePollMaxAge     = 6 * time.Second
)

// steamInvitePresence holds local runtime evidence only. A successful poll
// with no loaded hashes still proves the invitation bridge is active.
type steamInvitePresence struct {
	root, session    string
	self             string
	polled           time.Time
	hasInventory     bool
	heldTicket       bool
	settingsCapable  bool
	context          steamInviteContext
	observedRefusals int
}

// Caller holds a.mu. Binding freshness alone cannot prove the invitation
// bridge is enabled. The generic game process check cannot prove it either.
func (a *App) steamInviteBridgeStatusLocked(now time.Time) string {
	if !a.gameOpen {
		return "closed"
	}
	if a.runtimeRoot != "" {
		return "temporary"
	}
	binding, presence := a.bindings, a.steamInvitePresence
	if a.config.Root == "" || presence.root != a.config.Root ||
		binding.Status != "ready" || binding.Stale || binding.Session != presence.session ||
		a.bindingRetiredLocked(binding.Session) ||
		now.Sub(time.Unix(binding.Generated, 0)) > bindingMaxAge ||
		presence.polled.IsZero() || now.Sub(presence.polled) >= steamInvitePollMaxAge {
		return "unverified"
	}
	if !presence.hasInventory {
		return "inventory"
	}
	return "ready"
}

// Caller holds a.mu. Retire the evidence even if the next process opens
// before the last binding document on disk is replaced.
func (a *App) clearSteamInvitePresenceLocked() {
	if target := a.steamManagerHost; target != nil && a.bindingRetiredLocked(target.game) {
		a.steamManagerHost = nil
		a.counters["Steam external manager targets retired"]++
	}
	if !a.steamInvitePresence.polled.IsZero() {
		a.steamInvitePresence = steamInvitePresence{}
		a.counters["Steam invitation bridge scope cleared"]++
	}
}

type steamInviteNative struct {
	ID      string `json:"id"`
	Peer    string `json:"peer"`
	Connect string `json:"connect,omitempty"`
}

type steamInviteDecision struct {
	steamInviteNative
	Action        string `json:"action"`
	ProofExpires  int64  `json:"proofExpires,omitempty"`
	SettingsNonce string `json:"settingsNonce,omitempty"`
	RequireShare  bool   `json:"requireShare"`
}

type steamInviteBridgeForm struct {
	Protocol          int                             `json:"protocol"`
	Session           string                          `json:"session"`
	Self              string                          `json:"self"`
	Loaded            []string                        `json:"loaded"`
	Pending           *steamInviteNative              `json:"pending"`
	PreparedJoin      string                          `json:"preparedJoin,omitempty"`
	RX                []friendPacket                  `json:"rx"`
	Ack               []string                        `json:"ack"`
	Applied           []string                        `json:"applied"`
	Cancelled         []string                        `json:"cancelled"`
	Unconsumed        []string                        `json:"unconsumed,omitempty"`
	Context           *steamInviteContext             `json:"context,omitempty"`
	RestartCapable    bool                            `json:"restartCapable,omitempty"`
	RestartConfirm    string                          `json:"restartConfirm,omitempty"`
	RestartQuit       string                          `json:"restartQuit,omitempty"`
	SettingsSupported bool                            `json:"settingsSupported,omitempty"`
	SettingsCapable   bool                            `json:"settingsCapable,omitempty"`
	Settings          *steamInviteSettingsObservation `json:"settings,omitempty"`
}

// The authenticated local bridge reports the current world. An optional live
// join code stays in memory and enters only the private preparation offer.
type steamInviteContext struct {
	World    string `json:"world"`
	Phase    string `json:"phase,omitempty"`
	Epoch    string `json:"epoch,omitempty"`
	Target   string `json:"target,omitempty"`
	Connect  string `json:"connect,omitempty"`
	Admitted string `json:"admitted,omitempty"`
	Refusal  string `json:"refusal"`
	Refusals int    `json:"refusals"`
	Enforce  bool   `json:"enforce"`
	Share    bool   `json:"share"`

	policyKnown bool
}

func validSteamInviteContext(context *steamInviteContext) bool {
	if context == nil {
		return false
	}
	if context.Refusals < 0 || context.Refusals > 1<<31-1 {
		return false
	}
	switch context.World {
	case "hosting", "other", "unknown":
	default:
		return false
	}
	switch context.Phase {
	case "menu", "loading", "solo", "hosting", "joining", "connected", "unknown":
		if context.Epoch != "" && !bindingSessionID.MatchString(context.Epoch) ||
			context.Phase == "hosting" && (context.World != "hosting" || context.Epoch == "" || context.Target == "") ||
			context.World == "hosting" && context.Phase != "hosting" {
			return false
		}
	default:
		return false
	}
	if context.Target != "" && (context.Phase != "hosting" || !modpackSHA256Pattern.MatchString(context.Target)) {
		return false
	}
	if context.Connect != "" && (context.Phase != "hosting" || !validSteamInviteConnect(context.Connect) ||
		syncDigest([]byte(context.Connect)) != context.Target) {
		return false
	}
	if context.Admitted != "" && (context.Phase != "connected" || context.Epoch == "" ||
		!bindingSessionID.MatchString(context.Admitted)) {
		return false
	}
	switch context.Refusal {
	case "":
		return true
	case "native", "no-handshake", "inventory", "mismatch", "invalid":
		return context.Refusals > 0
	default:
		return false
	}
}

type steamInviteBridgeView struct {
	Protocol            int                       `json:"protocol"`
	OK                  bool                      `json:"ok"`
	Armed               bool                      `json:"armed"`
	HostActive          bool                      `json:"hostActive"`
	TX                  []friendPacket            `json:"tx"`
	Decision            *steamInviteDecision      `json:"decision,omitempty"`
	PreparedJoin        string                    `json:"preparedJoin,omitempty"`
	PreparedConnect     string                    `json:"preparedConnect,omitempty"`
	Settings            *steamInviteSettingsOffer `json:"settings,omitempty"`
	SuggestionsPending  int                       `json:"suggestionsPending,omitempty"`
	SuggestionsRevision string                    `json:"suggestionsRevision,omitempty"`
	SuggestionsDeferred bool                      `json:"suggestionsDeferred,omitempty"`
}

type steamInviteFrame struct {
	Version      int    `json:"v"`
	Kind         string `json:"kind"`
	ID           string `json:"id"`
	Expires      int64  `json:"expires"`
	Manifest     string `json:"manifest,omitempty"`
	Code         string `json:"code,omitempty"`
	Target       string `json:"target,omitempty"`
	Epoch        string `json:"epoch,omitempty"`
	Nonce        string `json:"nonce,omitempty"`
	RequireShare bool   `json:"requireShare"`
}

// All fields are guarded by App.mu, except immutable fields read by the worker.
type steamInviteState struct {
	inventoryWait     steamInventoryWait
	host              *steamInviteHost
	parent            *guestSession
	native            steamInviteNative
	self              string
	originalGame      string
	game              string
	loaded            []string
	heartbeat         time.Time
	deadline          time.Time
	manifest          string
	target            string
	receivedAt        time.Time
	hostEpoch         string
	expected          map[string]bool
	tx                *friendPacket
	txProofUntil      int64
	lastProofUntil    int64
	offer             *steamInviteFrame
	hostAnswerClaimed bool
	hostUnavailable   bool
	nextHello         time.Time
	observedMenu      bool
	startupLoaded     bool
	waitingNotice     bool
	helloExpires      time.Time
	resumed           bool
	grantGame         string
	grantUntil        int64
	grantRetries      int
	retiredTickets    []steamGuestTicket
	nativeJoinAt      time.Time
	joinObserved      bool
	failedAtMenu      bool
	runtimeRetired    bool
	challenge         steamInviteChallenge
	proofWait         time.Time
	proofGame         string
	admitted          string
	requiresShare     bool
	sharingWait       time.Time
	settings          steamInviteSettingsState
	drop              *friendDropLink
}

func validSteamInviteConnect(s string) bool {
	if len(s) < 5 || len(s) > 16 {
		return false
	}
	const alphabet = "ABCDEFGHJKMNPQRSTUVWXYZabcdefghjkmnpqrstuvxyz234"
	for i := range len(s) {
		c := s[i]
		if i < len(s)-4 && !strings.ContainsRune(alphabet, rune(c)) ||
			i >= len(s)-4 && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

func validSteamInviteBridge(f steamInviteBridgeForm) bool {
	if f.PreparedJoin != "" && !bindingSessionID.MatchString(f.PreparedJoin) {
		return false
	}
	if f.Protocol != steamInviteBridgeProtocol || !bindingSessionID.MatchString(f.Session) || !friendSteamID(f.Self) ||
		len(f.Loaded) > sessionMaxFiles || len(f.RX) > 1 ||
		len(f.Ack) > 1 || len(f.Applied) > 1 || len(f.Cancelled) > 1 || len(f.Unconsumed) > 1 || !validSteamInviteContext(f.Context) {
		return false
	}
	if f.Settings != nil && !f.SettingsCapable || !validSteamInviteSettingsObservation(f.Settings) ||
		(f.RestartConfirm != "" || f.RestartQuit != "") && !f.RestartCapable ||
		f.RestartConfirm != "" && f.RestartQuit != "" ||
		f.RestartConfirm != "" && !bindingSessionID.MatchString(f.RestartConfirm) ||
		f.RestartQuit != "" && !bindingSessionID.MatchString(f.RestartQuit) {
		return false
	}
	for _, ids := range [][]string{f.Ack, f.Applied, f.Cancelled, f.Unconsumed} {
		for _, id := range ids {
			if !bindingSessionID.MatchString(id) {
				return false
			}
		}
	}
	for _, hash := range f.Loaded {
		if !modpackSHA256Pattern.MatchString(hash) {
			return false
		}
	}
	if p := f.Pending; p != nil && (!bindingSessionID.MatchString(p.ID) ||
		!friendSteamID(p.Peer) || p.Peer == f.Self || !validSteamInviteConnect(p.Connect)) {
		return false
	}
	return len(f.RX) == 0 || f.RX[0].ID == "" && friendSteamID(f.RX[0].Peer) &&
		f.RX[0].Peer != f.Self && len(f.RX[0].Data) <= 2048
}

func decodeSteamInviteFrame(packet friendPacket, now time.Time) (steamInviteFrame, bool) {
	var f steamInviteFrame
	raw, err := base64.StdEncoding.Strict().DecodeString(packet.Data)
	if err != nil || !decodeSessionJSON(raw, 1536, &f) ||
		!bindingSessionID.MatchString(f.ID) || f.Expires <= now.Unix() ||
		f.Expires > now.Add(steamInviteLifetime+30*time.Second).Unix() {
		return steamInviteFrame{}, false
	}
	if f.Version != steamInviteFrameVersion {
		return f, false
	}
	if !steamFramePolicyKnown(raw) {
		return f, false
	}
	switch f.Kind {
	case "hello", "unavailable":
		return f, !f.RequireShare && f.Manifest == "" && f.Code == "" && f.Epoch == "" && f.Nonce == "" &&
			modpackSHA256Pattern.MatchString(f.Target)
	case "stale":
		return f, f.Code == "" && ((!f.RequireShare && f.Manifest == "" && f.Target == "" && f.Epoch == "" && f.Nonce == "") ||
			validSteamProofFrame(f, now))
	case "offer":
		code, ok := strings.CutPrefix(f.Code, sessionCodePrefix)
		canonical, err := canonicalPackInvite(code)
		return f, ok && err == nil && strings.ReplaceAll(code, "-", "") == canonical &&
			modpackSHA256Pattern.MatchString(f.Manifest) && modpackSHA256Pattern.MatchString(f.Target) &&
			bindingSessionID.MatchString(f.Epoch) && f.Nonce == ""
	case "challenge", "proof":
		return f, f.Code == "" && validSteamProofFrame(f, now)
	default:
		return f, false
	}
}

func steamInvitePacket(peer string, frame steamInviteFrame) *friendPacket {
	id, err := newFriendID()
	if err != nil {
		return nil
	}
	data, err := json.Marshal(frame)
	if err != nil {
		return nil
	}
	return &friendPacket{ID: id, Peer: peer, Data: base64.StdEncoding.EncodeToString(data)}
}

func steamInviteMatches(loaded []string, expected map[string]bool) bool {
	if len(expected) == 0 || len(loaded) < len(expected) {
		return false
	}
	seen := make(map[string]bool, len(loaded))
	for _, hash := range loaded {
		if !expected[hash] {
			return false
		}
		seen[hash] = true
	}
	return len(seen) == len(expected)
}

func (a *App) newSteamInviteLocked(role, phase, message string, now time.Time) (*guestSession, error) {
	if a.sessionOwnsLaunchLocked() || (a.guestSession != nil &&
		(!a.guestSession.workerDone || a.guestSession.stage.Root != "" || a.guestSession.retainedStage.Root != "")) {
		return nil, errors.New("End the current temporary session first")
	}
	return a.allocateSteamInviteLocked(role, phase, message, now)
}

func (a *App) allocateSteamInviteLocked(role, phase, message string, now time.Time) (*guestSession, error) {
	if a.sessionParent == nil || a.sessionParent.Err() != nil {
		return nil, errors.New("The desktop monitor is unavailable")
	}
	root := a.config.Root
	manager := selectedManager(a.config, root)
	if root == "" || manager == "unknown" {
		return nil, errors.New("Choose a game installation and its mod manager first")
	}
	generation, err := newFriendID()
	if err != nil {
		return nil, errors.New("Could not open a Steam invitation session")
	}
	ctx, cancel := context.WithTimeout(a.sessionParent, sessionLifetime)
	deadline := now.Add(steamInviteLifetime)
	s := &guestSession{
		root: root, manager: manager, owner: a.config.F7Owners[root][bridgeID],
		approve: make(chan []string, 1), ctx: ctx, cancel: cancel, workerDone: true,
		steam: &steamInviteState{deadline: deadline},
		view: guestSessionView{OK: true, Role: role, Phase: phase, Generation: generation,
			SteamInvite: true, Message: message, Expires: deadline.Unix()},
	}
	a.replaceGuestSessionLocked(s)
	return s, nil
}

func steamInviteCurrentPhase(phase string) bool {
	switch phase {
	case "steamWaiting", "steamConfirm", "waiting", "preparing", "reviewing", "syncing",
		"joining", "ready", "launching", "running":
		return true
	}
	return false
}

func (a *App) expireSteamInviteLocked(s *guestSession, now time.Time) {
	if s == nil || s.steam == nil || s.steam.host != nil || !steamInviteCurrentPhase(s.view.Phase) {
		return
	}
	inScope := a.sessionScopeLocked(s)
	if inScope && (s.steam.resumed || now.Before(s.steam.deadline)) {
		return
	}
	code, message := "invitation wait expired", "Player Sync stopped waiting for the Steam host. "+steamInviteUpgrade
	if !inScope {
		code, message = "invitation scope ended", "The local Player Sync session ended or the selected installation changed. Check your setup before asking for a fresh invite."
	}
	s.view.Phase, s.view.Message = "ended", message
	s.view.ReadyUntil = 0
	s.view.Admission = ""
	s.steam.forget()
	s.cancel()
	a.counters["Temporary session "+code]++
	a.record(event{now.UTC(), "warn", "Player Sync", message})
	a.workflowCaptureLocked("Temporary session "+code, now)
}

func (a *App) handleSteamInviteBridge(h packExchangeHTTP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, 64<<10)
		var form steamInviteBridgeForm
		if !readJSON(w, r, &form) {
			a.sessionAudit("Steam request rejected", "warn", "An invalid Steam invitation bridge request was rejected.")
			return
		}
		if form.Protocol != steamInviteBridgeProtocol || form.Context == nil || form.Context.Phase == "" ||
			!form.Context.policyKnown {
			a.noteOnce("Steam invitation upgrade required", "warn", steamInviteUpgrade, true)
			writeError(w, http.StatusUpgradeRequired, errors.New(steamInviteUpgrade))
			return
		}
		if !validSteamInviteBridge(form) {
			a.sessionAudit("Steam request rejected", "warn", "An invalid Steam invitation bridge request was rejected.")
			writeError(w, http.StatusBadRequest, errors.New("invalid Steam invitation bridge request"))
			return
		}
		view, event := a.steamInviteBridge(h, form, time.Now())
		if event != "" {
			level := "info"
			if strings.Contains(event, "rejected") || strings.Contains(event, "expired") ||
				strings.HasSuffix(event, "limit reached") || event == "peer upgrade required" ||
				event == "game returned to menu without joining" || event == "required sharing unavailable" {
				level = "warn"
			}
			a.sessionAudit(event, level, "Steam invitation "+event+".")
		}
		writeJSON(w, http.StatusOK, view)
	}
}

func (a *App) steamInviteBridge(h packExchangeHTTP, f steamInviteBridgeForm, now time.Time) (view steamInviteBridgeView, outcome string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	defer a.refreshSteamLaunchHintLocked(now)
	view = steamInviteBridgeView{Protocol: steamInviteBridgeProtocol, OK: true, TX: []friendPacket{}}
	if f.Protocol != steamInviteBridgeProtocol || f.Context == nil || f.Context.Phase == "" {
		return view, ""
	}
	binding, root := a.bindings, a.runtimeRootLocked()
	if root == "" || !a.gameOpen || a.gameState == "unknown" || binding.Status != "ready" ||
		binding.Stale || binding.Session != f.Session || now.Sub(time.Unix(binding.Generated, 0)) > bindingMaxAge {
		a.counters["Steam invitation bridge polls without current bindings"]++
		return view, ""
	}
	if a.bindingRetiredLocked(f.Session) {
		a.counters["Steam invitation polls for retired bindings"]++
		return view, ""
	}
	presence := a.steamInvitePresence
	context := *f.Context
	delete(a.suppressed, "Steam invitation upgrade required")
	hasInventory := len(f.Loaded) != 0
	sameScope := presence.root == root && presence.session == f.Session
	if !sameScope || now.Sub(presence.polled) >= steamInvitePollMaxAge ||
		presence.hasInventory != hasInventory {
		a.counters["Steam invitation bridge availability changes"]++
		message := "Steam invitation bridge connected. Waiting for the loaded mod inventory."
		if hasInventory {
			message = "Steam invitation bridge and loaded mod inventory verified."
		}
		a.record(event{now.UTC(), "info", "Player Sync", message})
	}
	if !sameScope || presence.context.World != context.World {
		a.counters["Steam invitation world status changes"]++
	}
	if sameScope && (presence.context.Enforce != context.Enforce || presence.context.Share != context.Share) {
		a.counters["Steam invitation inventory sharing status changes"]++
	}
	observedRefusals := 0
	if sameScope && presence.context.Epoch == context.Epoch {
		observedRefusals = presence.observedRefusals
	}
	switch context.World {
	case "other":
		if context.Phase != "loading" {
			observedRefusals = 0
		}
	case "hosting":
		added := context.Refusals - observedRefusals
		if added < 0 {
			added = context.Refusals
		}
		if added > 0 {
			a.counters["Steam invitation guest refusals observed"] += uint64(added)
			a.workflowCaptureLocked("Steam invitation guest refusal", now)
			if context.Refusal != "" {
				a.counters["Steam invitation latest refusal reports "+context.Refusal]++
			}
			a.record(event{now.UTC(), "warn", "Player Sync", "The active host world reported a guest refusal."})
		}
		observedRefusals = context.Refusals
	}
	a.steamInvitePresence = steamInvitePresence{root: root, session: f.Session, self: f.Self, polled: now,
		hasInventory: hasInventory, settingsCapable: f.SettingsCapable, context: context, observedRefusals: observedRefusals}
	originalSession := a.guestSession
	defer func() { a.observeSteamInviteSettingsLocked(originalSession, f, &view, now) }()
	defer a.observeRepairPeerPresenceLocked(now)
	a.lastLiveBinding = f.Session
	a.observeGameLaunchBridgeLocked(f.Session, now)
	a.observeSoloManagerLaunchBridgeLocked(f, now)
	a.counters["Steam invitation bridge polls accepted"]++
	a.observeIsolatedPlayBridgeLocked(root, f, now)
	a.observeHostLaunchBridgeLocked(f, now)
	a.observeInitialGuestRuntimeLocked(f, now)
	view.Armed = true
	view.SuggestionsPending = a.suggestionsPendingLocked()
	if view.SuggestionsPending > 0 {
		view.SuggestionsRevision = a.suggestionsRevisionLocked()
	}
	a.expireSteamHostPresenceLocked(now)
	s := a.guestSession
	if s != nil {
		a.observePreparationMenuLocked(s, f)
		a.offerPreparedConnectLocked(s, f, &view, now)
		if a.cancelSteamGuestTicketLocked(s, f, now) {
			return view, "cancelled"
		}
		if decision, step := a.supersedeSteamGuestAtWorldLocked(s, f, now); step != "" {
			view.Decision = decision
			return view, step
		}
		if s.steam != nil && s.view.Role == "guest" && steamInviteCurrentPhase(s.view.Phase) &&
			s.steam.resumed && s.steam.grantGame != "" && s.steam.grantGame != f.Session {
			a.retireSteamGuestRuntimeLocked(s, "Planet Crafter restarted. Accept a fresh invitation from Steam.",
				"Steam guest runtime replacements", now)
		}
	}
	event := ""
	if context.Phase == "hosting" && context.Target != "" && hasInventory && a.runtimeRoot == "" {
		if host, err := a.ensureSteamHostLocked(a.steamInvitePresence, now); err == nil {
			return a.pollSteamHostLocked(h, host, f, view, now)
		}
	}
	if s != nil && s.steam != nil && s.steam.host != nil && steamInviteCurrentPhase(s.view.Phase) {
		if f.Pending != nil {
			view.Decision = &steamInviteDecision{steamInviteNative: *f.Pending, Action: "cancel"}
			return view, "request rejected"
		}
		return view, ""
	}
	if context.Phase == "hosting" && f.Pending != nil {
		view.Decision = &steamInviteDecision{steamInviteNative: *f.Pending, Action: "cancel"}
		return view, "request rejected"
	}
	a.expireSteamInviteLocked(s, now)
	if s != nil && s.steam != nil && s.view.Role == "guest" {
		a.finishSteamGuestAtMenuLocked(s, f, now)
	}
	if s != nil && s.view.RetryPending && (f.Pending == nil || f.Pending.ID != s.retryTicket) {
		s.view.RetryPending, s.view.Message = false, s.retryMessage
		s.retryTicket, s.retryMessage = "", ""
	}
	if f.Pending != nil {
		switch {
		case s != nil && s.preparation != nil && s.steam == nil && steamInviteCurrentPhase(s.view.Phase):
			if !s.preparation.menuVerified || !s.workerDone {
				a.counters["Prepared guest invitations waiting for verification"]++
				return view, ""
			}
			next, decision, outcome := a.startSteamGuestRetryLocked(s, f, now)
			if outcome == steamSuggestionsDeferred {
				view.SuggestionsDeferred = true
				return view, ""
			}
			if next == nil {
				view.Decision = decision
				return view, outcome
			}
			s, event = next, outcome
		case s == nil || !steamInviteCurrentPhase(s.view.Phase):
			next, decision, outcome := a.startSteamGuestRetryLocked(s, f, now)
			if outcome == steamSuggestionsDeferred {
				view.SuggestionsDeferred = true
				return view, ""
			}
			if next == nil {
				view.Decision = decision
				if outcome != "" {
					event = outcome
				}
				return view, event
			}
			s = next
			if outcome != "" {
				event = outcome
			}
		case s.steam == nil:
			view.Decision = &steamInviteDecision{steamInviteNative: *f.Pending, Action: "cancel"}
			return view, "request rejected"
		}
	}
	if s == nil || s.steam == nil || s.view.Role != "guest" {
		return view, event
	}
	steam := s.steam
	terminal := !steamInviteCurrentPhase(s.view.Phase)
	if terminal {
		if f.Pending != nil {
			view.Decision = &steamInviteDecision{steamInviteNative: *f.Pending, Action: "cancel"}
		}
		return view, event
	}
	matchingPending := f.Pending != nil && steam.native == *f.Pending
	if f.Pending != nil && !matchingPending && steam.resumed && f.Session == steam.grantGame &&
		f.Self == steam.self && context.Phase == "menu" {
		return view, a.deferSteamGuestRetryLocked(s, f.Pending.ID)
	}
	if steam.self != "" && (steam.self != f.Self || f.Session != steam.originalGame) ||
		f.Pending != nil && !matchingPending {
		if f.Pending != nil {
			view.Decision = &steamInviteDecision{steamInviteNative: *f.Pending, Action: "cancel"}
		}
		return view, "identity rejected"
	}
	steam.loaded, steam.game, steam.heartbeat = f.Loaded, f.Session, now
	a.steamInvitePresence.heldTicket = matchingPending && len(f.Applied) == 0 &&
		len(f.Cancelled) == 0 && a.sessionScopeLocked(s)
	steam.startupLoaded = steam.startupLoaded || a.steamInvitePresence.heldTicket && hasInventory
	a.noteSteamInviteSettingsMenuLocked(s, f, now)
	if len(f.Cancelled) == 1 && f.Cancelled[0] == steam.native.ID {
		s.view.Phase, s.view.Message = "ended", "The Steam invitation was cancelled in the game."
		s.view.ReadyUntil = 0
		steam.forget()
		s.cancel()
		return view, "cancelled"
	}
	if matchingPending && context.Phase == "menu" && context.World == "other" &&
		len(f.Applied) == 0 && a.sessionScopeLocked(s) {
		steam.observedMenu = true
	}
	if len(f.Ack) == 1 && steam.tx != nil && f.Ack[0] == steam.tx.ID {
		steam.tx = nil
	}
	joinPending := s.view.Phase == "joining" &&
		!steam.resumed && s.view.ReadyUntil > now.Unix()
	previousGrant := steam.grantGame
	hasMatchingInventory := steamInviteMatches(f.Loaded, steam.expected)
	sharingReady := !steam.requiresShare || context.Share
	settingsReady := !joinPending || a.steamInviteSettingsReadyLocked(s, f, now)
	proofReady := joinPending && context.Phase == "menu" && hasMatchingInventory && sharingReady && settingsReady
	if joinPending && (context.Phase == "menu" && hasMatchingInventory || previousGrant != "") {
		if failure := a.checkSteamGuestSharingLocked(s, sharingReady, now); failure != "" {
			if matchingPending {
				view.Decision = &steamInviteDecision{steamInviteNative: *f.Pending, Action: "cancel"}
			}
			return view, failure
		}
	}
	if joinPending && context.Phase == "menu" && !hasMatchingInventory && previousGrant == "" {
		steam.clearChallenge()
		if failure := a.checkSteamInventoryLocked(s, now); failure != "" {
			return view, failure
		}
	} else if !steam.inventoryWait.since.IsZero() {
		if hasMatchingInventory {
			a.counters["Steam inventory recovered before join"]++
			if sharingReady {
				s.view.Message = "Loaded plugins verified. Waiting for the host to confirm the world."
			}
		}
		steam.inventoryWait = steamInventoryWait{}
	}
	if steam.grantGame == "" && (!proofReady || (steam.challenge.game != "" && steam.challenge.game != f.Session)) {
		steam.clearChallenge()
	}
	if len(f.RX) == 1 {
		if outcome := a.receiveSteamInviteOfferLocked(h, s, f, proofReady, &view, now); outcome != "" {
			event = outcome
		}
	}
	if s.view.Phase == "waiting" && !steam.waitingNotice && !steam.receivedAt.IsZero() &&
		now.Sub(steam.receivedAt) >= steamGuestReplyNoticeAfter {
		steam.waitingNotice = true
		s.view.Message = steamGuestReplyNotice
		a.auditSteamGuestOutcomeLocked("still waiting for host reply", "info", now)
	}
	if s.view.Phase == "waiting" && steam.tx == nil &&
		!now.Before(steam.nextHello) {
		frame := steamInviteFrame{
			Version: steamInviteFrameVersion, Kind: "hello", ID: steam.native.ID, Expires: steam.deadline.Unix(),
			Target: steam.target,
		}
		steam.tx = steamInvitePacket(steam.native.Peer, frame)
		steam.nextHello = now.Add(2 * time.Second)
	}
	if joinPending {
		if sharingReady && settingsReady && previousGrant == f.Session && steam.grantUntil > now.Unix() &&
			len(f.Applied) == 1 && f.Applied[0] == steam.native.ID {
			steam.resumed = true
			steam.nativeJoinAt = now
			steam.forget()
			s.view.Phase, s.view.Message = "running", "Player Sync passed the invitation to Planet Crafter. Confirm that you enter the host’s world."
			s.launchUntil = time.Time{}
			event = "join resumed"
		} else if steam.grantGame != "" && (steam.grantUntil <= now.Unix() || steam.grantGame != f.Session) {
			if proofReady && steam.grantGame == f.Session && steam.grantUntil <= now.Unix() &&
				a.retryUnconsumedSteamGrantLocked(s, f, matchingPending, now) {
				if outcome := a.queueSteamProofLocked(s, f.Session, now); outcome != "" {
					event = outcome
				} else {
					event = "unconsumed grant proof retried"
				}
			} else {
				a.rejectSteamInviteOfferLocked(s, "Planet Crafter did not confirm the verified Steam invitation in time. Ask for a fresh invitation.")
				event = "resume grant expired"
			}
		} else if context.Phase != "menu" {
			if s.launch.runtimeRoot == "" && (context.Phase == "solo" || context.Phase == "connected") {
				s.view.Message = "Save and return to Planet Crafter’s main menu to continue the approved invitation."
			}
		} else if proofReady && steam.grantGame == "" && steamInviteCurrentPhase(s.view.Phase) {
			if outcome := a.queueSteamProofLocked(s, f.Session, now); outcome != "" {
				event = outcome
			}
		}
	}
	if steam.resumed {
		if context.Phase == "joining" || context.Phase == "loading" {
			steam.joinObserved = true
		}
		if steam.grantGame == f.Session && context.Phase == "connected" &&
			context.Admitted == steam.native.ID && (steam.admitted == "" || steam.admitted == context.Epoch) {
			if s.view.Admission != "connected" {
				s.view.Admission = "connected"
				s.view.Message = "Planet Crafter entered the invited host’s world."
				steam.admitted = context.Epoch
				event = "guest admitted"
			}
			a.noteGuestHistoryAdmissionLocked(s, now)
			a.queueSessionInboxLocked(s, now)
		} else if steam.admitted != "" && context.Phase == "loading" && context.Epoch == steam.admitted {
			s.view.Admission = "unverified"
			s.view.Message = "Planet Crafter is loading the world. Waiting for a fresh connection report."
		} else if s.view.Admission == "connected" || s.view.Admission == "unverified" {
			s.view.Admission = "disconnected"
			s.view.Message = "Planet Crafter is no longer connected to the invited host’s world."
			event = "guest disconnected"
		}
	}
	if steam.tx != nil {
		view.TX = append(view.TX, *steam.tx)
	}
	return view, event
}

func (a *App) receiveSteamInviteOfferLocked(h packExchangeHTTP, s *guestSession, fbridge steamInviteBridgeForm, proofReady bool, view *steamInviteBridgeView, now time.Time) string {
	packet := fbridge.RX[0]
	f, ok := decodeSteamInviteFrame(packet, now)
	steam := s.steam
	if !ok {
		if f.Version > 0 && f.Version != steamInviteFrameVersion && packet.Peer == steam.native.Peer &&
			f.ID == steam.native.ID && s.view.Phase == "waiting" {
			a.counters["Steam invitation peer versions rejected"]++
			a.rejectSteamInviteOfferLocked(s, steamInviteUpgrade)
			return "peer upgrade required"
		}
		return "frame rejected"
	}
	if packet.Peer != steam.native.Peer || f.ID != steam.native.ID {
		return "peer rejected"
	}
	if f.Kind == "proof" || (f.Kind == "stale" && f.Nonce != "") {
		return a.applySteamProofLocked(s, f, fbridge.Session, proofReady, view, now)
	}
	if f.Kind != "offer" && f.Kind != "stale" && f.Kind != "unavailable" {
		return "peer rejected"
	}
	if s.view.Phase != "waiting" {
		return ""
	}
	if f.Kind == "stale" {
		a.rejectSteamInviteOfferLocked(s, "The host world no longer matches this Steam invitation. Ask for a fresh invitation from the loaded world.")
		return "stale invitation rejected"
	}
	if f.Target != steam.target {
		return "offer target rejected"
	}
	if f.Kind == "unavailable" {
		if f.Expires > steam.deadline.Unix() {
			return "host preparation failure rejected"
		}
		if fbridge.Pending != nil && *fbridge.Pending == steam.native {
			view.Decision = &steamInviteDecision{steamInviteNative: *fbridge.Pending, Action: "cancel"}
		}
		a.rejectSteamInviteOfferLocked(s, steamInviteHostFailed)
		s.view.Phase = "failed"
		a.counters["Steam host preparation failures received"]++
		return "host preparation failed"
	}
	if s.preparation != nil && (f.Manifest != s.preparation.manifest ||
		(f.RequireShare && !s.shareManifest)) {
		a.counters["Prepared guest offer mismatches"]++
		a.rejectSteamInviteOfferLocked(s, "This invitation needs different mods or sharing settings. Close Planet Crafter and ask for a fresh Steam invitation.")
		return "prepared guest offer rejected"
	}
	steam.manifest, steam.tx = f.Manifest, nil
	steam.hostEpoch = f.Epoch
	steam.drop = newFriendDropLink(a, s, friendDropTransport{exchange: h, localOnly: a.sessionLocalOnly}, f.Code, f.Manifest)
	steam.requiresShare, s.view.RequiresShare = f.RequireShare, f.RequireShare
	steam.deadline = minTime(steam.deadline, time.Unix(f.Expires, 0))
	s.view.Phase, s.view.Message = "preparing", "Verifying the Steam host’s temporary session."
	s.workerDone = false
	go a.runSteamInviteGuest(h, s, f.Code)
	return "offer accepted"
}

func (a *App) rejectSteamInviteOfferLocked(s *guestSession, message string) {
	s.view.Phase, s.view.Message = "ended", message
	s.view.ReadyUntil = 0
	s.steam.forget()
	s.cancel()
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func (i *steamInviteState) forget() {
	i.native.Connect = ""
	i.tx, i.offer = nil, nil
	i.challenge = steamInviteChallenge{}
	i.txProofUntil = 0
}
