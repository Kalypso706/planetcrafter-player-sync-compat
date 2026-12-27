package desktop

import (
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func TestDependencyBootstrapGithubRateLimit(t *testing.T) {
	calls := 0
	reset := time.Now().Add(15 * time.Minute).Truncate(time.Second)
	s := dependencySources{
		backoff: &dependencyBackoff{},
		transport: dependencyTransportFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			resp := dependencyResponse("rate limit exceeded")
			resp.StatusCode = http.StatusForbidden
			resp.Header.Set("X-RateLimit-Remaining", "0")
			resp.Header.Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
			return resp, nil
		}),
	}
	release, err := s.Resolve(t.Context(), dependencyBepInEx)
	if !errors.Is(err, errDependencyMetadataUnavailable) || release.Version != bepInExBootstrapVersion ||
		release.LatestVerified || release.SHA256 != bepInExBootstrapSHA256 || !release.RetryAt.Equal(reset) {
		t.Fatalf("unexpected dependency choice %+v, %v", release, err)
	}
	bootstrap, err := s.ResolveForBootstrap(t.Context(), dependencyBepInEx)
	if err != nil || bootstrap != release || calls != 1 {
		t.Fatalf("bootstrap did not reuse the reviewed source during backoff %+v, %v, %d calls", bootstrap, err, calls)
	}
}

func TestDependencyBootstrapUnavailableVersusMalformed(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		fallback   bool
	}{
		{"rate limit", "retry", http.StatusTooManyRequests, true},
		{"transient upstream outage", "", http.StatusServiceUnavailable, true},
		{"unverified latest release", "[]", http.StatusOK, false},
		{"broken metadata", "{", http.StatusOK, false},
		{"missing endpoint", "", http.StatusNotFound, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := dependencySources{transport: dependencyTransportFunc(func(*http.Request) (*http.Response, error) {
				resp := dependencyResponse(tc.body)
				resp.StatusCode = tc.status
				return resp, nil
			})}
			release, err := s.ResolveForBootstrap(t.Context(), dependencyBepInEx)
			if tc.fallback {
				if err != nil || release.LatestVerified || release.SHA256 != bepInExBootstrapSHA256 {
					t.Fatalf("reviewed archive unavailable after transient failure %+v, %v", release, err)
				}
			} else if err == nil || release.ID != "" {
				t.Fatalf("unverified latest metadata enabled installation %+v, %v", release, err)
			}
		})
	}
}

func TestDependencyCacheRejectsUnpinnedAndCorruptArchives(t *testing.T) {
	dir := t.TempDir()
	s := dependencySources{cache: dir}
	release := approvedBepInExBootstrap()
	name := dependencyCacheName(release)
	bad := make([]byte, release.Size)
	if err := os.WriteFile(filepath.Join(dir, name), bad, 0600); err != nil {
		t.Fatal(err)
	}
	if s.readCachedDependency(t.Context(), release) != nil {
		t.Fatal("corrupt archive accepted")
	}
	forged := release
	forged.SHA256 = setupDigest(bad)
	if dependencyCacheName(forged) != "" || s.readCachedDependency(t.Context(), forged) != nil {
		t.Fatal("mutable cache content can replace the approved digest")
	}
}

func TestDependencyLocalArchiveChecksBytes(t *testing.T) {
	dir := t.TempDir()
	const name = "archive.zip"
	const data = "verified bytes"
	release := dependencyRelease{Size: int64(len(data)), SHA256: setupDigest([]byte(data))}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if got := readVerifiedDependency(t.Context(), dir, name, release); string(got) != data {
		t.Fatal("approved bytes were not read")
	}
	release.Size--
	if readVerifiedDependency(t.Context(), dir, name, release) != nil {
		t.Fatal("wrong-sized archive accepted")
	}
}
