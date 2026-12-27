package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

func liveRepairTestReceipt(t *testing.T, app *App, now time.Time) liverepair.Receipt {
	t.Helper()
	catalog := app.liveRepairs.catalog
	if catalog == nil {
		t.Fatal("missing embedded repair catalog")
	}
	rule, ok := catalog.Lookup("architect-ghost")
	if !ok {
		t.Fatal("missing reviewed building preview repair")
	}
	return liverepair.Receipt{
		Schema: 1, Session: bindingTestSession, Sequence: 1, Generation: 1, At: now.Unix(),
		CatalogSHA256: catalog.Digest, GameModule: catalog.GameModule, Role: "host", Verified: true,
		Kit: rule.Requires, Decisions: []liverepair.Decision{{
			ID: rule.ID, Revision: rule.Revision, State: "intervened", Reason: "handled", Checks: 4, Interventions: 1,
		}},
		Incidents: []liverepair.Incident{{Fingerprint: "architect-ghost-destroyed", Count: 1}},
	}
}

func seedLiveRepairTestBinding(app *App, now time.Time) {
	app.gameOpen, app.gameState = true, "running"
	app.bindings = bindingView{Session: bindingTestSession, Generated: now.Unix(), Status: "ready"}
}

func TestLiveRepairCurrentSnapshotAndHostProof(t *testing.T) {
	now := time.Now()
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	data, err := json.Marshal(liveRepairTestReceipt(t, app, now))
	if err != nil {
		t.Fatal(err)
	}
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now, 0)))
	fileInF7Fixture(t, root, "PlayerSync/"+liveRepairSnapshot, string(data))
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	app.scanSessionState(t.Context())
	receipt, current := app.liveRepairScopeAtLocked(now)
	if current != root.Name() || receipt.Role != "host" || receipt.Sequence != 1 {
		t.Fatal("ready current binding did not accept the repair receipt")
	}
	if _, ok := app.currentHostRepairReceiptLocked(now); ok {
		t.Fatal("a receipt cannot grant remote host authority alone")
	}
	app.steamInvitePresence = steamInvitePresence{
		root: root.Name(), session: receipt.Session, self: "10000000000000001", polled: now, hasInventory: true,
		context: steamInviteContext{World: "hosting", Phase: "hosting", Epoch: strings.Repeat("1", 32), Target: strings.Repeat("2", 64)},
	}
	if _, ok := app.currentHostRepairReceiptLocked(now); !ok {
		t.Fatal("fresh host proof and verified repair did not agree")
	}
	app.steamInvitePresence.polled = now.Add(-steamInvitePollMaxAge)
	if _, ok := app.currentHostRepairReceiptLocked(now); ok {
		t.Fatal("stale online host proof authorized remote repair")
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://"+app.address+"/api/live-repairs", nil)
	app.Handler().ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("repair view returned %d", w.Code)
	}
	for _, private := range []string{receipt.Session, root.Name(), receipt.Kit[0].SHA256, "csrf", "nonce"} {
		if bytes.Contains(w.Body.Bytes(), []byte(private)) {
			t.Fatalf("repair view exposed data outside its public fields")
		}
	}
	var view liveRepairView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil || view.Status != "active" ||
		!view.Verified || len(view.Current) != 1 || view.Current[0].Interventions != 1 || view.BridgeReady {
		t.Fatalf("repair view did not show the current guarded operation: %v", err)
	}
}

func TestLiveRepairRejectsReplayAndRetiredScopes(t *testing.T) {
	now := time.Now()
	app := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	seedLiveRepairTestBinding(app, now)
	receipt := liveRepairTestReceipt(t, app, now)
	root, scope := app.runtimeRootLocked(), app.liveRepairs.scope
	observe := func(value liverepair.Receipt, err error) {
		app.observeLiveRepairLocked(root, scope, value, err, now)
	}
	observe(receipt, nil)
	observe(receipt, nil)
	if len(app.liveRepairs.pending) != 1 {
		t.Fatal("duplicate snapshot entered the receipt queue")
	}
	observe(liverepair.Receipt{}, os.ErrNotExist)
	observe(receipt, nil)
	if _, current := app.liveRepairScopeAtLocked(now); current != "" {
		t.Fatal("a replay restored authority after the bridge snapshot disappeared")
	}
	receipt.Sequence++
	observe(receipt, nil)
	if _, current := app.liveRepairScopeAtLocked(now); current != root {
		t.Fatal("fresh heartbeat failed to restore current evidence")
	}
	app.gameState = "unknown"
	observe(receipt, nil)
	app.gameState = "running"
	observe(receipt, nil)
	if _, current := app.liveRepairScopeAtLocked(now); current != "" {
		t.Fatal("process check uncertainty retained or restored command authority")
	}
	changed := receipt
	changed.Sequence++
	changed.Role = "guest"
	observe(changed, nil)
	if _, current := app.liveRepairScopeAtLocked(now); current != "" {
		t.Fatal("role changed without advancing the repair generation")
	}
	changed.Generation++
	observe(changed, nil)
	if _, current := app.liveRepairScopeAtLocked(now); current != root {
		t.Fatal("new generation failed to authorize the updated observation")
	}
	if _, current := app.liveRepairScopeAtLocked(now.Add(liveRepairMaxAge + time.Second)); current != "" {
		t.Fatal("expired observation remained current")
	}

	// Temporary and automatic configuration changes both invalidate the
	// captured scope even if the path changes away and then back.
	app.setSessionRuntimeRootLocked(temporaryRoot(t).Name())
	app.setSessionRuntimeRootLocked("")
	seedLiveRepairTestBinding(app, now)
	changed.Sequence++
	observe(changed, nil)
	if _, current := app.liveRepairScopeAtLocked(now); current != "" {
		t.Fatal("late snapshot was accepted after a runtime root switch returned to the same path")
	}
	nextScope := app.liveRepairs.scope
	app.retireBindingLocked(changed.Session)
	app.observeLiveRepairLocked(root, nextScope, changed, nil, now)
	if _, current := app.liveRepairScopeAtLocked(now); current != "" {
		t.Fatal("retired binding reused a fresh snapshot")
	}
}

func TestLiveRepairTemporaryHostNeedsApprovedStage(t *testing.T) {
	now := time.Now()
	app := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	staged := temporaryRoot(t).Name()
	app.setSessionRuntimeRootLocked(staged)
	seedLiveRepairTestBinding(app, now)
	receipt := liveRepairTestReceipt(t, app, now)
	app.observeLiveRepairLocked(staged, app.liveRepairs.scope, receipt, nil, now)
	app.steamInvitePresence = steamInvitePresence{
		root: staged, session: receipt.Session, self: "10000000000000001", polled: now, hasInventory: true,
		context: steamInviteContext{World: "hosting", Phase: "hosting", Epoch: strings.Repeat("1", 32), Target: strings.Repeat("2", 64)},
	}
	allowed := func() bool {
		_, ok := app.currentHostRepairReceiptLocked(now)
		return ok
	}
	if allowed() {
		t.Fatal("unassigned managed launch granted temporary host privileges")
	}
	scope, cancel := context.WithCancel(t.Context())
	defer cancel()
	session := &guestSession{
		ctx: scope, cancel: cancel, root: app.config.Root,
		manager: selectedManager(app.config, app.config.Root),
		view:    guestSessionView{Role: "guest", Phase: "running", Generation: strings.Repeat("3", 32)},
		stage:   sessionStage{launched: true, Root: staged},
		launch:  sessionLaunch{configuredRoot: app.config.Root, runtimeRoot: staged},
	}
	app.guestSession = session
	if allowed() {
		t.Fatal("temporary guest stage granted host privileges")
	}
	session.view.Role = "host"
	session.launch.runtimeRoot = app.config.Root
	if allowed() {
		t.Fatal("temporary host launch root disagreed with the active stage")
	}
	session.launch.runtimeRoot = staged
	session.view.Phase = "ended"
	if allowed() {
		t.Fatal("stale temporary host authorization remained valid")
	}
	session.view.Phase = "running"
	if !allowed() {
		t.Fatal("verified temporary host failed its own launch and online world checks")
	}
	if got := app.steamInviteBridgeStatusLocked(now); got != "temporary" {
		t.Fatal("repair authorization changed existing Steam invitation policy")
	}
	cancel()
	if allowed() {
		t.Fatal("cancelled temporary host authorization remained valid")
	}
}

func TestLiveRepairSnapshotBoundedAndRejectsForeignCatalog(t *testing.T) {
	root, now := temporaryRoot(t), time.Now()
	app := newPackExchangeTestApp(t, root.Name())
	receipt := liveRepairTestReceipt(t, app, now)
	receipt.CatalogSHA256 = strings.Repeat("b", 64)
	data, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	relative := "PlayerSync/" + liveRepairSnapshot
	fileInF7Fixture(t, root, relative, string(data))
	_, err = readLiveRepairSnapshot(root, app.liveRepairs.catalog)
	if !errors.Is(err, liverepair.ErrCatalog) {
		t.Fatalf("foreign catalog was accepted: %v", err)
	}
	full := filepath.Join(root.Name(), filepath.FromSlash(relative))
	if err := os.WriteFile(full, make([]byte, liverepair.ReceiptLimit+1), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := readLiveRepairSnapshot(root, app.liveRepairs.catalog); err == nil {
		t.Fatal("oversized repair snapshot was accepted")
	}
}

func TestLiveRepairActivitySummarySeparatesSkippedSnapshotsFromDrops(t *testing.T) {
	app := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	store, err := liverepair.Open(filepath.Join(t.TempDir(), "activity.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	receipt := liveRepairTestReceipt(t, app, time.Now().Add(-6*time.Minute))
	if _, err := store.Apply(app.liveRepairs.catalog, receipt); err != nil {
		t.Fatal(err)
	}
	receipt.At += 310
	receipt.Sequence += 4
	receipt.Decisions[0].Checks++
	if _, err := store.Apply(app.liveRepairs.catalog, receipt); err != nil {
		t.Fatal(err)
	}
	if !app.refreshLiveRepairHistory(store) {
		t.Fatal("history unavailable")
	}
	view := app.liveRepairViewLocked(time.Now(), true)
	if len(view.History) != 2 || view.History[1].Summary || !view.History[0].Summary ||
		view.History[0].Gap != 3 || view.History[0].Dropped != 0 || view.Totals == nil ||
		view.Totals.Summaries != 1 || view.Totals.SequenceGaps != 3 || view.Totals.Dropped != 0 {
		t.Fatal("summary, skipped snapshots or actual bridge drops misclassified")
	}
}

func TestLiveRepairDesktopPersistsAndLoadsHistory(t *testing.T) {
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	now := time.Now()
	seedLiveRepairTestBinding(app, now)
	receipt := liveRepairTestReceipt(t, app, now)
	app.observeLiveRepairLocked(root.Name(), app.liveRepairs.scope, receipt, nil, now)
	app.observeConfirmedGameExitLocked(now.Add(time.Second))

	run := func(app *App) {
		t.Helper()
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan struct{})
		go func() {
			defer close(done)
			app.watchLiveRepairStore(ctx)
		}()
		defer func() {
			cancel()
			<-done
		}()
		tick := time.NewTicker(10 * time.Millisecond)
		defer tick.Stop()
		timeout := time.NewTimer(3 * time.Second)
		defer timeout.Stop()
		for {
			app.mu.Lock()
			view := app.liveRepairViewLocked(time.Now(), true)
			app.mu.Unlock()
			if len(view.History) > 0 {
				if view.Status == "active" || view.Database != "ready" || view.Totals == nil ||
					view.Totals.Journaled != 1 || view.History[0].Decisions[0].ID != "architect-ghost" ||
					view.History[0].Decisions[0].CanWithdraw || view.History[0].Incidents[0].Count != 1 {
					t.Fatal("stored history was missing observation data or appeared to grant authority")
				}
				return
			}
			select {
			case <-tick.C:
			case <-timeout.C:
				t.Fatal("live repair database history was unavailable")
			}
		}
	}
	run(app)
	restarted, err := New(Options{Dir: app.dir, Root: root.Name(), Address: app.address})
	if err != nil {
		t.Fatal(err)
	}
	run(restarted)
}
