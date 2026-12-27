package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
	"planetcrafter-player-sync/internal/service"
)

func newRepairPeerHostFixture(t *testing.T) (*App, liverepair.Receipt, liverepair.Rule) {
	t.Helper()
	host := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	now := time.Now()
	catalog, err := liverepair.Load()
	if err != nil {
		t.Fatal(err)
	}
	rule, ok := catalog.Lookup("architect-ghost")
	if !ok {
		t.Fatal("fixture repair missing from catalog")
	}
	kit := slices.Clone(rule.Requires)
	kit = append(kit, liverepair.Build{GUID: "fixture-private-unrelated-mod", Version: "1.0.0",
		SHA256: strings.Repeat("c", 64)})
	r := liverepair.Receipt{Schema: liverepair.SchemaVersion, Session: steamTestID("1"),
		Sequence: 1, Generation: 1, At: now.Unix(), CatalogSHA256: catalog.Digest,
		GameModule: catalog.GameModule, Role: "host", Verified: true, Kit: kit,
		Decisions: []liverepair.Decision{{ID: rule.ID, Revision: rule.Revision, State: "armed", Reason: "active",
			Checks: 23}}}
	if err := catalog.ValidateReceipt(r); err != nil {
		t.Fatal(err)
	}
	host.sessionParent = t.Context()
	host.gameOpen, host.gameState = true, "running"
	host.bindings = bindingView{Session: r.Session, Status: "ready", Generated: now.Unix()}
	host.steamInvitePresence = steamInvitePresence{
		root: host.config.Root, session: r.Session, self: steamTestHost, polled: now, hasInventory: true,
		context: steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("2"),
			Target: strings.Repeat("d", 64)},
	}
	host.observeLiveRepairLocked(host.runtimeRootLocked(), host.liveRepairs.scope, r, nil, now)
	return host, r, rule
}

func TestRepairPeerTwoDesktopsPassConsentAndGameAcknowledgement(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	hub, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	var disclosed atomic.Bool
	relay := hub.PublicHandler()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut {
			raw, readErr := io.ReadAll(r.Body)
			_ = r.Body.Close()
			if readErr != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for _, marker := range []string{repairPeerProtocol, "architect-ghost", steamTestHost, "fixture-private-unrelated-mod"} {
				if bytes.Contains(raw, []byte(marker)) {
					disclosed.Store(true)
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		relay.ServeHTTP(w, r)
	}))
	defer func() {
		cancel()
		server.Close()
	}()
	transport := repairPeerTransport{
		exchange: packExchangeHTTP{base: server.URL, client: server.Client()},
		relay:    friendRelayHTTP{base: server.URL, client: server.Client()},
	}
	host, receipt, rule := newRepairPeerHostFixture(t)
	helper := newPackExchangeTestApp(t, "")
	helper.sessionParent, host.sessionParent = ctx, ctx

	action := func(app *App, form repairPeerForm, want int) repairPeerView {
		t.Helper()
		body, marshalErr := json.Marshal(form)
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}
		req := httptest.NewRequest(http.MethodPost, "/api/repair-peer", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		app.repairPeerAction(transport)(w, req)
		if w.Code != want {
			t.Fatalf("action %s returned %d, want %d", form.Action, w.Code, want)
		}
		var v repairPeerView
		if want == http.StatusOK && json.NewDecoder(w.Body).Decode(&v) != nil {
			t.Fatal("repair state response is invalid")
		}
		return v
	}
	wait := func(app *App, name string, ready func(repairPeerView) bool) repairPeerView {
		t.Helper()
		ticker := time.NewTicker(25 * time.Millisecond)
		defer ticker.Stop()
		for {
			now := time.Now()
			// Synthetic Steam heartbeat for the verified world. Actual packet
			// and game-command checks run through their production handlers.
			host.mu.Lock()
			host.steamInvitePresence.polled = now
			if live := host.liveRepairs.current; live.At != now.Unix() {
				live.Sequence, live.At = live.Sequence+1, now.Unix()
				host.bindings.Generated = now.Unix()
				host.observeLiveRepairLocked(host.runtimeRootLocked(), host.liveRepairs.scope, live, nil, now)
			}
			host.mu.Unlock()
			app.mu.Lock()
			v := app.repairPeerViewLocked(now)
			app.mu.Unlock()
			if ready(v) {
				return v
			}
			if v.Phase == "closed" {
				t.Fatalf("closed while waiting for %s (%s)", name, v.Reason)
			}
			select {
			case <-ctx.Done():
				t.Fatalf("timed out waiting for %s", name)
			case <-ticker.C:
			}
		}
	}

	offer := action(host, repairPeerForm{Action: "host"}, http.StatusOK)
	if offer.Phase != "offering" || offer.Role != "host" {
		t.Fatal("verified host could not offer pairing")
	}
	offer = wait(host, "pairing code", func(v repairPeerView) bool { return v.Code != "" })
	action(helper, repairPeerForm{Action: "helper", Code: offer.Code}, http.StatusOK)
	hostCheck := wait(host, "host phrase", func(v repairPeerView) bool { return v.Proof != "" })
	helperCheck := wait(helper, "helper phrase", func(v repairPeerView) bool { return v.Proof != "" })
	if len(hostCheck.Phrase) != 19 || hostCheck.Phrase != helperCheck.Phrase || hostCheck.Code != "" ||
		hostCheck.Proof == helperCheck.Proof {
		t.Fatal("paired peers did not get the same phrase and distinct local consent tokens")
	}
	action(host, repairPeerForm{Action: "verify", Session: hostCheck.Session, Proof: helperCheck.Proof}, http.StatusConflict)
	action(host, repairPeerForm{Action: "verify", Session: hostCheck.Session, Proof: hostCheck.Proof}, http.StatusOK)
	inspect := repairPeerForm{Action: "inspect", Session: helperCheck.Session, Epoch: 1, Repair: rule.ID, Revision: rule.Revision}
	action(helper, inspect, http.StatusConflict)
	action(helper, repairPeerForm{Action: "verify", Session: helperCheck.Session, Proof: helperCheck.Proof}, http.StatusOK)
	verified := wait(helper, "both peers verified", func(v repairPeerView) bool { return v.Phase == "paired" })
	inspect.Epoch = verified.Epoch
	action(helper, inspect, http.StatusOK)
	pending := wait(host, "host inspection review", func(v repairPeerView) bool { return v.Request != nil })
	if pending.Request.Operation != "inspect" || pending.Result != nil || pending.Request.Proof == "" {
		t.Fatal("inspection was not held for local review")
	}
	approval := repairPeerForm{Action: "approve", Session: helperCheck.Session, Epoch: pending.Epoch, Request: pending.Request.ID,
		Proof: pending.Request.Proof}
	action(helper, approval, http.StatusConflict)
	action(host, approval, http.StatusConflict)
	approval.Session = pending.Session
	action(host, approval, http.StatusOK)
	report := wait(helper, "approved inspection", func(v repairPeerView) bool { return v.Result != nil })
	if report.Result.Outcome != "shared" || report.Result.Scope != repairPeerDisclosure ||
		!slices.Equal(report.Result.Builds, rule.Requires) || len(report.Result.Decisions) != 1 ||
		report.Result.Decisions[0].Checks != 23 {
		t.Fatal("inspection did not release exactly the requested pinned builds and counters")
	}
	action(host, approval, http.StatusConflict)

	bridgeNonce := steamTestID("3")
	now := time.Now()
	poll := repairPollForm{repairCommandScope: repairScope(receipt), Schema: repairChannelVersion,
		BridgeNonce: bridgeNonce, Nonce: steamTestID("4"), Sequence: 1}
	game := func(f repairPollForm) repairPollReply {
		t.Helper()
		host.mu.Lock()
		reply, ok := host.pollRepairChannelLocked(time.Now(), f)
		host.mu.Unlock()
		if !ok {
			t.Fatal("fixture game repair poll failed")
		}
		return reply
	}
	game(poll)
	action(helper, repairPeerForm{Action: "withdraw", Session: helperCheck.Session, Epoch: verified.Epoch,
		Repair: rule.ID, Revision: rule.Revision}, http.StatusOK)
	pending = wait(host, "host repair review", func(v repairPeerView) bool { return v.Request != nil })
	poll.Sequence, poll.Nonce = 2, steamTestID("5")
	if res := game(poll); res.Command != nil || res.GrantID != "" {
		t.Fatal("unapproved request reached the game")
	}
	action(host, repairPeerForm{Action: "approve", Session: pending.Session, Epoch: pending.Epoch, Request: pending.Request.ID,
		Proof: approval.Proof}, http.StatusConflict)
	queued := action(host, repairPeerForm{Action: "approve", Session: pending.Session, Epoch: pending.Epoch, Request: pending.Request.ID,
		Proof: pending.Request.Proof}, http.StatusOK)
	if queued.Request == nil || queued.Request.State != "awaiting-game" || queued.Result != nil {
		t.Fatal("desktop approval was represented as a completed repair")
	}
	poll.Sequence, poll.Nonce = 3, steamTestID("6")
	proposal := game(poll)
	if proposal.Command == nil || proposal.Command.Operation != "withdraw" || proposal.GrantID != "" {
		t.Fatal("desktop approval did not create a separate F7 confirmation")
	}
	poll.CommandID, poll.Intent, poll.Outcome = proposal.Command.ID, "result", "applied"
	poll.Sequence, poll.Nonce = 4, steamTestID("7")
	if res := game(poll); res.ObservedID != "" {
		t.Fatal("a game result before F7 confirmation was accepted")
	}
	poll.Sequence, poll.Nonce = 5, steamTestID("8")
	poll.Intent, poll.Outcome = "approve", ""
	if res := game(poll); res.GrantID != poll.CommandID || res.GrantUntil <= now.Unix() {
		t.Fatal("approved F7 request got no current bridge grant")
	}
	poll.Sequence, poll.Nonce = 6, steamTestID("9")
	poll.Intent, poll.Outcome = "result", "applied"
	if res := game(poll); res.ObservedID != poll.CommandID {
		t.Fatal("the game acknowledgement was not accepted")
	}
	report = wait(helper, "game acknowledgement", func(v repairPeerView) bool { return v.Result != nil })
	if report.Result.Outcome != "applied" || report.Result.ID != pending.Request.ID || len(report.Result.Builds) > 0 {
		t.Fatal("remote result did not come from the approved game command")
	}
	close := action(host, repairPeerForm{Action: "revoke", Session: hostCheck.Session}, http.StatusOK)
	if close.Phase != "closed" || close.Reason != "revoked" || close.Result != nil {
		t.Fatal("remote revoke retained session state")
	}
	if disclosed.Load() {
		t.Fatal("the HTTPS relay received a plaintext repair or host identifier")
	}
}

func TestRepairPeerScopeReplayAndRevocation(t *testing.T) {
	app, receipt, rule := newRepairPeerHostFixture(t)
	now := time.Now()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, proof, ok := app.repairPeerHostLocked(now)
	if !ok {
		t.Fatal("fixture host was not verified")
	}
	s := &repairPeerSession{role: "host", phase: "paired", confirmed: true, peerConfirmed: true,
		established: true, epoch: 1, epochToken: steamTestID("a"), host: proof, viewToken: steamTestID("8"),
		expires: now.Add(time.Minute), catalog: app.liveRepairs.catalog, cancel: cancel}
	app.repairPeer.session = s
	req := repairPeerOperation{ID: "1", Operation: "inspect", Repair: rule.ID, Revision: rule.Revision,
		ExpiresAt: now.Add(time.Minute / 2).Unix()}
	frame := repairPeerFrame{Protocol: repairPeerProtocol, Challenge: steamTestID("5"), Catalog: s.catalog.Digest,
		Role: "helper", Ready: true, Epoch: s.epoch, EpochToken: s.epochToken, Request: &req}
	if !frame.valid(s, frame.Challenge) || frame.valid(s, steamTestID("6")) {
		t.Fatal("repair message crossed a pairing boundary")
	}
	app.acceptRepairPeerFrame(s, frame, now)
	if s.request == nil || !app.changeRepairPeerLocked(s, repairPeerForm{Action: "decline", Session: s.viewToken,
		Epoch: s.epoch, Request: req.ID, Proof: s.request.Proof}, now) {
		t.Fatal("valid request was not available for review")
	}
	app.acceptRepairPeerFrame(s, frame, now)
	if s.request != nil || app.counters["Remote repair duplicate request omitted"] != 1 {
		t.Fatal("replayed request reopened once declined")
	}
	req.ID, req.ExpiresAt = "2", now.Add(-time.Second).Unix()
	app.acceptRepairPeerFrame(s, frame, now)
	if s.request != nil || s.result.Outcome != "expired" {
		t.Fatal("expired request could still be reviewed")
	}
	req.ID, req.ExpiresAt = "3", now.Add(time.Minute/2).Unix()
	req.Operation = "withdraw"
	app.acceptRepairPeerFrame(s, frame, now)
	if s.request == nil {
		t.Fatal("valid withdrawal was not placed for review")
	}
	poll := repairPollForm{repairCommandScope: repairScope(receipt), Schema: repairChannelVersion,
		BridgeNonce: steamTestID("3"), Nonce: steamTestID("4"), Sequence: 1}
	if _, ok := app.pollRepairChannelLocked(now, poll); !ok {
		t.Fatal("fixture game poll was rejected")
	}
	form := repairPeerForm{Action: "approve", Session: s.viewToken, Epoch: s.epoch, Request: req.ID, Proof: s.request.Proof}
	if !app.changeRepairPeerLocked(s, form, now) || s.command == "" {
		t.Fatal("approved withdrawal was not queued for F7 review")
	}
	command := s.command
	app.steamInvitePresence.context.Epoch = steamTestID("7")
	if app.changeRepairPeerLocked(s, form, now) ||
		ctx.Err() != context.Canceled || s.phase != "closed" || s.reason != "host-changed" || s.result != nil {
		t.Fatal("world transition did not cancel effective host authority")
	}
	status, present := app.repairCommandStatusLocked(command)
	if !present || status.State != "revoked" || app.repairChannel.pending != nil {
		t.Fatal("ending the host lease retained a pending game command")
	}
}

func TestRepairPeerDeliversUnconfirmedOutcomeAfterRequestDeadline(t *testing.T) {
	host, receipt, rule := newRepairPeerHostFixture(t)
	now := time.Now()
	_, proof, ok := host.repairPeerHostLocked(now)
	if !ok {
		t.Fatal("fixture host was not verified")
	}
	_, cancelHost := context.WithCancel(t.Context())
	defer cancelHost()
	op := repairPeerOperation{ID: "1", Operation: "withdraw", Repair: rule.ID, Revision: rule.Revision,
		ExpiresAt: now.Add(45 * time.Second).Unix()}
	hostSession := &repairPeerSession{role: "host", phase: "paired", confirmed: true, peerConfirmed: true,
		established: true, epoch: 1, epochToken: steamTestID("a"), host: proof, viewToken: steamTestID("8"),
		expires: now.Add(time.Minute), catalog: host.liveRepairs.catalog, cancel: cancelHost,
		request: &repairPeerRequest{repairPeerOperation: op, State: "waiting", Proof: steamTestID("9")}}
	host.repairPeer.session = hostSession
	if _, ok := host.pollRepairChannelLocked(now, repairPollFixture(receipt, 1)); !ok {
		t.Fatal("fixture game poll was rejected")
	}
	form := repairPeerForm{Action: "approve", Session: hostSession.viewToken, Epoch: hostSession.epoch,
		Request: op.ID, Proof: hostSession.request.Proof}
	if !host.changeRepairPeerLocked(hostSession, form, now) || hostSession.command == "" {
		t.Fatal("withdrawal did not advance to in-game review")
	}
	if _, ok := host.pollRepairChannelLocked(now, repairPollFixture(receipt, 2)); !ok {
		t.Fatal("game could not receive withdrawal")
	}
	poll := repairPollFixture(receipt, 3)
	poll.Intent, poll.CommandID = "approve", hostSession.command
	if grant, ok := host.pollRepairChannelLocked(now, poll); !ok || grant.GrantID != poll.CommandID {
		t.Fatal("the game did not receive the F7 grant")
	}
	host.revokeRemoteRepairCommandLocked(hostSession.command)
	challenge := steamTestID("6")
	raw, ok := host.outgoingRepairPeerFrame(hostSession, challenge, now)
	var frame repairPeerFrame
	if !ok || !decodeRepairPeer(raw, &frame) || frame.Result == nil || frame.Result.Outcome != "unconfirmed" ||
		host.counters["Remote repair request unconfirmed"] != 1 {
		t.Fatal("host presented a granted repair without an acknowledgement as a definite outcome")
	}

	helper := newPackExchangeTestApp(t, "")
	_, cancelHelper := context.WithCancel(t.Context())
	defer cancelHelper()
	helperSession := &repairPeerSession{role: "helper", phase: "paired", confirmed: true, peerConfirmed: true,
		established: true, epoch: hostSession.epoch, epochToken: hostSession.epochToken, viewToken: steamTestID("7"),
		expires: now.Add(time.Minute), catalog: hostSession.catalog, cancel: cancelHelper,
		request: &repairPeerRequest{repairPeerOperation: op, State: "waiting"}}
	helper.repairPeer.session = helperSession
	transit := time.Unix(op.ExpiresAt, 0).Add(2 * time.Second)
	before := helper.repairPeerViewLocked(transit)
	if before.Request == nil || before.Request.State != "awaiting-result" || before.Request.ExpiresAt <= transit.Unix() {
		t.Fatal("helper discarded a pending game result at the operation deadline")
	}
	if retry, ok := helper.outgoingRepairPeerFrame(helperSession, challenge, transit); !ok ||
		bytes.Contains(retry, []byte(`"request"`)) {
		t.Fatal("result wait extended authority to send the expired request")
	}
	if !frame.valid(helperSession, challenge) {
		t.Fatal("helper rejected the unconfirmed outcome")
	}
	helper.acceptRepairPeerFrame(helperSession, frame, transit)
	after := helper.repairPeerViewLocked(transit)
	if after.Result == nil || after.Result.ID != op.ID || after.Result.Outcome != "unconfirmed" || after.Request != nil {
		t.Fatal("helper could not show unconfirmed result after the command deadline")
	}
	result := *after.Result
	result.Operation = "inspect"
	if result.valid(helperSession.catalog) {
		t.Fatal("a read-only inspection was allowed to claim a game acknowledgement was missing")
	}
}

func TestRepairPeerRejectsUnscopedDisclosureAndInvalidForms(t *testing.T) {
	catalog, err := liverepair.Load()
	if err != nil {
		t.Fatal(err)
	}
	rule, _ := catalog.Lookup("architect-ghost")
	result := repairPeerResult{ID: "1", Repair: rule.ID, Revision: rule.Revision, Operation: "inspect", Outcome: "shared",
		Scope: repairPeerDisclosure, Builds: slices.Clone(rule.Requires)}
	if !result.valid(catalog) {
		t.Fatal("valid disclosure was rejected")
	}
	result.Builds[0].SHA256 = strings.Repeat("e", 64)
	if result.valid(catalog) {
		t.Fatal("unreviewed digest was accepted")
	}
	result.Builds = nil
	result.Decisions = []liverepair.Decision{{ID: rule.ID, Revision: rule.Revision, State: "armed",
		Reason: "fixture-private-path"}}
	if result.valid(catalog) {
		t.Fatal("untyped diagnostic text was accepted")
	}
	for _, invalid := range []repairPeerForm{{}, {Action: "host", Code: "unused"},
		{Action: "approve", Request: "01"}, {Action: "inspect", Repair: rule.ID, Revision: 0},
		{Action: "verify", Proof: "invalid"}} {
		if invalid.valid() {
			t.Fatalf("invalid repair form (%s) was accepted", invalid.Action)
		}
	}
	var frame repairPeerFrame
	if decodeRepairPeer([]byte(`{"protocol":"PSFIX/1","path":"/fixture-private-file"}`), &frame) ||
		decodeRepairPeer(bytes.Repeat([]byte{32}, repairPeerWireLimit+1), &frame) {
		t.Fatal("unknown or oversized data crossed the protocol boundary")
	}
	if _, err := canonicalRepairPeerInvite("PSHELP-" + newPackInvite()); err == nil {
		t.Fatal("an existing support code entered the repair protocol")
	}
}

func TestRepairPeerRequiresDesktopOriginAndHostEvidence(t *testing.T) {
	a := newPackExchangeTestApp(t, "")
	a.sessionParent = t.Context()
	handler := a.Handler()
	for _, tc := range []struct {
		name, origin, csrf string
		want               int
	}{
		{"origin", "http://outside.test", a.csrf, http.StatusForbidden},
		{"csrf", "http://" + a.address, "", http.StatusForbidden},
		{"no active host", "http://" + a.address, a.csrf, http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://"+a.address+"/api/repair-peer",
				strings.NewReader(`{"action":"host"}`))
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("X-CSRF-Token", tc.csrf)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tc.want {
				t.Fatalf("repair route returned %d, want %d", w.Code, tc.want)
			}
		})
	}
}
