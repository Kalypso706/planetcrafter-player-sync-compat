package desktop

import (
	"bytes"
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestReportRetryAfterBounds(t *testing.T) {
	now := time.Date(2026, 12, 26, 2, 3, 4, 500_000_000, time.UTC)
	for _, tc := range []struct {
		name, value string
		want        time.Duration
	}{
		{"absent", "", 0},
		{"numeric", " 60 ", time.Minute},
		{"numeric zero", "0", 0},
		{"valid long", "120", 2 * time.Minute},
		{"numeric saturated", "184467440737095516155", reportRetryAfterLimit},
		{"invalid suffix", "184467440737095516155x", 0},
		{"malformed negative", "-2", 0},
		{"absolute", now.Add(time.Minute).Format(http.TimeFormat), time.Minute},
		{"round fraction upward", now.Add(750 * time.Millisecond).Format(http.TimeFormat), time.Second},
		{"past date", now.Add(-time.Second).Format(http.TimeFormat), 0},
		{"far date", now.Add(40 * time.Hour).Format(http.TimeFormat), reportRetryAfterLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseReportRetryAfter(tc.value, now); got != tc.want {
				t.Fatalf("delay %s, want %s", got, tc.want)
			}
		})
	}
}

func TestReportFailureRetryClassification(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		retry bool
		after time.Duration
	}{
		{"rate limited", reportHTTPError{code: 429, retryAfter: time.Minute}, true, time.Minute},
		{"busy", reportHTTPError{code: 503, retryAfter: 75 * time.Second}, true, 75 * time.Second},
		{"gateway", reportHTTPError{code: 502}, true, 0},
		{"gateway timeout", reportHTTPError{code: 504}, true, 0},
		{"server error", reportHTTPError{code: 500}, false, 0},
		{"auth declined", reportHTTPError{code: 403}, false, 0},
		{"validation", reportHTTPError{code: 400}, false, 0},
		{"lost connection", reportTransportError{io.EOF}, true, 0},
		{"reset", reportTransportError{syscall.ECONNRESET}, true, 0},
		{"Windows connection refused", reportTransportError{syscall.Errno(10061)}, true, 0},
		{"network deadline", reportTransportError{context.DeadlineExceeded}, true, 0},
		{"cancelled", reportTransportError{context.Canceled}, false, 0},
		{"DNS not found", reportTransportError{&net.DNSError{IsNotFound: true}}, false, 0},
		{"untrusted certificate", reportTransportError{x509.UnknownAuthorityError{}}, false, 0},
		{"invalid success receipt", io.ErrUnexpectedEOF, false, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, after := reportRetry(tc.err)
			if got != tc.retry || after != tc.after {
				t.Fatalf("retry %t after %s, want %t after %s", got, after, tc.retry, tc.after)
			}
		})
	}
}

func TestStartupReportRetryBudgetAndBackoff(t *testing.T) {
	temporary := reportHTTPError{code: http.StatusServiceUnavailable}
	throttled := reportHTTPError{code: http.StatusTooManyRequests, retryAfter: time.Minute}
	for _, tc := range []struct {
		name        string
		results     []error
		waits       []time.Duration
		attempts    int
		receipt     bool
		rateRetries int
		outcome     error
	}{
		{"ordinary backoff", []error{temporary, temporary, nil}, []time.Duration{time.Second, 5 * time.Second}, 3, true, 0, nil},
		{"honor rate limit", []error{throttled, temporary, nil}, []time.Duration{time.Minute, 5 * time.Second}, 3, true, 1, nil},
		{"long delay", []error{reportHTTPError{code: 503, retryAfter: 2 * time.Minute}}, nil, 1, false, 0, errStartupReportRetryBudget},
		{"budget used before next delay", []error{throttled, throttled}, []time.Duration{time.Minute}, 2, false, 1, errStartupReportRetryBudget},
		{"three failures", []error{temporary, temporary, temporary}, []time.Duration{time.Second, 5 * time.Second}, 3, false, 0, errStartupReportRetryBudget},
		{"permanent acknowledgement", []error{io.ErrUnexpectedEOF}, nil, 1, false, 0, io.ErrUnexpectedEOF},
		{"scope lost", []error{temporary, errStartupModScope}, []time.Duration{time.Second}, 2, false, 0, errStartupModScope},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := time.Now()
			at := started
			var waits []time.Duration
			attempts, rateRetries := 0, 0
			receipt, err := retryStartupReport(t.Context(), func() time.Time { return at },
				func(_ context.Context, delay time.Duration) error {
					waits = append(waits, delay)
					at = at.Add(delay)
					return nil
				}, func(ctx context.Context) (string, error) {
					limit, ok := ctx.Deadline()
					if !ok || time.Until(limit) > reportAttemptTimeout {
						t.Fatal("startup attempt needs its own deadline")
					}
					attempts++
					if attempts > len(tc.results) {
						t.Fatal("unplanned startup report attempt")
					}
					if err := tc.results[attempts-1]; err != nil {
						return "", err
					}
					return "actual-receipt", nil
				}, func(rateLimited bool) {
					if rateLimited {
						rateRetries++
					}
				})
			if !slices.Equal(waits, tc.waits) || attempts != tc.attempts || rateRetries != tc.rateRetries ||
				(receipt != "") != tc.receipt || !errors.Is(err, tc.outcome) {
				t.Fatalf("attempts=%d delays=%v rate=%d acknowledged=%t outcome=%v", attempts, waits, rateRetries, receipt != "", err)
			}
		})
	}
}

func TestStartupReportRetryRechecksConsentAndBinding(t *testing.T) {
	for _, mode := range []string{"acknowledged", "revoked", "process closed", "binding changed", "service changed"} {
		t.Run(mode, func(t *testing.T) {
			root := temporaryRoot(t)
			at := time.Now()
			fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, at, 1)))
			fileInF7Fixture(t, root, localReportingConfig, testModDiagnosticsConsent)
			a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
			if err != nil {
				t.Fatal(err)
			}
			running := true
			a.checkGame = func(context.Context) (bool, error) { return running, nil }
			folder, err := root.Stat(".")
			if err != nil {
				t.Fatal(err)
			}
			scope := a.startupModScopeLocked()
			d := &startupModDelivery{scope: scope, folder: folder, closedAt: at.Add(-time.Second)}
			a.startupMod = startupModDiagnostics{running: true, delivery: d}
			var requests [][]byte
			var operations []string
			a.client.Transport = dependencyTransportFunc(func(req *http.Request) (*http.Response, error) {
				id := req.Header.Get("Idempotency-Key")
				if req.URL.String() != defaultService+"/api/reports" || req.GetBody != nil ||
					!bindingSessionID.MatchString(id) {
					t.Fatal("startup retry used an unapproved route or operation")
				}
				raw, err := io.ReadAll(req.Body)
				if err != nil {
					return nil, err
				}
				requests = append(requests, raw)
				operations = append(operations, id)
				headers := make(http.Header)
				status, response := http.StatusCreated, `{"id":"startup-receipt"}`
				if len(requests) == 1 {
					status, response = http.StatusTooManyRequests, ""
					headers.Set("Retry-After", "60")
				}
				return &http.Response{StatusCode: status, Header: headers, Body: io.NopCloser(strings.NewReader(response))}, nil
			})
			report := &modDiagnosticsReport{Version: 1, Sources: []modDiagnosticsSource{{Source: "AutoMine", Error: 1}}}
			result, err := a.sendStartupModDiagnostics(t.Context(), d, report,
				func() time.Time { return at },
				func(_ context.Context, delay time.Duration) error {
					if delay != time.Minute {
						t.Fatalf("startup retry delay %s, expected 60 seconds", delay)
					}
					at = at.Add(delay)
					switch mode {
					case "revoked":
						fileInF7Fixture(t, root, localReportingConfig, "[Reporting]\nAutoReportErrors = false\nShareModDiagnostics = true\n")
					case "process closed":
						running = false
					case "binding changed":
						doc := string(bindingFixture(t, time.Now(), 1))
						fileInF7Fixture(t, root, "PlayerSync/bindings.json", strings.ReplaceAll(doc, bindingTestSession, "feedbeeffeedbeeffeedbeeffeedbeef"))
					case "service changed":
						a.config.Server = "https://unapproved.example"
					}
					return nil
				})
			if mode == "acknowledged" {
				if err != nil || result != "startup-receipt" || len(requests) != 2 ||
					operations[0] != operations[1] || !bytes.Equal(requests[0], requests[1]) {
					t.Fatalf("expected one identical retry and one real receipt, count=%d error=%v", len(requests), err)
				}
			} else if result != "" || !errors.Is(err, errStartupModScope) || len(requests) != 1 {
				t.Fatalf("scope invalidation did not prevent another send, count=%d error=%v", len(requests), err)
			}
		})
	}
}

func TestInGameReportRetrySignalAndSingleDispatch(t *testing.T) {
	root := temporaryRoot(t)
	now := time.Now()
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now, 1)))
	const addr = "127.0.0.1:48120"
	a, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: addr})
	if err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return true, nil }
	responses := []struct {
		status      int
		after, body string
	}{
		{status: 429, after: "60"},
		{status: 503, after: "120"},
		{status: 504, after: "61"},
		{status: 200, body: `{"id":"receipt-synthetic"}`},
		{status: 200, body: `{"id":"ack"} unrelated`},
		{status: 400},
	}
	const id = "0036128739a7473fa42333442f39af09"
	const otherID = "ed193e3998da4f49b5681ea44dadaabc"
	const thirdID = "fe193e3998da4f49b5681ea44dadaabc"
	var requests [][]byte
	a.client.Transport = dependencyTransportFunc(func(req *http.Request) (*http.Response, error) {
		i := len(requests)
		if i >= len(responses) || req.URL.String() != defaultService+"/api/reports" || req.GetBody != nil {
			t.Fatal("report retry reached an unapproved endpoint or could replay automatically")
		}
		data, err := io.ReadAll(req.Body)
		if err != nil {
			return nil, err
		}
		requests = append(requests, data)
		head := make(http.Header)
		head.Set("Retry-After", responses[i].after)
		return &http.Response{StatusCode: responses[i].status, Header: head,
			Body: io.NopCloser(strings.NewReader(responses[i].body))}, nil
	})
	form := gameErrorForm{ID: id, Session: bindingTestSession, Server: defaultService,
		Mod: "AutoMine", Summary: "Review this ordinary report.", Consent: true}
	handler := a.Handler()
	call := func(f gameErrorForm, status int, retry bool, after int) string {
		t.Helper()
		data, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest(http.MethodPost, "http://"+addr+"/api/game-error", bytes.NewReader(data))
		req.Header.Set("Origin", "http://"+addr)
		req.Header.Set("X-CSRF-Token", a.csrf)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		before := len(requests)
		handler.ServeHTTP(w, req)
		var reply struct {
			result
			Retryable         bool `json:"retryable"`
			RetryAfterSeconds int  `json:"retryAfterSeconds"`
		}
		if w.Code != status || json.NewDecoder(w.Body).Decode(&reply) != nil || len(requests) != before+1 ||
			reply.Retryable != retry || reply.RetryAfterSeconds != after {
			t.Fatalf("status=%d upstream attempts=%d retryable=%t delay=%d", w.Code, len(requests)-before, reply.Retryable, reply.RetryAfterSeconds)
		}
		return reply.ID
	}
	call(form, http.StatusBadGateway, true, 60)
	call(form, http.StatusBadGateway, true, 120)
	call(form, http.StatusBadGateway, true, 0)
	if got := call(form, http.StatusOK, false, 0); got != "receipt-synthetic" {
		t.Fatal("acknowledgement did not contain the service receipt")
	}
	for _, got := range requests[1:4] {
		if !bytes.Equal(got, requests[0]) {
			t.Fatal("retries changed the original report body")
		}
	}
	form.ID = otherID
	call(form, http.StatusBadGateway, false, 0)
	form.ID = thirdID
	call(form, http.StatusBadGateway, false, 0)
	if a.counters["In-game report transient failures"] != 3 || a.counters["In-game report sends failed"] != 2 ||
		a.counters["In-game reports acknowledged"] != 1 ||
		a.counters["In-game report duplicate operations"] != 3 {
		t.Fatal("the diagnostic counters did not distinguish delivery and retry outcomes")
	}
}
