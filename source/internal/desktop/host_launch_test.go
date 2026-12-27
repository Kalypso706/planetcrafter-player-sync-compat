package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func hostLaunchTestJob(t *testing.T) (*App, *hostLaunchJob, steamInviteBridgeForm, time.Time) {
	t.Helper()
	a, f, now := steamInviteFixture(t)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	f.Pending = nil
	j := &hostLaunchJob{
		ctx: ctx, cancel: cancel, selected: "manual",
		form:       hostLaunchForm{Root: a.config.Root, Profile: "fixture"},
		view:       hostLaunchView{Phase: "verifying", Generation: steamTestID("2"), Manager: "manual", CanCancel: true},
		dispatched: now.Add(-time.Second), priorSession: f.Session, expected: map[string]bool{f.Loaded[0]: true},
	}
	a.hostLaunch = j
	return a, j, f, now
}

func TestHostLaunchNeedsNewBindingExactInventoryAndOnlineWorld(t *testing.T) {
	a, j, form, now := hostLaunchTestJob(t)
	h := packExchangeHTTP{}
	a.steamInviteBridge(h, form, now)
	if j.game != "" || j.view.Phase != "verifying" {
		t.Fatal("a prior game process verified the Host launch")
	}
	a.bindings.Session = steamTestID("3")
	form.Session = a.bindings.Session
	mods := form.Loaded
	form.Loaded = []string{strings.Repeat("1", 64)}
	a.steamInviteBridge(h, form, now)
	if j.game != "" || j.view.Phase != "verifying" || !j.sawMismatch {
		t.Fatal("a different runtime inventory incorrectly verified the Host launch")
	}
	form.Loaded = mods
	a.steamInviteBridge(h, form, now)
	if j.game != form.Session || a.snapshot().HostLaunch.Phase != "ready" ||
		a.sessionOwnsLaunch() || a.guestSession != nil {
		t.Fatal("the matching menu did not verify launch without creating a temporary session")
	}
	form.Loaded = nil
	a.steamInviteBridge(h, form, now)
	if j.view.Phase != "ready" || a.snapshot().HostLaunch.Phase != "idle" {
		t.Fatal("missing runtime inventory should hide confirmation without becoming a mismatch")
	}
	form.Loaded = mods
	form.Context = &steamInviteContext{Phase: "hosting", World: "hosting",
		Epoch: steamTestID("4"), Target: syncDigest([]byte(steamTestConnect))}
	out, _ := a.steamInviteBridge(h, form, now)
	if a.snapshot().HostLaunch.Phase != "hosting" || !out.HostActive {
		t.Fatal("the observed host world did not arm the normal invitation listener")
	}
	form.Context = &steamInviteContext{Phase: "menu", World: "other"}
	a.steamInviteBridge(h, form, now)
	if a.snapshot().HostLaunch.Phase != "ready" {
		t.Fatal("online host confirmation survived a return to the menu")
	}
	a.bindings.Stale = true
	if a.snapshot().HostLaunch.Phase != "idle" {
		t.Fatal("stale runtime bindings kept a verified launch visible")
	}
}

func TestHostLaunchCancellationHasOneGenerationAndDoesNotCloseGame(t *testing.T) {
	a, j, form, now := hostLaunchTestJob(t)
	if _, err := a.cancelHostLaunch(hostLaunchForm{Generation: "old"}); err == nil || j.ctx.Err() != nil {
		t.Fatal("an obsolete cancel changed the active Host launch")
	}
	v, err := a.cancelHostLaunch(hostLaunchForm{Generation: j.view.Generation})
	if err != nil || v.Phase != "cancelled" || j.ctx.Err() == nil || !a.gameOpen ||
		a.sessionOwnsLaunch() || a.guestSession != nil {
		t.Fatal("the Host launch did not stop monitoring safely")
	}
	a.steamInviteBridge(packExchangeHTTP{}, form, now)
	if a.snapshot().HostLaunch.Phase != "cancelled" {
		t.Fatal("a game poll resurrected the cancelled job")
	}
}

func TestHostLaunchSeparatesMissingBridgeAndInventoryMismatch(t *testing.T) {
	for _, test := range []struct {
		running, mismatch bool
		phase, stage      string
	}{
		{true, false, "unverified", "host_bridge_unverified"},
		{true, true, "failed", "host_inventory_unmatched"},
		{false, false, "failed", "host_startup_missing"},
	} {
		a, j, _, _ := hostLaunchTestJob(t)
		a.config.WorkflowReports = true
		a.allowGameSend = func(string) bool { return true }
		a.gameOpen = test.running
		if test.running {
			a.gameState = "running"
		}
		j.sawMismatch = test.mismatch
		a.finishHostLaunchVerification(j)
		if got := a.snapshot().HostLaunch; got.Phase != test.phase ||
			test.mismatch && !strings.Contains(got.Message, "different loaded mod inventory") {
			t.Fatalf("unexpected final Host status: %+v", got)
		}
		if len(a.workflow.queue) != 1 || a.workflow.queue[0].Failure == nil {
			t.Fatal("missing desktop failure summary")
		}
		f := a.workflow.queue[0].Failure
		if f.Stage != test.stage || f.Evidence != "desktop_only" || f.Count != 1 || f.First <= 0 || f.First != f.Last {
			t.Fatalf("wrong evidence for %s: %+v", test.stage, f)
		}
	}
}

func TestHostLaunchFirstFailureSurvivesRepeatedBridgeObservations(t *testing.T) {
	for _, scenario := range []string{"failed", "recovered", "opted-out"} {
		t.Run(scenario, func(t *testing.T) {
			a, j, form, now := hostLaunchTestJob(t)
			a.config.WorkflowReports = scenario != "opted-out"
			a.allowGameSend = func(string) bool { return true }
			form.Session = steamTestID("3")
			a.bindings.Session = form.Session
			exact := form.Loaded
			form.Loaded = []string{strings.Repeat("1", 64)}
			for i := 0; i < 3; i++ {
				a.observeHostLaunchBridgeLocked(form, now.Add(time.Duration(i)*time.Second))
			}
			if scenario == "recovered" {
				form.Loaded = exact
				form.Context = &steamInviteContext{Phase: "hosting", World: "hosting",
					Epoch: steamTestID("4"), Target: syncDigest([]byte(steamTestConnect))}
				a.observeHostLaunchBridgeLocked(form, now.Add(3*time.Second))
			} else {
				a.finishHostLaunchVerification(j)
			}
			if scenario == "opted-out" {
				if len(a.workflow.queue) != 0 || len(a.workflow.active) != 0 {
					t.Fatal("desktop incident captured without local consent")
				}
				return
			}
			if len(a.workflow.queue) != 1 {
				t.Fatalf("expected one outcome, got %d", len(a.workflow.queue))
			}
			q := a.workflow.queue[0]
			if scenario == "recovered" {
				if q.Outcome != "hosting" || q.Failure != nil {
					t.Fatal("a recovered startup mismatch was counted as a failed host launch")
				}
				return
			}
			f := q.Failure
			if q.Outcome != "failed" || f == nil || f.Stage != "host_loaded_mismatch" ||
				f.Count != 3 || f.First != now.Unix() || f.Last != now.Add(2*time.Second).Unix() {
				t.Fatalf("lost first observation or repetition count: %+v", f)
			}
			wire, err := json.Marshal(q)
			if err != nil || bytes.Contains(wire, []byte(form.Loaded[0])) || bytes.Contains(wire, []byte(form.Session)) ||
				bytes.Contains(wire, []byte(a.config.Root)) || !bytes.Contains(wire, []byte(`"first_failure"`)) {
				t.Fatal("desktop timeline missing first failure or exposing private identity")
			}
		})
	}
}

func TestHostLaunchDispatchRechecksInventory(t *testing.T) {
	for _, scenario := range []string{"ready", "redeployed", "cancelled"} {
		t.Run(scenario, func(t *testing.T) {
			a, root := newGuestSessionFixture(t, "host")
			lib, revision, err := loadPackLibrary(a.dir)
			if err != nil {
				t.Fatal(err)
			}
			request := hostLaunchForm{Action: "start", Root: root.Name(), Revision: revision, Profile: lib.Activations[root.Name()].Active.ID}
			resolving := make(chan struct{})
			release := make(chan struct{})
			var launches atomic.Int32
			a.startLaunch = func(modpackLaunchCommand, func(error)) error {
				launches.Add(1)
				return nil
			}
			a.launchCommand = func(string, string) (modpackLaunchCommand, error) {
				close(resolving)
				select {
				case <-release:
				case <-t.Context().Done():
				}
				return modpackLaunchCommand{}, nil
			}
			job, err := a.startHostLaunch(request)
			if err != nil {
				t.Fatal(err)
			}
			select {
			case <-resolving:
			case <-time.After(4 * time.Second):
				t.Fatal(a.snapshot().HostLaunch.Message)
			}
			if _, err := a.startHostLaunch(request); err == nil {
				t.Fatal("duplicate Host request accepted")
			}
			want, count := "verifying", int32(1)
			switch scenario {
			case "redeployed":
				fileInF7Fixture(t, root, "plugins/Example.dll", "changed during launch")
				want, count = "failed", 0
			case "cancelled":
				if _, err := a.cancelHostLaunch(hostLaunchForm{Generation: job.Generation}); err != nil {
					t.Fatal(err)
				}
				want, count = "cancelled", 0
			}
			close(release)
			// Wait for dispatch to leave its critical section, even on cancellation.
			a.launchMu.Lock()
			a.launchMu.Unlock()
			until := time.Now().Add(4 * time.Second)
			for a.snapshot().HostLaunch.Phase != want && time.Now().Before(until) {
				time.Sleep(10 * time.Millisecond)
			}
			if view := a.snapshot().HostLaunch; view.Phase != want || launches.Load() != count {
				t.Fatalf("phase %q, launches %d: %s", view.Phase, launches.Load(), view.Message)
			}
		})
	}
}

func TestHostLaunchInvitationManifestChecksCompletePackagesAndAssets(t *testing.T) {
	const theme = "plugins/ModConfMenu/theme.json"
	for _, test := range []struct {
		name, phase, message            string
		firstRejected, dispatchRejected bool
	}{
		{name: "complete independently installed package", phase: "requested"},
		{name: "package member changed before review", phase: "blocked", message: hostLaunchManifestUnavailable, firstRejected: true},
		{name: "non-DLL asset changed during dispatch", phase: "blocked", message: hostLaunchManifestChanged, dispatchRejected: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, root := newGuestSessionFixture(t, "host")
			if err := root.Remove("plugins/Example.dll"); err != nil {
				t.Fatal(err)
			}
			pin := sessionPackageFixture(t, a, root, map[string][]byte{
				"Nested/Example.dll":   append(localArchiveTestDLL(), byte(12)),
				"Nested/data/map.json": []byte(`{"fixture":true}`),
			})
			fileInF7Fixture(t, root, theme, `{"theme":1}`)
			if test.firstRejected {
				asset := path.Join(localArchiveDestination("example"), "files/Nested/data/map.json")
				fileInF7Fixture(t, root, asset, `{"fixture":false}`)
			}
			lib, revision, err := loadPackLibrary(a.dir)
			if err != nil {
				t.Fatal(err)
			}
			profile := lib.Activations[root.Name()].Active
			profile.Items = []packItem{pin}
			lib.Profiles[0] = *profile
			revision, err = savePackLibrary(a.dir, revision, lib)
			if err != nil {
				t.Fatal(err)
			}
			j := &hostLaunchJob{
				ctx: t.Context(), selected: "manual",
				form: hostLaunchForm{Action: "start", Root: root.Name(), Revision: revision, Profile: profile.ID},
				view: hostLaunchView{Phase: "checking"},
			}
			a.hostLaunch = j
			var commands, launches int
			a.launchCommand = func(string, string) (modpackLaunchCommand, error) {
				commands++
				if test.dispatchRejected {
					fileInF7Fixture(t, root, theme, `{"theme":2}`)
				}
				return modpackLaunchCommand{}, nil
			}
			a.startLaunch = func(modpackLaunchCommand, func(error)) error {
				launches++
				return nil
			}
			status, message := a.dispatchHostLaunch(t.Context(), j)
			if status != test.phase || test.message != "" && !strings.HasPrefix(message, test.message) {
				t.Fatalf("unexpected Host launch result %q: %s", status, message)
			}
			switch {
			case test.firstRejected:
				if !strings.Contains(message, "example") || strings.Contains(message, root.Name()) {
					t.Fatal("the manifest rejection needs the plugin ID without an installation path")
				}
				if commands != 0 || launches != 0 || a.counters["Host invitation manifest rejected"] != 1 {
					t.Fatal("Host reached Steam command resolution with an incomplete invitation manifest")
				}
			case test.dispatchRejected:
				if commands != 1 || launches != 0 || a.counters["Host invitation manifest verified"] != 1 ||
					a.counters["Host invitation manifest recheck rejected"] != 1 {
					t.Fatal("Host dispatched after a reviewed non-DLL asset changed")
				}
			default:
				if commands != 1 || launches != 1 || a.counters["Host invitation manifest verified"] != 1 ||
					a.counters["Host invitation manifest rechecked"] != 1 {
					t.Fatal("Host did not dispatch with the independently installed package")
				}
			}
		})
	}
}

func TestHostLaunchHandlerRequiresCSRFAndSelectedInstallation(t *testing.T) {
	a, _, _, _ := hostLaunchTestJob(t)
	a.hostLaunch = nil
	url := "http://" + a.address + "/api/host-launch"
	body := []byte(`{"action":"start","root":"/another/profile","revision":"fixture","profile":"fixture"}`)
	for _, test := range []struct {
		csrf string
		code int
	}{{"", http.StatusForbidden}, {a.csrf, http.StatusConflict}} {
		r := httptest.NewRequest(http.MethodPost, url, bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", "http://"+a.address)
		r.Header.Set("X-CSRF-Token", test.csrf)
		w := httptest.NewRecorder()
		a.Handler().ServeHTTP(w, r)
		if w.Code != test.code || a.hostLaunch != nil {
			t.Fatalf("invalid Host request unexpectedly returned %d", w.Code)
		}
	}
}
