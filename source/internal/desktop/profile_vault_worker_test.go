package desktop

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

func TestProfileVaultIgnoresLocalIndexAndStaleRuntime(t *testing.T) {
	p := vaultProfile{ID: "p", runtimeSession: "session", runtimeSequence: 2,
		Mods: []vaultMod{{ID: "m", Enabled: vaultNo, runtimeObserved: true}}}
	doc := vaultDocument{Profiles: []vaultProfile{p}}
	p.settingsByID = map[string][]vaultSetting{"m": {}}
	if !equivalentProfileVault(doc, vaultDocument{Profiles: []vaultProfile{p}}) {
		t.Fatal("local settings index triggered an upload")
	}
	p.runtimeSequence = 1
	p.Mods = []vaultMod{{ID: "m", Enabled: vaultYes, runtimeObserved: true}}
	if mergeVaultProfile(doc.Profiles[0], p).Mods[0].Enabled != vaultNo {
		t.Fatal("older bridge observation undid a disable")
	}
}

func newVaultCoordinatorApp(t *testing.T) *App {
	t.Helper()
	app, err := New(Options{Address: "127.0.0.1:48120", Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	app.config.Root = filepath.Join(app.dir, "BepInEx")
	app.config.Managers[app.config.Root] = "manual"
	return app
}

func vaultCoordinatorRequest(app *App, method, endpoint string, data any, challenge string) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(data)
	req := httptest.NewRequest(method, "http://"+app.address+endpoint, bytes.NewReader(raw))
	req.Header.Set("Origin", "http://"+app.address)
	req.Header.Set("X-CSRF-Token", app.csrf)
	req.Header.Set("Content-Type", "application/json")
	if challenge != "" {
		req.Header.Set(profileVaultChallengeHeader, challenge)
	}
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, req)
	return w
}

func vaultCoordinatorAction(t *testing.T, app *App, form profileVaultForm) profileVaultView {
	t.Helper()
	w := vaultCoordinatorRequest(app, http.MethodPost, "/api/profile-vault", form, "")
	var view profileVaultView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
		t.Fatalf("unexpected action response %d: %s", w.Code, w.Body.String())
	}
	return view
}

func vaultCoordinatorView(t *testing.T, app *App) profileVaultView {
	t.Helper()
	w := vaultCoordinatorRequest(app, http.MethodGet, "/api/profile-vault", nil, "")
	var view profileVaultView
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &view) != nil {
		t.Fatalf("unexpected view response %d: %s", w.Code, w.Body.String())
	}
	return view
}

func vaultCoordinatorAttach(app *App, owner [32]byte) {
	app.mu.Lock()
	app.profileVault.owner, app.profileVault.hasOwner = owner, true
	app.mu.Unlock()
}

func vaultCoordinatorTLS(t *testing.T, app *App, wrap func(http.Handler) http.Handler) *httptest.Server {
	t.Helper()
	srv, err := service.New(service.Options{StateDir: t.TempDir(), ProfileVaultKey: bytes.Repeat([]byte{5}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	listener := httptest.NewTLSServer(wrap(srv.PublicHandler()))
	t.Cleanup(listener.Close)
	app.profileVaultFactory = func(owner []byte) (profileVaultRemote, error) {
		remote, err := newProfileVaultTransport(owner)
		if err == nil {
			testVaultTLS(remote, listener)
		}
		return remote, err
	}
	return listener
}

func TestProfileVaultCoordinatorLifecycle(t *testing.T) {
	app := newVaultCoordinatorApp(t)
	var offline atomic.Bool
	var saves, deletes, reads atomic.Int32
	server := vaultCoordinatorTLS(t, app, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case http.MethodPut:
				saves.Add(1)
			case http.MethodDelete:
				deletes.Add(1)
			case http.MethodGet:
				reads.Add(1)
			}
			if offline.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	owner := [32]byte{11}
	id := strings.Repeat("a", 64)
	var scans int
	version := "1.0.0"
	malformed := false
	app.profileVaultCapture = func(_ context.Context, key [32]byte) (vaultProfile, error) {
		if key == owner || key == ([32]byte{}) {
			t.Fatal("capture key must be independent of the root credential")
		}
		scans++
		now := time.Now().Add(time.Duration(scans) * time.Second)
		mod := newVaultMod("example.mod", now)
		mod.Version, mod.SHA256 = version, strings.Repeat("f", 64)
		mod.Installed, mod.Loaded, mod.Enabled, mod.Active = vaultYes, vaultYes, vaultNo, vaultNo
		mod.LastUsedAt = now.UnixMilli()
		mod.LastUsed = &vaultUsedState{At: mod.LastUsedAt, Version: mod.Version, SHA256: mod.SHA256,
			Active: mod.Active, Enabled: mod.Enabled, Settings: []vaultSetting{}}
		mod.runtimeObserved = true
		if malformed {
			mod.ID = "../raw-local-name"
		}
		return vaultProfile{
			ID: id, Manager: "manual", ObservedAt: now.UnixMilli(), LastPlayedAt: now.UnixMilli(),
			Mods: []vaultMod{mod}, filesComplete: true, packagesComplete: true, settingsComplete: true,
		}, nil
	}
	run := func() profileVaultView {
		t.Helper()
		app.runProfileVaultCycle(t.Context())
		return vaultCoordinatorView(t, app)
	}
	if view := run(); scans != 0 || reads.Load() != 0 || view.Enabled {
		t.Fatalf("ran while disabled: %+v", view)
	}
	if view := vaultCoordinatorAction(t, app, profileVaultForm{Action: "enable"}); !view.Enabled || view.Unlocked {
		t.Fatalf("expected an enabled record awaiting a key: %+v", view)
	}
	vaultCoordinatorAttach(app, owner)
	if view := run(); saves.Load() != 1 || len(view.Profiles) != 1 || view.Reference == "" || view.Status != "saved" {
		t.Fatalf("first capture failed: %+v", view)
	}
	if view := run(); saves.Load() != 1 || reads.Load() != 1 || view.Status != "saved" {
		t.Fatalf("unchanged capture should coalesce: %+v", view)
	}
	version = "1.1.0"
	offline.Store(true)
	if view := run(); saves.Load() != 2 || view.Status != "unavailable" || view.Profiles[0].Mods[0].Version != "1.0.0" {
		t.Fatalf("an unacknowledged capture replaced the saved view: %+v", view)
	}
	offline.Store(false)
	vaultCoordinatorAction(t, app, profileVaultForm{Action: "refresh"})
	if view := run(); saves.Load() != 3 || reads.Load() != 2 || view.Profiles[0].Mods[0].Version != "1.1.0" {
		t.Fatalf("did not retry changed inventory: %+v", view)
	}
	vaultCoordinatorAction(t, app, profileVaultForm{Action: "reason", ProfileID: id, ModID: "example.mod", Reason: "preference"})
	if view := run(); view.Profiles[0].Mods[0].ReasonSource != "manual" || view.Profiles[0].Mods[0].Reason != "preference" {
		t.Fatalf("manual disable reason not acknowledged: %+v", view)
	}
	if view := run(); view.Profiles[0].Mods[0].Reason != "preference" {
		t.Fatalf("scan erased manual reason: %+v", view)
	}
	malformed = true
	if view := run(); view.Status != "invalid" || view.Profiles[0].Mods[0].ID != "example.mod" {
		t.Fatalf("invalid capture should retain the saved view and report a failure: %+v", view)
	}
	if view := vaultCoordinatorAction(t, app, profileVaultForm{Action: "disable"}); view.Enabled || view.Unlocked || len(view.Profiles) != 0 {
		t.Fatalf("disabling exposed profile details: %+v", view)
	}
	before := scans
	if view := run(); scans != before || view.Enabled || deletes.Load() != 0 {
		t.Fatalf("disabled worker ran: %+v", view)
	}
	vaultCoordinatorAction(t, app, profileVaultForm{Action: "delete"})
	vaultCoordinatorAttach(app, owner)
	offline.Store(true)
	if view := run(); !view.DeletePending || view.Enabled || view.Status != "delete-failed" {
		t.Fatalf("offline deletion must stay pending: %+v", view)
	}
	offline.Store(false)
	if view := run(); view.DeletePending || view.Enabled || deletes.Load() != 1 || view.Status != "deleted" {
		t.Fatalf("deletion was not acknowledged: %+v", view)
	}
	probe, err := newProfileVaultTransport(owner[:])
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Close()
	testVaultTLS(probe, server)
	if _, _, err := probe.Get(t.Context()); !errors.Is(err, errProfileVaultAbsent) {
		t.Fatalf("server still retained a copy: %v", err)
	}
}

func TestProfileVaultCoordinatorNoSelectedProfile(t *testing.T) {
	app := newVaultCoordinatorApp(t)
	app.config.Root = ""
	app.profileVaultCapture = func(context.Context, [32]byte) (vaultProfile, error) {
		return vaultProfile{}, errors.New("local path omitted from status")
	}
	vaultCoordinatorTLS(t, app, func(next http.Handler) http.Handler { return next })
	vaultCoordinatorAction(t, app, profileVaultForm{Action: "enable"})
	vaultCoordinatorAttach(app, [32]byte{9})
	app.runProfileVaultCycle(t.Context())
	view := vaultCoordinatorView(t, app)
	if view.Status != "waiting-for-profile" || view.Reference != "" || app.counters["Profile vault capture failures"] != 1 {
		t.Fatalf("empty selection is not a saved profile: %+v", view)
	}
}

func TestProfileVaultCoordinatorAuthenticatedKeyHandoff(t *testing.T) {
	app := newVaultCoordinatorApp(t)
	app.config.ProfileVaultEnabled = true
	token := [32]byte{1}
	app.profileVault.binding = profileVaultKeyBinding{token: token, ready: true}
	path := "/api/profile-vault/key"
	challenge := strings.Repeat("b", 64)
	for _, malformed := range []string{"", strings.Repeat("a", 63), strings.Repeat("a", 66), strings.Repeat("A", 64)} {
		w := vaultCoordinatorRequest(app, http.MethodGet, path, nil, malformed)
		if w.Code != http.StatusForbidden {
			t.Fatalf("accepted malformed challenge: %d", w.Code)
		}
	}
	w := vaultCoordinatorRequest(app, http.MethodGet, path, nil, challenge)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"needsKey":true`) {
		t.Fatalf("missing key request: %d %s", w.Code, w.Body.String())
	}
	owner := [32]byte{9}
	payload, _ := json.Marshal(profileVaultKeyPayload{Status: "ready", Key: base64.RawURLEncoding.EncodeToString(owner[:])})
	block, err := aes.NewCipher(profileVaultLocalMAC(token, "request", challenge, app.csrf, ""))
	if err != nil {
		t.Fatal(err)
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		t.Fatal(err)
	}
	nonce := make([]byte, gcm.NonceSize())
	sealed := base64.RawURLEncoding.EncodeToString(gcm.Seal(nonce, nonce, payload, nil))
	form := map[string]string{"sealed": sealed}
	w = vaultCoordinatorRequest(app, http.MethodPost, path, form, strings.Repeat("c", 64))
	if w.Code != http.StatusForbidden || app.profileVault.hasOwner {
		t.Fatalf("accepted an unbound response: %d", w.Code)
	}
	w = vaultCoordinatorRequest(app, http.MethodPost, path, form, challenge)
	if w.Code != http.StatusNoContent || w.Body.Len() != 0 || app.profileVault.owner != owner {
		t.Fatalf("failed secure handoff: %d", w.Code)
	}
	w = vaultCoordinatorRequest(app, http.MethodPost, path, form, challenge)
	if w.Code != http.StatusForbidden {
		t.Fatalf("replayed secure handoff accepted: %d", w.Code)
	}
}

func TestProfileVaultCoordinatorOptOutCancelsUpload(t *testing.T) {
	app := newVaultCoordinatorApp(t)
	started := make(chan struct{})
	canceled := make(chan struct{})
	vaultCoordinatorTLS(t, app, func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPut {
				_, _ = io.Copy(io.Discard, r.Body)
				close(started)
				select {
				case <-r.Context().Done():
					close(canceled)
				case <-time.After(3 * time.Second):
				}
				return
			}
			next.ServeHTTP(w, r)
		})
	})
	app.profileVaultCapture = func(context.Context, [32]byte) (vaultProfile, error) {
		return vaultProfile{ID: strings.Repeat("b", 64), Manager: "manual", ObservedAt: time.Now().UnixMilli(),
			Mods: []vaultMod{}}, nil
	}
	vaultCoordinatorAction(t, app, profileVaultForm{Action: "enable"})
	vaultCoordinatorAttach(app, [32]byte{8})
	done := make(chan struct{})
	go func() {
		defer close(done)
		app.runProfileVaultCycle(t.Context())
	}()
	select {
	case <-started:
	case <-time.After(3 * time.Second):
		t.Fatal("no pending upload")
	}
	if view := vaultCoordinatorAction(t, app, profileVaultForm{Action: "disable"}); view.Enabled {
		t.Fatal("opt-out did not take effect")
	}
	select {
	case <-canceled:
	case <-time.After(4 * time.Second):
		t.Fatal("opting out did not cancel the pending HTTP request")
	}
	<-done
}
