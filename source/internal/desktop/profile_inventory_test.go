package desktop

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func inventoryHTTP(t *testing.T, app *App, method string, form profileInventoryForm, csrf string, want int) profileInventoryView {
	t.Helper()
	var raw []byte
	if method == http.MethodPost {
		raw, _ = json.Marshal(form)
	}
	r := httptest.NewRequest(method, "http://"+app.address+"/api/profile-inventory", bytes.NewReader(raw))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+app.address)
	r.Header.Set("X-CSRF-Token", csrf)
	w := httptest.NewRecorder()
	app.Handler().ServeHTTP(w, r)
	if w.Code != want {
		t.Fatalf("inventory %s %q returned %d, want %d: %s", method, form.Action, w.Code, want, w.Body)
	}
	if want >= 400 {
		return profileInventoryView{}
	}
	var view profileInventoryView
	if err := json.Unmarshal(w.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(w.Body.String(), app.dir) {
		t.Fatal("inventory included the private application data path")
	}
	return view
}

func runInventoryHTTP(t *testing.T, app *App, form profileInventoryForm) profileInventoryView {
	t.Helper()
	if accepted := inventoryHTTP(t, app, http.MethodPost, form, app.csrf, http.StatusAccepted); !accepted.Busy {
		t.Fatal("the endpoint did not enqueue profile inventory work")
	}
	deadline := time.Now().Add(profileInventoryTimeout + time.Second)
	for time.Now().Before(deadline) {
		view := inventoryHTTP(t, app, http.MethodGet, profileInventoryForm{}, "", http.StatusOK)
		if !view.Busy {
			return view
		}
		time.Sleep(15 * time.Millisecond)
	}
	t.Fatal("the inventory worker did not finish")
	return profileInventoryView{}
}

func TestProfileInventoryCanonicalIdentityAndRevision(t *testing.T) {
	profile := profileInventoryEntry{
		profileInventoryProfile: profileInventoryProfile{
			Source: "r2modman", Manager: "r2modman", Name: "Same label", Status: "ready", Evidence: "staged",
			Packages: []profileInventoryPackage{
				{ID: "source-a", Version: "1.0.0", SHA256: strings.Repeat("a", 64)},
				{ID: "source-b", Version: "2.0.0", SHA256: strings.Repeat("b", 64)},
			},
		},
		root: "/test/manager/install", nativeID: "profile-a", cloneable: true,
		items: []packItem{
			{ID: "mymod", Role: "required", SHA256: strings.Repeat("b", 64)},
			{ID: "earlier", Role: "required", SHA256: strings.Repeat("a", 64)},
		},
	}
	other := profile
	other.nativeID = "profile-b"
	first, warnings := normalizeInventoryProfiles([]profileInventoryEntry{profile, other})
	if len(first) != 2 || len(warnings) != 0 || first[0].ID == first[1].ID {
		t.Fatalf("duplicate names were not separated: %+v", first)
	}
	original, _ := normalizeInventoryProfiles([]profileInventoryEntry{profile})
	changed := profile
	changed.Packages = slices.Clone(profile.Packages)
	changed.items = slices.Clone(profile.items)
	slices.Reverse(changed.Packages)
	slices.Reverse(changed.items)
	changed.Active = true // Runtime activity alone is not a package revision.
	again, _ := normalizeInventoryProfiles([]profileInventoryEntry{changed})
	if original[0].ID != again[0].ID || original[0].Revision != again[0].Revision || original[0].FileCount != 2 {
		t.Fatalf("reorder or activity changed the revision: %+v, %+v", original, again)
	}
	changed.items[0].SHA256 = strings.Repeat("d", 64)
	changedRows, _ := normalizeInventoryProfiles([]profileInventoryEntry{changed})
	if original[0].ID != changedRows[0].ID || original[0].Revision == changedRows[0].Revision {
		t.Fatal("an underlying DLL change did not invalidate the profile revision")
	}
	invalid, warnings := normalizeInventoryProfiles([]profileInventoryEntry{profile, profile})
	if len(invalid) != 0 || len(warnings) == 0 {
		t.Fatal("duplicate profile handles should be omitted and reported")
	}
}

func TestProfileInventoryIncompleteComparisonKeepsUncertainty(t *testing.T) {
	left := profileInventoryEntry{
		profileInventoryProfile: profileInventoryProfile{Status: "ready", Evidence: "saved", Manager: "manual"},
		items:                   []packItem{{ID: "one", SHA256: strings.Repeat("a", 64), Role: "required"}},
	}
	right := profileInventoryEntry{
		profileInventoryProfile: profileInventoryProfile{Status: "incomplete", Evidence: "manager", Manager: "vortex"},
	}
	view := inventoryReviewPlan("compare", []profileInventoryEntry{left, right}, profileInventoryScope{}, nil)
	if view.Plan == nil || view.Plan.Ready || len(view.Plan.Entries) != 1 || view.Plan.Entries[0].Status != "unresolved" {
		t.Fatalf("comparison made a positive claim from incomplete data: %+v", view.Plan)
	}
}

func TestProfileInventoryHTTPReadCompareValidateAndCopy(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "plugins/Example.dll", "managed test DLL")
	hash := setupDigest([]byte("managed test DLL"))
	app, err := New(Options{Address: "127.0.0.1:48120", Root: root.Name(), Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	app.sessionParent = t.Context()
	app.config.Managers[root.Name()] = "manual"
	a := packProfile{ID: "first", Name: "Same name", Items: []packItem{{ID: "example", SHA256: hash, Role: "required"}}}
	b := packProfile{ID: "second", Name: "Same name", Items: []packItem{{ID: "example", SHA256: strings.Repeat("b", 64), Role: "required"}}}
	library := emptyPackLibrary()
	library.Profiles = append(library.Profiles, a, b)
	library.Activations[root.Name()] = packActivation{Active: &a}
	revision, err := savePackLibrary(app.dir, missingPackRevision, library)
	if err != nil {
		t.Fatal(err)
	}
	if initial := inventoryHTTP(t, app, http.MethodGet, profileInventoryForm{}, "", 200); initial.Phase != "idle" {
		t.Fatalf("GET should not start a scan: %+v", initial)
	}
	inventoryHTTP(t, app, http.MethodPost, profileInventoryForm{Action: "refresh"}, "", 403)
	inventoryHTTP(t, app, http.MethodPost, profileInventoryForm{Action: "clone"}, app.csrf, 400)
	current := runInventoryHTTP(t, app, profileInventoryForm{Action: "refresh"})
	saved := make([]profileInventoryProfile, 0, 2)
	for _, p := range current.Profiles {
		if p.Source == "saved" {
			saved = append(saved, p)
		}
	}
	if current.Error != "" || current.LibraryRevision != revision || len(saved) != 2 || saved[0].ID == saved[1].ID {
		t.Fatalf("unexpected refresh: %+v", current)
	}
	if !saved[0].Active {
		saved[0], saved[1] = saved[1], saved[0]
	}
	if saved[0].Packages[0].Status != "pinned" || !saved[0].Cloneable || saved[1].Manager != "unknown" {
		t.Fatalf("saved evidence was misrepresented: %+v", saved)
	}
	compare := profileInventoryForm{Action: "compare", ID: saved[0].ID, Revision: saved[0].Revision,
		OtherID: saved[1].ID, OtherRevision: saved[1].Revision, LibraryRevision: revision}
	c := runInventoryHTTP(t, app, compare)
	if c.Error != "" || c.Plan == nil || len(c.Plan.Entries) != 1 || c.Plan.Entries[0].Status != "mismatch" {
		t.Fatalf("comparison missed a digest mismatch: %+v", c)
	}
	validate := profileInventoryForm{Action: "validate", ID: saved[0].ID, Revision: saved[0].Revision, LibraryRevision: revision}
	v := runInventoryHTTP(t, app, validate)
	if v.Error != "" || v.Plan == nil || len(v.Plan.Entries) != 1 || v.Plan.Entries[0].Status != "installed" {
		t.Fatalf("validation missed the installed DLL: %+v", v)
	}
	clone := profileInventoryForm{Action: "clone", ID: saved[0].ID, Revision: saved[0].Revision, LibraryRevision: revision, Name: "Inactive copy"}
	copyView := runInventoryHTTP(t, app, clone)
	after, newRevision, err := loadPackLibrary(app.dir)
	if err != nil || copyView.Error != "" || copyView.LibraryRevision != newRevision || len(after.Profiles) != 3 ||
		!samePackTarget(*after.Activations[root.Name()].Active, a) || after.Profiles[2].Name != clone.Name ||
		!slices.Equal(after.Profiles[2].Items, a.Items) {
		t.Fatalf("copy changed the active profile or failed to preserve pins: %+v, %+v, %v", copyView, after, err)
	}
	replay := runInventoryHTTP(t, app, clone)
	if replay.Phase != "failed" || replay.Error == "" {
		t.Fatalf("old library revision permitted another copy: %+v", replay)
	}
}

// Read real manager profiles and write only the isolated test library.
// Optional display names select a known pair without leaking them to logs.
func TestProfileInventoryLocalHTTP(t *testing.T) {
	if runtime.GOOS != "linux" || os.Getenv("PLAYER_SYNC_TEST_PROFILE_INVENTORY_LOCAL") != "1" {
		t.Skip("set PLAYER_SYNC_TEST_PROFILE_INVENTORY_LOCAL=1 for read-only Linux manager inspection")
	}
	app, err := New(Options{
		Address: "127.0.0.1:48120", Dir: t.TempDir(), Root: os.Getenv("PLAYER_SYNC_TEST_PROFILE_INVENTORY_ROOT"),
	})
	if err != nil {
		t.Fatal(err)
	}
	app.sessionParent = t.Context()
	inventory := runInventoryHTTP(t, app, profileInventoryForm{Action: "refresh"})
	if inventory.Error != "" {
		t.Fatal(inventory.Error)
	}
	leftName, rightName := os.Getenv("PLAYER_SYNC_TEST_PROFILE_INVENTORY_LEFT"), os.Getenv("PLAYER_SYNC_TEST_PROFILE_INVENTORY_RIGHT")
	var left, right profileInventoryProfile
	for _, p := range inventory.Profiles {
		if p.Source == "r2modman" && p.Cloneable && p.FileCount > 0 && (leftName == "" || p.Name == leftName) {
			left = p
			break
		}
	}
	for _, p := range inventory.Profiles {
		if p.Source == "r2modman" && p.ID != left.ID && (rightName == "" || p.Name == rightName) {
			right = p
			break
		}
	}
	if left.ID == "" || right.ID == "" {
		t.Fatal("two installed r2modman profiles including one with verifiable DLLs are required")
	}
	result := runInventoryHTTP(t, app, profileInventoryForm{Action: "compare", ID: left.ID, Revision: left.Revision,
		OtherID: right.ID, OtherRevision: right.Revision, LibraryRevision: inventory.LibraryRevision})
	if result.Plan == nil || result.Error != "" {
		t.Fatalf("could not compare installed profiles: %s", result.Error)
	}
	copyResult := runInventoryHTTP(t, app, profileInventoryForm{Action: "clone", ID: left.ID, Revision: left.Revision,
		Name: "Local inventory fixture", LibraryRevision: inventory.LibraryRevision})
	library, _, err := loadPackLibrary(app.dir)
	if copyResult.Error != "" || err != nil || len(library.Profiles) != 1 || len(library.Activations) != 0 {
		t.Fatalf("copy did not remain inactive in the isolated library: %s, %v", copyResult.Error, err)
	}
	t.Logf("Compared two installed r2modman profiles, inspected %d DLL comparison rows and saved %d inactive pins in disposable state.",
		len(result.Plan.Entries), len(library.Profiles[0].Items))
}
