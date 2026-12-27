package livemodule

import (
	"archive/zip"
	"bytes"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
)

const (
	MaxFriendPatchBytes = 32 << 20
	friendPatchSchema   = 1
	friendPatchDomain   = "planetcrafter-player-sync/friend-patch/v1\n"
	friendPatchManifest = "patch.json"
	friendPatchArchive  = "mod.zip"
)

// FriendPatch holds verified metadata and the exact replacement ZIP. Checking
// the target against installed files and applying it are the caller's job.
type FriendPatch struct {
	PluginID       string
	PreviousSHA256 string
	ZIPSHA256      string
	Expires        int64
	ZIP            []byte
}

// The fields and their order are part of the canonical signed payload.
type friendPatchPayload struct {
	Schema         int    `json:"schema"`
	PluginID       string `json:"pluginId"`
	PreviousSHA256 string `json:"previousSha256"`
	ZIPSHA256      string `json:"zipSha256"`
	Expires        int64  `json:"expires"`
}

func (p friendPatchPayload) validate(now time.Time) error {
	if p.Schema != friendPatchSchema || !targetPattern.MatchString(p.PluginID) ||
		!sha256Pattern.MatchString(p.PreviousSHA256) || !sha256Pattern.MatchString(p.ZIPSHA256) {
		return errors.New("invalid signed support patch target or digest")
	}
	if p.Expires <= 0 || p.Expires <= now.Unix() {
		return errors.New("signed support patch has expired")
	}
	return nil
}

// SignFriendPatch wraps a reviewed mod ZIP and identifies the single installed
// plugin build that a receiver may replace automatically.
func SignFriendPatch(pluginID, previousSHA256 string, modZIP []byte, expires int64, now time.Time, key *rsa.PrivateKey) ([]byte, error) {
	if len(modZIP) == 0 || len(modZIP) > MaxFriendPatchBytes {
		return nil, errors.New("replacement mod ZIP is missing or too large")
	}
	if _, err := zip.NewReader(bytes.NewReader(modZIP), int64(len(modZIP))); err != nil {
		return nil, errors.New("replacement mod ZIP could not be opened")
	}
	p := friendPatchPayload{
		Schema:         friendPatchSchema,
		PluginID:       pluginID,
		PreviousSHA256: previousSHA256,
		ZIPSHA256:      digest(modZIP),
		Expires:        expires,
	}
	if err := p.validate(now); err != nil {
		return nil, err
	}
	if key == nil || !usableKey(&key.PublicKey) {
		return nil, errors.New("unsupported support patch signing key")
	}
	payload, err := json.Marshal(p)
	if err != nil {
		return nil, err
	}
	sum := friendPatchDigest(payload)
	signature, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
	if err != nil {
		return nil, errors.New("could not sign the support patch")
	}
	manifest, err := json.Marshal(envelope{
		Payload:   base64.StdEncoding.EncodeToString(payload),
		Signature: base64.StdEncoding.EncodeToString(signature),
	})
	if err != nil {
		return nil, err
	}
	return wrapFriendPatch(manifest, modZIP)
}

func wrapFriendPatch(manifest, modZIP []byte) ([]byte, error) {
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	for _, member := range []struct {
		name string
		data []byte
	}{{friendPatchManifest, manifest}, {friendPatchArchive, modZIP}} {
		file, err := writer.CreateHeader(&zip.FileHeader{Name: member.name, Method: zip.Store})
		if err != nil {
			return nil, err
		}
		if _, err := file.Write(member.data); err != nil {
			return nil, err
		}
	}
	if err := writer.Close(); err != nil {
		return nil, err
	}
	if buffer.Len() > MaxFriendPatchBytes {
		return nil, errors.New("signed support patch exceeds the delivery size limit")
	}
	return buffer.Bytes(), nil
}

// OpenFriendPatch recognizes a support patch by its reserved ZIP entry names.
// A malformed patch always returns an error, so it cannot fall back to normal
// mod installation. An ordinary ZIP returns recognized=false, err=nil.
func OpenFriendPatch(data []byte, now time.Time) (patch FriendPatch, recognized bool, err error) {
	return openFriendPatch(data, now, func() (*rsa.PublicKey, error) { return parsePublicKey(publicKeyDER) })
}

func openFriendPatch(data []byte, now time.Time, verificationKey func() (*rsa.PublicKey, error)) (FriendPatch, bool, error) {
	if len(data) == 0 || len(data) > MaxFriendPatchBytes {
		return FriendPatch{}, false, errors.New("received ZIP is missing or too large")
	}
	reader, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return FriendPatch{}, false, errors.New("received ZIP could not be opened")
	}
	var manifest, archive *zip.File
	found := false
	for _, file := range reader.File {
		switch {
		case strings.EqualFold(file.Name, friendPatchManifest):
			found = true
			manifest = file
		case strings.EqualFold(file.Name, friendPatchArchive):
			found = true
			archive = file
		}
	}
	if !found {
		return FriendPatch{}, false, nil
	}
	if len(reader.File) != 2 || manifest == nil || archive == nil ||
		manifest.Name != friendPatchManifest || archive.Name != friendPatchArchive {
		return FriendPatch{}, true, errors.New("a signed support patch must contain patch.json and mod.zip")
	}
	metadata, err := readFriendPatchMember(manifest, MaxBytes)
	if err != nil {
		return FriendPatch{}, true, err
	}
	key, err := verificationKey()
	if err != nil {
		return FriendPatch{}, true, err
	}
	p, err := verifyFriendPatchPayload(metadata, now, key)
	if err != nil {
		return FriendPatch{}, true, err
	}
	modZIP, err := readFriendPatchMember(archive, MaxFriendPatchBytes)
	if err != nil {
		return FriendPatch{}, true, err
	}
	if digest(modZIP) != p.ZIPSHA256 {
		return FriendPatch{}, true, errors.New("replacement mod ZIP differs from the signed digest")
	}
	return FriendPatch{
		PluginID:       p.PluginID,
		PreviousSHA256: p.PreviousSHA256,
		ZIPSHA256:      p.ZIPSHA256,
		Expires:        p.Expires,
		ZIP:            modZIP,
	}, true, nil
}

func readFriendPatchMember(file *zip.File, limit int) ([]byte, error) {
	// Store keeps processing bounded and preserves the exact inner ZIP.
	if !file.Mode().IsRegular() || file.Method != zip.Store ||
		file.UncompressedSize64 == 0 || file.UncompressedSize64 > uint64(limit) ||
		file.CompressedSize64 != file.UncompressedSize64 {
		return nil, errors.New("invalid signed support patch member size or format")
	}
	reader, err := file.Open()
	if err != nil {
		return nil, errors.New("could not open the signed support patch member")
	}
	defer reader.Close()
	data, err := io.ReadAll(io.LimitReader(reader, int64(file.UncompressedSize64)+1))
	if err != nil || uint64(len(data)) != file.UncompressedSize64 {
		return nil, errors.New("signed support patch member failed verification")
	}
	return data, nil
}

func verifyFriendPatchPayload(metadata []byte, now time.Time, key *rsa.PublicKey) (friendPatchPayload, error) {
	var signed envelope
	if !parseCanonical(metadata, &signed, true) {
		return friendPatchPayload{}, errors.New("invalid signed support patch envelope")
	}
	payload, payloadErr := decodeBase64(signed.Payload)
	signature, signatureErr := decodeBase64(signed.Signature)
	if payloadErr != nil || signatureErr != nil || !usableKey(key) || len(signature) != key.Size() {
		return friendPatchPayload{}, errors.New("support patch signature did not verify")
	}
	sum := friendPatchDigest(payload)
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, sum[:], signature); err != nil {
		return friendPatchPayload{}, errors.New("support patch signature did not verify")
	}
	var p friendPatchPayload
	if !parseCanonical(payload, &p, false) {
		return friendPatchPayload{}, errors.New("support patch metadata is not canonical")
	}
	if err := p.validate(now); err != nil {
		return friendPatchPayload{}, err
	}
	return p, nil
}

func friendPatchDigest(payload []byte) [sha256.Size]byte {
	return sha256.Sum256(append([]byte(friendPatchDomain), payload...))
}
