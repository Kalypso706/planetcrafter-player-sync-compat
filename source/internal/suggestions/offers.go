// Package suggestions defines the public, reference-only suggestion feed.
package suggestions

import (
	"errors"
	"path/filepath"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"planetcrafter-player-sync/internal/repair"
)

const (
	KindMod             = "mod"
	KindPatch           = "patch"
	MaxOffers           = 64
	MaxResponseBytes    = 128 << 10
	PatchCatalogue      = "/api/patches"
	ViewerID            = "interplanetaryinventoryviewer"
	ViewerSHA256        = "e4335f5464a562aba194e8e1f1be664f7b56302208993c06c361538acb48420a"
	ViewerArchiveSHA256 = "b03b9037f7f931eae03416a76bd88696142e8792f20ccbe668731fbc32f5ba18"
)

type Offer struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Version string `json:"version"`
	URL     string `json:"url"`
	SHA256  string `json:"sha256"`
}

func Viewer() Offer {
	return Offer{
		ID: ViewerID, Kind: KindMod, Name: "Interplanetary Inventory Viewer",
		Version: "1.0.0", URL: "https://www.nexusmods.com/planetcrafter/mods/288",
		SHA256: ViewerSHA256,
	}
}

// Patch maps an independently verified repair to its lightweight reference.
// Consumers must verify the repair itself and check its active status.
func Patch(p repair.Patch) (Offer, error) {
	o := Offer{
		ID: p.ID, Kind: KindPatch, Name: p.Mod, Version: p.Version,
		URL: PatchCatalogue, SHA256: p.After,
	}
	return o, o.Validate()
}

var (
	patchID  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,79}$`)
	patchDLL = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_ .-]{0,123}\.[dD][lL][lL]$`)
	digest   = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func (o Offer) Validate() error {
	switch o.Kind {
	case KindMod:
		if o == Viewer() {
			return nil
		}
	case KindPatch:
		if o.URL == PatchCatalogue && patchID.MatchString(o.ID) &&
			patchDLL.MatchString(o.Name) && filepath.IsLocal(o.Name) &&
			strings.TrimSpace(o.Version) != "" && len(o.Version) <= 128 &&
			utf8.ValidString(o.Version) && strings.IndexFunc(o.Version, unicode.IsControl) < 0 &&
			digest.MatchString(o.SHA256) {
			return nil
		}
	}
	return errors.New("unsupported suggestion reference")
}
