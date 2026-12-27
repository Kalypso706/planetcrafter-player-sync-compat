package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const nexusMenuFilesAPI = "https://api.nexusmods.com/v1/games/planetcrafter/mods/300/files"

var nexusVersionLabel = regexp.MustCompile(`^[0-9]{1,8}(\.[0-9]{1,8}){0,3}$`)

type nexusMenuFile struct {
	ID                int64  `json:"file_id"`
	Category          string `json:"category_name"`
	Version           string `json:"version"`
	Size              int64  `json:"size_in_bytes"`
	UploadedTimestamp int64  `json:"uploaded_timestamp"`
}

// Nexus V1 supplies file identity and an authorized URL, but no archive
// SHA-256. Keep the digest from package review independent of that response.
func approvedNexusMenuRelease(version string) (dependencyRelease, bool) {
	if version != "5" {
		return dependencyRelease{}, false
	}
	return dependencyRelease{
		ID: dependencyModConfMenu, Version: version, Source: "Nexus Mods authorized release API",
		SHA256: menuArchiveSHA256V5, Size: menuArchiveSizeV5,
	}, true
}

func (s dependencySources) resolveNexusMenu(ctx context.Context) (dependencyRelease, error) {
	var response struct {
		Files []nexusMenuFile `json:"files"`
	}
	if err := s.readNexus(ctx, nexusMenuFilesAPI+".json", &response); err != nil {
		return dependencyRelease{}, err
	}
	var selected nexusMenuFile
	ambiguous := false
	for _, file := range response.Files {
		if file.Category != "MAIN" && file.Category != "UPDATE" {
			continue
		}
		if file.ID <= 0 || file.UploadedTimestamp <= 0 {
			return dependencyRelease{}, errDependencyMetadataUnavailable
		}
		if file.UploadedTimestamp > selected.UploadedTimestamp {
			selected, ambiguous = file, false
		} else if file.UploadedTimestamp == selected.UploadedTimestamp {
			ambiguous = true
		}
	}
	if selected.ID == 0 || ambiguous {
		return dependencyRelease{}, errDependencyMetadataUnavailable
	}
	release, approved := approvedNexusMenuRelease(selected.Version)
	if !approved || selected.Size > 0 && selected.Size != release.Size {
		if nexusVersionLabel.MatchString(selected.Version) {
			return dependencyRelease{}, fmt.Errorf("%w (version %s)", errDependencyReview, selected.Version)
		}
		return dependencyRelease{}, errDependencyReview
	}
	release.nexusFileID = selected.ID
	return release, nil
}

func (s dependencySources) readNexus(ctx context.Context, endpoint string, target any) error {
	if s.nexusKey == "" {
		return errDependencyAuthorization
	}
	if endpoint != nexusMenuFilesAPI+".json" && !strings.HasPrefix(endpoint, nexusMenuFilesAPI+"/") {
		return errDependencyMetadataUnavailable
	}
	client := &http.Client{
		Transport: s.transport, Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("Nexus API redirects are disabled")
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return errDependencyMetadataUnavailable
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("apikey", s.nexusKey)
	req.Header.Set("Application-Name", "PlanetCrafter Player Sync")
	req.Header.Set("Application-Version", DesktopVersion)
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errDependencyMetadataUnavailable
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return errDependencyAuthorization
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%w from Nexus Mods (HTTP %d)", errDependencyMetadataUnavailable, resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, dependencyMetadataSize+1))
	if err != nil || len(data) > dependencyMetadataSize || json.Unmarshal(data, target) != nil {
		return errDependencyMetadataUnavailable
	}
	return nil
}

func (s dependencySources) downloadNexusMenu(ctx context.Context, release dependencyRelease) ([]byte, error) {
	var links []struct {
		URI string `json:"URI"`
	}
	endpoint := nexusMenuFilesAPI + "/" + strconv.FormatInt(release.nexusFileID, 10) + "/download_link.json"
	if err := s.readNexus(ctx, endpoint, &links); err != nil {
		return nil, err
	}
	for _, link := range links {
		location, err := url.Parse(link.URI)
		if err == nil && validNexusAssetURL(location) {
			return s.fetchNexusAsset(ctx, location, release)
		}
	}
	return nil, errors.New("Nexus Mods did not supply an authorized download location")
}

func validNexusAssetURL(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Fragment != "" || u.Path == "" || u.Port() != "" {
		return false
	}
	host := u.Hostname()
	return host == "files.nexusmods.com" || host == "cf-files.nexusmods.com" ||
		strings.HasSuffix(host, ".nexus-cdn.com")
}

func (s dependencySources) fetchNexusAsset(ctx context.Context, location *url.URL, release dependencyRelease) ([]byte, error) {
	client := &http.Client{
		Transport: s.transport, Timeout: 60 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > 3 || !validNexusAssetURL(req.URL) {
				return errors.New("Nexus asset redirected outside its download service")
			}
			return nil
		},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, location.String(), nil)
	if err != nil {
		return nil, errors.New("invalid Nexus download request")
	}
	req.Header.Set("Accept-Encoding", "identity")
	// The CDN URL carries transient authorization. Neither it nor the API
	// key belongs in the returned error, session state or application log.
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("Nexus download failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, errDependencyAuthorization
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Nexus download returned HTTP %d", resp.StatusCode)
	}
	return verifiedDependencyArchive(resp.Body, release.Size, release.SHA256)
}
