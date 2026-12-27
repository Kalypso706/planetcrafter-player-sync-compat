package desktop

import (
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const architectPage = "https://www.nexusmods.com/planetcrafter/mods/197"

func TestCanonicalPackSource(t *testing.T) {
	cases := []struct {
		input, id, ref string
	}{
		{architectPage, "@nexus:197", architectPage},
		{" https://nexusmods.com/planetcrafter/mods/197/?tab=files ", "@nexus:197", architectPage},
		{"https://thunderstore.io/c/the-planet-crafter/p/Example/Example_Pack", "@thunderstore:example/example_pack",
			"https://thunderstore.io/c/the-planet-crafter/p/Example/Example_Pack/"},
		{"https://github.com/Example/PlanetCrafter/releases/tag/V1.0", "@github:example/planetcrafter",
			"https://github.com/example/planetcrafter/releases/tag/V1.0"},
	}
	for _, tc := range cases {
		t.Run(tc.id+" "+tc.input, func(t *testing.T) {
			id, ref, err := canonicalPackSource(tc.input)
			if err != nil || id != tc.id || ref != tc.ref {
				t.Fatalf("unexpected source identity: %q %q, %v", id, ref, err)
			}
		})
	}
	for _, invalid := range []string{
		"http://www.nexusmods.com/planetcrafter/mods/197",
		"https://www.nexusmods.com.example.test/planetcrafter/mods/197",
		"https://user@www.nexusmods.com/planetcrafter/mods/197",
		"https://www.nexusmods.com:443/planetcrafter/mods/197",
		"https://www.nexusmods.com/skyrim/mods/197",
		"https://www.nexusmods.com/planetcrafter/mods/%31%39%37",
		architectPage + "#section",
		architectPage + "?unknown=info",
		"https://thunderstore.io/c/riskofrain2/p/Example/Pack/",
		"https://github.com/example/project/releases/download/v1/binary.zip",
		"https://github.com/example/../releases",
		"https://github.com/example/project%2Freleases",
	} {
		t.Run(invalid, func(t *testing.T) {
			if _, _, err := canonicalPackSource(invalid); err == nil {
				t.Fatal("accepted an invalid source URL")
			}
		})
	}
	if _, err := newPackSourceItem(architectPage, "name@example.test"); err == nil {
		t.Fatal("accepted an email address as a mod name")
	}
}

func TestPackCodeSourceReferencesPreserveRolesAndExactBuilds(t *testing.T) {
	architect, err := newPackSourceItem(architectPage, "Architect")
	if err != nil {
		t.Fatal(err)
	}
	architect.Role = "host-only"
	pinned := packItem{ID: "another", Version: "1.0", SHA256: strings.Repeat("a", 64), Role: "optional",
		SourceRef: "https://github.com/example/another/releases/tag/v1.0", Label: "Another mod"}
	local := packItem{ID: "example", SHA256: strings.Repeat("d", 64), Role: "required"}
	want := []packItem{architect, pinned, local}
	code, err := encodePackCode([]packItem{local, pinned, architect})
	if err != nil || !strings.HasPrefix(code, packSourcePrefix) {
		t.Fatalf("expected a source-aware code, got error %v", err)
	}
	got, err := decodePackCode(code)
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("source-aware code changed items: %+v (%v)", got, err)
	}
	legacyPrefix := strings.Replace(code, packSourcePrefix, packRolePrefix, 1)
	if _, err := decodePackCode(legacyPrefix); err == nil {
		t.Fatal("a legacy code accepted source metadata")
	}
	bad := []packItem{architect, architect, architect, architect}
	bad[0].ID = "placeholder"
	bad[1].Version = "1.0"
	bad[2].SHA256 = local.SHA256
	bad[3].SourceRef += "?tab=files"
	for _, invalid := range bad {
		if _, err := encodePackCode([]packItem{invalid}); err == nil {
			t.Fatalf("encoded an invalid source item: %+v", invalid)
		}
	}
	pinned.ID = "other"
	pinned.SourceRef = architectPage
	if _, err := encodePackCode([]packItem{architect, pinned}); err == nil {
		t.Fatal("encoded two entries for the same source listing")
	}
	duplicateField := `[{"id":"@nexus:197","version":"","sha256":"","role":"required","source_ref":"` + architectPage +
		`","source_ref":"` + architectPage + `","label":"Architect"}]`
	malformed := strings.Replace(modpackCodeFixture(t, duplicateField), modpackPrefix, packSourcePrefix, 1)
	if _, err := decodePackCode(malformed); err == nil {
		t.Fatal("accepted a duplicate source field")
	}
}

func TestModPackSourceReviewAndPortableFile(t *testing.T) {
	downloadHome := t.TempDir()
	t.Setenv("HOME", downloadHome)
	t.Setenv("USERPROFILE", downloadHome)
	app, err := New(Options{Dir: t.TempDir(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	f := packProfileFixture{app: app}
	initial := f.request(t, http.MethodGet, packProfileForm{}, "", http.StatusOK)
	review := packProfileForm{Action: "source", Revision: initial.Revision, SourceRef: architectPage + "?tab=files", Label: "Architect"}
	f.request(t, http.MethodPost, review, "", http.StatusForbidden)
	preview := f.post(t, review, http.StatusOK)
	if preview.Items == nil || len(*preview.Items) != 1 || preview.Revision != initial.Revision || len(preview.Profiles) != 0 {
		t.Fatalf("source preview should leave the library unchanged: %+v", preview)
	}
	item := (*preview.Items)[0]
	if item.ID != "@nexus:197" || item.SourceRef != architectPage || item.Label != "Architect" ||
		item.Role != "required" || item.SHA256 != "" || item.Version != "" {
		t.Fatalf("unexpected source preview: %+v", item)
	}
	saved := f.post(t, packProfileForm{Action: "save", Revision: initial.Revision, Name: "Local Profile",
		Items: []packItem{item}}, http.StatusOK)
	mixed := []packItem{item, {ID: "example", SHA256: strings.Repeat("d", 64), Role: "optional"}}
	for _, items := range [][]packItem{{item}, mixed} {
		file := f.post(t, packProfileForm{Action: "file", Revision: saved.Revision, Items: items}, http.StatusOK)
		if filepath.Dir(file.Path) != filepath.Join(downloadHome, filepath.FromSlash(exportFolder)) ||
			filepath.Ext(file.Path) != ".pcmodpack" || file.Revision != saved.Revision {
			t.Fatalf("unexpected portable file result: %+v", file)
		}
		data, err := os.ReadFile(file.Path)
		if err != nil || !strings.HasPrefix(string(data), packSourcePrefix) {
			t.Fatalf("could not read a source-aware portable file: %v", err)
		}
		restored := f.post(t, packProfileForm{Action: "import", Revision: saved.Revision, Code: string(data)}, http.StatusOK)
		if restored.Items == nil || !slices.Equal(*restored.Items, items) || restored.Revision != saved.Revision {
			t.Fatalf("portable file changed the reviewed list or saved state: %+v", restored)
		}
	}
}
