package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModManagerRouteRequiresCurrentInstallationRevisionAndCSRF(t *testing.T) {
	app := newModManagerTestApp(t)
	get := callModManager(t, app, http.MethodGet, managerRequest{}, false)
	view := readModManagerTestView(t, get)
	if view.Prepared || view.Revision == "" {
		t.Fatal("expected a preparation review for the selected installation")
	}
	f := managerRequest{Action: "prepare", Revision: view.Revision}
	if got := callModManager(t, app, http.MethodPost, f, false); got.Code != http.StatusForbidden {
		t.Fatalf("no CSRF token yielded HTTP %d", got.Code)
	}
	f.Revision = strings.Repeat("0", 64)
	if got := callModManager(t, app, http.MethodPost, f, true); got.Code != http.StatusConflict {
		t.Fatalf("stale revision yielded HTTP %d", got.Code)
	}
	f.Revision = view.Revision
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	if got := callModManager(t, app, http.MethodPost, f, true); got.Code != http.StatusConflict ||
		!strings.Contains(got.Body.String(), "Close Planet Crafter") {
		t.Fatalf("open game was not refused: HTTP %d %s", got.Code, got.Body)
	}
	app.modManagerMu.Lock()
	busy := callModManager(t, app, http.MethodGet, managerRequest{}, false)
	app.modManagerMu.Unlock()
	if busy.Code != http.StatusConflict {
		t.Fatalf("concurrent read yielded HTTP %d", busy.Code)
	}
	counts := app.counters
	if counts["Mod Manager prepare refused"] != 2 || counts["Mod Manager refresh refused"] != 1 {
		t.Fatalf("manager guard metrics did not record rejected requests: %#v", counts)
	}
}

func TestModManagerPointerOnlyPublishesCurrentOwnedSelection(t *testing.T) {
	app := newModManagerTestApp(t)
	ctx := t.Context()
	scope := app.modManagerScope()
	id := "pack-valid"
	key := strings.Repeat("c", 64)
	differentKey := strings.Repeat("e", 64)
	record := modManagerRecord{Schema: 1, Profile: id, Packages: []modManagerSelection{
		{Key: key, Enabled: true}, {Key: differentKey, Enabled: false},
	}}
	if err := app.publishModManagerPointer(ctx, scope, "", record); err != nil {
		t.Fatal(err)
	}
	latest, rev, err := app.readModManagerPointer(ctx, scope)
	if err != nil || rev == "" || latest.Profile != id {
		t.Fatalf("persisted pointer could not be re-read: %s, %v", latest.Profile, err)
	}
	bad := record
	bad.Profile = "alternate"
	if err := app.publishModManagerPointer(ctx, scope, "", bad); err == nil {
		t.Fatal("stale pointer write succeeded")
	}
	reopened, err := New(Options{Dir: app.dir, Address: app.address})
	if err != nil {
		t.Fatal(err)
	}
	latest, after, err := reopened.readModManagerPointer(ctx, scope)
	if err != nil || after != rev || latest.Profile != id || latest.Packages[1].Enabled {
		t.Fatalf("pointer state changed after reopen: %+v, %v", latest, err)
	}
	other := profileInventoryScope{root: scope.root, manager: "r2modman"}
	if _, rev, err := reopened.readModManagerPointer(ctx, other); err != nil || rev != "" {
		t.Fatal("a different manager resolved to the original pointer")
	}

	profileRoot := filepath.Join(app.dir, "Managed", "profiles", id, "BepInEx")
	if err := os.MkdirAll(profileRoot, 0700); err != nil {
		t.Fatal(err)
	}
	meta := nativeProfile{Root: t.TempDir(), Name: "Fixture", Keys: []string{key}}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	metaPath := filepath.Join(filepath.Dir(profileRoot), "profile.json")
	if err := os.WriteFile(metaPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	profile, err := reopened.openModManagerProfile(ctx, record)
	if err != nil || profile.Root != profileRoot {
		t.Fatalf("expected owned root, got %q: %v", profile.Root, err)
	}
	meta.Keys = append(meta.Keys, differentKey)
	raw, err = json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(metaPath, raw, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.openModManagerProfile(ctx, record); err == nil {
		t.Fatal("an unauthorized package entered the Managed profile")
	}
}

func TestModManagerWriteBlockedWhenProcessCheckCannotConfirm(t *testing.T) {
	app := newModManagerTestApp(t)
	app.checkGame = func(context.Context) (bool, error) { return false, errors.New("uncertain process status") }
	view := readModManagerTestView(t, callModManager(t, app, http.MethodGet, managerRequest{}, false))
	response := callModManager(t, app, http.MethodPost, managerRequest{Action: "prepare", Revision: view.Revision}, true)
	if response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), "could not verify") {
		t.Fatalf("uncertain game state was not refused: HTTP %d %s", response.Code, response.Body)
	}
}

func newModManagerTestApp(t *testing.T) *App {
	t.Helper()
	root := filepath.Join(t.TempDir(), "BepInEx")
	if err := os.MkdirAll(filepath.Join(root, "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	return newPackExchangeTestApp(t, root)
}

func TestModManagerSettingsUseSelectedPackageState(t *testing.T) {
	rows := []managerSetting{
		{GUID: "mod.enabled", Key: "K1"},
		{GUID: "mod.disabled", Key: "K2", Category: "binding"},
		{GUID: "mod.removed", Key: "K3"},
		{GUID: "BepInEx", Key: "K4"},
	}
	active, disabled, omitted := modManagerSettingsForPackages(rows, map[string]bool{
		"mod.enabled": true, "mod.disabled": false,
	})
	if !omitted || len(active) != 2 || active[0].Key != "K1" || active[1].Key != "K4" ||
		len(disabled) != 1 || disabled[0].Key != "K2" || disabled[0].Reason == "" {
		t.Fatalf("package settings were not classified by current selection: %v, %v, %v", active, disabled, omitted)
	}
}

func callModManager(t *testing.T, app *App, method string, form managerRequest, csrf bool) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(form)
	if err != nil {
		t.Fatal(err)
	}
	origin := "http://" + app.address
	request := httptest.NewRequest(method, origin+"/api/mod-manager", bytes.NewReader(body))
	request.RemoteAddr = "127.0.0.1:48121"
	request.Header.Set("Origin", origin)
	request.Header.Set("Content-Type", "application/json")
	if csrf {
		request.Header.Set("X-CSRF-Token", app.csrf)
	}
	response := httptest.NewRecorder()
	app.Handler().ServeHTTP(response, request)
	return response
}

func readModManagerTestView(t *testing.T, response *httptest.ResponseRecorder) managerView {
	t.Helper()
	var view managerView
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &view) != nil {
		t.Fatalf("invalid Mod Manager response HTTP %d %s", response.Code, response.Body)
	}
	return view
}
