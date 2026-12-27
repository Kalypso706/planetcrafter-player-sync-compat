package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"planetcrafter-player-sync/internal/desktopupdate"
)

const (
	dependencyBepInEx       = "bepinex"
	dependencyModConfMenu   = "modconfmenu"
	dependencyBridge        = "bridge"
	bepInExReleaseAPI       = "https://api.github.com/repos/BepInEx/BepInEx/releases"
	bepInExPackageBase      = "https://github.com/BepInEx/BepInEx/releases/download/"
	playerSyncReleaseAPI    = "https://api.github.com/repos/supere989/planetcrafter-player-sync/releases/latest"
	dependencyMetadataSize  = 4 << 20
	bepInExBootstrapVersion = "5.4.23.6"
	bepInExBootstrapSize    = 642076
	bepInExBootstrapSHA256  = "6c57a714a892efb4e9e1fef63d608a3391f30ec984031c465404e4ee381a0755"
	menuArchiveSizeV5       = 13762541
	menuArchiveSHA256V5     = "5284c01441bbdf7a316c4acf4f3bdf479c2d9feb50437ea66939767472f0188b"
)

var (
	errDependencyAuthorization       = errors.New("ModConfMenu latest release or automatic download requires an authorized distribution source")
	errDependencyReview              = errors.New("the latest ModConfMenu release requires an approved package hash")
	errDependencyDesktopUpdate       = errors.New("the newer Player Sync bridge requires its matching desktop release")
	errDependencyMetadataUnavailable = errors.New("latest release metadata could not be verified")
	bepInExStableVersion             = regexp.MustCompile(`^5\.4\.(0|[1-9][0-9]{0,7})(\.(0|[1-9][0-9]{0,7}))?$`)
)

// A nonempty release returned alongside an error is a verified source for
// offline provisioning only. The error still prevents a latest/current claim.
type dependencyRelease struct {
	ID, Version, Source, SHA256, URL string
	Size                             int64
	LatestVerified                   bool
	RetryAt                          time.Time
	nexusFileID                      int64
}

type dependencySources struct {
	transport http.RoundTripper
	downloads string
	cache     string
	backoff   *dependencyBackoff
	nexusKey  string
	observe   func(string, string, string)
}

var sharedDependencyBackoff dependencyBackoff

// kwsecret can inject this optional credential into the monitor. Consume it
// before any setup jobs so a later game launch cannot inherit the value.
var readDependencyNexusKey = sync.OnceValue(func() string {
	key := strings.TrimSpace(os.Getenv("PLAYER_SYNC_NEXUS_API_KEY"))
	if os.Unsetenv("PLAYER_SYNC_NEXUS_API_KEY") != nil || len(key) > 512 ||
		strings.ContainsAny(key, "\r\n\x00") {
		return ""
	}
	return key
})

func normalDependencies() dependencySources {
	home, err := os.UserHomeDir()
	var downloads string
	if err == nil {
		downloads = filepath.Join(home, "Downloads")
	}
	var cache string
	if root, err := os.UserCacheDir(); err == nil && filepath.IsAbs(root) {
		cache = filepath.Join(root, "PlanetCrafterPlayerSync", "dependencies")
	}
	return dependencySources{downloads: downloads, cache: cache, backoff: &sharedDependencyBackoff, nexusKey: readDependencyNexusKey()}
}

func (s dependencySources) withObservations(a *App) dependencySources {
	s.observe = a.flag
	return s
}

type githubDependencyAsset struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Digest string `json:"digest"`
	URL    string `json:"browser_download_url"`
	Size   int64  `json:"size"`
}

type githubDependencyRelease struct {
	Tag        string                  `json:"tag_name"`
	Draft      bool                    `json:"draft"`
	Prerelease bool                    `json:"prerelease"`
	Assets     []githubDependencyAsset `json:"assets"`
}

func (s dependencySources) Resolve(ctx context.Context, id string) (dependencyRelease, error) {
	if err := ctx.Err(); err != nil {
		return dependencyRelease{}, err
	}
	var release dependencyRelease
	var err error
	switch id {
	case dependencyBepInEx:
		release, err = s.resolveBepInEx(ctx)
	case dependencyModConfMenu:
		release, err = s.resolveMenu(ctx)
	case dependencyBridge:
		release, err = s.resolveBridge(ctx)
	default:
		return dependencyRelease{}, errors.New("unknown automatic dependency")
	}
	release.LatestVerified = err == nil
	var temporary *dependencyMetadataRetry
	if errors.As(err, &temporary) {
		release.RetryAt = temporary.at
	}
	return release, err
}

// Bootstrap may fill a missing dependency from an approved archive when the
// current release cannot be checked. Callers display LatestVerified separately
// from the outcome of archive verification and installation.
func (s dependencySources) ResolveForBootstrap(ctx context.Context, id string) (dependencyRelease, error) {
	release, err := s.Resolve(ctx, id)
	if ctx.Err() != nil {
		return dependencyRelease{}, ctx.Err()
	}
	if err != nil && release.ID == id && release.Size > 0 && release.Size <= archiveLimit &&
		modpackSHA256Pattern.MatchString(release.SHA256) {
		s.note("Dependency bootstrap archive selected", "info", id+" latest release was unavailable. Setup will verify the reviewed archive.")
		return release, nil
	}
	return release, err
}

func bepInExAsset(version string) (name, location string) {
	name = "BepInEx_win_x64_" + version + ".zip"
	return name, bepInExPackageBase + "v" + version + "/" + name
}

func newerBepInEx(candidate, current string) bool {
	if current == "" {
		return true
	}
	for _, index := range []int{2, 3} {
		parts := func(version string) int {
			parts := strings.Split(version, ".")
			if len(parts) <= index {
				return 0
			}
			n, _ := strconv.Atoi(parts[index])
			return n
		}
		a, b := parts(candidate), parts(current)
		if a != b {
			return a > b
		}
	}
	return false
}

func (s dependencySources) resolveBepInEx(ctx context.Context) (dependencyRelease, error) {
	var selected githubDependencyRelease
	for page := 1; page <= 3; page++ {
		var releases []githubDependencyRelease
		location := bepInExReleaseAPI + "?per_page=100&page=" + strconv.Itoa(page)
		next, err := s.githubMetadata(ctx, location, &releases)
		if err != nil {
			var temporary *dependencyMetadataRetry
			if errors.As(err, &temporary) {
				return approvedBepInExBootstrap(), err
			}
			return dependencyRelease{}, err
		}
		for _, release := range releases {
			version, tagged := strings.CutPrefix(release.Tag, "v")
			if !tagged || release.Draft || release.Prerelease || !bepInExStableVersion.MatchString(version) {
				continue
			}
			if newerBepInEx(version, strings.TrimPrefix(selected.Tag, "v")) {
				selected = release
			}
		}
		if !next {
			return selectBepInExAsset(selected)
		}
	}
	return dependencyRelease{}, fmt.Errorf("%w for BepInEx release history", errDependencyMetadataUnavailable)
}

func approvedBepInExBootstrap() dependencyRelease {
	_, location := bepInExAsset(bepInExBootstrapVersion)
	return dependencyRelease{
		ID: dependencyBepInEx, Version: bepInExBootstrapVersion, Source: "Reviewed Windows x64 BepInEx release",
		SHA256: bepInExBootstrapSHA256, URL: location, Size: bepInExBootstrapSize,
	}
}

func selectBepInExAsset(release githubDependencyRelease) (dependencyRelease, error) {
	version := strings.TrimPrefix(release.Tag, "v")
	if !bepInExStableVersion.MatchString(version) {
		return dependencyRelease{}, fmt.Errorf("%w for BepInEx 5.4", errDependencyMetadataUnavailable)
	}
	name, location := bepInExAsset(version)
	var result dependencyRelease
	for _, asset := range release.Assets {
		if asset.Name != name {
			continue
		}
		digest, sha := strings.CutPrefix(asset.Digest, "sha256:")
		if result.ID != "" || !sha || !modpackSHA256Pattern.MatchString(digest) ||
			asset.State != "uploaded" || asset.URL != location || asset.Size <= 0 || asset.Size > archiveLimit {
			return dependencyRelease{}, fmt.Errorf("%w for the latest Windows x64 BepInEx archive", errDependencyMetadataUnavailable)
		}
		result = dependencyRelease{
			ID: dependencyBepInEx, Version: version, Source: "BepInEx GitHub releases",
			SHA256: digest, URL: location, Size: asset.Size,
		}
	}
	if result.ID == "" {
		return dependencyRelease{}, fmt.Errorf("%w for the latest Windows x64 BepInEx archive", errDependencyMetadataUnavailable)
	}
	return result, nil
}

func (s dependencySources) resolveMenu(ctx context.Context) (dependencyRelease, error) {
	sourceErr := errDependencyAuthorization
	if s.nexusKey != "" {
		release, err := s.resolveNexusMenu(ctx)
		if err == nil {
			return release, nil
		}
		if errors.Is(err, errDependencyReview) {
			return dependencyRelease{}, err
		}
		sourceErr = err
	}
	release, _ := approvedNexusMenuRelease("5")
	if s.readCachedDependency(ctx, release) != nil {
		release.Source = "Verified ModConfMenu archive from the local cache"
		return release, sourceErr
	}
	if _, err := s.localMenuArchive(ctx); err != nil {
		if ctx.Err() != nil {
			return dependencyRelease{}, ctx.Err()
		}
		return dependencyRelease{}, sourceErr
	}
	release.Source = "Known ModConfMenu archive from Nexus Mods"
	return release, sourceErr
}

func (s dependencySources) localMenuArchive(ctx context.Context) ([]byte, error) {
	if s.downloads == "" {
		return nil, errDependencyAuthorization
	}
	root, err := os.OpenRoot(s.downloads)
	if err != nil {
		return nil, errDependencyAuthorization
	}
	defer root.Close()
	dir, err := root.Open(".")
	if err != nil {
		return nil, errDependencyAuthorization
	}
	defer dir.Close()

	// Only verify plausible candidates. Bound work even on a large shared directory.
	examined := 0
	for scanned := 0; scanned < 4096 && examined < 8; scanned += 128 {
		entries, readErr := dir.ReadDir(128)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			name := strings.ToLower(entry.Name())
			if !strings.HasPrefix(name, "modconfmenu") || !strings.HasSuffix(name, ".zip") {
				continue
			}
			info, err := root.Lstat(entry.Name())
			if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() != menuArchiveSizeV5 {
				continue
			}
			examined++
			file, err := setupOpenDLL(root, entry.Name(), info)
			if err == nil {
				data, verifyErr := verifiedDependencyArchive(file, menuArchiveSizeV5, menuArchiveSHA256V5)
				file.Close()
				if verifyErr == nil {
					return data, nil
				}
			}
			if examined == 8 {
				break
			}
		}
		if readErr != nil {
			break
		}
	}
	return nil, errDependencyAuthorization
}

func (s dependencySources) resolveBridge(ctx context.Context) (dependencyRelease, error) {
	bundle, err := verifiedBundledBridge()
	if err != nil || bundle.Version != DesktopVersion {
		return dependencyRelease{}, errors.New("this desktop has no verified matching Player Sync bridge")
	}
	archive := bundle.Archives["thunderstore"]
	release := dependencyRelease{
		ID: dependencyBridge, Version: bundle.Version, Source: "Verified bridge bundled with Player Sync",
		SHA256: setupDigest(archive), Size: int64(len(archive)),
	}
	var latest githubDependencyRelease
	if _, err := s.githubMetadata(ctx, playerSyncReleaseAPI, &latest); err != nil {
		var temporary *dependencyMetadataRetry
		if errors.As(err, &temporary) {
			return release, err
		}
		return dependencyRelease{}, err
	}
	version := strings.TrimPrefix(latest.Tag, "v")
	if latest.Draft || latest.Prerelease || !desktopupdate.IsVersion(version) {
		return dependencyRelease{}, fmt.Errorf("%w for Player Sync", errDependencyMetadataUnavailable)
	}
	if desktopupdate.Newer(version, bundle.Version) {
		return dependencyRelease{ID: dependencyBridge, Version: version, Source: "Player Sync GitHub releases"}, errDependencyDesktopUpdate
	}
	return release, nil
}

func (s dependencySources) githubMetadata(ctx context.Context, location string, target any) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := s.backoff.pending(time.Now()); err != nil {
		return false, err
	}
	client := &http.Client{
		Transport: s.transport,
		Timeout:   15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("dependency metadata redirects are disabled")
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location, nil)
	if err != nil {
		return false, errDependencyMetadataUnavailable
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		return false, &dependencyMetadataRetry{at: time.Now().Add(2 * time.Minute)}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		if retry := githubDependencyRetry(resp, time.Now()); retry != nil {
			if retry.rateLimited {
				s.backoff.pause(retry)
			}
			return false, retry
		}
		return false, fmt.Errorf("%w (HTTP %d)", errDependencyMetadataUnavailable, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, dependencyMetadataSize+1))
	if err != nil || len(data) > dependencyMetadataSize || json.Unmarshal(data, target) != nil {
		return false, errDependencyMetadataUnavailable
	}
	return strings.Contains(resp.Header.Get("Link"), `rel="next"`), nil
}

func (s dependencySources) Download(ctx context.Context, release dependencyRelease) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if release.Size <= 0 || release.Size > archiveLimit || !modpackSHA256Pattern.MatchString(release.SHA256) {
		return nil, errors.New("dependency archive has no verified metadata")
	}
	switch release.ID {
	case dependencyBepInEx:
		name, location := bepInExAsset(release.Version)
		if !bepInExStableVersion.MatchString(release.Version) || release.URL != location {
			return nil, errors.New("invalid BepInEx package location")
		}
		if data := s.readCachedDependency(ctx, release); data != nil {
			return data, nil
		}
		if data := readVerifiedDependency(ctx, s.downloads, name, release); data != nil {
			s.cacheDependency(ctx, release, data)
			return data, nil
		}
		client := &http.Client{Transport: s.transport, Timeout: 45 * time.Second, CheckRedirect: dependencyAssetRedirect}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, release.URL, nil)
		if err != nil {
			return nil, errors.New("invalid dependency download request")
		}
		req.Header.Set("Accept-Encoding", "identity")
		resp, err := client.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			return nil, errors.New("dependency download failed")
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("dependency download returned HTTP %d", resp.StatusCode)
		}
		data, err := verifiedDependencyArchive(resp.Body, release.Size, release.SHA256)
		if err == nil {
			s.cacheDependency(ctx, release, data)
		}
		return data, err
	case dependencyModConfMenu:
		approved, ok := approvedNexusMenuRelease(release.Version)
		if !ok || release.URL != "" || release.SHA256 != approved.SHA256 || release.Size != approved.Size {
			return nil, errDependencyAuthorization
		}
		if data := s.readCachedDependency(ctx, release); data != nil {
			return data, nil
		}
		var data []byte
		var err error
		if release.nexusFileID > 0 {
			data, err = s.downloadNexusMenu(ctx, release)
		} else {
			data, err = s.localMenuArchive(ctx)
		}
		if err == nil {
			s.cacheDependency(ctx, release, data)
		}
		return data, err
	case dependencyBridge:
		bundle, err := verifiedBundledBridge()
		if err != nil || bundle.Version != release.Version || release.URL != "" {
			return nil, errDependencyDesktopUpdate
		}
		return verifiedDependencyArchive(bytes.NewReader(bundle.Archives["thunderstore"]), release.Size, release.SHA256)
	}
	return nil, errors.New("unknown automatic dependency")
}

func dependencyAssetRedirect(req *http.Request, via []*http.Request) error {
	if len(via) < 1 || len(via) > 3 || !validDependencyAssetURL(req.URL) {
		return errors.New("dependency download redirected outside the official release asset service")
	}
	return nil
}

func validDependencyAssetURL(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && u.Fragment == "" &&
		(u.Host == "release-assets.githubusercontent.com" || u.Host == "objects.githubusercontent.com")
}

func verifiedDependencyArchive(reader io.Reader, size int64, digest string) ([]byte, error) {
	if size <= 0 || size > archiveLimit || !modpackSHA256Pattern.MatchString(digest) {
		return nil, errors.New("invalid dependency archive metadata")
	}
	data, err := io.ReadAll(io.LimitReader(reader, size+1))
	if err != nil || int64(len(data)) != size || setupDigest(data) != digest {
		return nil, errors.New("dependency archive size or SHA-256 did not match its verified metadata")
	}
	return data, nil
}
