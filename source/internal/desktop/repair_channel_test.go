package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

const (
	repairFixtureBridge = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	repairFixtureEpoch  = "cccccccccccccccccccccccccccccccc"
)

func repairChannelFixture(t *testing.T, role string) (*App, liverepair.Receipt, time.Time) {
	t.Helper()
	now := time.Now()
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now, 1)))
	a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return true, nil }
	catalog, err := liverepair.Load()
	if err != nil {
		t.Fatal(err)
	}
	rule, ok := catalog.Lookup("architect-ghost")
	if !ok || len(rule.Requires) == 0 {
		t.Fatal("the reviewed repair fixture is missing")
	}
	r := liverepair.Receipt{
		Schema: 1, Session: bindingTestSession, Sequence: 1, Generation: 1, At: now.Unix(),
		CatalogSHA256: catalog.Digest, GameModule: catalog.GameModule, Role: role, Verified: true,
		Kit: rule.Requires, Decisions: []liverepair.Decision{
			{ID: rule.ID, Revision: rule.Revision, State: "armed", Reason: "matched"},
		}, Incidents: []liverepair.Incident{},
	}
	a.bindings = bindingView{Session: r.Session, Status: "ready", Generated: now.Unix()}
	a.gameState, a.gameOpen = "running", true
	a.liveRepairs.root, a.liveRepairs.binding, a.liveRepairs.current = root.Name(), r.Session, r
	if role == "host" {
		a.steamInvitePresence = steamInvitePresence{
			root: root.Name(), session: r.Session, self: "76561198000000000", polled: now, hasInventory: true,
			context: steamInviteContext{
				World: "hosting", Phase: "hosting", Epoch: repairFixtureEpoch, Target: strings.Repeat("d", 64),
			},
		}
	}
	return a, r, now
}

func repairPollFixture(r liverepair.Receipt, seq uint64) repairPollForm {
	return repairPollForm{
		repairCommandScope: repairScope(r), Schema: repairChannelVersion, BridgeNonce: repairFixtureBridge,
		Nonce: fmt.Sprintf("%032x", seq), Sequence: seq,
	}
}

func TestRepairChannelLocalApprovalAndAcknowledgement(t *testing.T) {
	a, r, now := repairChannelFixture(t, "solo")
	h := a.Handler()
	send := func(method, path string, body any, csrf, origin string, status int) *httptest.ResponseRecorder {
		t.Helper()
		var content []byte
		if body != nil {
			var err error
			content, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		req := httptest.NewRequest(method, "http://"+a.address+path, bytes.NewReader(content))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", origin)
		req.Header.Set("X-CSRF-Token", csrf)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != status {
			t.Fatalf("%s %s returned HTTP %d wanted %d. %s", method, path, w.Code, status, w.Body)
		}
		return w
	}
	parsePoll := func(p repairPollForm, status int) repairPollReply {
		t.Helper()
		w := send("POST", "/api/game-repairs/poll", p, a.csrf, "http://"+a.address, status)
		var reply repairPollReply
		if status == http.StatusOK {
			if err := json.Unmarshal(w.Body.Bytes(), &reply); err != nil ||
				reply.Sequence != p.Sequence || reply.Nonce != p.Nonce || reply.repairCommandScope != p.repairCommandScope {
				t.Fatalf("invalid poll correlation: %+v, %v", reply, err)
			}
		}
		return reply
	}
	bootstrap := send("GET", "/api/game-repairs/session", nil, "", "", http.StatusOK)
	var info struct {
		Schema  int
		Session string
		CSRF    string
	}
	if err := json.Unmarshal(bootstrap.Body.Bytes(), &info); err != nil ||
		info.Schema != repairChannelVersion || info.Session != r.Session || info.CSRF != a.csrf {
		t.Fatal("missing scoped bootstrap")
	}
	poll := repairPollFixture(r, 1)
	send("POST", "/api/game-repairs/poll", poll, "", "http://"+a.address, http.StatusForbidden)
	send("POST", "/api/game-repairs/poll", poll, a.csrf, "https://example.test", http.StatusForbidden)
	if reply := parsePoll(poll, http.StatusOK); reply.Command != nil {
		t.Fatal("poll arrived with unrequested action")
	}
	origin := "http://" + a.address
	form := liveRepairOperationForm{
		Operation: "withdraw", RepairID: "architect-ghost", Revision: 1, Consent: true,
		ReceiptSequence: r.Sequence, Generation: r.Generation, CatalogSHA256: r.CatalogSHA256,
		ControlID: strings.Repeat("a", 32),
	}
	send("POST", "/api/live-repairs/operation", form, a.csrf, origin, http.StatusConflict)
	form.ControlID = a.repairChannelControlIDLocked()
	form.Operation = "write-file"
	send("POST", "/api/live-repairs/operation", form, a.csrf, origin, http.StatusBadRequest)
	form.Operation = "withdraw"
	form.Consent = false
	send("POST", "/api/live-repairs/operation", form, a.csrf, origin, http.StatusBadRequest)
	form.Consent = true
	queued := send("POST", "/api/live-repairs/operation", form, a.csrf, origin, http.StatusAccepted)
	if strings.Contains(queued.Body.String(), r.Session) || strings.Contains(queued.Body.String(), repairFixtureBridge) ||
		strings.Contains(queued.Body.String(), a.config.Root) {
		t.Fatal("local confirmation response exposed authorization scope")
	}
	send("POST", "/api/live-repairs/operation", form, a.csrf, origin, http.StatusConflict)
	poll = repairPollFixture(r, 2)
	reply := parsePoll(poll, http.StatusOK)
	if reply.Command == nil || reply.Command.Operation != "withdraw" || reply.Command.Origin != "local" ||
		reply.Command.ExpiresAt <= now.Unix() || reply.GrantID != "" {
		t.Fatal("command omitted or granted before F7 approval")
	}
	id := reply.Command.ID
	poll = repairPollFixture(r, 3)
	poll.Intent, poll.CommandID, poll.Outcome = "result", id, "applied"
	if reply = parsePoll(poll, http.StatusOK); reply.ObservedID != "" {
		t.Fatal("accepted success before consent")
	}
	poll = repairPollFixture(r, 4)
	poll.Intent, poll.CommandID = "approve", id
	reply = parsePoll(poll, http.StatusOK)
	if reply.GrantID != id || reply.GrantUntil > now.Add(5*time.Second).Unix() {
		t.Fatal("missing bound grant after F7 approval")
	}
	parsePoll(poll, http.StatusConflict)
	poll = repairPollFixture(r, 5)
	poll.Intent, poll.CommandID, poll.Outcome = "result", id, "applied"
	if reply := parsePoll(poll, http.StatusOK); reply.ObservedID != id || reply.Command != nil {
		t.Fatal("valid result was not acknowledged")
	}
	poll.Sequence++
	poll.Nonce = fmt.Sprintf("%032x", poll.Sequence)
	if reply := parsePoll(poll, http.StatusOK); reply.ObservedID != id ||
		a.counters["Repair channel commands applied"] != 1 {
		t.Fatal("repeated acknowledgement changed the ledger")
	}
	if status, ok := a.repairCommandStatus(id); !ok || status.State != "applied" {
		t.Fatal("applied command status unavailable")
	}
}

func TestRepairChannelReplayAcrossPausesAndReset(t *testing.T) {
	a, r, now := repairChannelFixture(t, "guest")
	poll := repairPollFixture(r, 101)
	if _, ok := a.pollRepairChannelLocked(now, poll); !ok {
		t.Fatal("verified guest could not enter local channel")
	}
	firstControl := a.repairChannel.controlID
	if _, ok := a.pollRepairChannelLocked(now.Add(repairPollAge), poll); ok {
		t.Fatal("replayed poll accepted after a pause")
	}
	a.resetRepairChannelLocked()
	if _, ok := a.pollRepairChannelLocked(now, poll); ok {
		t.Fatal("replayed poll accepted after reset")
	}
	fresh := repairPollFixture(r, 102)
	if _, ok := a.pollRepairChannelLocked(now, fresh); !ok || firstControl == a.repairChannel.controlID {
		t.Fatal("new poll could not restore access with a fresh control ID after transient loss")
	}
	other := repairPollFixture(r, 103)
	other.BridgeNonce = "81818181818181818181818181818181"
	if _, ok := a.pollRepairChannelLocked(now, other); ok {
		t.Fatal("different bridge claimed current scope")
	}
	if _, err := a.queueRemoteRepairCommandLocked(r, "withdraw", "architect-ghost", 1, now.Add(time.Minute)); err == nil {
		t.Fatal("remote operation permitted in guest role")
	}
}

func TestRepairChannelRemoteRevokesOnHostWorldChange(t *testing.T) {
	a, r, now := repairChannelFixture(t, "host")
	if _, ok := a.pollRepairChannelLocked(now, repairPollFixture(r, 1)); !ok {
		t.Fatal("verified host could not enter channel")
	}
	changed := r
	changed.Generation++
	if _, err := a.queueRemoteRepairCommandLocked(changed, "withdraw", "architect-ghost", 1, now.Add(time.Minute)); err == nil {
		t.Fatal("remote operation permitted with out-of-date generation")
	}
	if _, err := a.queueRemoteRepairCommandLocked(r, "withdraw", "architect-ghost", 2, now.Add(time.Minute)); err == nil {
		t.Fatal("remote operation permitted with out-of-date rule revision")
	}
	id, err := a.queueRemoteRepairCommandLocked(r, "withdraw", "architect-ghost", 1, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	reply, ok := a.pollRepairChannelLocked(now, repairPollFixture(r, 2))
	if !ok || reply.Command == nil || reply.Command.ID != id || reply.Command.Origin != "remote" {
		t.Fatal("host did not receive the bounded repair request")
	}
	a.steamInvitePresence.context.Epoch = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
	poll := repairPollFixture(r, 3)
	poll.Intent, poll.CommandID = "approve", id
	reply, ok = a.pollRepairChannelLocked(now, poll)
	if !ok || reply.GrantID != "" || reply.Command != nil {
		t.Fatal("host changed worlds after review but command was granted")
	}
	if status, ok := a.repairCommandStatus(id); !ok || status.State != "revoked" {
		t.Fatal("revoked operation missing from ledger")
	}
}

func TestRepairChannelRemoteDeadlineAndRevocation(t *testing.T) {
	a, r, now := repairChannelFixture(t, "host")
	if _, ok := a.pollRepairChannelLocked(now, repairPollFixture(r, 1)); !ok {
		t.Fatal("verified host poll failed")
	}
	end := now.Add(3 * time.Second)
	id, err := a.queueRemoteRepairCommandLocked(r, "withdraw", "architect-ghost", 1, end)
	if err != nil {
		t.Fatal(err)
	}
	reply, ok := a.pollRepairChannelLocked(now, repairPollFixture(r, 2))
	if !ok || reply.Command == nil || reply.Command.ExpiresAt != end.Unix() {
		t.Fatal("command exceeded remote approval deadline")
	}
	poll := repairPollFixture(r, 3)
	poll.Intent, poll.CommandID = "approve", id
	if reply, ok := a.pollRepairChannelLocked(end, poll); !ok || reply.Command != nil || reply.GrantID != "" {
		t.Fatal("expired remote approval could be used")
	}
	if v, ok := a.repairCommandStatus(id); !ok || v.State != "expired" {
		t.Fatal("expiry not visible to peer")
	}
	a.steamInvitePresence.polled = now
	id, err = a.queueRemoteRepairCommandLocked(r, "withdraw", "architect-ghost", 1, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	a.revokeRemoteRepairCommand(id)
	poll = repairPollFixture(r, 4)
	poll.Intent, poll.CommandID = "approve", id
	if reply, ok := a.pollRepairChannelLocked(now, poll); !ok || reply.Command != nil || reply.GrantID != "" {
		t.Fatal("revoked remote operation could be granted")
	}
}

func TestRepairChannelPostGrantRevocationLeavesOutcomeUnconfirmed(t *testing.T) {
	a, r, now := repairChannelFixture(t, "host")
	if _, ok := a.pollRepairChannelLocked(now, repairPollFixture(r, 1)); !ok {
		t.Fatal("verified host poll failed")
	}
	id, err := a.queueRemoteRepairCommandLocked(r, "withdraw", "architect-ghost", 1, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := a.pollRepairChannelLocked(now, repairPollFixture(r, 2)); !ok {
		t.Fatal("host could not receive command")
	}
	poll := repairPollFixture(r, 3)
	poll.Intent, poll.CommandID = "approve", id
	if reply, ok := a.pollRepairChannelLocked(now, poll); !ok || reply.GrantID != id {
		t.Fatal("command could not be granted after F7 approval")
	}
	a.revokeRemoteRepairCommand(id)
	poll = repairPollFixture(r, 4)
	poll.Intent, poll.CommandID, poll.Outcome = "result", id, "applied"
	if reply, ok := a.pollRepairChannelLocked(now, poll); !ok || reply.ObservedID != "" {
		t.Fatal("a result after revocation silently restored authority")
	}
	if s, ok := a.repairCommandStatus(id); !ok || s.State != "unconfirmed" ||
		a.counters["Repair channel commands applied"] > 0 {
		t.Fatal("the issued grant was represented as applied or canceled without proof")
	}
}
