package desktop

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
	"planetcrafter-player-sync/internal/liverepair"
)

func liveModuleTestOffer(id string, rev int, revoke bool, now time.Time) verifiedLiveModule {
	m := livemodule.Module{
		Schema: 1, ID: id, Revision: rev, Expires: now.Add(time.Minute).Unix(), Revoked: revoke,
		Target: "Example.Module", Version: "1.0.0", SHA256: strings.Repeat("a", 64),
	}
	if !revoke {
		m.ModuleSHA256, m.Entry, m.Summary = syncDigest(localArchiveTestDLL()), "Fixture.SignedRepair", "A reviewed fixture."
	}
	return verifiedLiveModule{module: m, digest: livemodule.Digest(m), envelope: json.RawMessage(`{"payload":"fixture","signature":"fixture"}`)}
}

func TestLiveModuleBookKeepsIndependentRevisionFloors(t *testing.T) {
	now := time.Now()
	book := liveModuleBook{ready: true}
	add := func(id string, rev int, revoke bool) {
		t.Helper()
		next, changed, err := book.accept(liveModuleTestOffer(id, rev, revoke, now))
		if err != nil || !changed {
			t.Fatalf("import %s %d: changed %v error %v", id, rev, changed, err)
		}
		book = next
	}
	add("example.one", 1, false)
	add("example.two", 1, false)
	add("example.one", 3, false)
	add("example.one", 2, true)
	if book.entries["example.one"].floor() != 2 || book.entries["example.two"].floor() != 0 ||
		!book.entries["example.one"].offer(now) || !book.entries["example.two"].offer(now) {
		t.Fatal("revoking one module revision changed another module or replaced a newer offer")
	}
	if _, _, err := book.accept(liveModuleTestOffer("example.one", 1, false, now)); err == nil {
		t.Fatal("a signed rollback displaced the module high-water mark")
	}
	if _, _, err := book.accept(liveModuleTestOffer("example.one", 3, true, now)); err == nil {
		t.Fatal("a different signed payload at the same revision displaced the offer")
	}
	add("example.one", 4, true)
	if book.entries["example.one"].offer(now) || !book.entries["example.two"].offer(now) {
		t.Fatal("a tombstone enabled a package or affected an unrelated module")
	}
	if book.entries["example.two"].offer(now.Add(time.Hour)) {
		t.Fatal("expired module remained available")
	}
}

func TestLiveModuleStagesAndVerifiesBinaryContent(t *testing.T) {
	root := temporaryRoot(t)
	raw := localArchiveTestDLL()
	digest := syncDigest(raw)
	if err := stageLiveModuleDLL(root.Name(), digest, raw); err != nil {
		t.Fatal(err)
	}
	if err := stageLiveModuleDLL(root.Name(), digest, raw); err != nil {
		t.Fatal("second identical staging was not idempotent:", err)
	}
	if !verifyStagedLiveModule(root.Name(), digest) {
		t.Fatal("the ordinary binary module could not be reverified")
	}
	dir, err := openLiveModuleFolder(root.Name(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := dir.WriteFile(digest+".dll", []byte("tampered"), 0600); err != nil {
		t.Fatal(err)
	}
	if verifyStagedLiveModule(root.Name(), digest) || stageLiveModuleDLL(root.Name(), digest, raw) == nil {
		t.Fatal("tampered staged module was trusted or silently replaced")
	}
}

func liveModuleTestPolledApp(t *testing.T) (*App, liverepair.Receipt, time.Time, verifiedLiveModule) {
	t.Helper()
	a, r, now := repairChannelFixture(t, "solo")
	offer := liveModuleTestOffer("example.shared", 1, false, now)
	r.Kit = append(r.Kit, liverepair.Build{GUID: "example.module", Version: offer.module.Version, SHA256: offer.module.SHA256})
	a.liveRepairs.current = r
	a.liveModules = liveModuleBook{ready: true, entries: map[string]liveModuleEntry{offer.module.ID: {latest: offer}}}
	return a, r, now, offer
}

func TestLiveModuleLocalApprovalAndResult(t *testing.T) {
	a, r, now, offer := liveModuleTestPolledApp(t)
	poll := func(seq uint64, id, intent, outcome string, active ...liveModuleActive) repairPollReply {
		t.Helper()
		f := repairPollFixture(r, seq)
		f.ModuleVersion, f.ActiveModules = liveModuleVersion, active
		f.CommandID, f.Intent, f.Outcome = id, intent, outcome
		if !f.valid() {
			t.Fatal("test poll malformed")
		}
		reply, ok := a.pollRepairChannelLocked(now, f)
		if !ok {
			t.Fatal("same-session poll rejected")
		}
		return reply
	}
	if reply := poll(1, "", "", ""); reply.Command != nil {
		t.Fatal("a staged module activated without local consent")
	}
	operation := liveModuleOperationForm{
		ID: offer.module.ID, Operation: "activate", ControlID: a.repairChannel.controlID,
		Revision: offer.module.Revision, Digest: offer.digest, Consent: true,
	}
	root := a.runtimeRootLocked()
	if _, err := a.queueLiveModuleLocked(now, operation, root, ""); err == nil {
		t.Fatal("a module activation was queued without checked staged bytes")
	}
	cmd, err := a.queueLiveModuleLocked(now, operation, root, offer.module.ModuleSHA256)
	if err != nil {
		t.Fatal(err)
	}
	got := poll(2, "", "", "")
	if got.Command == nil || got.Command.Module == nil || *got.Command.Module != offer.module ||
		got.Command.ModuleDigest != offer.digest || got.Command.ModuleEnvelope == "" || got.GrantID != "" {
		t.Fatal("activation was not reviewable or already had an execution grant")
	}
	ack := poll(3, cmd.ID, "approve", "")
	if ack.GrantID != cmd.ID {
		t.Fatal("local in-game confirmation did not receive a grant")
	}
	active := liveModuleActive{ID: offer.module.ID, Revision: offer.module.Revision, Digest: offer.digest}
	poll(4, cmd.ID, "result", "applied", active)
	if a.repairChannelStatusLocked().State != "applied" {
		t.Fatal("activation was not confirmed by the exact active runtime identity")
	}
	operation.Operation = "withdraw"
	cmd, err = a.queueLiveModuleLocked(now, operation, "", "")
	if err != nil {
		t.Fatal(err)
	}
	undo := poll(5, "", "", "", active)
	if undo.Command == nil || undo.Command.Module != nil || undo.Command.ModuleEnvelope != "" ||
		undo.Command.ModuleDigest != offer.digest {
		t.Fatal("withdrawal included module material or did not bind the active digest")
	}
	if poll(6, cmd.ID, "approve", "", active).GrantID != cmd.ID {
		t.Fatal("exact active module could not be withdrawn")
	}
	poll(7, cmd.ID, "result", "applied")
	if len(a.repairChannel.activeModules) != 0 || a.repairChannelStatusLocked().State != "applied" {
		t.Fatal("runtime confirmation of withdrawal was lost")
	}
}

func TestLiveModuleRevocationNegotiatesAndKeepsOtherModules(t *testing.T) {
	a, r, now, offer := liveModuleTestPolledApp(t)
	revoked := liveModuleTestOffer(offer.module.ID, 2, true, now)
	a.liveModules.entries[offer.module.ID] = liveModuleEntry{latest: revoked, revocation: revoked}
	legacy := repairPollFixture(r, 1)
	reply, ok := a.pollRepairChannelLocked(now, legacy)
	data, _ := json.Marshal(reply)
	if !ok || strings.Contains(string(data), "revokeModules") {
		t.Fatal("older bridge received nonnegotiated module fields")
	}
	active := repairPollFixture(r, 2)
	active.ModuleVersion = liveModuleVersion
	active.ActiveModules = []liveModuleActive{
		{ID: offer.module.ID, Revision: 1, Digest: offer.digest},
		{ID: "other.module", Revision: 1, Digest: strings.Repeat("b", 64)},
	}
	reply, ok = a.pollRepairChannelLocked(now, active)
	if !ok || len(reply.RevokeModules) != 1 || reply.RevokeModules[0].ID != offer.module.ID ||
		reply.RevokeModules[0].Revision != 2 {
		t.Fatal("revocation was not isolated to its module ID")
	}
	if !validLiveModulePoll(liveModuleVersion, active.ActiveModules) ||
		validLiveModulePoll(0, active.ActiveModules) ||
		validLiveModulePoll(liveModuleVersion, append(active.ActiveModules, active.ActiveModules[0])) {
		t.Fatal("invalid module capability or duplicate module identity accepted")
	}
}

func TestLiveModulePollAcceptsFullNegotiatedInventory(t *testing.T) {
	a, r, _, offer := liveModuleTestPolledApp(t)
	f := repairPollFixture(r, 1)
	f.ModuleVersion = liveModuleVersion
	for i := 0; i < liveModuleMaxIDs; i++ {
		key := string(rune('a' + i))
		f.ActiveModules = append(f.ActiveModules, liveModuleActive{
			ID: key + strings.Repeat("m", 47), Revision: 1, Digest: offer.digest,
			Target: key + strings.Repeat("t", 127),
		})
	}
	body, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) <= 4096 {
		t.Fatal("fixture does not exercise the expanded negotiated poll")
	}
	req := httptest.NewRequest(http.MethodPost, "/api/game-repairs/poll", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	out := httptest.NewRecorder()
	a.gameRepairPoll(out, req)
	if out.Code != http.StatusOK || len(a.repairChannel.activeModules) != liveModuleMaxIDs {
		t.Fatalf("maximum module inventory returned %d: %s", out.Code, out.Body)
	}
}

func TestLiveModuleUnsignedImportRejected(t *testing.T) {
	a, _, _, _ := liveModuleTestPolledApp(t)
	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	part, err := form.CreateFormFile("manifest", "module.json")
	if err != nil {
		t.Fatal(err)
	}
	part.Write([]byte(`{"payload":"fixture","signature":"fixture"}`))
	form.Close()
	req := httptest.NewRequest(http.MethodPost, "http://"+a.address+"/api/live-modules/import", &body)
	req.Header.Set("Content-Type", form.FormDataContentType())
	req.Header.Set("Origin", "http://"+a.address)
	req.Header.Set("X-CSRF-Token", a.csrf)
	out := httptest.NewRecorder()
	a.Handler().ServeHTTP(out, req)
	if out.Code != http.StatusBadRequest {
		t.Fatalf("unsigned import returned %d: %s", out.Code, out.Body)
	}
	if _, err := os.Stat(a.dir + "/" + liveModuleRegistryName); !os.IsNotExist(err) {
		t.Fatal("an unsigned upload affected the persistent registry")
	}
}
