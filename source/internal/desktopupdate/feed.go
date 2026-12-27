// Package desktopupdate verifies and stages complete Player Sync desktop releases.
package desktopupdate

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	Product           = "planetcrafter-player-sync"
	EditionStandard   = "standard"
	EditionFullAuto   = "full-auto"
	EditionSession    = "player-sync-session"
	SessionChannel    = "stable-session"
	SessionProtocol   = 5
	OfficialPublicKey = "p2i6OuyL2wygVkS9H/AKLpnqHoAITM2rszyXenoh6kc="
	SessionPublicKey  = "r3OW/dZ0XR6EcP+6qRruKOZ1eEYX0TupC4P0MhqJJCY="
	project           = "supere989/" + Product
	feedURL           = "https://raw.githubusercontent.com/" + project + "/main/registry/desktop.json"
	sessionFeedURL    = "https://github.com/" + project + "/releases/latest/download/" + SessionFeedFilename
	assetBaseURL      = "https://github.com/" + project + "/releases/download/"
	domain            = Product + "/desktop-update/v1\n"
	maxFeed           = 16 << 10
	maxArchive        = 512 << 20
)

type Feed struct {
	Product   string  `json:"product"`
	Channel   string  `json:"channel"`
	Version   string  `json:"version"`
	Assets    []Asset `json:"assets"`
	Signature string  `json:"signature,omitempty"`
}

type Asset struct {
	Platform string `json:"platform"`
	Arch     string `json:"arch"`
	Edition  string `json:"edition"`
	Size     int64  `json:"size"`
	SHA256   string `json:"sha256"`
}

var (
	stableVersion = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
	sha256Pattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func IsVersion(version string) bool {
	return stableVersion.MatchString(version)
}

func Newer(version, current string) bool {
	if !IsVersion(version) || !IsVersion(current) {
		return false
	}
	left, right := strings.Split(version, "."), strings.Split(current, ".")
	for i := range left {
		a, _ := strconv.Atoi(left[i])
		b, _ := strconv.Atoi(right[i])
		if a != b {
			return a > b
		}
	}
	return false
}

func (f Feed) Select(platform, arch, edition string) (Asset, error) {
	for _, a := range f.Assets {
		if a.Platform == platform && a.Arch == arch && a.Edition == edition {
			return a, nil
		}
	}
	return Asset{}, errors.New("no desktop update for this platform and edition")
}

func (a Asset) Filename(version string) string {
	product := "PlanetCrafter-Player-Sync"
	if a.Edition == EditionFullAuto || a.Edition == EditionSession {
		product += "-Full-Auto"
	}
	return fmt.Sprintf("%s-%s-%s-x64.zip", product, version, a.Platform)
}

func (f Feed) validate() error {
	if f.Product != Product || !IsVersion(f.Version) {
		return errors.New("invalid desktop feed metadata")
	}
	switch f.Channel {
	case "stable":
		if len(f.Assets) != 4 {
			return errors.New("stable desktop feed must cover both editions and platforms")
		}
	case SessionChannel:
		if len(f.Assets) != 2 {
			return errors.New("session desktop feed must cover both platforms")
		}
	default:
		return errors.New("unknown desktop release channel")
	}
	seen := make(map[[2]string]bool, len(f.Assets))
	for _, a := range f.Assets {
		editionAllowed := (f.Channel == SessionChannel && a.Edition == EditionSession) ||
			(f.Channel == "stable" && (a.Edition == EditionStandard || a.Edition == EditionFullAuto))
		if (a.Platform != "linux" && a.Platform != "windows") || a.Arch != "amd64" ||
			!editionAllowed ||
			a.Size < 1 || a.Size > maxArchive || !sha256Pattern.MatchString(a.SHA256) {
			return errors.New("invalid desktop asset metadata")
		}
		id := [2]string{a.Platform, a.Edition}
		if seen[id] {
			return errors.New("duplicate desktop asset")
		}
		seen[id] = true
	}
	return nil
}

func (f Feed) payload() ([]byte, error) {
	f.Signature = ""
	data, err := json.Marshal(f)
	if err != nil {
		return nil, err
	}
	return append([]byte(domain), data...), nil
}

func Sign(f Feed, key ed25519.PrivateKey) (Feed, error) {
	if f.Signature != "" || len(key) != ed25519.PrivateKeySize {
		return Feed{}, errors.New("invalid signing input")
	}
	if err := f.validate(); err != nil {
		return Feed{}, err
	}
	data, err := f.payload()
	if err != nil {
		return Feed{}, err
	}
	f.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, data))
	return f, nil
}

func (f Feed) verify(key ed25519.PublicKey) error {
	if err := f.validate(); err != nil {
		return err
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(f.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize || len(key) != ed25519.PublicKeySize {
		return errors.New("invalid desktop feed signature")
	}
	data, err := f.payload()
	if err != nil {
		return err
	}
	if !ed25519.Verify(key, data, sig) {
		return errors.New("desktop feed signature did not verify")
	}
	return nil
}

func (f Feed) Verify() error {
	keyText := OfficialPublicKey
	if f.Channel == SessionChannel {
		keyText = SessionPublicKey
	}
	key, err := base64.StdEncoding.Strict().DecodeString(keyText)
	if err != nil {
		return errors.New("invalid embedded desktop verification key")
	}
	return f.verify(ed25519.PublicKey(key))
}

func decodeFeed(r io.Reader) (Feed, error) {
	f, err := decodeBounded[Feed](r, maxFeed, true)
	if err != nil {
		return Feed{}, errors.New("invalid desktop feed JSON")
	}
	return f, nil
}

func decodeBounded[T any](r io.Reader, limit int64, strict bool) (T, error) {
	var out T
	src := &io.LimitedReader{R: r, N: limit + 1}
	dec := json.NewDecoder(src)
	if strict {
		dec.DisallowUnknownFields()
	}
	if err := dec.Decode(&out); err != nil {
		return out, err
	}
	if dec.Decode(new(any)) != io.EOF || src.N == 0 {
		return out, errors.New("expected one bounded JSON object")
	}
	return out, nil
}

func Fetch(ctx context.Context) (Feed, error) {
	client := &http.Client{
		Timeout: 15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("desktop feed redirects are disabled")
		},
	}
	return fetchFeed(ctx, client, feedURL, "stable")
}

// FetchSession retrieves the signed session feed from the project's latest
// public release. A missing release asset returns os.ErrNotExist.
func FetchSession(ctx context.Context) (Feed, error) {
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: sessionFeedRedirect}
	f, err := fetchFeed(ctx, client, sessionFeedURL, SessionChannel)
	var status responseStatusError
	if errors.As(err, &status) && status.code == http.StatusNotFound {
		return Feed{}, os.ErrNotExist
	}
	return f, err
}

func sessionFeedRedirect(req *http.Request, via []*http.Request) error {
	if req.URL.Scheme == "https" && req.URL.User == nil && req.URL.Host == "github.com" &&
		len(via) == 1 && via[0].URL.String() == sessionFeedURL &&
		req.URL.RawQuery == "" && !req.URL.ForceQuery && req.URL.EscapedPath() == req.URL.Path {
		tag, prefixOK := strings.CutPrefix(req.URL.Path, "/"+project+"/releases/download/v")
		version, suffixOK := strings.CutSuffix(tag, "/"+SessionFeedFilename)
		if prefixOK && suffixOK && IsVersion(version) {
			return nil
		}
	}
	return downloadRedirect(req, via)
}

func fetchFeed(ctx context.Context, client *http.Client, url, channel string) (Feed, error) {
	resp, err := get(ctx, client, url)
	if err != nil {
		return Feed{}, err
	}
	defer resp.Body.Close()
	f, err := decodeFeed(resp.Body)
	if err != nil {
		return Feed{}, err
	}
	if f.Channel != channel {
		return Feed{}, errors.New("desktop feed uses a different release channel")
	}
	return f, f.Verify()
}

type responseStatusError struct {
	code int
}

func (e responseStatusError) Error() string {
	return fmt.Sprintf("desktop update request returned HTTP %d", e.code)
}

func get(ctx context.Context, client *http.Client, url string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, errors.New("invalid desktop update request")
	}
	req.Header.Set("Accept-Encoding", "identity")
	resp, err := client.Do(req)
	if err != nil {
		// A redirect may carry a transient credential in its URL.
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("desktop update request failed")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, responseStatusError{code: resp.StatusCode}
	}
	return resp, nil
}
