package service

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const reportTestKey = "00112233445566778899aabbccddeeff"

func testReports(t *testing.T, h http.Handler) []triageReport {
	t.Helper()
	w := request(t, h, "GET", "/api/triage", "", testToken, "")
	statusCode(t, w, 200)
	var rows []triageReport
	if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), `"submissions":`) || strings.Contains(w.Body.String(), `"scope":`) {
		t.Fatal("triage API returned internal receipt material")
	}
	return rows
}

func TestReportReceiptConcurrentRestart(t *testing.T) {
	opts := Options{StateDir: t.TempDir(), AdminToken: testToken}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	post := func(svc *Service, body, key string) (string, int, error) {
		req := httptest.NewRequest("POST", "/api/reports", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		res := httptest.NewRecorder()
		svc.Handler().ServeHTTP(res, req)
		if res.Code != 201 {
			return "", res.Code, nil
		}
		var received map[string]string
		err := json.Unmarshal(res.Body.Bytes(), &received)
		if len(received) != 1 {
			t.Error("public receipt exposed additional metadata")
		}
		return received["id"], res.Code, err
	}
	const payload = `{"kind":"bug","mod":"Test","summary":"Open inventory","log":"invalid state"}`
	const concurrency = 4
	ids := make([]string, concurrency)
	var wg sync.WaitGroup
	for i := range ids {
		wg.Add(1)
		go func() {
			defer wg.Done()
			id, status, err := post(s, payload, reportTestKey)
			if status != 201 || err != nil {
				t.Errorf("repeat %d failed: %d %v", i, status, err)
			}
			ids[i] = id
		}()
	}
	wg.Wait()
	for _, id := range ids {
		if len(id) != 32 || id != ids[0] {
			t.Fatalf("concurrent replies did not share a receipt: %v", ids)
		}
	}
	if s.accepted.Load() != 1 {
		t.Fatalf("concurrent replays counted %d times", s.accepted.Load())
	}
	restarted, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	id, status, err := post(restarted, payload, reportTestKey)
	if id != ids[0] || status != 201 || err != nil || restarted.accepted.Load() != 0 {
		t.Fatalf("unrecognized restart receipt: %q %d %v", id, status, err)
	}
	unique, status, err := post(restarted, payload, "")
	if len(unique) != 32 || unique == id || status != 201 || err != nil {
		t.Fatal("deliberate identical submission did not get a distinct receipt")
	}
	different, status, err := post(restarted, strings.Replace(payload, "invalid state", "different evidence", 1), reportTestKey)
	if len(different) != 32 || different == id || status != 201 || err != nil {
		t.Fatal("different payload with same key incorrectly received prior ID")
	}
	if _, status, _ := post(restarted, payload, strings.ToUpper(reportTestKey)); status != 400 {
		t.Fatal("invalid key accepted")
	}
	rows := testReports(t, restarted.Handler())
	if len(rows) != 2 || rows[0].GroupCount != 3 || rows[0].SubmissionCount != 2 || rows[1].SubmissionCount != 1 {
		t.Fatalf("evidence and count unexpectedly grouped: %+v", rows)
	}
}

func TestReportGroupingExpiryAndMutation(t *testing.T) {
	s, err := New(Options{StateDir: t.TempDir(), AdminToken: testToken, ReportTTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	old := time.Now().UTC().Add(-30 * time.Minute).Truncate(time.Second)
	submit := func(input ReportInput, at time.Time) string {
		t.Helper()
		id, err := s.acceptReport(input, "", at)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	input := ReportInput{Kind: "bug", Mod: " MyMod 1.0", Summary: "Inventory   panel stays open.", Log: "First trace"}
	legacyID := "legacy-test-receipt"
	s.state.Reports = []Report{{ReportInput: input, ID: legacyID, Status: "new", ReceivedAt: old}}
	second := submit(input, old.Add(5*time.Minute))
	other := input
	other.Mod = "mymod 1.0"
	other.Summary = "inventory panel stays OPEN."
	other.Log = "Another trace"
	other.Screenshot = "distinct fixture image"
	different := submit(other, old.Add(10*time.Minute))
	other.Kind = "repair"
	submit(other, old.Add(11*time.Minute))
	other.Kind, other.Mod = "bug", "MyMod 2.0"
	submit(other, old.Add(12*time.Minute))
	rows := testReports(t, s.Handler())
	if len(rows) != 4 || rows[0].GroupCount != 3 || rows[0].SubmissionCount != 2 ||
		rows[0].GroupID != rows[1].GroupID || rows[0].GroupID == rows[2].GroupID || rows[0].GroupID == rows[3].GroupID ||
		!rows[0].GroupFirstAt.Equal(old) || !rows[0].GroupLastAt.Equal(old.Add(10*time.Minute)) ||
		rows[1].Screenshot != "distinct fixture image" || rows[1].Log != "Another trace" {
		t.Fatalf("bad groups or missing distinct evidence: %+v", rows)
	}
	statusCode(t, request(t, s.Handler(), "PATCH", "/api/triage/"+legacyID, `{"status":"resolved"}`, testToken, ""), 204)
	rows = testReports(t, s.Handler())
	if rows[0].GroupStatus != "resolved" || rows[1].Status != "resolved" || rows[2].Status != "new" {
		t.Fatal("group status mutation crossed a group boundary")
	}
	s.expireReports(old.Add(time.Hour))
	if subs := s.state.Reports[0].Submissions; len(subs) != 1 || subs[0].ID != second {
		t.Fatalf("legacy occurrence did not expire independently: %+v", subs)
	}
	statusCode(t, request(t, s.Handler(), "DELETE", "/api/triage/"+different, "", testToken, ""), 204)
	rows = testReports(t, s.Handler())
	if len(rows) != 3 || rows[0].GroupCount != 1 || rows[0].GroupStatus != "resolved" ||
		!rows[0].GroupFirstAt.Equal(old.Add(5*time.Minute)) {
		t.Fatalf("evidence deletion broke shared status or remaining count: %+v", rows)
	}
	s.expireReports(old.Add(2 * time.Hour))
	if rows = testReports(t, s.Handler()); len(rows) != 0 {
		t.Fatal("queue retained expired evidence")
	}
}
