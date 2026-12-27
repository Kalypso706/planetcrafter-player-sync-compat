package service

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"regexp"
	"strings"
	"time"
)

const (
	maxPendingReports     = 1024
	maxPendingSubmissions = 8192
	reportFullRetryAfter  = "60"
)

var (
	idempotencyPattern = regexp.MustCompile(`^[a-f0-9]{32}$`)
	errReportQueueFull = errors.New("report queue is full")
)

type submission struct {
	ID    string    `json:"id"`
	At    time.Time `json:"at"`
	Scope string    `json:"scope,omitempty"`
}

func receiptScope(key string, input ReportInput) (string, error) {
	if key == "" {
		return "", nil
	}
	if !idempotencyPattern.MatchString(key) {
		return "", errors.New("Idempotency-Key must be 32 lowercase hexadecimal characters")
	}
	data, err := json.Marshal(input)
	if err != nil {
		return "", err
	}
	hash := sha256.New()
	_, _ = hash.Write([]byte(key))
	_, _ = hash.Write(data)
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func reportGroup(input ReportInput) string {
	normalize := func(value string) string {
		return strings.Join(strings.Fields(strings.ToLower(value)), " ")
	}
	parts := [3]string{input.Kind, normalize(input.Mod), normalize(input.Summary)}
	data, _ := json.Marshal(parts)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func submissions(row Report) []submission {
	if len(row.Submissions) != 0 {
		return row.Submissions
	}
	// Reports from before grouping represent one submission at the old timestamp.
	return []submission{{ID: row.ID, At: row.ReceivedAt}}
}

func pruneReports(rows []Report, cutoff time.Time) ([]Report, int) {
	kept := make([]Report, 0, len(rows))
	expired := 0
	for _, row := range rows {
		attempts := submissions(row)
		live := make([]submission, 0, len(attempts))
		var earliest time.Time
		for _, sub := range attempts {
			if !sub.At.After(cutoff) {
				expired++
				continue
			}
			live = append(live, sub)
			if earliest.IsZero() || sub.At.Before(earliest) {
				earliest = sub.At
			}
		}
		if len(live) != 0 {
			row.ReceivedAt, row.Submissions = earliest, live
			kept = append(kept, row)
		}
	}
	return kept, expired
}

type reportQueueStatus struct {
	RetainedReports     int    `json:"retained_reports"`
	RetainedSubmissions int    `json:"retained_submissions"`
	ReportLimit         int    `json:"report_limit"`
	SubmissionLimit     int    `json:"submission_limit"`
	StateByteLimit      int    `json:"state_byte_limit"`
	FullRejections      uint64 `json:"full_rejections"`
	DuplicateRetries    uint64 `json:"duplicate_retries"`
}

// reportQueueStatusLocked counts stored occupancy, including expired records
// until the next successful expiry pass. Call with s.mu held.
func (s *Service) reportQueueStatusLocked() reportQueueStatus {
	status := reportQueueStatus{
		RetainedReports:  len(s.state.Reports),
		ReportLimit:      maxPendingReports,
		SubmissionLimit:  maxPendingSubmissions,
		StateByteLimit:   maxStateBytes,
		FullRejections:   s.reportQueueFull,
		DuplicateRetries: s.reportRetries,
	}
	for _, row := range s.state.Reports {
		status.RetainedSubmissions += max(1, len(row.Submissions))
	}
	return status
}

func (s *Service) acceptReport(input ReportInput, scope string, now time.Time) (string, error) {
	group := reportGroup(input)
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	var expired int
	next.Reports, expired = pruneReports(next.Reports, now.Add(-s.options.ReportTTL))
	total := 0
	match := -1
	status, latest := "new", time.Time{}
	for i, row := range next.Reports {
		for _, sub := range row.Submissions {
			if scope != "" && sub.Scope == scope {
				s.reportRetries++
				log.Print("event=report_retry")
				return sub.ID, nil
			}
			total++
		}
		if row.ReportInput == input {
			match = i
		}
		if reportGroup(row.ReportInput) == group && row.ReceivedAt.After(latest) {
			status, latest = row.Status, row.ReceivedAt
		}
	}
	// Use the same response for new evidence and repeats when the queue is full.
	if total >= maxPendingSubmissions || len(next.Reports) >= maxPendingReports {
		s.reportQueueFull++
		log.Printf("event=report_queue_full reports=%d submissions=%d", len(next.Reports), total)
		return "", errReportQueueFull
	}
	var idBytes [16]byte
	if _, err := rand.Read(idBytes[:]); err != nil {
		return "", err
	}
	id := hex.EncodeToString(idBytes[:])
	sub := submission{ID: id, At: now, Scope: scope}
	if match < 0 {
		row := Report{ReportInput: input, ID: id, ReceivedAt: now, Status: status, Submissions: []submission{sub}}
		next.Reports = append(next.Reports, row)
	} else {
		row := &next.Reports[match]
		row.Submissions = append(row.Submissions, sub)
		if now.Before(row.ReceivedAt) {
			row.ReceivedAt = now
		}
	}
	if err := s.saveLocked(next, false); err != nil {
		return "", err
	}
	s.accepted.Add(1)
	if expired > 0 {
		log.Printf("event=reports_expired submissions=%d", expired)
	}
	log.Printf("event=report_received kind=%s shared_evidence=%t", input.Kind, match >= 0)
	return id, nil
}

type triageReport struct {
	Report
	GroupID         string    `json:"group_id"`
	GroupCount      int       `json:"group_count"`
	GroupFirstAt    time.Time `json:"group_first_at"`
	GroupLastAt     time.Time `json:"group_last_at"`
	GroupStatus     string    `json:"group_status"`
	SubmissionCount int       `json:"submission_count"`
}

func groupedReports(rows []Report) []triageReport {
	type groupStats struct {
		count                 int
		first, last, statusAt time.Time
		status                string
	}
	groups := make(map[string]groupStats)
	result := make([]triageReport, 0, len(rows))
	for _, row := range rows {
		id := reportGroup(row.ReportInput)
		group := groups[id]
		attempts := submissions(row)
		group.count += len(attempts)
		for _, sub := range attempts {
			if group.first.IsZero() || sub.At.Before(group.first) {
				group.first = sub.At
			}
			if sub.At.After(group.last) {
				group.last = sub.At
			}
		}
		if row.ReceivedAt.After(group.statusAt) {
			group.statusAt, group.status = row.ReceivedAt, row.Status
		}
		groups[id] = group
		row.Submissions = nil
		result = append(result, triageReport{Report: row, GroupID: id, SubmissionCount: len(attempts)})
	}
	for i, row := range result {
		stats := groups[row.GroupID]
		result[i].GroupCount = stats.count
		result[i].GroupFirstAt = stats.first
		result[i].GroupLastAt = stats.last
		result[i].GroupStatus = stats.status
	}
	return result
}
