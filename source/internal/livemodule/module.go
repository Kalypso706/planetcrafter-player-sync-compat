// Package livemodule authenticates the descriptor and exact bytes of reviewed
// modules. Runtime permission and loaded-target checks belong to the bridge.
package livemodule

import (
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

const (
	Schema      = 1
	MaxBytes    = 8192
	MaxDLLBytes = 512 << 10
	KeyBits     = 3072
	KeyExponent = 65537
	maxRevision = 1<<31 - 1
	domain      = "planetcrafter-player-sync/live-module/v1\n"
)

var (
	ErrExpired     = errors.New("live module has expired")
	ErrUnavailable = errors.New("no usable live module verification key is configured")
	idPattern      = regexp.MustCompile(`^[a-z][a-z0-9.-]{0,47}$`)
	targetPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	versionPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,63}$`)
	sha256Pattern  = regexp.MustCompile(`^[a-f0-9]{64}$`)
	entryPattern   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)+$`)
)

// Field order and JSON names are part of the signed wire format.
type Module struct {
	Schema       int    `json:"schema"`
	ID           string `json:"id"`
	Revision     int    `json:"revision"`
	Expires      int64  `json:"expires"`
	Revoked      bool   `json:"revoked"`
	Target       string `json:"target"`
	Version      string `json:"version"`
	SHA256       string `json:"sha256"`
	ModuleSHA256 string `json:"moduleSha256"`
	Entry        string `json:"entry"`
	Summary      string `json:"summary"`
}

type envelope struct {
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

func (m Module) validate() error {
	if m.Schema != Schema || m.Revision < 1 || m.Revision > maxRevision || m.Expires <= 0 ||
		!idPattern.MatchString(m.ID) || m.ID == "hud-power" {
		return errors.New("unsupported live module identity or revision")
	}
	if !targetPattern.MatchString(m.Target) || !versionPattern.MatchString(m.Version) || !sha256Pattern.MatchString(m.SHA256) {
		return errors.New("unsupported live module target")
	}
	if !validSummary(m.Summary) {
		return errors.New("unsupported live module summary")
	}
	if m.Revoked {
		if m.ModuleSHA256 != "" || m.Entry != "" {
			return errors.New("a live module revocation must omit assembly and entry values")
		}
		return nil
	}
	if !sha256Pattern.MatchString(m.ModuleSHA256) || len(m.Entry) > 160 || !entryPattern.MatchString(m.Entry) {
		return errors.New("unsupported live module assembly digest or entry type")
	}
	return nil
}

func validSummary(summary string) bool {
	if len(summary) == 0 || len(summary) > 160 || strings.TrimSpace(summary) != summary {
		return false
	}
	for i := range len(summary) {
		c := summary[i]
		if c < ' ' || c > '~' || strings.ContainsRune("\"\\&<>", rune(c)) {
			return false
		}
	}
	return true
}

func (m Module) fresh(now time.Time) error {
	if m.Expires <= now.Unix() {
		return ErrExpired
	}
	return nil
}

// ParseDraft fills the module digest from the exact DLL bytes selected by the
// signer. A draft with a populated digest must match that DLL.
func ParseDraft(data []byte, moduleSHA256 string, now time.Time) (Module, error) {
	var m Module
	if !parseCanonical(data, &m, true) {
		return Module{}, errors.New("live module draft is not canonical")
	}
	if m.Revoked {
		if moduleSHA256 != "" {
			return Module{}, errors.New("a live module revocation cannot carry an assembly")
		}
	} else {
		if !sha256Pattern.MatchString(moduleSHA256) || m.ModuleSHA256 != "" && m.ModuleSHA256 != moduleSHA256 {
			return Module{}, errors.New("assembly digest differs from the live module draft")
		}
		m.ModuleSHA256 = moduleSHA256
	}
	if err := m.validate(); err != nil {
		return Module{}, err
	}
	if err := m.fresh(now); err != nil {
		return Module{}, err
	}
	return m, nil
}

// Digest identifies the canonical payload, independent of the signature.
func Digest(m Module) string {
	data, _ := json.Marshal(m)
	return digest(data)
}

// VerifyDLL checks the exact immutable bytes before they are written or loaded.
func VerifyDLL(m Module, data []byte) error {
	if m.Revoked || len(data) == 0 || len(data) > MaxDLLBytes || digest(data) != m.ModuleSHA256 {
		return errors.New("live module assembly size or digest did not match")
	}
	return nil
}

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// Sign issues a manifest with a caller-provided authoring key. Runtime
// verifiers only accept the embedded public key.
func Sign(m Module, now time.Time, key *rsa.PrivateKey) ([]byte, error) {
	if err := m.validate(); err != nil {
		return nil, err
	}
	if err := m.fresh(now); err != nil {
		return nil, err
	}
	if key == nil || !usableKey(&key.PublicKey) {
		return nil, errors.New("unsupported live module signing key")
	}
	payload, _ := json.Marshal(m)
	sum := signedDigest(payload)
	signature, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
	if err != nil {
		return nil, errors.New("could not sign live module manifest")
	}
	return json.Marshal(envelope{
		Payload:   base64.StdEncoding.EncodeToString(payload),
		Signature: base64.StdEncoding.EncodeToString(signature),
	})
}

// Verify authenticates the manifest and enforces its activation deadline.
func Verify(data []byte, now time.Time) (Module, error) {
	m, err := VerifyArchived(data)
	if err != nil {
		return Module{}, err
	}
	if err := m.fresh(now); err != nil {
		return Module{}, err
	}
	return m, nil
}

// VerifyArchived authenticates even expired manifests when rebuilding
// revision floors. Call Verify before activating a module.
func VerifyArchived(data []byte) (Module, error) {
	key, err := parsePublicKey(publicKeyDER)
	if err != nil {
		return Module{}, err
	}
	return verifyWithKey(data, key)
}

func parsePublicKey(pin string) (*rsa.PublicKey, error) {
	if len(pin) == 0 || len(pin) > MaxBytes {
		return nil, ErrUnavailable
	}
	der, err := decodeBase64(pin)
	if err != nil {
		return nil, ErrUnavailable
	}
	value, err := x509.ParsePKIXPublicKey(der)
	key, _ := value.(*rsa.PublicKey)
	if err != nil || !usableKey(key) {
		return nil, ErrUnavailable
	}
	return key, nil
}

func usableKey(key *rsa.PublicKey) bool {
	return key != nil && key.N != nil && key.N.BitLen() == KeyBits && key.E == KeyExponent
}

func verifyWithKey(data []byte, key *rsa.PublicKey) (Module, error) {
	var signed envelope
	if !parseCanonical(data, &signed, true) {
		return Module{}, errors.New("invalid live module envelope")
	}
	payload, payloadErr := decodeBase64(signed.Payload)
	signature, signatureErr := decodeBase64(signed.Signature)
	if payloadErr != nil || signatureErr != nil || !usableKey(key) || len(signature) != key.Size() {
		return Module{}, errors.New("live module signature did not verify")
	}
	sum := signedDigest(payload)
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], signature); err != nil {
		return Module{}, errors.New("live module signature did not verify")
	}
	var m Module
	if !parseCanonical(payload, &m, false) {
		return Module{}, errors.New("live module payload is not canonical")
	}
	if err := m.validate(); err != nil {
		return Module{}, err
	}
	return m, nil
}

func signedDigest(payload []byte) [sha256.Size]byte {
	return sha256.Sum256(append([]byte(domain), payload...))
}

func parseCanonical[T any](data []byte, output *T, allowWhitespace bool) bool {
	if len(data) == 0 || len(data) > MaxBytes || json.Unmarshal(data, output) != nil {
		return false
	}
	canonical, err := json.Marshal(output)
	if err != nil {
		return false
	}
	if !allowWhitespace {
		return bytes.Equal(data, canonical)
	}
	var compact bytes.Buffer
	return json.Compact(&compact, data) == nil && bytes.Equal(compact.Bytes(), canonical)
}

func decodeBase64(s string) ([]byte, error) {
	data, err := base64.StdEncoding.Strict().DecodeString(s)
	if err != nil || base64.StdEncoding.EncodeToString(data) != s {
		return nil, errors.New("invalid live module base64 encoding")
	}
	return data, nil
}
