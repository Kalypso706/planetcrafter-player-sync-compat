package service

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func reportCapacityFixture(t *testing.T, opts Options, rowCount, submissionCount int, now time.Time) (snapshot, string) {
	t.Helper()
	rows := make([]Report, rowCount)
	var firstKey string
	for i := range rows {
		input := ReportInput{Kind: "bug", Mod: "fixture mod", Summary: fmt.Sprintf("Fixture %d", i), Log: "fixture evidence"}
		id := fmt.Sprintf("%032x", i+1)
		key := fmt.Sprintf("%032x", 0x10000+i)
		scope, err := receiptScope(key, input)
		if err != nil {
			t.Fatal(err)
		}
		at, status := now.Add(-2*time.Hour), "new"
		if i == 0 {
			at, status, firstKey = now.Add(-3*time.Hour), "resolved", key
		}
		rows[i] = Report{
			ReportInput: input,
			ID:          id,
			ReceivedAt:  at,
			Status:      status,
			Submissions: []submission{{ID: id, At: at, Scope: scope}},
		}
	}
	for i := rowCount; i < submissionCount; i++ {
		id := fmt.Sprintf("%032x", i+1)
		rows[1].Submissions = append(rows[1].Submissions, submission{ID: id, At: now.Add(-time.Hour)})
	}
	fixture := snapshot{Reports: rows}
	encoded, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(opts.StateDir, "catalogue.json"), encoded, 0600); err != nil {
		t.Fatal(err)
	}
	return fixture, firstKey
}

func reportCapacityPost(t *testing.T, s *Service, input ReportInput, key string) *httptest.ResponseRecorder {
	t.Helper()
	raw, err := json.Marshal(input)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/reports", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	w := httptest.NewRecorder()
	s.PublicHandler().ServeHTTP(w, r)
	return w
}

func assertReportQueueStatus(t *testing.T, s *Service, reports, submissions int, full, retries uint64) {
	t.Helper()
	w := request(t, s.PublicHandler(), "GET", "/api/status", "", "", "")
	statusCode(t, w, http.StatusOK)
	var response struct {
		ReportQueue reportQueueStatus `json:"report_queue"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	expected := reportQueueStatus{
		RetainedReports:     reports,
		RetainedSubmissions: submissions,
		ReportLimit:         1024,
		SubmissionLimit:     8192,
		StateByteLimit:      96 << 20,
		FullRejections:      full,
		DuplicateRetries:    retries,
	}
	if response.ReportQueue != expected {
		t.Fatalf("unexpected public queue totals: %+v, want %+v", response.ReportQueue, expected)
	}
	if bytes.Contains(w.Body.Bytes(), []byte("fixture evidence")) || bytes.Contains(w.Body.Bytes(), []byte("fixture mod")) {
		t.Fatal("public status contained private evidence")
	}
}

func TestReportCapacityReopensLegacyFullQueue(t *testing.T) {
	opts := Options{StateDir: t.TempDir(), AdminToken: testToken}
	now := time.Now().UTC().Truncate(time.Second)
	fixture, firstKey := reportCapacityFixture(t, opts, 80, 441, now)
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if s.options.ReportTTL != 14*24*time.Hour {
		t.Fatal("default report retention changed")
	}
	assertReportQueueStatus(t, s, 80, 441, 0, 0)
	input := ReportInput{Kind: "bug", Mod: "fixture mod", Summary: "Fresh incident", Log: "new fixture evidence"}
	w := reportCapacityPost(t, s, input, reportTestKey)
	statusCode(t, w, http.StatusCreated)
	var fresh map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &fresh); err != nil || len(fresh) != 1 || len(fresh["id"]) != 32 {
		t.Fatalf("invalid receipt: %v", err)
	}
	assertReportQueueStatus(t, s, 81, 442, 0, 0)

	reopened, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(reopened.state.Reports) != 81 || !reflect.DeepEqual(reopened.state.Reports[:80], fixture.Reports) {
		t.Fatal("existing evidence, status, receipts or timestamps changed")
	}
	for _, check := range []struct {
		input ReportInput
		key   string
		id    string
	}{
		{fixture.Reports[0].ReportInput, firstKey, fixture.Reports[0].ID},
		{input, reportTestKey, fresh["id"]},
	} {
		w := reportCapacityPost(t, reopened, check.input, check.key)
		statusCode(t, w, http.StatusCreated)
		var receipt map[string]string
		if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil || receipt["id"] != check.id {
			t.Fatalf("original receipt was not returned after restart: %v", err)
		}
	}
	assertReportQueueStatus(t, reopened, 81, 442, 0, 2)
}

func TestReportCapacityRejectsOverflowAndRecoversAfterExpiry(t *testing.T) {
	for _, tc := range []struct {
		name        string
		reports     int
		submissions int
	}{
		{"report limit", 1024, 1024},
		{"submission limit", 80, 8192},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opts := Options{StateDir: t.TempDir(), ReportTTL: 4 * time.Hour}
			now := time.Now().UTC().Truncate(time.Second)
			fixture, firstKey := reportCapacityFixture(t, opts, tc.reports, tc.submissions, now)
			s, err := New(opts)
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(s.statePath())
			if err != nil {
				t.Fatal(err)
			}
			input := ReportInput{Kind: "bug", Mod: "fixture mod", Summary: "Future incident"}
			original := fixture.Reports[0]
			for _, blocked := range []ReportInput{input, original.ReportInput} {
				w := reportCapacityPost(t, s, blocked, "")
				statusCode(t, w, http.StatusServiceUnavailable)
				if w.Header().Get("Retry-After") != "60" {
					t.Fatal("full queue did not return its retry interval")
				}
			}
			w := reportCapacityPost(t, s, original.ReportInput, firstKey)
			statusCode(t, w, http.StatusCreated)
			var receipt map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &receipt); err != nil || receipt["id"] != original.ID {
				t.Fatal("full queue did not return the stored receipt for an exact retry")
			}
			after, err := os.ReadFile(s.statePath())
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(before, after) || !reflect.DeepEqual(s.state, fixture) {
				t.Fatal("rejection or exact retry changed report storage")
			}
			assertReportQueueStatus(t, s, tc.reports, tc.submissions, 2, 1)

			admittedAt := now.Add(time.Hour)
			if _, err := s.acceptReport(input, "", admittedAt); err != nil {
				t.Fatalf("expired receipt did not release capacity: %v", err)
			}
			if !reflect.DeepEqual(s.state.Reports[:tc.reports-1], fixture.Reports[1:]) ||
				s.state.Reports[tc.reports-1].ReportInput != input {
				t.Fatal("expiry and admission changed retained records")
			}
			assertReportQueueStatus(t, s, tc.reports, tc.submissions, 2, 1)
		})
	}
}
