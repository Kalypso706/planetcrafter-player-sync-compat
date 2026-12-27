package desktop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"
)

const (
	supportInvitePrefix = "PSHELP-"
	supportDomain       = "player-sync/support/v1/"
	supportProtocol     = "PSHELP/1"
	supportWireLimit    = 1024
)

type supportTransport struct {
	exchange packExchangeHTTP
	relay    friendRelayHTTP
}

type supportHandshake struct {
	Protocol  string           `json:"protocol"`
	Challenge string           `json:"challenge"`
	Reader    friendRelayGrant `json:"reader"`
}

func canonicalSupportInvite(code string) (string, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if !strings.HasPrefix(code, supportInvitePrefix) {
		return "", errPackInviteInvalid
	}
	return canonicalPackInvite(strings.TrimPrefix(code, supportInvitePrefix))
}

func decodeSupport(raw []byte, target any) bool {
	if len(raw) > supportWireLimit {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(target) == nil && errors.Is(d.Decode(new(any)), io.EOF)
}

func (h supportTransport) sendHandshake(ctx context.Context, keys packExchangeKeys, challenge string, slot *friendRelay) error {
	raw, err := json.Marshal(supportHandshake{Protocol: supportProtocol, Challenge: challenge, Reader: slot.grant})
	if err != nil {
		return err
	}
	_, err = h.exchange.publish(ctx, keys, string(raw))
	return err
}

func (h supportTransport) receiveHandshake(ctx context.Context, keys packExchangeKeys) (string, *friendRelay, error) {
	raw, err := h.exchange.claimPayload(ctx, keys, supportWireLimit)
	if err != nil {
		return "", nil, err
	}
	var handshake supportHandshake
	if !decodeSupport(raw, &handshake) || handshake.Protocol != supportProtocol || !validSupportChallenge(handshake.Challenge) {
		return "", nil, errPackExchangeData
	}
	reader, err := h.relay.connect(handshake.Reader, time.Now())
	if err != nil {
		return "", nil, errPackExchangeData
	}
	return handshake.Challenge, reader, nil
}

func validSupportChallenge(challenge string) bool {
	return len(challenge) == 32 && strings.IndexFunc(challenge, func(ch rune) bool {
		return !strings.ContainsRune("0123456789abcdef", ch)
	}) == -1
}

func supportPhrase(challenge string, player, helper *friendRelay) string {
	sum := sha256.Sum256([]byte(supportDomain + "phrase/" + challenge + "/" +
		player.grant.Read + "/" + player.grant.Key + "/" + helper.grant.Read + "/" + helper.grant.Key))
	words := strings.ToUpper(hex.EncodeToString(sum[:4]))
	return words[:4] + "-" + words[4:]
}
