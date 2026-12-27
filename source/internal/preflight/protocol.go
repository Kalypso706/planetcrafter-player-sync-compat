package preflight

import (
	"encoding/hex"
	"strings"
	"time"
)

const (
	Path             = "/api/preflight/v1/session"
	LandingPath      = "/prepare"
	LandingScript    = "/prepare.js"
	Lifetime         = 30 * time.Minute
	BulkTimeout      = 5 * time.Minute
	MaxManifestBytes = 256 << 10
	MaxBlobBytes     = 64 << 20
	MaxBundleBytes   = 256 << 20
	MaxBlobs         = 256
	SealOverhead     = 28 // AES-GCM nonce and tag.
	ExpiryHeader     = "PlayerSync-Expires"
)

// IsDigest accepts only the canonical lowercase hexadecimal representation.
func IsDigest(s string) bool {
	if len(s) != 64 || strings.ToLower(s) != s {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// CreateRequest contains opaque blob handles and ciphertext lengths.
type CreateRequest struct {
	GuestDigest string           `json:"guest_digest"`
	Blobs       map[string]int64 `json:"blobs"`
}

type Expiration struct {
	Expires int64 `json:"expires"`
}

type ReadyNotice struct {
	Guest string `json:"guest"`
}

type ReadyCount struct {
	Count int `json:"count"`
}
