// Package repair verifies and applies an approved delta to an exact installed DLL.
package repair

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	MaxData = 4 * 1024 * 1024
	MaxDLL  = 32 * 1024 * 1024
)

type Patch struct {
	ID        string `json:"id"`
	Mod       string `json:"mod"`
	Version   string `json:"version"`
	Before    string `json:"before"`
	After     string `json:"after"`
	Notes     string `json:"notes"`
	PR        string `json:"pr"`
	Data      string `json:"data"`
	Signature string `json:"signature"`
}

var (
	idPattern  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_-]{0,79}$`)
	dllPattern = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_ .-]{0,123}\.[dD][lL][lL]$`)
	shaPattern = regexp.MustCompile(`^[a-f0-9]{64}$`)
)

func digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (p Patch) message() ([]byte, error) {
	p.Signature = ""
	return json.Marshal(p)
}

func validMetadata(p Patch) error {
	if !idPattern.MatchString(p.ID) || !dllPattern.MatchString(p.Mod) || !filepath.IsLocal(p.Mod) {
		return errors.New("repair requires a safe ID and DLL basename")
	}
	if strings.TrimSpace(p.Version) == "" || len(p.Version) > 128 ||
		len(p.Notes) > 4096 || len(p.PR) > 512 {
		return errors.New("invalid repair metadata length")
	}
	if !shaPattern.MatchString(p.Before) || !shaPattern.MatchString(p.After) || p.Before == p.After {
		return errors.New("repair requires two distinct SHA-256 digests")
	}
	if len(p.Data) == 0 || len(p.Data) > MaxData {
		return errors.New("repair data exceeds its size limit")
	}
	return nil
}

// Verify checks the metadata, signature and binary delta format.
func Verify(p Patch, key ed25519.PublicKey) error {
	if err := validMetadata(p); err != nil {
		return err
	}
	if len(p.Signature) != base64.StdEncoding.EncodedLen(ed25519.SignatureSize) ||
		len(key) != ed25519.PublicKeySize {
		return errors.New("invalid repair signing key or signature")
	}
	sig, err := base64.StdEncoding.Strict().DecodeString(p.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize {
		return errors.New("invalid repair signing key or signature")
	}
	message, err := p.message()
	if err != nil {
		return err
	}
	if !ed25519.Verify(key, message, sig) {
		return errors.New("repair signature does not match configured key")
	}
	_, err = decodeDelta(p.Data)
	return err
}

// Sign constructs the delta and signs the canonical JSON manifest.
func Sign(p Patch, before, after []byte, key ed25519.PrivateKey) (Patch, error) {
	if len(key) != ed25519.PrivateKeySize {
		return Patch{}, errors.New("invalid Ed25519 private key")
	}
	if len(before) == 0 || len(after) == 0 || len(before) > MaxDLL || len(after) > MaxDLL {
		return Patch{}, fmt.Errorf("both DLLs must be between 1 and %d bytes", MaxDLL)
	}
	data, err := encodeDelta(before, after)
	if err != nil {
		return Patch{}, err
	}
	p.Before, p.After, p.Data = digest(before), digest(after), data
	if err := validMetadata(p); err != nil {
		return Patch{}, err
	}
	message, err := p.message()
	if err != nil {
		return Patch{}, err
	}
	p.Signature = base64.StdEncoding.EncodeToString(ed25519.Sign(key, message))
	return p, nil
}
