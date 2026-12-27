package desktop

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/assistant"
)

func TestAssistantInventoryMissingSelectionIsNotEnabled(t *testing.T) {
	p := profileInventoryProfile{Source: "vortex", Status: "incomplete", Packages: []profileInventoryPackage{
		{ID: "missing", Status: "missing"}, {ID: "other", Disabled: true},
	}}
	for _, selected := range []bool{false, true} {
		row := assistantInventoryRow(p, "source-1", selected)
		if row.PackageCount != 1 || row.DisabledPackageCount != 1 || row.MissingSelections != 1 || len(row.Packages) != 0 {
			t.Fatalf("missing selection counted as enabled: %+v", row)
		}
	}
}

func TestAssistantInventoryPackageEvidence(t *testing.T) {
	p := profileInventoryProfile{
		ID: "private-id", Name: "A private name", Manager: "vortex", Source: "vortex", Status: "ready", Evidence: "deployed", Cloneable: true,
		Packages: []profileInventoryPackage{
			{ID: "Nexus package title é", FileID: "PreferThisDLL", SHA256: strings.Repeat("a", 64)},
			{ID: "Namespace-CamelCase"},
			{ID: "無名"},
			{ID: "Public Mod Package", FileID: "354126", Disabled: true},
			{ID: "a\\private\\path"},
		},
	}
	row := assistantInventoryRow(p, "source-1", true)
	if !slices.Equal(row.Packages, []string{"namespace-camelcase", "package-3", "package-5", "preferthisdll"}) ||
		!slices.Equal(row.DisabledPackages, []string{"public-mod-package"}) ||
		row.DisabledPackageCount != 1 || row.PackageCount != 5 || !row.Cloneable {
		t.Fatalf("unexpected selected evidence: %+v", row)
	}
	summary := assistantInventoryRow(p, "source-1", false)
	if len(summary.Packages) != 0 || len(summary.DisabledPackages) != 0 || summary.Cloneable ||
		summary.DisabledPackageCount != 1 || summary.PackageCount != 5 {
		t.Fatalf("unselected summary disclosed detail or lost counts: %+v", summary)
	}
	raw, err := json.Marshal(row)
	if err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"private-id", "private name", "private/path", p.Packages[0].SHA256} {
		if strings.Contains(string(raw), private) {
			t.Fatalf("selected evidence exposed private information: %s", raw)
		}
	}
}

func TestAssistantInventoryComparisonUsesVerifiedFileCounts(t *testing.T) {
	plan := &packPlan{Entries: []packPlanEntry{
		{modpackEntry: modpackEntry{ID: "same", Status: "installed", SHA256: "a", InstalledSHA256: "a"}},
		{modpackEntry: modpackEntry{ID: "missing", Status: "missing", SHA256: "b"}},
		{modpackEntry: modpackEntry{ID: "different", Status: "mismatch", SHA256: "c", InstalledSHA256: "d"}},
		{modpackEntry: modpackEntry{ID: "extra", Status: "extra", InstalledSHA256: "d"}},
		{modpackEntry: modpackEntry{ID: "unknown", Status: "unmapped"}},
		{modpackEntry: modpackEntry{ID: "ambiguous", Status: "missing"}},
	}}
	comparison := assistantInventoryComparison(plan, assistant.InventoryProfile{Ref: "source-1", Status: "ready"},
		assistant.InventoryProfile{Ref: "source-2", Status: "ready"})
	if comparison.Matching != 1 || comparison.Missing != 1 || comparison.Extra != 1 ||
		comparison.Different != 1 || comparison.Unresolved != 2 || comparison.Complete ||
		!slices.Equal(comparison.MissingIDs, []string{"missing"}) || !slices.Equal(comparison.ExtraIDs, []string{"extra"}) {
		t.Fatalf("unexpected file comparison: %+v", comparison)
	}
}

func TestAssistantInventoryPairAndApprovedClone(t *testing.T) {
	app, root, revision, _ := assistantDraftFixture(t)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("APPDATA", t.TempDir())
	app.sessionParent = t.Context()
	library, _, err := loadPackLibrary(app.dir)
	if err != nil {
		t.Fatal(err)
	}
	other := packProfile{ID: "other", Name: "Private alternate profile", Items: []packItem{
		{ID: "onlyright", SHA256: strings.Repeat("c", 64), Role: "required"},
	}}
	library.Profiles = append(library.Profiles, other)
	if _, err := savePackLibrary(app.dir, revision, library); err != nil {
		t.Fatal(err)
	}
	calls := make(chan assistant.Request, 2)
	service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req assistant.Request
		if json.NewDecoder(r.Body).Decode(&req) != nil {
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		calls <- req
		writeJSON(w, http.StatusOK, assistant.Response{
			Answer: "I can save a local clone.", Action: assistant.ActionCloneProfile, Clone: &assistant.Clone{Ref: "source-2"},
		})
	}))
	t.Cleanup(service.Close)
	t.Setenv("PLAYER_SYNC_ASSISTANT_DEV_ORIGIN", service.URL)
	if _, err := app.startProfileInventory(profileInventoryForm{Action: "refresh"}); err != nil {
		t.Fatal(err)
	}
	var view profileInventoryView
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		view = app.profileInventorySnapshot()
		if !view.Busy {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	find := func(name string) profileInventoryProfile {
		t.Helper()
		for _, p := range view.Profiles {
			if p.Name == name {
				return p
			}
		}
		t.Fatalf("inventory did not return %q: %+v", name, view)
		return profileInventoryProfile{}
	}
	left, right := find("Current ModPack"), find(other.Name)
	body, err := json.Marshal(struct {
		Question  string                      `json:"question"`
		Inventory assistantInventorySelection `json:"inventory"`
	}{"Compare these and propose a copy of the second.", assistantInventorySelection{left.ID, left.Revision, right.ID, right.Revision}})
	if err != nil {
		t.Fatal(err)
	}
	assistantCall(t, app, http.MethodPost, assistant.Path, string(body), app.csrf, http.StatusAccepted)
	reply := waitAssistantTurn(t, app, assistant.Path, "")
	if reply.Action != assistant.ActionCloneProfile || reply.Clone == nil || reply.Clone.Name != other.Name || reply.Error != "" {
		t.Fatalf("unexpected clone proposal: %+v", reply)
	}
	request := <-calls
	c := request.Evidence.InventoryComparison
	if c == nil || c.Left != "source-1" || c.Right != "source-2" || c.Missing != 3 || c.Extra != 1 ||
		request.Evidence.Inventory[0].Validation == "" || request.Evidence.Inventory[1].Validation == "" {
		t.Fatalf("did not send reviewed source pair: %+v", request.Evidence)
	}
	wire, _ := json.Marshal(request)
	for _, local := range []string{other.Name, left.ID, right.ID, right.Packages[0].SHA256, root} {
		if strings.Contains(string(wire), local) {
			t.Fatalf("assistant request disclosed local source metadata: %s", wire)
		}
	}
	approval := `{"apply":"clone_profile","proposal":"` + reply.Proposal + `","name":"Approved clone"}`
	assistantCall(t, app, http.MethodPost, assistant.Path, approval, app.csrf, http.StatusAccepted)
	reply = waitAssistantTurn(t, app, assistant.Path, "")
	saved, revision, err := loadPackLibrary(app.dir)
	if err != nil || reply.Error != "" || len(saved.Profiles) != 3 || saved.Profiles[2].Name != "Approved clone" ||
		!slices.Equal(saved.Profiles[2].Items, other.Items) || saved.Activations[root].Active.ID != "active" {
		t.Fatalf("approved clone failed or changed the active profile: %+v %+v %v", reply, saved, err)
	}
	assistantCall(t, app, http.MethodPost, assistant.Path, approval, app.csrf, http.StatusConflict)

	assistantCall(t, app, http.MethodPost, assistant.Path, string(body), app.csrf, http.StatusAccepted)
	reply = waitAssistantTurn(t, app, assistant.Path, "")
	if reply.Action != assistant.ActionCloneProfile || reply.Proposal == "" {
		t.Fatalf("missing second clone proposal: %+v", reply)
	}
	<-calls
	saved.Profiles[1].Items[0].SHA256 = strings.Repeat("d", 64)
	newRevision, err := savePackLibrary(app.dir, revision, saved)
	if err != nil {
		t.Fatal(err)
	}
	staleApproval := `{"apply":"clone_profile","proposal":"` + reply.Proposal + `","name":"Stale copy"}`
	assistantCall(t, app, http.MethodPost, assistant.Path, staleApproval, app.csrf, http.StatusAccepted)
	reply = waitAssistantTurn(t, app, assistant.Path, "")
	after, gotRevision, err := loadPackLibrary(app.dir)
	if err != nil || reply.Error == "" || len(after.Profiles) != 3 || gotRevision != newRevision {
		t.Fatalf("stale approval changed the reviewed profile library: %+v %+v %v", reply, after, err)
	}
}
