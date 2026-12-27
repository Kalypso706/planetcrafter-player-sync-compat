package desktop

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"testing"
)

func preparationTestArchive(t *testing.T, names []string, data []byte) []byte {
	t.Helper()
	var output bytes.Buffer
	w := zip.NewWriter(&output)
	for _, name := range names {
		member, err := w.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := member.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestPreparationArchiveRequiresApprovedBytesAndPaths(t *testing.T) {
	dll := localArchiveTestDLL()
	file := sessionFileRecord(sessionHostDir+"Example.dll", dll)
	for _, test := range []struct {
		name  string
		paths []string
		bad   bool
		count int
	}{
		{"matching archive", []string{"BepInEx/plugins/Example/Example.dll"}, false, 1},
		{"unrelated files", []string{"Other.dll"}, false, 0},
		{"duplicate path", []string{"Example.dll", "example.dll"}, true, 0},
		{"path traversal", []string{"../Example.dll"}, true, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := preparationTestArchive(t, test.paths, dll)
			got, err := approvedPreparationArchiveFiles(t.Context(), raw, []sessionFile{file})
			if (err != nil) != test.bad || len(got) != test.count {
				t.Fatalf("got %d projected files, err=%v", len(got), err)
			}
		})
	}
	corrupt := slices.Clone(dll)
	corrupt[len(corrupt)-1] ^= 1
	raw := preparationTestArchive(t, []string{"Example.dll"}, corrupt)
	got, err := approvedPreparationArchiveFiles(t.Context(), raw, []sessionFile{file})
	if err != nil || len(got) != 0 {
		t.Fatalf("archive member of same size with different hash was accepted: %v", err)
	}
}

func TestPreparationUsesPinnedGitHubVersionAndTreatsLatestAsAdvisory(t *testing.T) {
	dll := localArchiveTestDLL()
	file := sessionFileRecord(sessionHostDir+"Example.dll", dll)
	raw := preparationTestArchive(t, []string{"Example.dll"}, dll)
	const releaseURL = "https://github.com/exampleowner/planetcrafter-mod/releases/download/v1.0.0/Example.zip"
	release := githubDependencyRelease{Tag: "v1.0.0", Assets: []githubDependencyAsset{{
		Name: "Example.zip", State: "uploaded", URL: releaseURL, Size: int64(len(raw)), Digest: "sha256:" + syncDigest(raw),
	}}}
	stale := false
	sources := dependencySources{transport: dependencyTransportFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://api.github.com/repos/exampleowner/planetcrafter-mod/releases/latest":
			return dependencyResponse(`{"tag_name":"v2.0.0"}`), nil
		case "https://api.github.com/repos/exampleowner/planetcrafter-mod/releases/tags/v1.0.0":
			data, _ := json.Marshal(release)
			return dependencyResponse(string(data)), nil
		case releaseURL:
			copyRaw := slices.Clone(raw)
			if stale {
				copyRaw[len(copyRaw)-1] ^= 1
			}
			return dependencyResponse(string(copyRaw)), nil
		default:
			return nil, fmt.Errorf("unexpected request to %s", req.URL.Host)
		}
	})}
	pkg := preparationPackage{ID: "example", Version: "1.0.0", Source: "https://github.com/exampleowner/planetcrafter-mod"}
	result := projectPreparationArchive(t.Context(), sources, pkg, []sessionFile{file}, true)
	if result.status != "published" || result.latest != "2.0.0" || !bytes.Equal(result.files[file.SHA256], dll) {
		t.Fatalf("expected locked package download with advisory latest version, got %s %s", result.status, result.latest)
	}
	stale = true
	result = projectPreparationArchive(t.Context(), sources, pkg, []sessionFile{file}, false)
	if result.status != "unavailable" || len(result.files) != 0 {
		t.Fatal("the archive digest pin did not reject changed release bytes")
	}
}

func TestPreparationThunderstoreCanVerifyPublishedPackageWithoutArchiveSize(t *testing.T) {
	dll := localArchiveTestDLL()
	file := sessionFileRecord(sessionHostDir+"Example.dll", dll)
	raw := preparationTestArchive(t, []string{"BepInEx/plugins/Example.dll"}, dll)
	const download = "https://thunderstore.io/package/download/ExampleOwner/Example/1.2.3/"
	sources := dependencySources{transport: dependencyTransportFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case "https://thunderstore.io/api/experimental/package/ExampleOwner/Example/":
			return dependencyResponse(`{"latest":{"version_number":"1.4.0"}}`), nil
		case "https://thunderstore.io/api/experimental/package/ExampleOwner/Example/1.2.3/":
			return dependencyResponse(`{"version_number":"1.2.3","download_url":"` + download + `"}`), nil
		case download:
			return dependencyResponse(string(raw)), nil
		default:
			return nil, fmt.Errorf("unexpected request to %s", req.URL.Host)
		}
	})}
	pkg := preparationPackage{ID: "example", Version: "1.2.3", Source: "https://thunderstore.io/c/the-planet-crafter/p/ExampleOwner/Example/"}
	result := projectPreparationArchive(t.Context(), sources, pkg, []sessionFile{file}, true)
	if result.status != "published" || result.latest != "1.4.0" || !bytes.Equal(result.files[file.SHA256], dll) {
		t.Fatalf("expected locked package download with advisory latest version, got %s %s", result.status, result.latest)
	}
}

func TestPreparationNexusRequiresAuthorizationAndIgnoresUntrustedRedirects(t *testing.T) {
	sources := dependencySources{transport: dependencyTransportFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("a Nexus request was made without configured authorization")
		return nil, nil
	})}
	pkg := preparationPackage{ID: "example", Version: "1.2.3", Source: "https://www.nexusmods.com/planetcrafter/mods/300"}
	files := []sessionFile{sessionFileRecord(sessionHostDir+"Example.dll", localArchiveTestDLL())}
	if result := projectPreparationArchive(t.Context(), sources, pkg, files, true); result.status != "unavailable" || len(result.files) != 0 {
		t.Fatal("an unavailable provider was treated as published")
	}
	locations := map[string]string{
		"@github":       "https://release-assets.githubusercontent.com.untrusted.invalid/download",
		"@nexus":        "https://files.nexusmods.com:443/download",
		"@thunderstore": "https://user@gcdn.thunderstore.io/download",
	}
	for provider, raw := range locations {
		location, _ := url.Parse(raw)
		if preparationArchiveRedirect(provider, location) {
			t.Fatalf("%s would follow an untrusted redirect", provider)
		}
	}
}

func TestPreparationR2ReadsExactFilesFromAnInactiveCachedPackage(t *testing.T) {
	base := temporaryRoot(t)
	prefix := "ThePlanetCrafter/"
	profile := prefix + "profiles/Guest/"
	fileInF7Fixture(t, base, profile+"mods.yml", `- manifestVersion: 1
  name: Example-Other
  enabled: true
  installMode: managed
  onlineSource: true
  versionNumber:
    major: 1
    minor: 0
    patch: 0
`)
	fileInF7Fixture(t, base, profile+"_state/installation_state.yml", "currentState: []\n")
	fileInF7Fixture(t, base, profile+"BepInEx/config/fixture.cfg", "local test")
	cache := prefix + "cache/Example-Target/1.2.3/"
	fileInF7Fixture(t, base, cache+"manifest.json", `{"name":"Target","version_number":"1.2.3"}`)
	dll := localArchiveTestDLL()
	fileInF7Fixture(t, base, cache+"BepInEx/plugins/Example.dll", string(dll))
	dllFile := sessionFileRecord(sessionHostDir+"Example.dll", dll)
	pkg := preparationPackage{
		ID: "example-target", CacheName: "Example-Target", Version: "1.2.3",
		Status: "local", Digests: []string{dllFile.SHA256},
	}
	root := filepath.Join(base.Name(), filepath.FromSlash(profile+"BepInEx"))
	got := preparationManagerFiles(t.Context(), root, "r2modman", []preparationPackage{pkg}, map[string]sessionFile{dllFile.SHA256: dllFile}, nil)
	if !bytes.Equal(got[dllFile.SHA256], dll) {
		t.Fatal("the required cached bytes were not found")
	}
}
