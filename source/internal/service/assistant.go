package service

import (
	"context"
	"errors"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino-ext/components/model/openai"
	"golang.org/x/time/rate"

	"planetcrafter-player-sync/internal/assistant"
)

// AssistantOptions are supplied by the operator to the existing Player Sync
// service. Zero values leave the assistant endpoint disabled.
type AssistantOptions struct {
	BaseURL string
	APIKey  string
	Model   string
}

type assistantService struct {
	runner   *assistantRunner
	slots    chan struct{}
	limit    *rate.Limiter
	started  atomic.Uint64
	rejected atomic.Uint64
	finished atomic.Uint64
	failed   atomic.Uint64
}

func newAssistantService(opts AssistantOptions) (*assistantService, error) {
	if opts == (AssistantOptions{}) {
		return nil, nil
	}
	base, err := url.Parse(strings.TrimRight(opts.BaseURL, "/"))
	if err != nil || base.Hostname() == "" || base.User != nil || base.ForceQuery ||
		base.RawQuery != "" || base.Fragment != "" || base.Path != "/v1" ||
		(base.Scheme != "https" && !(base.Scheme == "http" && isLoopbackName(base.Hostname()))) ||
		strings.TrimSpace(opts.APIKey) == "" || !assistantIdentifier.MatchString(opts.Model) {
		return nil, errors.New("assistant requires an API key, model ID and an HTTPS /v1 endpoint or loopback HTTP /v1 endpoint")
	}
	client := &http.Client{
		Timeout: 25 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	// Charge actual usage through the operator's Pangolin key. A generous query
	// limit keeps reasoning models from exhausting the answer's token allowance.
	maxTokens := 4096
	model, err := openai.NewChatModel(context.Background(), &openai.ChatModelConfig{
		BaseURL: base.String(), APIKey: opts.APIKey, Model: opts.Model,
		MaxTokens: &maxTokens, HTTPClient: client,
	})
	if err != nil {
		return nil, errors.New("could not configure assistant model")
	}
	return &assistantService{
		runner: &assistantRunner{model: model},
		slots:  make(chan struct{}, 4),
		limit:  rate.NewLimiter(rate.Every(2500*time.Millisecond), 4),
	}, nil
}

func isLoopbackName(name string) bool {
	return name == "localhost" || net.ParseIP(name).IsLoopback()
}

func (s *assistantService) handle(w http.ResponseWriter, r *http.Request) {
	peer, _, err := net.SplitHostPort(r.RemoteAddr)
	host := r.Host
	if name, _, splitErr := net.SplitHostPort(host); splitErr == nil {
		host = name
	}
	if err != nil || !net.ParseIP(peer).IsLoopback() || !isLoopbackName(host) ||
		r.Header.Get("Origin") != "" || r.Header.Get("Sec-Fetch-Site") != "" {
		s.reject(w, http.StatusForbidden, "local desktop access required")
		return
	}
	var req assistant.Request
	if err := readJSON(w, r, assistant.MaxRequestBytes, &req); err != nil {
		s.reject(w, http.StatusBadRequest, err.Error())
		return
	}
	if !validateAssistantRequest(&req) {
		s.reject(w, http.StatusBadRequest, "invalid question, conversation history or evidence")
		return
	}
	if !s.limit.Allow() {
		s.reject(w, http.StatusTooManyRequests, "assistant request rate exceeded")
		return
	}
	select {
	case s.slots <- struct{}{}:
		defer func() { <-s.slots }()
	default:
		s.reject(w, http.StatusTooManyRequests, "assistant is busy")
		return
	}
	s.started.Add(1)
	ctx, cancel := context.WithTimeout(r.Context(), 28*time.Second)
	defer cancel()
	answer, err := s.runner.run(ctx, req)
	if err != nil {
		s.failed.Add(1)
		reason, status := "model", http.StatusBadGateway
		if ctx.Err() != nil {
			reason, status = "cancelled_or_timed_out", http.StatusGatewayTimeout
		}
		log.Printf("event=assistant_request_failed reason=%s", reason)
		http.Error(w, "Assistant could not finish the analysis", status)
		return
	}
	s.finished.Add(1)
	respond(w, http.StatusOK, answer)
}

func (s *assistantService) reject(w http.ResponseWriter, status int, message string) {
	s.rejected.Add(1)
	log.Printf("event=assistant_request_rejected status=%d reason=%q", status, message)
	http.Error(w, message, status)
}

func (s *assistantService) status() map[string]any {
	if s == nil {
		return map[string]any{"enabled": false}
	}
	return map[string]any{
		"enabled": true, "active": len(s.slots), "started": s.started.Load(),
		"finished": s.finished.Load(), "failed": s.failed.Load(), "rejected": s.rejected.Load(),
		"tools": s.runner.status(),
	}
}

var (
	assistantIdentifier = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.:@/-]{0,127}$`)
	assistantFile       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_. -]{0,127}$`)
	assistantStage      = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9 _-]{0,63}$`)
	assistantErrorClass = regexp.MustCompile(`^[a-zA-Z0-9_]{1,64}$`)
)

func validateAssistantRequest(req *assistant.Request) bool {
	req.Question = redact(strings.TrimSpace(req.Question))
	if req.Question == "" || len(req.Question) > assistant.MaxQuestionBytes || len(req.History) > assistant.MaxHistory {
		return false
	}
	for i := range req.History {
		turn := &req.History[i]
		if turn.Role != "assistant" && turn.Role != "user" {
			return false
		}
		turn.Text = redact(strings.TrimSpace(turn.Text))
		limit := assistant.MaxQuestionBytes
		if turn.Role == "assistant" {
			limit = assistant.MaxAnswerBytes
		}
		if turn.Text == "" || len(turn.Text) > limit {
			return false
		}
	}
	evidence := req.Evidence
	if (evidence.Kind != "" && !assistantStage.MatchString(evidence.Kind)) ||
		(evidence.Manager != "" && !assistantStage.MatchString(evidence.Manager)) ||
		(evidence.ErrorClass != "" && !assistantErrorClass.MatchString(evidence.ErrorClass)) ||
		evidence.Expected < 0 || evidence.Expected > 4096 || evidence.Loaded < 0 || evidence.Loaded > 4096 {
		return false
	}
	switch evidence.DependencyState {
	case "", "ready", "missing_loader", "missing_menu", "bridge_unverified", "unknown":
	default:
		return false
	}
	for _, names := range [][]string{evidence.Missing, evidence.Extra, evidence.Companions} {
		if len(names) > assistant.MaxEvidenceNames {
			return false
		}
		for _, name := range names {
			if !assistantFile.MatchString(name) {
				return false
			}
		}
	}
	for _, list := range []struct {
		names []string
		total int
	}{
		{evidence.Packages, evidence.PackageCount}, {evidence.AvailablePackages, evidence.AvailablePackageCount},
	} {
		if len(list.names) > assistant.MaxPackageIDs || list.total < 0 ||
			(list.total != 0 && list.total < len(list.names)) {
			return false
		}
		for _, name := range list.names {
			if !assistantFile.MatchString(name) {
				return false
			}
		}
	}
	return validAssistantInventory(evidence)
}
