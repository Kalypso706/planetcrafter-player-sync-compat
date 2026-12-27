package desktop

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

type dependencyTransportFunc func(*http.Request) (*http.Response, error)

func (f dependencyTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func dependencyResponse(body string) *http.Response {
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

func bepInExTestRelease(version, data string) githubDependencyRelease {
	name, location := bepInExAsset(version)
	return githubDependencyRelease{
		Tag: "v" + version,
		Assets: []githubDependencyAsset{{
			Name: name, URL: location, State: "uploaded",
			Digest: "sha256:" + setupDigest([]byte(data)), Size: int64(len(data)),
		}},
	}
}

func TestDependencyBepInExLatestCompatiblePackage(t *testing.T) {
	const data = "verified package bytes"
	latest := bepInExTestRelease("5.4.23.10", data)
	prerelease := bepInExTestRelease("5.4.24", "prerelease")
	prerelease.Prerelease = true
	newMajor := bepInExTestRelease("6.0.0", "new major")
	older := bepInExTestRelease("5.4.23.6", "older")
	first, _ := json.Marshal([]githubDependencyRelease{newMajor, older, prerelease})
	second, _ := json.Marshal([]githubDependencyRelease{latest})
	_, asset := bepInExAsset("5.4.23.10")
	corrupt := false
	source := dependencySources{transport: dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case bepInExReleaseAPI + "?per_page=100&page=1":
			resp := dependencyResponse(string(first))
			resp.Header.Set("Link", `<https://untrusted.invalid/ignored>; rel="next"`)
			return resp, nil
		case bepInExReleaseAPI + "?per_page=100&page=2":
			return dependencyResponse(string(second)), nil
		case asset:
			if corrupt {
				return dependencyResponse(strings.Repeat("x", len(data))), nil
			}
			return dependencyResponse(data), nil
		default:
			t.Fatalf("unexpected request %s", r.URL.Host)
			return nil, errors.New("unexpected request")
		}
	})}
	release, err := source.Resolve(t.Context(), dependencyBepInEx)
	if err != nil || release.Version != "5.4.23.10" {
		t.Fatalf("resolved unexpected BepInEx version %+v, %v", release, err)
	}
	got, err := source.Download(t.Context(), release)
	if err != nil || string(got) != data {
		t.Fatalf("verified download failed %v", err)
	}
	corrupt = true
	if _, err := source.Download(t.Context(), release); err == nil {
		t.Fatal("download accepted bytes of the expected size with a different hash")
	}
	release.URL += "?untrusted=1"
	if _, err := source.Download(t.Context(), release); err == nil {
		t.Fatal("download accepted a modified release location")
	}
}

func TestDependencyBepInExRejectsUnverifiedNewestRelease(t *testing.T) {
	latest := bepInExTestRelease("5.4.23.10", "newest")
	latest.Assets[0].Digest = ""
	older := bepInExTestRelease("5.4.23.6", "older")
	body, _ := json.Marshal([]githubDependencyRelease{older, latest})
	source := dependencySources{transport: dependencyTransportFunc(func(*http.Request) (*http.Response, error) {
		return dependencyResponse(string(body)), nil
	})}
	release, err := source.Resolve(t.Context(), dependencyBepInEx)
	if release.ID != "" || !errors.Is(err, errDependencyMetadataUnavailable) {
		t.Fatalf("resolved an older release after newest verification failed %+v, %v", release, err)
	}
}

func TestDependencyAssetRedirectScope(t *testing.T) {
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://release-assets.githubusercontent.com/asset?transient=1", true},
		{"https://objects.githubusercontent.com/asset", true},
		{"http://release-assets.githubusercontent.com/asset", false},
		{"https://release-assets.githubusercontent.com.attacker.invalid/asset", false},
		{"https://release-assets.githubusercontent.com:443/asset", false},
		{"https://user@release-assets.githubusercontent.com/asset", false},
	} {
		location, err := url.Parse(tc.url)
		if err != nil {
			t.Fatal(err)
		}
		if got := validDependencyAssetURL(location); got != tc.want {
			t.Errorf("redirect %s allowed=%t, want %t", location.Host, got, tc.want)
		}
	}
}

func TestDependencyModConfMenuWithoutAuthorizedPackage(t *testing.T) {
	source := dependencySources{downloads: t.TempDir()}
	release, err := source.Resolve(t.Context(), dependencyModConfMenu)
	if release.ID != "" || !errors.Is(err, errDependencyAuthorization) {
		t.Fatalf("reported an available package without a verified source %+v, %v", release, err)
	}
}

func TestDependencyAuthorizedMenuReleaseAndArchive(t *testing.T) {
	const apiKey = "test-only-nexus-api-key"
	const cdn = "https://files.nexus-cdn.com/archive?transient=test-only"
	const archive = "approved test bytes"
	source := dependencySources{
		downloads: t.TempDir(), nexusKey: apiKey,
		transport: dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
			switch r.URL.String() {
			case nexusMenuFilesAPI + ".json":
				if r.Header.Get("apikey") != apiKey {
					t.Fatal("authenticated metadata request omitted credential")
				}
				return dependencyResponse(`{"files":[
					{"file_id":100,"category_name":"MAIN","version":"1","uploaded_timestamp":1},
					{"file_id":105,"category_name":"MAIN","version":"5","uploaded_timestamp":5,"size_in_bytes":13762541},
					{"file_id":110,"category_name":"OPTIONAL","version":"10","uploaded_timestamp":10}
				]}`), nil
			case nexusMenuFilesAPI + "/105/download_link.json":
				if r.Header.Get("apikey") != apiKey {
					t.Fatal("authorized link request omitted credential")
				}
				return dependencyResponse(`[{"URI":"https://files.nexus-cdn.com.attacker.invalid/archive"},{"URI":"` + cdn + `"}]`), nil
			case cdn:
				if r.Header.Get("apikey") != "" {
					t.Fatal("private API credential sent to download host")
				}
				return dependencyResponse(archive), nil
			default:
				t.Fatalf("unexpected request to %s", r.URL.Host)
				return nil, errors.New("unexpected request")
			}
		}),
	}
	release, err := source.Resolve(t.Context(), dependencyModConfMenu)
	if err != nil || release.nexusFileID != 105 || release.Version != "5" ||
		release.URL != "" || release.SHA256 != menuArchiveSHA256V5 {
		t.Fatalf("failed to resolve approved version 5: %v", err)
	}
	if _, err := source.Download(t.Context(), release); err == nil {
		t.Fatal("authenticated download accepted an archive outside the catalog hash")
	}
	release.Size, release.SHA256 = int64(len(archive)), setupDigest([]byte(archive))
	data, err := source.downloadNexusMenu(t.Context(), release)
	if err != nil || string(data) != archive {
		t.Fatalf("authorized archive fixtures did not verify: %v", err)
	}
}

func TestDependencyNexusNewReleaseNeedsReview(t *testing.T) {
	source := dependencySources{
		downloads: t.TempDir(), nexusKey: "test-only-nexus-api-key",
		transport: dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.String() != nexusMenuFilesAPI+".json" {
				t.Fatal("unreviewed release made a download request")
			}
			return dependencyResponse(`{"files":[
				{"file_id":105,"category_name":"MAIN","version":"5","uploaded_timestamp":5},
				{"file_id":108,"category_name":"UPDATE","version":"8","uploaded_timestamp":8}
			]}`), nil
		}),
	}
	release, err := source.Resolve(t.Context(), dependencyModConfMenu)
	if release.ID != "" || !errors.Is(err, errDependencyReview) || !strings.Contains(err.Error(), "version 8") {
		t.Fatalf("new release did not report catalog review: %v", err)
	}
}

func TestDependencyNexusAuthorizationFailureIsReported(t *testing.T) {
	source := dependencySources{
		downloads: t.TempDir(), nexusKey: "test-only-nexus-api-key",
		transport: dependencyTransportFunc(func(*http.Request) (*http.Response, error) {
			resp := dependencyResponse("denied")
			resp.StatusCode = http.StatusForbidden
			return resp, nil
		}),
	}
	release, err := source.Resolve(t.Context(), dependencyModConfMenu)
	if release.ID != "" || !errors.Is(err, errDependencyAuthorization) {
		t.Fatalf("provider refusal did not report missing permission: %v", err)
	}
}
