package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

type preparationArchiveResult struct {
	latest string
	status string
	files  map[string][]byte
}

type preparationArchive struct {
	url    string
	sha256 string
	size   int64
}

func projectPreparationArchive(ctx context.Context, sources dependencySources, pkg preparationPackage, files []sessionFile, checkLatest bool) preparationArchiveResult {
	result := preparationArchiveResult{status: "unavailable"}
	if len(files) == 0 {
		return result
	}
	if pkg.ID == modpackID(bridgeDLL) && pkg.Version == DesktopVersion {
		bundle, err := verifiedBundledBridge()
		if err == nil && bundle.Version == pkg.Version && len(files) == 1 && files[0].matches(bundle.DLL) {
			return preparationArchiveResult{
				latest: bundle.Version,
				status: "published",
				files:  map[string][]byte{files[0].SHA256: bundle.DLL},
			}
		}
		return result
	}
	id, ref, err := canonicalPackSource(pkg.Source)
	if err != nil || ref != pkg.Source {
		return result
	}
	provider, identity, _ := strings.Cut(id, ":")
	var archives []preparationArchive
	switch provider {
	case "@github":
		result.latest, archives = preparationGitHub(ctx, sources, ref, identity, pkg.Version, checkLatest)
	case "@thunderstore":
		result.latest, archives = preparationThunderstore(ctx, sources, ref, pkg.Version, checkLatest)
	case "@nexus":
		result.latest, archives = preparationNexus(ctx, sources, identity, pkg.Version)
	default:
		return result
	}
	result.files = make(map[string][]byte)
	modified := false
	for _, archive := range archives {
		raw, err := downloadPreparationArchive(ctx, sources, provider, archive)
		if err != nil {
			continue
		}
		verified, err := approvedPreparationArchiveFiles(ctx, raw, files)
		if err != nil {
			continue
		}
		if len(verified) == len(files) {
			result.status, result.files = "published", verified
			return result
		}
		modified = true
		// Alternative archives can represent different package variants.
		// Only a single release archive can establish a published package.
		if len(verified) > len(result.files) {
			result.files = verified
		}
	}
	if modified {
		result.status = "modified"
	}
	return result
}

func preparationGitHub(ctx context.Context, sources dependencySources, ref, project, version string, checkLatest bool) (string, []preparationArchive) {
	base := "https://api.github.com/repos/" + project + "/releases"
	var latest string
	if checkLatest {
		var value githubDependencyRelease
		if _, err := sources.githubMetadata(ctx, base+"/latest", &value); err == nil && !value.Draft && !value.Prerelease {
			latest = preparationVersion(value.Tag)
		}
	}
	tag := ""
	if _, suffix, pinned := strings.Cut(ref, "/releases/tag/"); pinned {
		tag = suffix
	}
	if !modpackVersionPattern.MatchString(version) || (tag != "" && preparationVersion(tag) != version) {
		return latest, nil
	}
	tags := []string{tag}
	if tag == "" {
		tags = []string{"v" + version, version}
	}
	for _, candidate := range tags {
		var release githubDependencyRelease
		if _, err := sources.githubMetadata(ctx, base+"/tags/"+url.PathEscape(candidate), &release); err != nil ||
			release.Draft || release.Tag != candidate {
			continue
		}
		var found []preparationArchive
		for _, asset := range release.Assets {
			location := "https://github.com/" + project + "/releases/download/" + url.PathEscape(candidate) + "/" + url.PathEscape(asset.Name)
			digest, known := strings.CutPrefix(asset.Digest, "sha256:")
			if !known || !modpackSHA256Pattern.MatchString(digest) || !preparationGitHubAsset(asset, location) {
				continue
			}
			found = append(found, preparationArchive{asset.URL, digest, asset.Size})
			if len(found) >= 4 {
				break
			}
		}
		return latest, found
	}
	return latest, nil
}

func preparationGitHubAsset(asset githubDependencyAsset, want string) bool {
	if asset.State != "uploaded" || asset.Size <= 0 || asset.Size > archiveLimit ||
		!validLocalArchivePath(asset.Name) || strings.Contains(asset.Name, "/") ||
		!strings.EqualFold(path.Ext(asset.Name), ".zip") {
		return false
	}
	location, err := url.Parse(asset.URL)
	if err != nil || location.Scheme != "https" || location.Host != "github.com" {
		return false
	}
	// The REST API can preserve owner name and repository capitalization.
	return strings.EqualFold(location.String(), want)
}

type preparationThunderstoreVersion struct {
	Version  string `json:"version_number"`
	Download string `json:"download_url"`
	FileSize int64  `json:"file_size"`
}

func preparationThunderstore(ctx context.Context, sources dependencySources, ref, version string, checkLatest bool) (string, []preparationArchive) {
	location, err := url.Parse(ref)
	if err != nil {
		return "", nil
	}
	match := thunderstoreModPage.FindStringSubmatch(strings.TrimSuffix(location.Path, "/"))
	if match == nil {
		return "", nil
	}
	pkg := match[1] + "/" + match[2] + "/"
	base := "https://thunderstore.io/api/experimental/package/" + pkg
	var latest string
	if checkLatest {
		var listing struct {
			Latest preparationThunderstoreVersion `json:"latest"`
		}
		if readPreparationMetadata(ctx, sources, base, false, &listing) == nil {
			latest = preparationVersion(listing.Latest.Version)
		}
	}
	if !localVersionPattern.MatchString(version) {
		return latest, nil
	}
	var release preparationThunderstoreVersion
	if readPreparationMetadata(ctx, sources, base+version+"/", false, &release) != nil ||
		release.Version != version || release.FileSize < 0 || release.FileSize > archiveLimit {
		return latest, nil
	}
	want := "https://thunderstore.io/package/download/" + pkg + version + "/"
	if !strings.EqualFold(release.Download, want) {
		return latest, nil
	}
	return latest, []preparationArchive{{url: release.Download, size: release.FileSize}}
}

func preparationNexus(ctx context.Context, sources dependencySources, identity, version string) (string, []preparationArchive) {
	if sources.nexusKey == "" {
		return "", nil
	}
	if id, err := strconv.ParseInt(identity, 10, 32); err != nil || id <= 0 {
		return "", nil
	}
	base := "https://api.nexusmods.com/v1/games/planetcrafter/mods/" + identity + "/files"
	var listing struct {
		Files []nexusMenuFile `json:"files"`
	}
	if readPreparationMetadata(ctx, sources, base+".json", true, &listing) != nil {
		return "", nil
	}
	var latest nexusMenuFile
	var exact []nexusMenuFile
	for _, file := range listing.Files {
		if file.ID <= 0 || file.Category != "MAIN" && file.Category != "UPDATE" {
			continue
		}
		if file.UploadedTimestamp > latest.UploadedTimestamp {
			latest = file
		}
		if version != "" && samePreparationVersion(file.Version, version) && file.Size > 0 && file.Size <= archiveLimit && len(exact) < 4 {
			exact = append(exact, file)
		}
	}
	var archives []preparationArchive
	for _, file := range exact {
		var links []struct {
			URI string `json:"URI"`
		}
		endpoint := base + "/" + strconv.FormatInt(file.ID, 10) + "/download_link.json"
		if readPreparationMetadata(ctx, sources, endpoint, true, &links) != nil {
			continue
		}
		for _, link := range links {
			location, err := url.Parse(link.URI)
			if err == nil && validNexusAssetURL(location) {
				archives = append(archives, preparationArchive{url: link.URI, size: file.Size})
				break
			}
		}
	}
	return preparationVersion(latest.Version), archives
}

func preparationVersion(v string) string {
	v = strings.TrimPrefix(v, "v")
	if modpackVersionPattern.MatchString(v) {
		return v
	}
	return ""
}

func samePreparationVersion(a, b string) bool {
	a, b = preparationVersion(a), preparationVersion(b)
	if a == "" || b == "" {
		return false
	}
	return strings.TrimSuffix(strings.TrimSuffix(a, ".0"), ".0") ==
		strings.TrimSuffix(strings.TrimSuffix(b, ".0"), ".0")
}

func readPreparationMetadata(ctx context.Context, sources dependencySources, endpoint string, nexus bool, target any) error {
	client := &http.Client{Transport: sources.transport, Timeout: 12 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return errDependencyMetadataUnavailable
	}
	req.Header.Set("Accept", "application/json")
	if nexus {
		if req.URL.Scheme != "https" || req.URL.Host != "api.nexusmods.com" || sources.nexusKey == "" {
			return errDependencyAuthorization
		}
		req.Header.Set("apikey", sources.nexusKey)
		req.Header.Set("Application-Name", "PlanetCrafter Player Sync")
		req.Header.Set("Application-Version", DesktopVersion)
	}
	resp, err := client.Do(req)
	if err != nil {
		return errDependencyMetadataUnavailable
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, dependencyMetadataSize+1))
	if resp.StatusCode != http.StatusOK || err != nil || len(raw) > dependencyMetadataSize || json.Unmarshal(raw, target) != nil {
		return errDependencyMetadataUnavailable
	}
	return nil
}

func downloadPreparationArchive(ctx context.Context, sources dependencySources, provider string, archive preparationArchive) ([]byte, error) {
	if archive.size < 0 || archive.size > archiveLimit || archive.size == 0 && provider != "@thunderstore" {
		return nil, errors.New("the package exceeds the supported download size")
	}
	client := &http.Client{Transport: sources.transport, Timeout: 45 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) <= 3 && preparationArchiveRedirect(provider, req.URL) {
			return nil
		}
		return http.ErrUseLastResponse
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archive.url, nil)
	if err != nil {
		return nil, errors.New("the published archive location is unavailable")
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("the published archive download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the published archive returned HTTP %d", resp.StatusCode)
	}
	if archive.sha256 != "" {
		return verifiedDependencyArchive(resp.Body, archive.size, archive.sha256)
	}
	bound := archive.size
	if bound == 0 {
		bound = archiveLimit
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, bound+1))
	if err != nil || len(raw) == 0 || int64(len(raw)) > bound || archive.size > 0 && int64(len(raw)) != archive.size {
		return nil, errors.New("the published archive size did not match its metadata")
	}
	return raw, nil
}

func preparationArchiveRedirect(provider string, next *url.URL) bool {
	switch provider {
	case "@github":
		return validDependencyAssetURL(next)
	case "@nexus":
		return validNexusAssetURL(next)
	case "@thunderstore":
		return next.Scheme == "https" && next.User == nil && next.Fragment == "" && next.Host == "gcdn.thunderstore.io"
	}
	return false
}

func approvedPreparationArchiveFiles(ctx context.Context, data []byte, wanted []sessionFile) (map[string][]byte, error) {
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(reader.File) > 2048 {
		return nil, errors.New("the package is not a bounded ZIP archive")
	}
	expected := make(map[string][]sessionFile)
	for _, file := range wanted {
		leaf := strings.ToLower(path.Base(file.Path))
		expected[leaf] = append(expected[leaf], file)
	}
	output := make(map[string][]byte)
	seen := make(map[string]localMemberPath)
	var inspected int64
	for _, member := range reader.File {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		dir := member.FileInfo().IsDir()
		name := strings.TrimSuffix(member.Name, "/")
		if !validLocalArchivePath(name) || !recordLocalMemberPath(seen, name, dir) ||
			member.Mode().Type() != 0 && member.Mode().Type() != fs.ModeDir || member.Flags&1 != 0 {
			return nil, errors.New("the package contains a linked, unsafe or duplicate path")
		}
		if dir {
			continue
		}
		for _, file := range expected[strings.ToLower(path.Base(name))] {
			if member.UncompressedSize64 != uint64(file.Size) || output[file.SHA256] != nil {
				continue
			}
			inspected += file.Size
			if inspected > sessionMaxBytes {
				return nil, errors.New("the package exceeded the file verification limit")
			}
			input, err := member.Open()
			if err != nil {
				return nil, err
			}
			content, err := io.ReadAll(io.LimitReader(input, file.Size+1))
			input.Close()
			if err == nil && file.matches(content) {
				output[file.SHA256] = content
			}
		}
	}
	return output, nil
}
