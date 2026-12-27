// Package registry defines signed listings for installable Player Sync add-ons.
package registry

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	project     = "supere989/planetcrafter-player-sync"
	releaseBase = "https://github.com/" + project + "/releases/download/"
)

type Addon struct {
	ID                  string `json:"id"`
	Version             string `json:"version"`
	Name                string `json:"name"`
	Target              string `json:"target"`
	TargetGUID          string `json:"target_guid"`
	Before              string `json:"before"`
	Plugin              string `json:"plugin"`
	PluginGUID          string `json:"plugin_guid"`
	PluginSHA256        string `json:"plugin_sha256"`
	Notes               string `json:"notes"`
	Upstream            string `json:"upstream"`
	PR                  string `json:"pr"`
	VortexURL           string `json:"vortex_url"`
	VortexSHA256        string `json:"vortex_sha256"`
	ThunderstoreURL     string `json:"thunderstore_url"`
	ThunderstoreSHA256  string `json:"thunderstore_sha256"`
	VortexListing       string `json:"vortex_listing,omitempty"`
	ThunderstoreListing string `json:"thunderstore_listing,omitempty"`
	Signature           string `json:"signature"`
}

type Listing struct {
	Addon  Addon  `json:"addon"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

var (
	idPattern           = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,79}$`)
	guidPattern         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,127}$`)
	versionPattern      = regexp.MustCompile(`^[0-9][A-Za-z0-9_.+-]{0,79}$`)
	dllPattern          = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_ .-]{0,123}\.[dD][lL][lL]$`)
	digestPattern       = regexp.MustCompile(`^[a-f0-9]{64}$`)
	repoPattern         = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,38}/[A-Za-z0-9_.-]{1,100}$`)
	pullPattern         = regexp.MustCompile(`^[1-9][0-9]{0,15}$`)
	releasePathPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,99}/[A-Za-z0-9][A-Za-z0-9_.+-]{0,123}\.zip$`)
	vortexListing       = regexp.MustCompile(`^https://(?:www\.)?nexusmods\.com/planetcrafter/mods/[1-9][0-9]{0,15}/?$`)
	thunderstoreListing = regexp.MustCompile(`^https://thunderstore\.io/c/the-planet-crafter/p/[A-Za-z0-9_-]{1,100}/[A-Za-z0-9_-]{1,100}/?$`)
)

func validateText(text string, limit int, multiline bool) bool {
	if !utf8.ValidString(text) || len(text) > limit {
		return false
	}
	for _, r := range text {
		if unicode.IsControl(r) && !(multiline && (r == '\n' || r == '\r' || r == '\t')) {
			return false
		}
	}
	return true
}

func validDLL(name string) bool {
	return dllPattern.MatchString(name) && filepath.IsLocal(name)
}

func validRelease(url string) bool {
	path, ok := strings.CutPrefix(url, releaseBase)
	return ok && releasePathPattern.MatchString(path)
}

func validPR(pr, upstream string) bool {
	const prefix = "https://github.com/"
	if !strings.HasPrefix(pr, prefix) {
		return false
	}
	repo, number, ok := strings.Cut(strings.TrimPrefix(pr, prefix), "/pull/")
	return ok && strings.EqualFold(repo, upstream) && pullPattern.MatchString(number)
}

func validate(a Addon) error {
	if !idPattern.MatchString(a.ID) || !versionPattern.MatchString(a.Version) ||
		strings.TrimSpace(a.Name) == "" || !validateText(a.Name, 256, false) ||
		!validateText(a.Notes, 8192, true) {
		return errors.New("invalid add-on ID, version, name or notes")
	}
	if !validDLL(a.Plugin) || !guidPattern.MatchString(a.PluginGUID) ||
		!digestPattern.MatchString(a.PluginSHA256) {
		return errors.New("invalid add-on plugin basename, BepInEx GUID or SHA-256")
	}
	if a.ID == "player-sync" {
		if a.Target != "" || a.TargetGUID != "" || a.Before != "" || a.Upstream != project {
			return errors.New("player-sync must name its own upstream repository and omit target fields")
		}
	} else if !validDLL(a.Target) || !guidPattern.MatchString(a.TargetGUID) ||
		!digestPattern.MatchString(a.Before) ||
		strings.EqualFold(a.TargetGUID, a.PluginGUID) || strings.EqualFold(a.Target, a.Plugin) {
		return errors.New("a repair add-on needs an exact target DLL, BepInEx GUID and SHA-256 distinct from its own plugin")
	}
	if a.Upstream != "" {
		if !repoPattern.MatchString(a.Upstream) || strings.HasSuffix(a.Upstream, "/.") ||
			strings.HasSuffix(a.Upstream, "/..") {
			return errors.New("upstream must be a GitHub owner/repository")
		}
		if (a.ID != "player-sync" || a.PR != "") && !validPR(a.PR, a.Upstream) {
			return errors.New("the pull request must belong to the listed upstream repository")
		}
	} else if a.PR != "" {
		return errors.New("a pull request requires an upstream repository")
	}
	archives := []struct{ name, url, digest string }{
		{"Vortex", a.VortexURL, a.VortexSHA256},
		{"Thunderstore", a.ThunderstoreURL, a.ThunderstoreSHA256},
	}
	for _, archive := range archives {
		if !validRelease(archive.url) || !digestPattern.MatchString(archive.digest) {
			return fmt.Errorf("%s needs a ZIP asset URL from the Player Sync GitHub releases and a SHA-256", archive.name)
		}
	}
	if a.VortexListing != "" && !vortexListing.MatchString(a.VortexListing) {
		return errors.New("Vortex listing must point to a Planet Crafter mod page on Nexus Mods")
	}
	if a.ThunderstoreListing != "" && !thunderstoreListing.MatchString(a.ThunderstoreListing) {
		return errors.New("Thunderstore listing must point to a Planet Crafter package page")
	}
	return nil
}

func signingMessage(a Addon) ([]byte, error) {
	a.Signature = ""
	body, err := json.Marshal(a)
	if err != nil {
		return nil, err
	}
	return append([]byte("PlanetCrafter Player Sync add-on v1\n"), body...), nil
}

// Sign validates all listing fields before signing their canonical representation.
func Sign(a Addon, key ed25519.PrivateKey) (Addon, error) {
	if len(key) != ed25519.PrivateKeySize {
		return Addon{}, errors.New("invalid Ed25519 private key length")
	}
	if err := validate(a); err != nil {
		return Addon{}, err
	}
	message, err := signingMessage(a)
	if err != nil {
		return Addon{}, err
	}
	a.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, message))
	return a, nil
}

// Verify validates the signed add-on with the player's pinned public key.
func Verify(a Addon, key ed25519.PublicKey) error {
	if err := validate(a); err != nil {
		return err
	}
	if len(a.Signature) != base64.StdEncoding.EncodedLen(ed25519.SignatureSize) || len(key) != ed25519.PublicKeySize {
		return errors.New("invalid add-on signature or key length")
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(a.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid add-on signature encoding")
	}
	message, err := signingMessage(a)
	if err != nil {
		return err
	}
	if !ed25519.Verify(key, message, sig) {
		return errors.New("add-on signature does not match the configured key")
	}
	return nil
}
