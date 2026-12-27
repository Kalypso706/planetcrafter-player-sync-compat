package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

func newWorkflowTestApp(t *testing.T, server string) *App {
	t.Helper()
	a, err := New(Options{Dir: t.TempDir(), Address: "127.0.0.1:48120", Server: server})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func setWorkflowConsent(t *testing.T, a *App, body, csrf string, want int) {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "http://"+a.address+"/api/workflow-reports", strings.NewReader(body))
	req.Header.Set("Origin", "http://"+a.address)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-CSRF-Token", csrf)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("reporting preference returned %d, want %d: %s", w.Code, want, w.Body)
	}
}

func TestWorkflowConsentAndScope(t *testing.T) {
	a := newWorkflowTestApp(t, "")
	a.flag("Temporary session guest admitted", "info", "first")
	if a.config.WorkflowReports || len(a.workflow.queue) != 0 || a.counters["Workflow events captured"] != 0 {
		t.Fatal("workflow reporting captured data before consent")
	}
	setWorkflowConsent(t, a, `{"enabled":true}`, "", http.StatusForbidden)
	setWorkflowConsent(t, a, "{}", a.csrf, http.StatusBadRequest)
	other := newWorkflowTestApp(t, "https://other.example")
	setWorkflowConsent(t, other, `{"enabled":true}`, other.csrf, http.StatusConflict)
	setWorkflowConsent(t, a, `{"enabled":true}`, a.csrf, http.StatusOK)
	reopened, err := New(Options{Dir: a.dir, Address: a.address})
	if err != nil || !reopened.config.WorkflowReports {
		t.Fatalf("consent did not persist: %v", err)
	}
	a.flag("Temporary session guest admitted", "info", "second")
	a.flag("Temporary session received", "info", "third")
	setWorkflowConsent(t, a, `{"enabled":false}`, a.csrf, http.StatusOK)
	if a.config.WorkflowReports || len(a.workflow.queue) != 0 || len(a.workflow.active) != 0 || a.counters["Workflow reports discarded"] != 2 {
		t.Fatal("revoking consent did not discard pending work")
	}
	setWorkflowConsent(t, a, `{"enabled":true}`, a.csrf, http.StatusOK)
	a.flag("Temporary session guest admitted", "info", "fourth")
	a.config.Root = "/new-install/BepInEx"
	a.dispatchWorkflowReport(context.Background(), time.Now())
	if len(a.workflow.queue) != 0 || a.counters["Workflow reports discarded"] != 3 {
		t.Fatal("queued report outlived its installation")
	}
}

func TestWorkflowTimelineOutcomesAndBounds(t *testing.T) {
	a := newWorkflowTestApp(t, "")
	setWorkflowConsent(t, a, `{"enabled":true}`, a.csrf, http.StatusOK)
	now := time.Now()
	add := func(key string) { a.workflowCaptureLocked(key, now) }
	add("Steam launch requests observed")
	add("Temporary session Steam guest files verified")
	if len(a.workflow.queue) != 0 {
		t.Fatal("verifying mod files must not count as admission")
	}
	add("Temporary session Steam running guest reused")
	add("Temporary session Steam running guest reused")
	add("Temporary session guest admitted")
	add("Steam launch requests observed")
	add("Temporary session game returned to menu without joining")
	add("Steam launch requests observed")
	a.expireWorkflowTimelinesLocked(now.Add(workflowIdleTimeout))
	q := a.workflow.queue
	if len(q) != 3 || q[0].Outcome != "admitted" || q[1].Outcome != "failed" || q[2].Outcome != "unresolved" ||
		len(q[0].Steps) != 4 || q[0].Steps[2].Code != "running_game_reused" || q[0].Steps[2].Count != 2 {
		t.Fatalf("unexpected timelines: %+v", q)
	}
	for i := 0; i <= workflowQueueSize; i++ {
		add("Temporary session game returned to menu without joining")
	}
	if len(a.workflow.queue) != workflowQueueSize || a.counters["Workflow reports queue full"] == 0 {
		t.Fatal("report queue exceeded its bound or failed to audit overflow")
	}
}

func TestWorkflowSteamHandoffEvidence(t *testing.T) {
	for _, route := range []struct {
		name, outcome string
		keys, codes   []string
	}{
		{
			"settings without restart", "admitted",
			[]string{"Temporary session Steam running guest gameplay settings difference",
				"Temporary session Steam guest temporary settings waiting for menu",
				"Temporary session Steam guest temporary settings offered",
				"Temporary session Steam guest temporary settings verified", "Temporary session guest admitted"},
			[]string{"settings_mismatch", "session_settings_waiting_menu", "session_settings_offered", "session_settings_verified", "world_entered"},
		},
		{
			"missing host files at the menu", "failed",
			[]string{"Temporary session Steam running guest plugin difference", "Temporary session Steam guest needs host profile"},
			[]string{"plugin_mismatch", "mod_file_blocked"},
		},
		{
			"player joined another game", "superseded",
			[]string{"Steam guest invitations superseded by connected world"},
			[]string{"independent_world"},
		},
		{
			"inventory missing", "unresolved",
			[]string{"Temporary session Steam running guest inventory unavailable"},
			[]string{"inventory_unavailable"},
		},
		{
			"slow startup followed by admission", "admitted",
			[]string{"Temporary session Steam guest startup inventory wait started",
				"Temporary session Steam guest startup inventory wait completed", "Temporary session guest admitted"},
			[]string{"startup_inventory_wait", "startup_inventory_wait_over", "world_entered"},
		},
		{
			"startup lost the invitation", "unresolved",
			[]string{"Temporary session Steam guest startup inventory wait started",
				"Temporary session Steam guest startup inventory wait interrupted"},
			[]string{"startup_inventory_wait", "startup_inventory_interrupted"},
		},
		{
			"startup inventory expired", "expired",
			[]string{"Temporary session Steam guest startup inventory wait started",
				"Temporary session Steam guest startup inventory wait expired"},
			[]string{"startup_inventory_wait", "startup_inventory_expired"},
		},
	} {
		t.Run(route.name, func(t *testing.T) {
			// Each scenario models an independent handoff, not a backlog
			// of reports. Overflow is tested separately.
			a := newWorkflowTestApp(t, "")
			setWorkflowConsent(t, a, `{"enabled":true}`, a.csrf, http.StatusOK)
			now := time.Now()
			start := len(a.workflow.queue)
			for i, key := range route.keys {
				a.workflowCaptureLocked(key+" untrusted text", now)
				a.workflowCaptureLocked(key, now)
				if i < len(route.keys)-1 && len(a.workflow.queue) != start {
					t.Fatal("a partial handoff ended the timeline")
				}
			}
			if len(a.workflow.queue) != start+1 || a.workflow.active[workflowGuest] != nil {
				t.Fatal("each handoff must finish precisely one timeline")
			}
			report := a.workflow.queue[start]
			if report.Role != workflowGuest || report.Outcome != route.outcome || len(report.Steps) != len(route.codes) {
				t.Fatal("wrong Steam guest outcome or step count")
			}
			for i, step := range report.Steps {
				if step.Code != route.codes[i] || step.Count != 1 {
					t.Fatalf("unexpected handoff step %d", i)
				}
			}
			expectFailure := route.outcome == "unresolved" || route.outcome == "expired" || route.outcome == "failed"
			if (report.Failure != nil) != expectFailure {
				t.Fatalf("wrong failure classification for handoff outcome %s", route.outcome)
			}
		})
	}
}

func TestWorkflowGuestSettingsFailureAfterAdmission(t *testing.T) {
	for _, tc := range []struct {
		name, code                string
		cause                     error
		launched, optOut, changed bool
	}{
		{"before launch", "staged_settings_changed", errSessionGameplayChanged, false, false, false},
		{"after admission", "runtime_settings_changed", errSessionGameplayChanged, true, false, false},
		{"local controls", "staged_local_settings_changed", errSessionStagedSettingsChanged, false, false, false},
		{"local diagnostics", "staged_local_settings_changed", errSessionDiagnosticSettingsChange, false, false, false},
		{"unreadable before launch", "staged_settings_unreadable", errSessionSettingsUnreadable, false, false, false},
		{"unstable after admission", "runtime_settings_unstable", errSessionSettingsUnstable, true, false, false},
		{"malformed after admission", "runtime_settings_malformed", errSessionSettingsMalformed, true, false, false},
		{"canceled after admission", "", context.Canceled, true, false, false},
		{"sharing off", "", errSessionSettingsMalformed, true, true, false},
		{"different installation", "", errSessionGameplayChanged, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newWorkflowTestApp(t, "")
			if !tc.optOut {
				setWorkflowConsent(t, a, `{"enabled":true}`, a.csrf, http.StatusOK)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			s := &guestSession{
				ctx: ctx, cancel: cancel, root: a.config.Root, manager: selectedManager(a.config, a.config.Root),
				view: guestSessionView{Role: "guest", Phase: "running"}, stage: sessionStage{launched: tc.launched},
			}
			a.guestSession = s
			if tc.launched {
				a.flag("Temporary session guest admitted", "info", "admission complete")
			}
			if tc.changed {
				a.config.Root = "/another/profile/BepInEx"
			}
			before := len(a.workflow.queue)
			a.completeGuestSession(s, fmt.Errorf("synthetic-private-detail: %w", tc.cause))
			if tc.code == "" {
				if len(a.workflow.queue) != before {
					t.Fatal("a disabled or superseded session emitted a settings incident")
				}
				return
			}
			if len(a.workflow.queue) != before+1 {
				t.Fatal("lost settings failure after the invitation timeline closed")
			}
			report := a.workflow.queue[before]
			if report.Outcome != "failed" || report.Role != workflowGuest ||
				len(report.Steps) != 1 || report.Steps[0].Code != tc.code || report.Transfer != nil {
				t.Fatalf("unexpected settings failure evidence: %+v", report)
			}
			raw, err := json.Marshal(report)
			if err != nil || bytes.Contains(raw, []byte("synthetic-private-detail")) ||
				report.Failure == nil || report.Failure.Stage != tc.code {
				t.Fatal("settings failure did not report only the bounded stage")
			}
		})
	}
}

func TestWorkflowDeliversSafePayloadAndRetriesSameReceipt(t *testing.T) {
	s, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	type submission struct{ body, id string }
	captured := make(chan submission, 2)
	var peers sync.Map
	h := s.PublicHandler()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := peers.Load(r.RemoteAddr); !ok {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/api/reports" {
			t.Error("unexpected workflow delivery route")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "could not read request", http.StatusBadRequest)
			return
		}
		select {
		case captured <- submission{string(raw), r.Header.Get("Idempotency-Key")}:
		default:
			t.Error("unexpected extra workflow delivery")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(raw))
		if len(captured) == 1 {
			h.ServeHTTP(httptest.NewRecorder(), r) // Accept the report, then simulate losing its receipt.
			http.Error(w, "temporary gateway failure", http.StatusBadGateway)
			return
		}
		h.ServeHTTP(w, r)
	}))
	defer server.Close()
	foreign, err := server.Client().Get(server.URL + "/api/reports")
	if err != nil {
		t.Fatal("could not check workflow fixture isolation")
	}
	foreign.Body.Close()
	if foreign.StatusCode != http.StatusForbidden || len(captured) != 0 {
		t.Fatal("unrelated traffic counted as a report")
	}
	a := newWorkflowTestApp(t, server.URL)
	a.allowGameSend = func(address string) bool { return address == server.URL }
	setWorkflowConsent(t, a, `{"enabled":true}`, a.csrf, http.StatusOK)
	const sensitive = "steam://rungameid/123 /home/player/private"
	a.flag("Temporary session received", "info", sensitive)
	a.flag("Unknown "+sensitive, "warn", sensitive)
	a.flag("Temporary session guest admitted", "info", sensitive)
	a.dispatchWorkflowReport(trackLoopbackClient(context.Background(), &peers), time.Now())
	if len(captured) != 2 || a.counters["Workflow reports acknowledged"] != 1 || a.counters["Workflow report retries"] != 1 {
		t.Fatalf("unexpected delivery counters: %v", a.counters)
	}
	first, retry := <-captured, <-captured
	if first != retry || !bindingSessionID.MatchString(first.id) {
		t.Fatal("workflow retry did not reuse the request body and operation ID")
	}
	for _, value := range []string{"steam://", "/home", "123", "Unknown"} {
		if strings.Contains(first.body, value) {
			t.Fatalf("workflow report contains unexpected data %q", value)
		}
	}
	var envelope struct{ Log string }
	var timeline workflowTimeline
	if json.Unmarshal([]byte(first.body), &envelope) != nil || json.Unmarshal([]byte(envelope.Log), &timeline) != nil ||
		timeline.Outcome != "admitted" || len(timeline.Steps) != 2 || timeline.Steps[1].Code != "world_entered" {
		t.Fatal("report did not carry the expected admission timeline")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/status", nil))
	var status struct {
		Accepted int `json:"reports_accepted"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || status.Accepted != 1 {
		t.Fatalf("service must persist exactly one receipt, got %s (%v)", w.Body, err)
	}
}

func TestWorkflowOptOutCancelsInFlightWithoutBlockingState(t *testing.T) {
	a := newWorkflowTestApp(t, "")
	entered, finished := make(chan struct{}), make(chan struct{})
	a.client.Transport = dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
		close(entered)
		<-r.Context().Done()
		return nil, r.Context().Err()
	})
	setWorkflowConsent(t, a, `{"enabled":true}`, a.csrf, http.StatusOK)
	a.flag("Temporary session guest admitted", "info", "world entry")
	go func() {
		defer close(finished)
		a.dispatchWorkflowReport(context.Background(), time.Now())
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("background dispatch did not reach the HTTP transport")
	}
	if !a.snapshot().WorkflowReports {
		t.Fatal("workflow state was unavailable during dispatch")
	}
	setWorkflowConsent(t, a, `{"enabled":false}`, a.csrf, http.StatusOK)
	select {
	case <-finished:
	case <-time.After(3 * time.Second):
		t.Fatal("revoking consent did not cancel the request")
	}
	if a.counters["Workflow reports discarded"] != 1 || a.counters["Workflow reports acknowledged"] != 0 {
		t.Fatal("cancellation was not audited correctly")
	}
}
