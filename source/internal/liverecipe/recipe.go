// Package liverecipe authenticates bounded declarations for known in-game hooks.
package liverecipe

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/desktopupdate"
)

const (
	MaxBytes    = 4096
	Schema      = 1
	MaxRevision = 1<<31 - 1
	HUDPowerID  = "hud-power"

	hudTarget  = "sangbigye.planetcrafter.hudmetrics"
	hudVersion = "1.1.0"
	hudSHA256  = "3ad96d4f9a35e6491c0757eb987e785c2dad2c87093154ef4a29386c01b0c5e7"
	hudHook    = "hud.power"
	domain     = "planetcrafter-player-sync/live-recipe/v1\n"
	maxText    = 80
)

var ErrExpired = errors.New("live recipe has expired")

// Field order and JSON names are part of the signed v1 wire format.
type Recipe struct {
	Schema   int    `json:"schema"`
	ID       string `json:"id"`
	Revision int    `json:"revision"`
	Expires  int64  `json:"expires"`
	Revoked  bool   `json:"revoked"`
	Target   string `json:"target"`
	Version  string `json:"version"`
	SHA256   string `json:"sha256"`
	Hook     string `json:"hook"`
	Pattern  string `json:"pattern"`
	Guard    string `json:"guard"`
	Output   string `json:"output"`
}

type signedRecipe struct {
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

func (r Recipe) validate() error {
	if r.Schema != Schema || r.ID != HUDPowerID ||
		r.Revision < 1 || r.Revision > MaxRevision || r.Expires <= 0 {
		return errors.New("unsupported live recipe identity or revision")
	}
	if r.Target != hudTarget || r.Version != hudVersion || r.SHA256 != hudSHA256 || r.Hook != hudHook {
		return errors.New("unsupported live recipe target or hook")
	}
	if r.Revoked {
		if r.Pattern != "" || r.Guard != "" || r.Output != "" {
			return errors.New("a revocation must have empty behavior fields")
		}
		return nil
	}
	switch r.Guard {
	case "0-1=2", "1-0=2", "0+1=2":
	default:
		return errors.New("unsupported live recipe guard")
	}
	if !validTemplate(r.Pattern, true) || !validTemplate(r.Output, false) {
		return errors.New("unsupported live recipe template")
	}
	return nil
}

func (r Recipe) fresh(now time.Time) error {
	if r.Expires <= now.Unix() {
		return ErrExpired
	}
	return nil
}

func validTemplate(s string, input bool) bool {
	if len(s) == 0 || len(s) > maxText {
		return false
	}
	var slots, seen, previousEnd int
	for i := 0; i < len(s); {
		c := s[i]
		if c == '{' {
			if i+2 >= len(s) || s[i+1] < '0' || s[i+1] > '2' || s[i+2] != '}' {
				return false
			}
			bit := 1 << (s[i+1] - '0')
			if input && (seen&bit != 0 || slots > 0 && i == previousEnd) {
				return false
			}
			seen |= bit
			slots++
			i += 3
			previousEnd = i
			continue
		}
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z':
		case !input && c >= '0' && c <= '9':
		case strings.ContainsRune(" .,:/%()+-=", rune(c)):
		default:
			return false
		}
		i++
	}
	if input {
		return seen == 7 && slots == 3
	}
	return slots >= 1 && slots <= 4
}

// ParseDraft reads a canonical recipe object with optional JSON whitespace.
// Comparing the compact form rejects missing, unknown, repeated and retyped
// fields before signing.
func ParseDraft(data []byte, now time.Time) (Recipe, error) {
	r, err := parseRecipe(data, true)
	if err != nil {
		return Recipe{}, err
	}
	if err := r.fresh(now); err != nil {
		return Recipe{}, err
	}
	return r, nil
}

func parseRecipe(data []byte, allowWhitespace bool) (Recipe, error) {
	var r Recipe
	if len(data) == 0 || len(data) > MaxBytes || json.Unmarshal(data, &r) != nil ||
		!matchesCanonical(data, r.canonical(), allowWhitespace) {
		return Recipe{}, errors.New("live recipe payload is not canonical")
	}
	if err := r.validate(); err != nil {
		return Recipe{}, err
	}
	return r, nil
}

func (r Recipe) canonical() []byte {
	// Recipe has only strings, integers and a boolean. json.Marshal cannot
	// fail for this fixed struct.
	data, _ := json.Marshal(r)
	return data
}

func matchesCanonical(data, canonical []byte, allowWhitespace bool) bool {
	if !allowWhitespace {
		return bytes.Equal(data, canonical)
	}
	var compact bytes.Buffer
	return json.Compact(&compact, data) == nil && bytes.Equal(compact.Bytes(), canonical)
}

// Digest identifies the canonical payload without a signature or time of use.
func Digest(r Recipe) string {
	digest := sha256.Sum256(r.canonical())
	return hex.EncodeToString(digest[:])
}

// Sign builds a portable envelope. Shipping verifiers accept only the pinned
// session release key, and the release command verifies its output with it.
func Sign(r Recipe, now time.Time, key ed25519.PrivateKey) ([]byte, error) {
	if err := r.validate(); err != nil {
		return nil, err
	}
	if err := r.fresh(now); err != nil {
		return nil, err
	}
	if len(key) != ed25519.PrivateKeySize {
		return nil, errors.New("invalid live recipe signing key")
	}
	payload := r.canonical()
	signed := signedRecipe{
		Payload:   base64.StdEncoding.EncodeToString(payload),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, append([]byte(domain), payload...))),
	}
	data, err := json.Marshal(signed)
	if err != nil || len(data) > MaxBytes {
		return nil, errors.New("live recipe envelope exceeds the supported size")
	}
	return data, nil
}

// Verify authenticates an envelope and checks its deadline before activation.
func Verify(data []byte, now time.Time) (Recipe, error) {
	r, err := VerifyArchived(data)
	if err != nil {
		return Recipe{}, err
	}
	if err := r.fresh(now); err != nil {
		return Recipe{}, err
	}
	return r, nil
}

// VerifyArchived authenticates expired as well as current evidence for revision
// and revocation floors. Use Verify when deciding whether a recipe may run.
func VerifyArchived(data []byte) (Recipe, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(desktopupdate.SessionPublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		return Recipe{}, errors.New("invalid embedded live recipe verification key")
	}
	return verifyWithKey(data, ed25519.PublicKey(key))
}

func verifyWithKey(data []byte, key ed25519.PublicKey) (Recipe, error) {
	var envelope signedRecipe
	if len(data) == 0 || len(data) > MaxBytes || json.Unmarshal(data, &envelope) != nil {
		return Recipe{}, errors.New("invalid live recipe envelope")
	}
	canonical, _ := json.Marshal(envelope)
	if !matchesCanonical(data, canonical, true) {
		return Recipe{}, errors.New("live recipe envelope is not canonical")
	}
	payload, payloadErr := decodeBase64(envelope.Payload)
	signature, signatureErr := decodeBase64(envelope.Signature)
	if payloadErr != nil || signatureErr != nil || len(signature) != ed25519.SignatureSize ||
		len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, append([]byte(domain), payload...), signature) {
		return Recipe{}, errors.New("live recipe signature did not verify")
	}
	return parseRecipe(payload, false)
}

func decodeBase64(value string) ([]byte, error) {
	data, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || base64.StdEncoding.EncodeToString(data) != value {
		return nil, errors.New("invalid live recipe base64 encoding")
	}
	return data, nil
}
