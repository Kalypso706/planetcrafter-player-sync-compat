package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/liverecipe"
	"planetcrafter-player-sync/internal/liverepair"
)

func signedRepairFixture(now time.Time, revision int, revoked bool) verifiedLiveRecipe {
	r := liverecipe.Recipe{
		Schema: liverecipe.Schema, ID: liveRecipeID, Revision: revision, Expires: now.Add(time.Hour).Unix(), Revoked: revoked,
		Target: "sangbigye.planetcrafter.hudmetrics", Version: "1.1.0",
		SHA256: "3ad96d4f9a35e6491c0757eb987e785c2dad2c87093154ef4a29386c01b0c5e7",
		Hook:   "hud.power",
	}
	if !revoked {
		r.Pattern, r.Guard, r.Output = "{0} - {1} = {2}", "0-1=2", "{2}"
	}
	return verifiedLiveRecipe{recipe: r, digest: liverecipe.Digest(r)}
}

func TestSignedRepairRevisionFloor(t *testing.T) {
	now := time.Now()
	book := liveRecipeBook{ready: true}
	offer := signedRepairFixture(now, 4, false)
	var changed bool
	var err error
	book, changed, err = book.importOffer(offer)
	if err != nil || !changed {
		t.Fatal("initial verified offer was rejected")
	}
	if _, changed, err := book.importOffer(offer); err != nil || changed {
		t.Fatal("identical verified envelope was not idempotent")
	}
	if _, _, err := book.importOffer(signedRepairFixture(now, 3, false)); err == nil {
		t.Fatal("signed rollback was accepted")
	}
	if _, _, err := book.importOffer(signedRepairFixture(now, 4, true)); err == nil {
		t.Fatal("different payload at the same signed revision was accepted")
	}
	// A missed older tombstone can prevent an old active repair continuing.
	// It can never replace the newer offer or lower the current cutoff.
	book, changed, err = book.importOffer(signedRepairFixture(now, 3, true))
	if err != nil || !changed || book.latest.digest != offer.digest || book.revokedThrough() != 3 {
		t.Fatal("older tombstone replaced the newer offer or lost its cutoff")
	}
	book, changed, err = book.importOffer(signedRepairFixture(now, 5, true))
	if err != nil || !changed || book.revokedThrough() != 5 {
		t.Fatal("fresh signed revocation did not retire the offer")
	}
	if _, ok := book.offer(now); ok {
		t.Fatal("a tombstone became an executable offer")
	}
	book, changed, err = book.importOffer(signedRepairFixture(now, 6, false))
	if err != nil || !changed || book.revokedThrough() != 5 || book.latest.recipe.Revision != 6 {
		t.Fatal("new offer lost the persisted prior revocation")
	}
	if _, ok := book.offer(now.Add(2 * time.Hour)); ok {
		t.Fatal("expired offer could still execute")
	}
}

func signedRepairApp(t *testing.T) (*App, liverepair.Receipt, time.Time, verifiedLiveRecipe) {
	t.Helper()
	a, r, now := repairChannelFixture(t, "solo")
	offer := signedRepairFixture(now, 4, false)
	r.Kit = append(r.Kit, liverepair.Build{GUID: offer.recipe.Target, Version: offer.recipe.Version, SHA256: offer.recipe.SHA256})
	a.liveRepairs.current = r
	a.liveRecipes = liveRecipeBook{ready: true, latest: offer}
	return a, r, now, offer
}

func TestSignedRepairRequiresExplicitGameApproval(t *testing.T) {
	a, r, now, offer := signedRepairApp(t)
	poll := func(seq uint64, id, intent, outcome string, active int, digest string) repairPollReply {
		t.Helper()
		f := repairPollFixture(r, seq)
		f.RecipeVersion = liveRecipeVersion
		f.ActiveRecipeRevision, f.ActiveRecipeDigest = active, digest
		f.CommandID, f.Intent, f.Outcome = id, intent, outcome
		if !f.valid() {
			t.Fatal("test poll is invalid")
		}
		reply, ok := a.pollRepairChannelLocked(now, f)
		if !ok {
			t.Fatal("current same-session poll was rejected")
		}
		return reply
	}
	if reply := poll(1, "", "", "", 0, ""); reply.Command != nil || reply.GrantID != "" {
		t.Fatal("importing a signed package presented it to the game automatically")
	}
	f := liveRecipeOperationForm{
		Operation: "activate", Revision: offer.recipe.Revision, Digest: offer.digest,
		ControlID: a.repairChannel.controlID, Consent: true,
	}
	wrong := f
	wrong.Digest = strings.Repeat("a", 64)
	if _, err := a.queueLiveRecipeLocked(now, wrong); err == nil {
		t.Fatal("a stale UI digest queued a different signed offer")
	}
	cmd, err := a.queueLiveRecipeLocked(now, f)
	if err != nil {
		t.Fatal(err)
	}
	delivered := poll(2, "", "", "", 0, "")
	if delivered.Command == nil || delivered.Command.ID != cmd.ID || delivered.Command.Recipe == nil ||
		delivered.Command.RecipeDigest != offer.digest || delivered.GrantID != "" {
		t.Fatal("staging did not preserve the signed offer or skipped actual in-game approval")
	}
	grant := poll(3, cmd.ID, "approve", "", 0, "")
	if grant.GrantID != cmd.ID || grant.GrantUntil-now.Unix() > int64(repairGrantLifetime/time.Second) {
		t.Fatal("short local approval grant missing")
	}
	accepted := poll(4, cmd.ID, "result", "applied", offer.recipe.Revision, offer.digest)
	if accepted.ObservedID != cmd.ID || a.repairChannelStatusLocked().State != "applied" {
		t.Fatal("the running bridge did not confirm activation")
	}
	f.Operation = "withdraw"
	withdraw, err := a.queueLiveRecipeLocked(now, f)
	if err != nil {
		t.Fatal(err)
	}
	reply := poll(5, "", "", "", offer.recipe.Revision, offer.digest)
	if reply.Command == nil || reply.Command.Recipe != nil || reply.Command.RecipeDigest != offer.digest {
		t.Fatal("withdrawal did not name the active digest without an activation recipe")
	}
	if poll(6, withdraw.ID, "approve", "", offer.recipe.Revision, offer.digest).GrantID != withdraw.ID {
		t.Fatal("confirmed exact withdrawal did not receive a grant")
	}
	poll(7, withdraw.ID, "result", "applied", 0, "")
	if a.repairChannelStatusLocked().State != "applied" || a.repairChannel.activeRecipeRevision != 0 {
		t.Fatal("withdrawal was not confirmed")
	}
}

func TestSignedRepairRechecksOfferAtGrant(t *testing.T) {
	a, r, now, offer := signedRepairApp(t)
	first := repairPollFixture(r, 1)
	first.RecipeVersion = liveRecipeVersion
	if _, ok := a.pollRepairChannelLocked(now, first); !ok {
		t.Fatal("active opted-in bridge was rejected")
	}
	command, err := a.queueLiveRecipeLocked(now, liveRecipeOperationForm{
		Operation: "activate", Revision: offer.recipe.Revision, Digest: offer.digest, ControlID: a.repairChannel.controlID,
	})
	if err != nil {
		t.Fatal(err)
	}
	offerPoll := repairPollFixture(r, 2)
	offerPoll.RecipeVersion = liveRecipeVersion
	if _, ok := a.pollRepairChannelLocked(now, offerPoll); !ok {
		t.Fatal("could not deliver the offer")
	}
	revocation := signedRepairFixture(now, 5, true)
	a.liveRecipes.latest, a.liveRecipes.revocation = revocation, revocation
	approve := repairPollFixture(r, 3)
	approve.RecipeVersion = liveRecipeVersion
	approve.CommandID, approve.Intent = command.ID, "approve"
	reply, ok := a.pollRepairChannelLocked(now, approve)
	if !ok || reply.GrantID != "" || reply.RevokeRecipeThrough != 5 {
		t.Fatal("signed tombstone did not block grant or reach the game")
	}
	legacy, ok := a.pollRepairChannelLocked(now, repairPollFixture(r, 4))
	raw, _ := json.Marshal(legacy)
	if !ok || legacy.Command != nil || legacy.RevokeRecipeThrough != 0 || strings.Contains(string(raw), "revokeRecipeThrough") {
		t.Fatal("legacy poll received unnegotiated signed recipe fields")
	}
}

func TestSignedRepairImportRejectsUnsignedWrongOriginAndOversized(t *testing.T) {
	a, _, _, _ := signedRepairApp(t)
	h := a.Handler()
	for _, tt := range []struct {
		name, origin string
		data         []byte
		status       int
	}{
		{"foreign origin", "https://example.invalid", []byte("{}"), http.StatusForbidden},
		{"unsigned", "http://" + a.address, []byte(`{"payload":"abc"}`), http.StatusBadRequest},
		{"oversized", "http://" + a.address, bytes.Repeat([]byte{'x'}, liverecipe.MaxBytes+1), http.StatusBadRequest},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "http://"+a.address+"/api/live-recipes/import", bytes.NewReader(tt.data))
			req.Header.Set("Origin", tt.origin)
			req.Header.Set("X-CSRF-Token", a.csrf)
			res := httptest.NewRecorder()
			h.ServeHTTP(res, req)
			if res.Code != tt.status {
				t.Fatalf("wrong status %d: %s", res.Code, res.Body)
			}
		})
	}
}

func TestSignedRepairRegistryFixture(t *testing.T) {
	path := os.Getenv("PLAYER_SYNC_SIGNED_REPAIR_FIXTURE")
	if path == "" {
		t.Skip("requires a signed, unexpired HUD Metrics repair fixture")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	r, err := liverecipe.Verify(raw, time.Now())
	if err != nil || r.Revoked {
		t.Fatalf("signed repair fixture invalid: %v", err)
	}
	a, _, _, _ := signedRepairApp(t)
	a.liveRecipes = liveRecipeBook{}
	req := httptest.NewRequest(http.MethodPost, "http://"+a.address+"/api/live-recipes/import", bytes.NewReader(raw))
	req.Header.Set("Origin", "http://"+a.address)
	req.Header.Set("X-CSRF-Token", a.csrf)
	res := httptest.NewRecorder()
	a.Handler().ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("signed repair import failed: %s", res.Body)
	}
	root, err := a.openLiveRecipeRoot()
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	book, err := readLiveRecipeRegistry(root)
	if err != nil || book.latest.recipe != r || book.latest.digest != liverecipe.Digest(r) {
		t.Fatal("signed repair did not survive reload")
	}
}

func TestSignedRepairBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	a, r, now, _ := signedRepairApp(t)
	f := repairPollFixture(r, 1)
	f.RecipeVersion = liveRecipeVersion
	if _, ok := a.pollRepairChannelLocked(now, f); !ok {
		t.Fatal("could not establish a signed repair game channel")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	go func() {
		t := time.NewTicker(time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case now := <-t.C:
				a.mu.Lock()
				a.bindings.Generated = now.Unix()
				a.liveRepairs.current.At = now.Unix()
				a.repairChannel.polled = now
				a.mu.Unlock()
			}
		}
	}()
	server := httptest.NewUnstartedServer(a.Handler())
	a.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	cmd := exec.CommandContext(ctx, python, "-B", "../../tests/signed_repairs_browser.py", server.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("signed repair UI trial failed: %v\n%s", err, out)
	}
}
