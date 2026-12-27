package desktop

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/repair"
	"planetcrafter-player-sync/internal/suggestions"
)

func suggestionFixture(t *testing.T) *App {
	t.Helper()
	root := filepath.Join(t.TempDir(), "BepInEx")
	if err := os.MkdirAll(filepath.Join(root, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	app := newPackExchangeTestApp(t, root)
	app.sessionParent = t.Context()
	app.gameOpen, app.gameState = false, "closed"
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	return app
}

func connectSuggestionFixture(t *testing.T, app *App, handler http.HandlerFunc) {
	t.Helper()
	server := httptest.NewTLSServer(handler)
	t.Cleanup(server.Close)
	cfg := app.config
	cfg.Server = server.URL
	if err := app.save(cfg); err != nil {
		t.Fatal(err)
	}
	app.config = cfg
	app.client = server.Client()
}

func postSuggestionFixture(app *App, path, kind, key string, data []byte) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://"+app.address+path, bytes.NewReader(data))
	req.Header.Set("Origin", "http://"+app.address)
	req.Header.Set("X-CSRF-Token", app.csrf)
	req.Header.Set("Content-Type", kind)
	req.Header.Set("X-Suggestion-Key", key)
	r := httptest.NewRecorder()
	app.Handler().ServeHTTP(r, req)
	return r
}

func suggestionAction(t *testing.T, app *App, action, key string, want int) {
	t.Helper()
	data, err := json.Marshal(suggestionForm{Action: action, Key: key})
	if err != nil {
		t.Fatal(err)
	}
	reply := postSuggestionFixture(app, "/api/suggestions", "application/json", "", data)
	if reply.Code != want {
		t.Fatalf("%s: HTTP %d, %s", action, reply.Code, reply.Body.String())
	}
}

func waitSuggestionDeployment(t *testing.T, app *App, want string) suggestionsView {
	t.Helper()
	until := time.Now().Add(5 * time.Second)
	for {
		view := app.snapshot().Suggestions
		if view.Deployment.Status != "deploying" || time.Now().After(until) {
			if view.Deployment.Status != want {
				t.Fatalf("deployment = %+v, want status %q", view.Deployment, want)
			}
			return view
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestSuggestionsReviewPersistsForTheActiveProfile(t *testing.T) {
	app := suggestionFixture(t)
	viewer := suggestions.Viewer()
	connectSuggestionFixture(t, app, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/suggestions" || r.URL.RawQuery != "" {
			t.Errorf("unexpected suggestion request %s", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		writeJSON(w, http.StatusOK, []suggestions.Offer{viewer})
	})
	app.refreshSuggestions(context.Background())
	view := app.snapshot().Suggestions
	if view.Pending != 1 || len(view.Rows) != 1 || view.Rows[0].State != "pending" {
		t.Fatalf("missing review: %+v", view)
	}
	key := view.Rows[0].Key
	submit := func(action string, expect int) {
		data, err := json.Marshal(suggestionForm{Action: action, Key: key})
		if err != nil {
			t.Fatal(err)
		}
		r := postSuggestionFixture(app, "/api/suggestions", "application/json", "", data)
		if r.Code != expect {
			t.Fatalf("%s: HTTP %d, %s", action, r.Code, r.Body.String())
		}
	}
	if err := app.suggestionsGate(); err != nil || view.LaunchHold != "" {
		t.Fatalf("an unaccepted Viewer offer held launch: %v, %+v", err, view)
	}
	app.gameOpen, app.gameState = true, "running"
	submit("accepted", http.StatusConflict)
	app.gameOpen, app.gameState = false, "closed"
	submit("accepted", http.StatusOK)
	if app.suggestionsGate() != errSuggestionsPending || app.snapshot().Suggestions.LaunchHold != suggestionLaunchReview {
		t.Fatal("acceptance without installation released launch")
	}
	badZIP := postSuggestionFixture(app, "/api/suggestions/install", "application/zip", key, []byte("arbitrary bytes"))
	if badZIP.Code != http.StatusUnprocessableEntity {
		t.Fatal("nonmatching ZIP was not rejected")
	}
	submit("skipped", http.StatusOK)
	if err := app.suggestionsGate(); err != nil {
		t.Fatalf("explicit skip did not release launch: %v", err)
	}

	reopened, err := New(Options{Dir: app.dir, Address: app.address})
	if err != nil {
		t.Fatal(err)
	}
	reopened.client = app.client
	reopened.refreshSuggestions(context.Background())
	if next := reopened.snapshot().Suggestions; len(next.Rows) != 1 || next.Rows[0].State != "skipped" || next.Pending != 0 {
		t.Fatal("the same build in the same profile lost its decision")
	}
	library := emptyPackLibrary()
	library.Activations[app.config.Root] = packActivation{Active: &packProfile{ID: "new-profile", Name: "New profile", Items: []packItem{}}}
	if _, err := savePackLibrary(app.dir, missingPackRevision, library); err != nil {
		t.Fatal(err)
	}
	submit("accepted", http.StatusConflict)
	reopened.refreshSuggestions(context.Background())
	if next := reopened.snapshot().Suggestions; next.Pending != 1 || next.Rows[0].Key == key {
		t.Fatal("a decision leaked into a different profile")
	}
}

func TestSuggestionsBoundedStartupAndDeferredOffer(t *testing.T) {
	app := suggestionFixture(t)
	now := time.Now()
	app.suggestions.started = now
	if !app.suggestionsCheckingLocked(now) || app.suggestionsCheckingLocked(now.Add(suggestionsCheckTimeout)) {
		t.Fatal("the first check must have a finite checking notice")
	}
	row := suggestionRow{Key: "offer"}
	decisions := suggestionDecisions{"offer": {Action: "later", Until: now.Add(time.Hour).Unix()}}
	if got := applySuggestionDecisions([]suggestionRow{row}, decisions, now)[0].State; got != "later" {
		t.Fatalf("deferred status = %s", got)
	}
	if got := applySuggestionDecisions([]suggestionRow{row}, decisions, now.Add(time.Hour))[0].State; got != "pending" {
		t.Fatalf("expired deferred status = %s", got)
	}
}

func TestSuggestionsLaunchHoldKeepsReviewScopeAndVisiblePending(t *testing.T) {
	app := suggestionFixture(t)
	viewer := suggestions.Viewer()
	unknownViewer := viewer
	unknownViewer.Version = "9.9.9"
	patch := suggestions.Offer{Kind: suggestions.KindPatch, ID: "approved-patch"}
	for _, tc := range []struct {
		name, want string
		rows       []suggestionRow
		pending    int
		stale      bool
		deploying  bool
	}{
		{name: "viewer", rows: []suggestionRow{{Offer: viewer, State: "pending"}}, pending: 1},
		{name: "accepted viewer", rows: []suggestionRow{{Offer: viewer, State: "accepted"}}, pending: 1, want: suggestionLaunchReview},
		{name: "nonexact viewer", rows: []suggestionRow{{Offer: unknownViewer, State: "pending"}}, pending: 1, want: suggestionLaunchReview},
		{name: "unknown offer", rows: []suggestionRow{{State: "pending"}}, pending: 1, want: suggestionLaunchReview},
		{name: "reviewed patch", rows: []suggestionRow{{Offer: viewer, State: "pending"}, {Offer: patch, State: "pending"}}, pending: 2, want: suggestionLaunchReview},
		{name: "deferred patch", rows: []suggestionRow{{Offer: patch, State: "later"}}},
		{name: "stale patch", rows: []suggestionRow{{Offer: patch, State: "pending"}}, stale: true},
		{name: "stale active deployment", stale: true, deploying: true, want: suggestionLaunchDeploying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app.suggestions.selection = app.suggestionSelectionLocked()
			app.suggestions.rows = tc.rows
			if tc.stale {
				app.suggestions.selection.deployment++
			}
			app.suggestions.deployment = nil
			if tc.deploying {
				app.suggestions.deployment = &suggestionDeployment{view: suggestionDeploymentView{Status: "deploying"}}
			}
			view := app.suggestionsViewLocked()
			err := app.suggestionWorkflowBlockedLocked("Game launches", time.Now())
			if view.Pending != tc.pending || view.LaunchHold != tc.want || (err != nil) != (view.LaunchHold != "") {
				t.Fatalf("gate disagrees with view: %+v, %v", view, err)
			}
			if (app.suggestionsRevisionLocked() != "") != (tc.pending != 0) {
				t.Fatal("launch gating altered the pending offer revision")
			}
			raw, err := json.Marshal(view)
			if err != nil || !bytes.Contains(raw, []byte(`"launch_hold":"`+tc.want+`"`)) {
				t.Fatalf("view did not publish the launch hold: %s, %v", raw, err)
			}
		})
	}
}

func TestSuggestionsOnlyShowsVerifiedApplicablePatch(t *testing.T) {
	app := suggestionFixture(t)
	public, private, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	before := []byte("fixture before")
	if err := os.WriteFile(filepath.Join(app.config.Root, "plugins", "Fixture.dll"), before, 0600); err != nil {
		t.Fatal(err)
	}
	valid, err := repair.Sign(repair.Patch{ID: "fixture", Mod: "Fixture.dll", Version: "1.2", PR: "https://github.com/example/project/pull/7"}, before, []byte("fixture after"), private)
	if err != nil {
		t.Fatal(err)
	}
	untrusted := valid
	untrusted.ID = "modified-signature"
	revoked, err := repair.Sign(repair.Patch{ID: "revoked", Mod: valid.Mod, Version: "1.2"}, before, []byte("fixture after"), private)
	if err != nil {
		t.Fatal(err)
	}
	app.config.PublicKey = base64.StdEncoding.EncodeToString(public)
	listing := []catalogueItem{{Patch: valid, Status: "active"}, {Patch: untrusted, Status: "active"}, {Patch: revoked, Status: "revoked"}}
	references := make([]suggestions.Offer, 0, len(listing))
	for _, item := range listing {
		ref, err := suggestions.Patch(item.Patch)
		if err != nil {
			t.Fatal(err)
		}
		references = append(references, ref)
	}
	connectSuggestionFixture(t, app, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/suggestions":
			writeJSON(w, http.StatusOK, references)
		case "/api/patches":
			writeJSON(w, http.StatusOK, listing)
		default:
			http.NotFound(w, r)
		}
	})
	app.refreshSuggestions(context.Background())
	view := app.snapshot().Suggestions
	if len(view.Rows) != 1 || view.Rows[0].ID != valid.ID || view.Rows[0].Pull != valid.PR || view.Pending != 1 {
		t.Fatalf("unexpected signed patch view: %+v", view)
	}
	if count := app.counters["Suggestion entries rejected"]; count != 2 {
		t.Errorf("suggestion entries rejected = %d", count)
	}
}

func TestSuggestionsInstallsOfficialViewerFixture(t *testing.T) {
	path := os.Getenv("PLAYER_SYNC_VIEWER_ZIP")
	if path == "" {
		t.Skip("set PLAYER_SYNC_VIEWER_ZIP to the original Nexus archive")
	}
	archive, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	app := suggestionFixture(t)
	viewer := suggestions.Viewer()
	connectSuggestionFixture(t, app, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, []suggestions.Offer{viewer})
	})
	app.refreshSuggestions(context.Background())
	key := app.snapshot().Suggestions.Rows[0].Key
	review := postSuggestionFixture(app, "/api/suggestions", "application/json", "", []byte(`{"action":"accepted","key":"`+key+`"}`))
	if review.Code != http.StatusOK {
		t.Fatal(review.Body.String())
	}
	installed := postSuggestionFixture(app, "/api/suggestions/install", "application/zip", key, archive)
	if installed.Code != http.StatusAccepted {
		t.Fatalf("official archive: HTTP %d, %s", installed.Code, installed.Body.String())
	}
	waitSuggestionDeployment(t, app, "installed")
	if !localArchiveReceiptMatches(app.dir, app.config.Root, viewer.URL, viewer.ID, viewer.SHA256) {
		t.Fatal("the installation lacks a matching ownership receipt")
	}
	app.refreshSuggestions(context.Background())
	if view := app.snapshot().Suggestions; view.Pending != 0 || view.Rows[0].State != "installed" {
		t.Fatalf("installed file did not pass deployed verification: %+v", view)
	}
}

func TestSuggestionsFindsVerifiedViewerInDownloads(t *testing.T) {
	publisherZIP := os.Getenv("PLAYER_SYNC_VIEWER_ZIP")
	if publisherZIP == "" {
		t.Skip("set PLAYER_SYNC_VIEWER_ZIP to the original Nexus archive")
	}
	archive, err := os.ReadFile(publisherZIP)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	folder := filepath.Join(home, "Downloads")
	if err := os.Mkdir(folder, 0700); err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{
		"viewer-name-with-wrong-content.zip": []byte("incorrect download"),
		"Verified download (1).ZIP":          archive,
	} {
		if err := os.WriteFile(filepath.Join(folder, name), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	app := suggestionFixture(t)
	viewer := suggestions.Viewer()
	connectSuggestionFixture(t, app, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, []suggestions.Offer{viewer})
	})
	app.refreshSuggestions(t.Context())
	key := app.snapshot().Suggestions.Rows[0].Key
	suggestionAction(t, app, "deploy", key, http.StatusConflict)
	suggestionAction(t, app, "accepted", key, http.StatusOK)
	suggestionAction(t, app, "deploy", key, http.StatusAccepted)
	view := waitSuggestionDeployment(t, app, "installed")
	if view.Pending != 0 || !localArchiveReceiptMatches(app.dir, app.config.Root, viewer.URL, viewer.ID, viewer.SHA256) {
		t.Fatal("verified Viewer did not settle with an ownership receipt")
	}
}

func TestSuggestedRepairDeploymentChecksClosedGameAndCurrentCatalogue(t *testing.T) {
	for _, test := range []struct {
		name                                                        string
		revoke, launched, duplicate, pinned, undoAfter, retireAfter bool
	}{
		{name: "apply"},
		{name: "undo after apply", undoAfter: true},
		{name: "retire after apply", retireAfter: true},
		{name: "revoked", revoke: true},
		{name: "game started", launched: true},
		{name: "second copy", duplicate: true},
		{name: "ModPack pin", pinned: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			app := suggestionFixture(t)
			before, after := []byte("original bytes"), []byte("patched bytes")
			dll := filepath.Join(app.config.Root, "plugins", "Fixture.dll")
			if err := os.WriteFile(dll, before, 0600); err != nil {
				t.Fatal(err)
			}
			key, priv, err := ed25519.GenerateKey(nil)
			if err != nil {
				t.Fatal(err)
			}
			patch, err := repair.Sign(repair.Patch{ID: "fixture", Mod: "Fixture.dll", Version: "1.2"}, before, after, priv)
			if err != nil {
				t.Fatal(err)
			}
			offer, err := suggestions.Patch(patch)
			if err != nil {
				t.Fatal(err)
			}
			app.config.PublicKey = base64.StdEncoding.EncodeToString(key)
			if test.pinned {
				lib := emptyPackLibrary()
				item := packItem{ID: "fixture", SHA256: patch.Before, Role: "required"}
				lib.Activations[app.config.Root] = packActivation{Active: &packProfile{ID: "reviewed", Name: "Reviewed", Items: []packItem{item}}}
				if _, err := savePackLibrary(app.dir, missingPackRevision, lib); err != nil {
					t.Fatal(err)
				}
			}
			var revoked atomic.Bool
			connectSuggestionFixture(t, app, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/suggestions":
					writeJSON(w, http.StatusOK, []suggestions.Offer{offer})
				case "/api/patches":
					status := "active"
					if revoked.Load() {
						status = "revoked"
					}
					writeJSON(w, http.StatusOK, []catalogueItem{{Patch: patch, Status: status}})
				default:
					http.NotFound(w, r)
				}
			})
			app.refreshSuggestions(t.Context())
			id := app.snapshot().Suggestions.Rows[0].Key
			suggestionAction(t, app, "accepted", id, http.StatusOK)
			revoked.Store(test.revoke)
			if test.duplicate {
				dir := filepath.Join(filepath.Dir(dll), "duplicate")
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, filepath.Base(dll)), before, 0600); err != nil {
					t.Fatal(err)
				}
			}
			app.checkGame = func(context.Context) (bool, error) { return test.launched, nil }
			suggestionAction(t, app, "deploy", id, http.StatusAccepted)
			want, wantDLL := "installed", after
			if test.revoke || test.launched || test.duplicate || test.pinned {
				want, wantDLL = "failed", before
			}
			waitSuggestionDeployment(t, app, want)
			actual, err := os.ReadFile(dll)
			if err != nil || !bytes.Equal(actual, wantDLL) {
				t.Fatalf("DLL readback = %q, %v", actual, err)
			}
			if test.undoAfter {
				suggestionAction(t, app, "undo", id, http.StatusAccepted)
				waitSuggestionDeployment(t, app, "restored")
			}
			if test.retireAfter {
				revoked.Store(true)
				app.refreshSuggestions(t.Context())
			}
			if test.undoAfter || test.retireAfter {
				actual, err := os.ReadFile(dll)
				if err != nil || !bytes.Equal(actual, before) {
					t.Fatalf("restored DLL = %q, %v", actual, err)
				}
			}
		})
	}
}

func TestSuggestedDeploymentBlocksLaunchAndDuplicateActions(t *testing.T) {
	app := suggestionFixture(t)
	viewer := suggestions.Viewer()
	connectSuggestionFixture(t, app, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, []suggestions.Offer{viewer})
	})
	app.refreshSuggestions(t.Context())
	row := app.snapshot().Suggestions.Rows[0]
	suggestionAction(t, app, "accepted", row.Key, http.StatusOK)

	// Exercise the API priority while a deployment is reserved. The installed
	// list can be unavailable during a refresh, so the job must gate launches
	// independently of the pending offer count.
	app.mu.Lock()
	app.suggestions.deployment = &suggestionDeployment{view: suggestionDeploymentView{Key: row.Key, Status: "deploying"}}
	app.mu.Unlock()
	suggestionAction(t, app, "deploy", row.Key, http.StatusConflict)
	suggestionAction(t, app, "skipped", row.Key, http.StatusConflict)
	app.mu.Lock()
	app.suggestions.rows = nil
	app.mu.Unlock()
	if err := app.suggestionsGate(); err != errSuggestionDeployment {
		t.Fatalf("launch gate = %v", err)
	}
}
