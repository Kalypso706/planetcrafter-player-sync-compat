package desktop

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

const assistantDraftRemoveFixture = "remove on the reviewed copy"

func assistantDraftFixture(t *testing.T) (*App, string, string, map[string]string) {
	t.Helper()
	root := temporaryRoot(t)
	app, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	app.config.Assistant = true
	app.config.Managers[app.config.Root] = "manual"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	optional := []byte("deployed optional example")
	for name, data := range map[string][]byte{
		"plugins/Additional.dll": optional,
		"plugins/Remove.dll":     []byte(assistantDraftRemoveFixture),
	} {
		if err := root.WriteFile(name, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	active := packProfile{ID: "active", Name: "Current ModPack", Items: []packItem{
		{ID: "core", Role: "required", SHA256: strings.Repeat("a", 64)},
		{ID: "modconfmenu", Role: "optional", SHA256: strings.Repeat("b", 64)},
		{ID: "remove", Role: "required", SHA256: setupDigest([]byte(assistantDraftRemoveFixture))},
	}}
	previous := packProfile{ID: "previous", Name: "Previous ModPack", Items: []packItem{}}
	library := emptyPackLibrary()
	library.Profiles = append(library.Profiles, active)
	library.Activations[root.Name()] = packActivation{Active: &active, Previous: &previous}
	revision, err := savePackLibrary(app.dir, missingPackRevision, library)
	if err != nil {
		t.Fatal(err)
	}
	return app, root.Name(), revision, map[string]string{"additional": setupDigest(optional)}
}

func TestAssistantDraftSavesInactiveCopy(t *testing.T) {
	app, root, revision, reviewed := assistantDraftFixture(t)
	before, _, err := loadPackLibrary(app.dir)
	if err != nil {
		t.Fatal(err)
	}
	message, err := app.assistantDraft(t.Context(), root, "manual", revision, "New ModPack",
		[]string{"additional"}, []string{"remove"}, reviewed)
	if err != nil || !strings.Contains(message, "inactive") {
		t.Fatalf("could not save inactive copy: %q %v", message, err)
	}
	after, version, err := loadPackLibrary(app.dir)
	if err != nil || version == revision || len(after.Profiles) != 2 {
		t.Fatalf("copy not persisted: %+v %v", after.Profiles, err)
	}
	if !samePackTarget(after.Profiles[0], before.Profiles[0]) {
		t.Fatal("draft changed the source profile")
	}
	saved := after.Profiles[1]
	expected := append([]packItem{{ID: "additional", Role: "optional", SHA256: reviewed["additional"]}}, before.Profiles[0].Items[:2]...)
	if saved.ID == "" || saved.ID == before.Profiles[0].ID || saved.Name != "New ModPack" || !slices.Equal(saved.Items, expected) {
		t.Fatalf("unexpected copy: %+v", saved)
	}
	current, starting := after.Activations[root], before.Activations[root]
	if !samePackTarget(*current.Active, *starting.Active) || !samePackTarget(*current.Previous, *starting.Previous) {
		t.Fatal("draft changed the active or previous ModPack")
	}
	inventory, err := scanModpack(root, nil)
	if err != nil || inventory.files["additional"].digest != reviewed["additional"] ||
		inventory.files["remove"].digest != setupDigest([]byte(assistantDraftRemoveFixture)) {
		t.Fatal("draft modified the deployed DLLs")
	}
	if got := app.counters["Assistant ModPack drafts saved"]; got != 1 {
		t.Fatalf("draft success count = %d", got)
	}
}

func TestAssistantDraftSummarizesKnownDependencies(t *testing.T) {
	message := assistantDraftSummary([]packItem{{ID: modpackID(bridgeDLL), Role: "required", SHA256: strings.Repeat("a", 64)}})
	if !strings.Contains(message, "Validate its dependencies and launch") || !strings.Contains(message, "requires ModConfMenu") {
		t.Fatalf("draft should mention both validation and the known missing dependency: %q", message)
	}
}

func TestAssistantDraftRejectsInvalidChanges(t *testing.T) {
	for _, tc := range []struct {
		name             string
		include, exclude []string
	}{
		{name: "infrastructure", exclude: []string{"modconfmenu"}},
		{name: "no-op include", include: []string{"core"}},
		{name: "missing evidence", include: []string{"unknown"}},
		{name: "missing active entry", exclude: []string{"unknown"}},
		{name: "path", include: []string{"../additional"}},
		{name: "duplicate", include: []string{"additional", "additional"}},
		{name: "contradictory", include: []string{"additional"}, exclude: []string{"additional"}},
		{name: "no changes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			app, root, revision, reviewed := assistantDraftFixture(t)
			if _, err := app.assistantDraft(t.Context(), root, "manual", revision, "New ModPack", tc.include, tc.exclude, reviewed); err == nil {
				t.Fatal("invalid draft was accepted")
			}
			after, version, err := loadPackLibrary(app.dir)
			if err != nil || version != revision || len(after.Profiles) != 1 || app.counters["Assistant ModPack drafts refused"] != 1 {
				t.Fatalf("refused draft changed state or missed audit: %+v %v", after.Profiles, err)
			}
		})
	}
}

func TestAssistantDraftRequiresFreshReview(t *testing.T) {
	app, root, revision, reviewed := assistantDraftFixture(t)
	apply := func(ctx context.Context, rev string) error {
		_, err := app.assistantDraft(ctx, root, "manual", rev, "New ModPack", []string{"additional"}, nil, reviewed)
		return err
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := apply(ctx, revision); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled draft was accepted: %v", err)
	}
	if err := apply(t.Context(), strings.Repeat("c", 64)); !errors.Is(err, errPackLibraryChanged) {
		t.Fatalf("stale draft was accepted: %v", err)
	}
	app.config.Assistant = false
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context(), revision); err == nil {
		t.Fatal("draft was accepted after reviewing consent was disabled")
	}
	app.config.Assistant = true
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	deployment, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer deployment.Close()
	if err := deployment.WriteFile("plugins/Additional.dll", []byte("changed after review"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := apply(t.Context(), revision); err == nil {
		t.Fatal("draft pinned a deployed DLL that differed from review")
	}
	after, version, err := loadPackLibrary(app.dir)
	if err != nil || version != revision || len(after.Profiles) != 1 {
		t.Fatalf("stale review modified the library: %+v %v", after.Profiles, err)
	}
}

func TestAssistantDraftRejectsDuplicateDeploymentsAndNames(t *testing.T) {
	app, root, revision, reviewed := assistantDraftFixture(t)
	if _, err := app.assistantDraft(t.Context(), root, "manual", revision, "current MODPACK", nil, []string{"remove"}, reviewed); err == nil {
		t.Fatal("draft accepted a name already in use")
	}
	deployment, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}
	defer deployment.Close()
	if err := deployment.Mkdir("plugins/duplicate", 0700); err != nil {
		t.Fatal(err)
	}
	if err := deployment.WriteFile("plugins/duplicate/Additional.dll", []byte("deployed optional example"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := app.assistantDraft(t.Context(), root, "manual", revision, "New ModPack", []string{"additional"}, nil, reviewed); err == nil {
		t.Fatal("draft accepted two copies of the included DLL")
	}
	after, version, err := loadPackLibrary(app.dir)
	if err != nil || version != revision || len(after.Profiles) != 1 {
		t.Fatalf("refused draft modified the library: %+v %v", after.Profiles, err)
	}
}
