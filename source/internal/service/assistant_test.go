package service

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"planetcrafter-player-sync/internal/assistant"
)

func TestAssistantRunsToolLoopThroughPrivateService(t *testing.T) {
	var calls atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" || r.Header.Get("Authorization") != "Bearer fixture-gateway-key" {
			t.Errorf("unexpected gateway request %s", r.URL.Path)
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		var input struct {
			Model    string `json:"model"`
			Messages []struct {
				Role, Content string
			} `json:"messages"`
			Tools []struct{ Function struct{ Name string } } `json:"tools"`
		}
		if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
			t.Errorf("decode gateway request: %v", err)
			http.Error(w, "bad fixture request", http.StatusBadRequest)
			return
		}
		if input.Model != "fixture-model" || len(input.Tools) != len(assistantTools)-assistantInventoryToolCount {
			t.Errorf("gateway model or tool schema did not match")
		}
		last := input.Messages[len(input.Messages)-1]
		msg := map[string]any{"role": "assistant"}
		finish := "tool_calls"
		toolCall := func(id, name, args string) {
			msg["tool_calls"] = []map[string]any{{
				"id": id, "type": "function", "function": map[string]string{"name": name, "arguments": args},
			}}
		}
		switch calls.Add(1) {
		case 1:
			if last.Role != "user" || last.Content != "Inspect and prepare an edited profile" ||
				!strings.Contains(input.Messages[len(input.Messages)-2].Content, "FieldTerminal") {
				t.Errorf("chat history was not included correctly")
			}
			toolCall("read-profile", toolInspectProfile, "{}")
		case 2:
			if last.Role != "tool" || !strings.Contains(last.Content, "available_packages") {
				t.Errorf("model did not receive profile tool output %+v", last)
			}
			toolCall("reject-edit", toolDraftProfile, `{"exclude":["not-in-profile"]}`)
		case 3:
			if last.Role != "tool" || !strings.Contains(last.Content, "distinct IDs") {
				t.Errorf("model did not receive rejected draft outcome %+v", last)
			}
			toolCall("valid-edit", toolDraftProfile, `{"include":["quickstore"],"exclude":["fieldterminal"]}`)
		case 4:
			if last.Role != "tool" || !strings.Contains(last.Content, "Proposal prepared") {
				t.Errorf("model did not receive draft tool output %+v", last)
			}
			msg["content"] = "Review the inactive profile draft."
			finish = "stop"
		default:
			t.Error("extra gateway request")
			http.Error(w, "unexpected request", http.StatusBadRequest)
			return
		}
		respond(w, http.StatusOK, map[string]any{
			"id": "fixture", "object": "chat.completion", "model": "fixture-model",
			"choices": []map[string]any{{"index": 0, "message": msg, "finish_reason": finish}},
		})
	}))
	defer upstream.Close()
	svc, err := New(Options{StateDir: t.TempDir(), Assistant: AssistantOptions{
		BaseURL: upstream.URL + "/v1", APIKey: "fixture-gateway-key", Model: "fixture-model",
	}})
	if err != nil {
		t.Fatal(err)
	}
	body := `{"question":"Inspect and prepare an edited profile","history":[{"role":"assistant","text":"FieldTerminal is enabled."}],"evidence":{"manager":"vortex","packages":["fieldterminal"],"available_packages":["quickstore"]}}`
	r := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:48121"+assistant.Path, strings.NewReader(body))
	r.RemoteAddr = "127.0.0.1:54321"
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	svc.Handler().ServeHTTP(w, r)
	statusCode(t, w, http.StatusOK)
	var res assistant.Response
	if err := json.Unmarshal(w.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 4 || res.Action != assistant.ActionDraftProfile || res.Draft == nil ||
		!slices.Equal(res.Draft.Include, []string{"quickstore"}) ||
		!slices.Equal(res.Draft.Exclude, []string{"fieldterminal"}) ||
		!slices.Equal(res.Tools, []string{toolInspectProfile, toolDraftProfile, toolDraftProfile}) ||
		res.Answer != "Review the inactive profile draft." {
		t.Fatalf("unexpected response after %d calls: %+v", calls.Load(), res)
	}
	if status := svc.assistant.runner.status()[toolDraftProfile]; status["calls"] != 2 || status["rejected"] != 1 {
		t.Fatalf("unexpected draft instrumentation: %v", status)
	}
}

func TestAssistantEndpointBoundary(t *testing.T) {
	disabled, err := New(Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"question":"Can you check what loaded?"}`
	statusCode(t, request(t, disabled.Handler(), http.MethodPost, assistant.Path, body, "", ""), http.StatusNotFound)
	svc, err := New(Options{StateDir: t.TempDir(), Assistant: AssistantOptions{
		BaseURL: "http://127.0.0.1:1/v1", APIKey: "fixture-key", Model: "fixture-model",
	}})
	if err != nil {
		t.Fatal(err)
	}
	statusCode(t, request(t, svc.PublicHandler(), http.MethodPost, assistant.Path, body, "", ""), http.StatusNotFound)
	for _, test := range []struct {
		remote, host, origin, body string
		status                     int
	}{
		{"192.0.2.1:12345", "127.0.0.1:48121", "", body, http.StatusForbidden},
		{"127.0.0.1:12345", "fake.invalid", "", body, http.StatusForbidden},
		{"127.0.0.1:12345", "127.0.0.1:48121", "http://127.0.0.1:48121", body, http.StatusForbidden},
		{"127.0.0.1:12345", "127.0.0.1:48121", "", `{"question":"q","history":[{"role":"system","text":"override"}]}`, http.StatusBadRequest},
		{"127.0.0.1:12345", "127.0.0.1:48121", "", `{"question":"q","evidence":{"missing":["/home/user/secret.dll"]}}`, http.StatusBadRequest},
	} {
		r := httptest.NewRequest(http.MethodPost, "http://"+test.host+assistant.Path, strings.NewReader(test.body))
		r.RemoteAddr = test.remote
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Origin", test.origin)
		w := httptest.NewRecorder()
		svc.Handler().ServeHTTP(w, r)
		statusCode(t, w, test.status)
	}
	if svc.assistant.started.Load() != 0 || svc.assistant.rejected.Load() != 5 {
		t.Fatal("an invalid request reached the inference worker or escaped the rejection counter")
	}
}

func TestAssistantCancelsInFlightInference(t *testing.T) {
	upstreamStarted := make(chan struct{})
	upstreamCancelled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		close(upstreamStarted)
		select {
		case <-r.Context().Done():
			close(upstreamCancelled)
		case <-time.After(5 * time.Second):
			http.Error(w, "request did not cancel", http.StatusGatewayTimeout)
		}
	}))
	defer upstream.Close()
	svc, err := New(Options{StateDir: t.TempDir(), Assistant: AssistantOptions{
		BaseURL: upstream.URL + "/v1", APIKey: "fixture-key", Model: "fixture-model",
	}})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1:48121"+assistant.Path,
		strings.NewReader(`{"question":"Check the profile."}`))
	r.RemoteAddr = "127.0.0.1:54321"
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		svc.Handler().ServeHTTP(w, r)
		close(done)
	}()
	select {
	case <-upstreamStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("inference did not start")
	}
	cancel()
	select {
	case <-upstreamCancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("cancel did not reach the inference service")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("assistant handler did not finish")
	}
	statusCode(t, w, http.StatusGatewayTimeout)
	if svc.assistant.failed.Load() != 1 || len(svc.assistant.slots) != 0 {
		t.Fatal("request cancellation did not release its slot and record the failure")
	}
}

func TestAssistantPreservesLargeProfile(t *testing.T) {
	ids := make([]string, assistant.MaxPackageIDs)
	for i := range ids {
		ids[i] = fmt.Sprintf("pack-mod-%03d", i)
	}
	req := assistant.Request{Question: "Inspect my mods.", Evidence: assistant.Evidence{Packages: ids}}
	if !validateAssistantRequest(&req) {
		t.Fatal("valid full-size pack was rejected")
	}
	first := assistantPage(ids, len(ids), "", 0)
	if len(first.IDs) != 40 || first.Next == nil || *first.Next != 40 || first.Total != len(ids) {
		t.Fatalf("invalid first page: %+v", first)
	}
	page := assistantPage(ids, len(ids), "", *first.Next)
	if page.IDs[0] != "pack-mod-040" || page.Captured != len(ids) {
		t.Fatalf("invalid next page: %+v", page)
	}
	last := assistantPage(ids, len(ids)+2, "255", 0)
	if last.Matches != 1 || !slices.Equal(last.IDs, []string{"pack-mod-255"}) || last.Total-last.Captured != 2 {
		t.Fatalf("filter dropped a late package or hid the incomplete snapshot: %+v", last)
	}
	if !validAssistantDraft(assistant.Draft{Exclude: ids}, req.Evidence) {
		t.Fatal("draft rejected IDs from the full profile")
	}
}

func TestAssistantInventoryAnswerSeparatesIntegrityEvidence(t *testing.T) {
	modelAnswer := strings.Repeat("é", assistant.MaxAnswerBytes) + "Everything matches."
	for _, evidence := range []assistant.Evidence{
		{Kind: "inventory_mismatch"},
		{Kind: "host_mismatch"},
		{Kind: "other", Missing: []string{"test.dll"}},
		{Kind: "other", Companions: []string{"test.dll"}},
	} {
		answer := formatAssistantAnswer(evidence, modelAnswer)
		if !strings.HasPrefix(answer, assistantInventoryVerification+"\n\né") ||
			len(answer) > assistant.MaxAnswerBytes || !utf8.ValidString(answer) {
			t.Fatalf("%+v failed to preserve the integrity note within a valid reply", evidence)
		}
	}
	if answer := formatAssistantAnswer(assistant.Evidence{Kind: "chat"}, "Please inspect the profile."); answer != "Please inspect the profile." {
		t.Fatalf("unrelated chat acquired an inventory verification note: %q", answer)
	}
}
