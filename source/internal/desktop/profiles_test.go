package desktop

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type packProfileFixture struct {
	app  *App
	root string
}

func (f packProfileFixture) request(t *testing.T, method string, form packProfileForm, csrf string, status int) packProfilesView {
	t.Helper()
	body, err := json.Marshal(form)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(method, "http://"+f.app.address+"/api/modpack-profiles", bytes.NewReader(body))
	req.Header.Set("Origin", "http://"+f.app.address)
	req.Header.Set("X-CSRF-Token", csrf)
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	f.app.Handler().ServeHTTP(rec, req)
	if rec.Code != status {
		t.Fatalf("%s: got status %d, want %d (%s)", form.Action, rec.Code, status, rec.Body)
	}
	var view packProfilesView
	if status == http.StatusOK {
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || !view.OK {
			t.Fatalf("could not read %s result: %v", form.Action, err)
		}
	}
	return view
}

func (f packProfileFixture) post(t *testing.T, form packProfileForm, status int) packProfilesView {
	t.Helper()
	form.Root = f.root
	return f.request(t, http.MethodPost, form, f.app.csrf, status)
}

func TestModPackProfileRouteLibraryAndSourceReview(t *testing.T) {
	app, err := New(Options{Dir: t.TempDir(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	f := packProfileFixture{app: app}
	initial := f.request(t, http.MethodGet, packProfileForm{}, "", http.StatusOK)
	if initial.Revision == "" || initial.Profiles == nil || len(initial.Profiles) != 0 || initial.Active != nil {
		t.Fatalf("new library is invalid: %+v", initial)
	}
	f.post(t, packProfileForm{Action: "save", Revision: initial.Revision, Name: "Missing items"}, http.StatusUnprocessableEntity)
	empty := packProfileForm{Action: "save", Revision: initial.Revision, Name: "Empty", Items: []packItem{}}
	f.request(t, http.MethodPost, empty, "", http.StatusForbidden)
	withEmpty := f.post(t, empty, http.StatusOK)
	if len(withEmpty.Profiles) != 1 || withEmpty.Profiles[0].Items == nil {
		t.Fatalf("explicit empty profiles should round-trip as empty arrays: %+v", withEmpty.Profiles)
	}
	f.post(t, empty, http.StatusConflict)
	staleRoot := empty
	staleRoot.Revision, staleRoot.Root = withEmpty.Revision, "/different/BepInEx"
	f.request(t, http.MethodPost, staleRoot, app.csrf, http.StatusConflict)

	playerSync := packItem{ID: modpackID(bridgeDLL),
		SHA256: "04dda57cff03146c99a8413eb98b9aa8a7034c72b3b436ea18a40763dde4c688", Role: "host-only"}
	withHostOnly := f.post(t, packProfileForm{
		Action: "save", Revision: withEmpty.Revision, Name: "Host-only example", Items: []packItem{playerSync},
	}, http.StatusOK)
	source := withHostOnly.Profiles[1]
	exported := f.post(t, packProfileForm{
		Action: "export", Revision: withHostOnly.Revision, ID: source.ID,
	}, http.StatusOK)
	if !strings.HasPrefix(exported.Code, "PCSMP2.") || exported.Revision != withHostOnly.Revision {
		t.Fatalf("export changed the library or omitted its code: %+v", exported)
	}
	preview := f.post(t, packProfileForm{
		Action: "import", Revision: withHostOnly.Revision, Code: exported.Code,
	}, http.StatusOK)
	if preview.Items == nil || len(*preview.Items) != 1 || (*preview.Items)[0] != playerSync ||
		preview.Revision != withHostOnly.Revision {
		t.Fatalf("import preview mutated the library or changed a role: %+v", preview)
	}
	comparison := f.post(t, packProfileForm{Action: "compare", Revision: withHostOnly.Revision,
		ID: source.ID, OtherID: withEmpty.Profiles[0].ID, Mode: "guest"}, http.StatusOK)
	if comparison.Plan == nil || !comparison.Plan.Ready || len(comparison.Plan.Entries) != 1 {
		t.Fatalf("guest comparison should allow an absent host-only item: %+v", comparison.Plan)
	}
}

func TestModPackActivationStoresSnapshotsAndLeavesPluginsAlone(t *testing.T) {
	root := temporaryRoot(t)
	app, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	app.config.Managers[app.config.Root] = "manual"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	const plugin = "plugins/Example.dll"
	if err := root.WriteFile(plugin, []byte("local deployment fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	f := packProfileFixture{app: app, root: app.config.Root}
	initial := f.request(t, http.MethodGet, packProfileForm{}, "", http.StatusOK)
	local := f.post(t, packProfileForm{Action: "inventory", Revision: initial.Revision}, http.StatusOK)
	if local.Items == nil || len(*local.Items) != 1 || (*local.Items)[0].Role != "required" {
		t.Fatalf("expected editable inventory preview: %+v", local.Items)
	}
	target := packItem{ID: "additional", SHA256: strings.Repeat("b", 64), Role: "required"}
	withTarget := f.post(t, packProfileForm{Action: "save", Revision: initial.Revision,
		Name: "Target", Items: []packItem{target}}, http.StatusOK)
	profileID := withTarget.Profiles[0].ID
	activated := f.post(t, packProfileForm{Action: "activate", Revision: withTarget.Revision, ID: profileID}, http.StatusOK)
	if activated.Active == nil || len(activated.Active.Items) != 1 || activated.Active.Items[0] != target ||
		activated.Previous == nil || len(activated.Previous.Items) != 1 || activated.Previous.Items[0] != (*local.Items)[0] ||
		activated.Plan == nil || activated.Plan.Ready {
		t.Fatalf("activation did not preserve the physical deployment and pending plan: %+v", activated)
	}
	repeated := f.post(t, packProfileForm{Action: "activate", Revision: activated.Revision, ID: profileID}, http.StatusOK)
	if repeated.Revision != activated.Revision || repeated.Previous == nil || repeated.Previous.ID != activated.Previous.ID {
		t.Fatalf("repeat activation lost the original restore target: %+v", repeated)
	}
	f.post(t, packProfileForm{Action: "delete", Revision: repeated.Revision, ID: profileID}, http.StatusUnprocessableEntity)
	f.post(t, packProfileForm{Action: "remove", Revision: repeated.Revision, ID: profileID, Confirm: true}, http.StatusUnprocessableEntity)
	if err := root.Mkdir("plugins/duplicate", 0700); err != nil {
		t.Fatal(err)
	}
	const duplicate = "plugins/duplicate/Example.dll"
	if err := root.WriteFile(duplicate, []byte("ambiguous copy"), 0600); err != nil {
		t.Fatal(err)
	}
	f.post(t, packProfileForm{Action: "restore", Revision: repeated.Revision}, http.StatusUnprocessableEntity)
	afterConflict := f.request(t, http.MethodGet, packProfileForm{}, "", http.StatusOK)
	if afterConflict.Revision != repeated.Revision || afterConflict.Active == nil || afterConflict.Active.ID != profileID ||
		len(afterConflict.Profiles) != 1 || len(afterConflict.Backups) != 0 {
		t.Fatalf("a partial scan changed the activation: %+v", afterConflict)
	}
	if err := root.Remove(duplicate); err != nil {
		t.Fatal(err)
	}
	restored := f.post(t, packProfileForm{Action: "restore", Revision: repeated.Revision}, http.StatusOK)
	if restored.Active == nil || restored.Active.ID != activated.Previous.ID || restored.Previous == nil ||
		restored.Previous.ID != profileID || restored.Plan == nil || !restored.Plan.Ready {
		t.Fatalf("restore did not swap the immutable targets: %+v", restored)
	}
	data, err := root.ReadFile(plugin)
	if err != nil || string(data) != "local deployment fixture" {
		t.Fatalf("target changes modified deployed plugins: %q (%v)", data, err)
	}
}
