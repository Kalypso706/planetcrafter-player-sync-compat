package desktop

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestGuestPackageRecoverySurvivesFailedSteamInvitation(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	a, _ := newGuestSessionFixture(t, "guest")
	a.mu.Lock()
	s, err := a.allocateSteamInviteLocked("guest", "syncing", "", time.Now())
	a.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	req := &guestPackageRequirementsError{Requirements: []guestPackageRequirement{
		newGuestPackageRequirement(sessionFieldTerminal, "missing", nil),
		newGuestPackageRequirement(sessionWarningSounds, "incomplete", nil),
	}}
	a.completeGuestSession(s, fmt.Errorf("verify packages: %w", req))
	a.mu.Lock()
	initial := a.guestSessionViewLocked(false)
	a.mu.Unlock()
	if initial.Phase != "failed" || s.ctx.Err() == nil || initial.PackageRecovery == nil || len(initial.PackageRecovery.Rows) != 2 {
		t.Fatalf("failed invitation did not retain both recovery requirements: %+v", initial)
	}

	post := func(route string, body any, credential string, want int) *httptest.ResponseRecorder {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "http://"+a.address+route, bytes.NewReader(data))
		request.Header.Set("Origin", "http://"+a.address)
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("X-CSRF-Token", credential)
		response := httptest.NewRecorder()
		a.Handler().ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("%s returned %d, want %d: %s", route, response.Code, want, response.Body.String())
		}
		return response
	}
	const endpoint = "/api/guest-packages"
	start := map[string]string{"action": "start", "generation": initial.Generation}
	post(endpoint, start, "", http.StatusForbidden)
	post(endpoint, map[string]string{"action": "start", "generation": "stale"}, a.csrf, http.StatusConflict)
	post(endpoint, start, a.csrf, http.StatusAccepted)
	post(endpoint, start, a.csrf, http.StatusConflict)

	cancel := map[string]string{"action": "cancel", "generation": initial.Generation}
	response := post(endpoint, cancel, a.csrf, http.StatusOK)
	var cancelled guestSessionView
	if err := json.Unmarshal(response.Body.Bytes(), &cancelled); err != nil ||
		cancelled.PackageRecovery == nil || cancelled.PackageRecovery.Phase != "cancelled" {
		t.Fatalf("package cancellation was not reflected in the failed invitation: %s", response.Body.String())
	}

	post(endpoint, start, a.csrf, http.StatusAccepted)
	a.mu.Lock()
	job := s.packages.job
	a.config.Root = ""
	a.reconcileGuestPackageRecoveryLocked()
	view := a.guestSessionViewLocked(false)
	a.mu.Unlock()
	if job == nil || job.ctx.Err() == nil || view.PackageRecovery != nil {
		t.Fatal("switching installations did not cancel and hide the previous acquisition")
	}
	post(endpoint, start, a.csrf, http.StatusConflict)
}

func TestGuestPackageDownloadsFindsExactCompletedArchive(t *testing.T) {
	downloads := t.TempDir()
	const expected = "original publisher zip"
	pending := []guestPackageRequirement{
		{ID: sessionFieldTerminal, ArchiveSize: int64(len(expected)), ArchiveSHA256: syncDigest([]byte(expected))},
	}
	write := func(name, data string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(downloads, name), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("unfinished.zip.part", expected)
	write("wrong.zip", "corrupted package data")
	seen := make(map[guestPackageDownloadFile]bool)
	if found := scanGuestPackageDownloads(t.Context(), downloads, pending, seen); len(found) != 0 {
		t.Fatal("accepted an incomplete or altered download")
	}
	write("anything.zip", expected)
	if found := scanGuestPackageDownloads(t.Context(), downloads, pending, seen); string(found[sessionFieldTerminal]) != expected {
		t.Fatal("did not detect the completed archive by its independently pinned digest")
	}
}

func TestGuestPackageNexusDownloadUsesAuthorizedPinnedArchive(t *testing.T) {
	const api = "https://api.nexusmods.com/v1/games/planetcrafter/mods/220/files"
	const cdn = "https://files.nexus-cdn.com/reviewed"
	const fixtureKey = "test-only-nexus-key"
	const zip = "exact package"
	req := guestPackageRequirement{
		Name: "Field Terminal", Version: "1.1.0", NexusID: "220",
		ArchiveSize: int64(len(zip)), ArchiveSHA256: syncDigest([]byte(zip)),
	}
	var corrupt, denied bool
	source := dependencySources{nexusKey: fixtureKey, transport: dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case api + ".json":
			if r.Header.Get("apikey") != fixtureKey {
				t.Fatal("the Nexus metadata request omitted local authorization")
			}
			return dependencyResponse(fmt.Sprintf(`{"files":[{"file_id":3,"category_name":"MAIN","version":"1.1.0","size_in_bytes":%d}]}`, len(zip))), nil
		case api + "/3/download_link.json":
			resp := dependencyResponse(`[{"URI":"` + cdn + `"}]`)
			if denied {
				resp.StatusCode = http.StatusForbidden
			}
			return resp, nil
		case cdn:
			if r.Header.Get("apikey") != "" || denied {
				t.Fatal("the CDN received credentials or the download lacked authorization")
			}
			if corrupt {
				return dependencyResponse("wrong package"), nil
			}
			return dependencyResponse(zip), nil
		default:
			return nil, fmt.Errorf("unexpected host %s", r.URL.Host)
		}
	})}
	if data, err := downloadGuestPublisherArchive(t.Context(), source, req); err != nil || string(data) != zip {
		t.Fatalf("approved archive failed: %v", err)
	}
	corrupt = true
	if _, err := downloadGuestPublisherArchive(t.Context(), source, req); err == nil {
		t.Fatal("accepted different bytes with the expected size")
	}
	denied = true
	if _, err := downloadGuestPublisherArchive(t.Context(), source, req); err == nil {
		t.Fatal("accepted an archive without publisher authorization")
	}
}

func TestGuestPackageLocalArchiveRequiresLocalZIP(t *testing.T) {
	req := newGuestPackageRequirement("savekeeper", "missing", nil)
	if req.SourceURL != "https://www.nexusmods.com/planetcrafter/mods/215?tab=files" || req.NexusID != "" {
		t.Fatalf("expected a Files link without automatic access: %+v", req)
	}
	if view := newGuestPackageRecovery([]guestPackageRequirement{req}).view; !view.Rows[0].LocalArchiveOnly || view.Rows[0].Status != "needed" {
		t.Fatalf("the original Files page changed the local ZIP requirement: %+v", view)
	}
	source := dependencySources{nexusKey: "test-only", transport: dependencyTransportFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("a local archive request tried to call Nexus")
		return nil, nil
	})}
	if _, err := downloadGuestPublisherArchive(t.Context(), source, req); err == nil || err.Error() != "this package requires a matching local ZIP" {
		t.Fatalf("expected a local ZIP requirement, got %v", err)
	}
}
