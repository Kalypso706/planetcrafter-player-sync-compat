package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/assistant"
)

func assistantCall(t *testing.T, app *App, method, route, body, csrf string, status int) assistantView {
	t.Helper()
	request := httptest.NewRequest(method, "http://"+app.address+route, strings.NewReader(body))
	request.Header.Set("Origin", "http://"+app.address)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", csrf)
	recorder := httptest.NewRecorder()
	app.Handler().ServeHTTP(recorder, request)
	if recorder.Code != status {
		t.Fatalf("%s %s returned %d, want %d: %s", method, route, recorder.Code, status, recorder.Body)
	}
	var v assistantView
	if status < 400 {
		if err := json.Unmarshal(recorder.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
	}
	return v
}

func waitAssistantTurn(t *testing.T, app *App, route, body string) assistantView {
	t.Helper()
	method := http.MethodGet
	if body != "" {
		method = http.MethodPost
	}
	deadline := time.Now().Add(5 * time.Second)
	for now := time.Now(); now.Before(deadline); now = time.Now() {
		v := assistantCall(t, app, method, route, body, app.csrf, http.StatusOK)
		if !v.Busy {
			return v
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("Assistant turn did not complete")
	return assistantView{}
}

func newAssistantTestApp(t *testing.T, server http.Handler) *App {
	t.Helper()
	service := httptest.NewServer(server)
	t.Cleanup(service.Close)
	t.Setenv("PLAYER_SYNC_ASSISTANT_DEV_ORIGIN", service.URL)
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, time.Now(), 1)))
	app, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	app.sessionParent = t.Context()
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	return app
}

func TestAssistantConsentAndSeparateBridgeConversation(t *testing.T) {
	calls := make(chan assistant.Request, 4)
	app := newAssistantTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req assistant.Request
		if r.Method != http.MethodPost || r.URL.Path != assistant.Path ||
			json.NewDecoder(r.Body).Decode(&req) != nil || r.Header.Get("Authorization") != "" {
			http.Error(w, "wrong request", http.StatusBadRequest)
			return
		}
		calls <- req
		writeJSON(w, http.StatusOK, assistant.Response{Answer: "Check the selected profile."})
	}))
	session := `{"session":"` + bindingTestSession + `"}`
	const chat = `{"question":"Contact player@example.test. token: personalsecret. Steam 76561198012345678."}`
	if view := assistantCall(t, app, http.MethodGet, assistant.Path, "", "", 200); !view.Available || view.Enabled {
		t.Fatalf("initial state %+v", view)
	}
	assistantCall(t, app, http.MethodPost, assistant.Path, chat, "", 403)
	assistantCall(t, app, http.MethodPost, assistant.Path, chat, app.csrf, 409)
	assistantCall(t, app, http.MethodPost, assistant.Path, `{"enabled":true}`, app.csrf, 200)
	assistantCall(t, app, http.MethodPost, assistant.Path, chat, app.csrf, 202)
	view := waitAssistantTurn(t, app, assistant.Path, "")
	if len(view.Messages) != 2 || view.Messages[1].Role != "assistant" || view.Error != "" {
		t.Fatalf("desktop history %+v", view)
	}
	got := <-calls
	if strings.Contains(got.Question, "personalsecret") || strings.Contains(got.Question, "player@example.test") ||
		strings.Contains(got.Question, "76561198012345678") || got.Evidence.Kind != "chat" {
		t.Fatalf("unexpected inference request: %+v", got)
	}

	bridgeRoute := assistant.Path + "/bridge"
	if game := assistantCall(t, app, http.MethodPost, bridgeRoute, session, app.csrf, 200); len(game.Messages) != 0 || !game.Enabled {
		t.Fatalf("game history contains unrelated desktop chat: %+v", game)
	}
	bridgeQuestion := strings.TrimSuffix(session, "}") + `,"question":"Why is my mod missing?"}`
	assistantCall(t, app, http.MethodPost, bridgeRoute, bridgeQuestion, app.csrf, 202)
	game := waitAssistantTurn(t, app, bridgeRoute, session)
	if len(game.Messages) != 2 || game.Messages[0].Text != "Why is my mod missing?" {
		t.Fatalf("game history %+v", game)
	}
	if req := <-calls; len(req.History) != 0 || req.Question != game.Messages[0].Text {
		t.Fatalf("inference mixed game and desktop histories: %+v", req)
	}
	assistantCall(t, app, http.MethodPost, assistant.Path, `{"enabled":false}`, app.csrf, 200)
	if view := assistantCall(t, app, http.MethodGet, assistant.Path, "", "", 200); view.Enabled || len(view.Messages) != 0 {
		t.Fatalf("revoked consent did not erase conversation: %+v", view)
	}
}

func TestAssistantCancellationAndStaleGameBinding(t *testing.T) {
	started := make(chan struct{})
	canceled := make(chan struct{})
	app := newAssistantTestApp(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Read the body to ensure the client connection cancellation reaches this handler.
		var req assistant.Request
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		close(started)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-time.After(6 * time.Second):
		}
	}))
	assistantCall(t, app, http.MethodPost, assistant.Path, `{"enabled":true}`, app.csrf, 200)
	body := `{"session":"` + bindingTestSession + `","question":"Check the installation."}`
	assistantCall(t, app, http.MethodPost, assistant.Path+"/bridge", body, app.csrf, 202)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("service never received in-game question")
	}
	app.mu.Lock()
	app.observeConfirmedGameExitLocked(time.Now())
	app.mu.Unlock()
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("game exit did not cancel inference")
	}
	assistantCall(t, app, http.MethodPost, assistant.Path+"/bridge", body, app.csrf, 409)
	if view := assistantCall(t, app, http.MethodGet, assistant.Path, "", "", 200); len(view.Messages) != 0 {
		t.Fatalf("discarded game question changed desktop history: %+v", view)
	}
}

func TestAssistantDraftProposalRequiresCurrentApproval(t *testing.T) {
	app, root, _, _ := assistantDraftFixture(t)
	app.sessionParent = t.Context()
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req assistant.Request
		if json.NewDecoder(r.Body).Decode(&req) != nil || req.Evidence.PackageCount < 2 {
			http.Error(w, "missing profile evidence", http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, assistant.Response{Answer: "A copy can omit this mod.", Action: assistant.ActionDraftProfile,
			Draft: &assistant.Draft{Include: []string{"additional"}, Exclude: []string{"remove"}}})
	}))
	t.Cleanup(service.Close)
	t.Setenv("PLAYER_SYNC_ASSISTANT_DEV_ORIGIN", service.URL)
	assistantCall(t, app, http.MethodPost, assistant.Path, `{"question":"Remove the optional one."}`, app.csrf, 202)
	view := waitAssistantTurn(t, app, assistant.Path, "")
	if view.Action != assistant.ActionDraftProfile || view.Draft == nil || len(view.Proposal) != 32 {
		t.Fatalf("missing proposal: %+v", view)
	}
	if library, _, err := loadPackLibrary(app.dir); err != nil || len(library.Profiles) != 1 {
		t.Fatalf("proposal wrote before approval: %+v, %v", library, err)
	}
	bad := `{"apply":"draft_profile","proposal":"` + strings.Repeat("0", 32) + `","name":"Assistant copy"}`
	assistantCall(t, app, http.MethodPost, assistant.Path, bad, app.csrf, 409)
	body := bytes.ReplaceAll([]byte(bad), []byte(strings.Repeat("0", 32)), []byte(view.Proposal))
	assistantCall(t, app, http.MethodPost, assistant.Path, string(body), app.csrf, 202)
	view = waitAssistantTurn(t, app, assistant.Path, "")
	library, _, err := loadPackLibrary(app.dir)
	if err != nil || view.Error != "" || len(library.Profiles) != 2 || library.Activations[root].Active.ID != "active" {
		t.Fatalf("approved draft did not preserve the current profile: %+v, %+v, %v", view, library, err)
	}
	assistantCall(t, app, http.MethodPost, assistant.Path, string(body), app.csrf, 409)
}

func TestAssistantDevelopmentOriginStaysOnLoopback(t *testing.T) {
	t.Setenv("PLAYER_SYNC_ASSISTANT_DEV_ORIGIN", "")
	t.Setenv("PLAYER_SYNC_ASSISTANT_DEVELOPMENT", "")
	if assistantServiceOrigin(defaultService) != "" {
		t.Fatal("preview should keep the public report service independent from inference")
	}
	for _, origin := range []string{
		"https://127.0.0.1:9001", "http://localhost:9001", "http://127.0.0.1:9001/extra",
		"http://user@127.0.0.1:9001", "http://127.0.0.1:9001/?",
	} {
		t.Setenv("PLAYER_SYNC_ASSISTANT_DEV_ORIGIN", origin)
		if assistantServiceOrigin(defaultService) != "" {
			t.Fatalf("unexpected preview origin %q", origin)
		}
	}
	t.Setenv("PLAYER_SYNC_ASSISTANT_DEV_ORIGIN", "http://127.0.0.1:9001/")
	if origin := assistantServiceOrigin(defaultService); origin != "http://127.0.0.1:9001" {
		t.Fatalf("could not configure inference separately: %q", origin)
	}
}

func TestAssistantAutomaticallyAnalyzesHostInventoryMismatch(t *testing.T) {
	calls := make(chan assistant.Request, 1)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var request assistant.Request
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		calls <- request
		writeJSON(w, http.StatusOK, assistant.Response{Answer: "One expected file is absent from the loaded inventory."})
	}))
	t.Cleanup(service.Close)
	t.Setenv("PLAYER_SYNC_ASSISTANT_DEV_ORIGIN", service.URL)
	app, job, form, now := hostLaunchTestJob(t)
	app.config.Assistant = true
	digest := form.Loaded[0]
	job.assistantFiles = map[string]modpackLocal{
		"fixturemod": {path: "plugins/private-parent/fixturemod.dll", digest: digest, copies: 1},
	}
	form.Session = steamTestID("3")
	form.Loaded = []string{strings.Repeat("e", 64)}
	app.mu.Lock()
	app.observeHostLaunchBridgeLocked(form, now)
	app.mu.Unlock()
	app.finishHostLaunchVerification(job)
	view := waitAssistantTurn(t, app, assistant.Path, "")
	if len(view.Messages) != 2 || view.Error != "" {
		t.Fatalf("host mismatch analysis unavailable: %+v", view)
	}
	got := <-calls
	if e := got.Evidence; e.Kind != "inventory_mismatch" || e.Expected != 1 || e.Loaded != 1 ||
		len(e.Missing) != 1 || e.Missing[0] != "fixturemod" || len(e.Extra) != 1 || e.Extra[0] != "unidentified" {
		t.Fatalf("unexpected host mismatch evidence %+v", got)
	}
	if encoded, _ := json.Marshal(got); bytes.Contains(encoded, []byte("private-parent")) ||
		bytes.Contains(encoded, []byte(digest)) || bytes.Contains(encoded, []byte(form.Session)) {
		t.Fatal("request leaked a local path, digest, or game session")
	}
	if state := app.snapshot(); state.HostLaunch.Phase != "failed" {
		t.Fatalf("diagnosis altered admission: %+v", state.HostLaunch)
	}
}
