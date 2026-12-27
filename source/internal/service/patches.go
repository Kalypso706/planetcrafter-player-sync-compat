package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"regexp"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/repair"
)

var (
	repoPattern = regexp.MustCompile(`^[A-Za-z0-9-]+/[A-Za-z0-9_.-]+$`)
	prPattern   = regexp.MustCompile(`^https://github\.com/([A-Za-z0-9-]+/[A-Za-z0-9_.-]+)/pull/([1-9][0-9]{0,15})$`)
)

type publication struct {
	Patch    repair.Patch `json:"patch"`
	Upstream string       `json:"upstream"`
}

func prRepository(upstream, link string) (string, string, error) {
	if upstream == "" && link == "" {
		return "", "", nil
	}
	if !repoPattern.MatchString(upstream) || strings.HasSuffix(upstream, "/.") || strings.HasSuffix(upstream, "/..") {
		return "", "", errors.New("supply the upstream GitHub repository as OWNER/REPO")
	}
	parts := prPattern.FindStringSubmatch(link)
	if len(parts) != 3 || !strings.EqualFold(parts[1], upstream) {
		return "", "", errors.New("a pull request URL in the mapped GitHub repository is required")
	}
	return parts[1], parts[2], nil
}

func (s *Service) checkPR(ctx context.Context, upstream, link string) (merged *time.Time, err error) {
	repo, number, err := prRepository(upstream, link)
	if err != nil || repo == "" {
		return nil, err
	}
	s.githubChecks.Add(1)
	defer func() {
		if err != nil {
			s.githubErrors.Add(1)
			log.Printf("event=github_check_failed upstream=%s pull=%s error=%v", repo, number, err)
		}
	}()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.github.com/repos/"+repo+"/pulls/"+number, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "PlanetCrafter-Player-Sync")
	if s.options.GitHubToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.options.GitHubToken)
	}
	res, err := s.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GitHub returned HTTP %d", res.StatusCode)
	}
	var pull struct {
		MergedAt *time.Time `json:"merged_at"`
		Base     struct {
			Repo struct {
				FullName string `json:"full_name"`
				Private  bool   `json:"private"`
			} `json:"repo"`
		} `json:"base"`
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 2<<20)).Decode(&pull); err != nil {
		return nil, errors.New("unreadable pull request metadata")
	}
	if !strings.EqualFold(pull.Base.Repo.FullName, repo) || pull.Base.Repo.Private {
		return nil, errors.New("pull request base repository is not the mapped public upstream")
	}
	return pull.MergedAt, nil
}

func (s *Service) publish(w http.ResponseWriter, r *http.Request) {
	if len(s.options.PublicKey) == 0 {
		http.Error(w, "Publication requires a configured verification key", http.StatusServiceUnavailable)
		return
	}
	var input publication
	if err := readJSON(w, r, maxPatchBytes, &input); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := repair.Verify(input.Patch, s.options.PublicKey); err != nil {
		http.Error(w, "Patch verification failed", http.StatusBadRequest)
		return
	}
	if _, _, err := prRepository(input.Upstream, input.Patch.PR); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	merged, err := s.checkPR(r.Context(), input.Upstream, input.Patch.PR)
	if err != nil {
		http.Error(w, "Could not verify the upstream pull request", http.StatusBadGateway)
		return
	}
	if merged != nil {
		http.Error(w, "The upstream pull request was already merged", http.StatusConflict)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, row := range s.state.Patches {
		if row.Patch.ID == input.Patch.ID {
			http.Error(w, "Patch ID has already been used", http.StatusConflict)
			return
		}
		if strings.EqualFold(row.Patch.Mod, input.Patch.Mod) && row.Upstream != "" && !strings.EqualFold(row.Upstream, input.Upstream) {
			http.Error(w, "Patch upstream conflicts with the existing mod mapping", http.StatusConflict)
			return
		}
		if row.Status == "active" && strings.EqualFold(row.Patch.Mod, input.Patch.Mod) && row.Patch.Before == input.Patch.Before {
			http.Error(w, "An active repair already targets these DLL bytes", http.StatusConflict)
			return
		}
	}
	row := Listing{Patch: input.Patch, Status: "active", Upstream: input.Upstream, Reason: "Reviewed community repair"}
	next := s.state
	next.Patches = append(append([]Listing(nil), next.Patches...), row)
	if err := s.saveLocked(next, true); err != nil {
		s.writeFailed(w, "publish", err)
		return
	}
	s.rememberPatchSuggestionLocked(row.Patch)
	s.refreshSuggestionsLocked()
	s.published.Add(1)
	log.Printf("event=patch_published id=%s mod=%s upstream=%s", row.Patch.ID, row.Patch.Mod, row.Upstream)
	respond(w, http.StatusCreated, map[string]string{"id": row.Patch.ID})
}

func (s *Service) manualRevoke(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Reason string `json:"reason"`
	}
	if err := readJSON(w, r, 4096, &input); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	input.Reason = redact(strings.TrimSpace(input.Reason))
	if input.Reason == "" || len(input.Reason) > 1000 {
		http.Error(w, "Enter a public reason of at most 1000 bytes", http.StatusBadRequest)
		return
	}
	if err := s.revoke(r.PathValue("id"), input.Reason, nil); err != nil {
		if errors.Is(err, errInactive) {
			http.Error(w, err.Error(), http.StatusNotFound)
		} else {
			s.writeFailed(w, "revoke", err)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

var errInactive = errors.New("Active patch not found")

func (s *Service) revoke(id, reason string, merged *time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, row := range s.state.Patches {
		if row.Patch.ID != id || row.Status != "active" {
			continue
		}
		next := s.state
		next.Patches = append([]Listing(nil), next.Patches...)
		row.Status = "revoked"
		row.Reason = reason
		row.MergedAt = merged
		next.Patches[i] = row
		if err := s.saveLocked(next, true); err != nil {
			return err
		}
		delete(s.suggestions.verified, id)
		s.refreshSuggestionsLocked()
		s.revoked.Add(1)
		log.Printf("event=patch_revoked id=%s merged=%t", id, merged != nil)
		return nil
	}
	return errInactive
}

func (s *Service) poll(ctx context.Context) {
	now := time.Now()
	s.expireReports(now)
	s.profileVault.expire(now)
	s.mu.Lock()
	var tracked []Listing
	for _, row := range s.state.Patches {
		if row.Status == "active" && row.Upstream != "" {
			tracked = append(tracked, row)
		}
	}
	s.mu.Unlock()
	for _, row := range tracked {
		if ctx.Err() != nil {
			return
		}
		merged, err := s.checkPR(ctx, row.Upstream, row.Patch.PR)
		if err != nil || merged == nil {
			continue
		}
		if err := s.revoke(row.Patch.ID, "Upstream pull request merged. Install the author's release when available.", merged); err != nil && !errors.Is(err, errInactive) {
			s.failedWrites.Add(1)
			log.Printf("event=persistence_failed operation=upstream_merge id=%s error=%v", row.Patch.ID, err)
		}
	}
}

// Monitor checks active GitHub pull requests and expires private reports and profiles.
func (s *Service) Monitor(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Minute
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		s.poll(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
