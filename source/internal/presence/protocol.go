// Package presence exchanges advisory availability hints. Presence never
// authorizes a transfer, a game launch, or admission to a multiplayer world.
package presence

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"time"
)

const (
	Path          = "/api/presence/v1"
	PulseInterval = 15 * time.Second
	PeerLifetime  = 45 * time.Second
	MaxTags       = 512
	MaxPeers      = MaxTags
	MaxResponse   = 64 << 10

	tokenBytes = 32
	digestSize = sha256.Size * 2
)

type PulseRequest struct {
	State string   `json:"state"`
	Tags  []string `json:"tags"`
}

type Peer struct {
	Tag   string `json:"tag"`
	State string `json:"state"`
}

type PulseResponse struct {
	Lease string `json:"lease,omitempty"`
	Peers []Peer `json:"peers"`
}

// Tag lets a desktop match a local Steam friend without transmitting either
// SteamID. The side prefix distinguishes a local report from the reciprocal
// report. Anyone who knows the two SteamIDs can compute these hints.
func Tag(self, peer string) string {
	if self == peer || !ValidSteamID(self) || !ValidSteamID(peer) {
		return ""
	}
	first, second, side := self, peer, "0"
	if first > second {
		first, second, side = second, first, "1"
	}
	digest := sha256.Sum256([]byte("playersync presence v1\x00" + first + "\x00" + second))
	return side + hex.EncodeToString(digest[:])
}

func Complement(tag string) string {
	if !ValidTag(tag) {
		return ""
	}
	if tag[0] == '0' {
		return "1" + tag[1:]
	}
	return "0" + tag[1:]
}

func ValidTag(tag string) bool {
	if len(tag) != 1+digestSize || (tag[0] != '0' && tag[0] != '1') {
		return false
	}
	for _, ch := range tag[1:] {
		if !(ch >= 'a' && ch <= 'f') && !(ch >= '0' && ch <= '9') {
			return false
		}
	}
	return true
}

func ValidSteamID(text string) bool {
	// SteamID64 stores universe, account type, instance and account number.
	const publicIndividualDesktop = uint64(1)<<56 | uint64(1)<<52 | uint64(1)<<32
	if len(text) != 17 {
		return false
	}
	value, err := strconv.ParseUint(text, 10, 64)
	return err == nil && value > publicIndividualDesktop &&
		value <= publicIndividualDesktop+(1<<32)-1 && strconv.FormatUint(value, 10) == text
}

func ValidState(state string) bool {
	switch state {
	case "idle", "preparing", "ready", "hosting", "playing":
		return true
	default:
		return false
	}
}

func ValidToken(token string) bool {
	if len(token) != base64.RawURLEncoding.EncodedLen(tokenBytes) {
		return false
	}
	data, err := base64.RawURLEncoding.Strict().DecodeString(token)
	return err == nil && len(data) == tokenBytes
}
