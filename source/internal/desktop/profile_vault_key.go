package desktop

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"time"
)

const (
	profileVaultDesktopTokenEnv = "PS_PROFILE_VAULT_DESKTOP_TOKEN"
	profileVaultChallengeHeader = "X-Profile-Vault-Challenge"
	profileVaultLocalDomain     = "player-sync/vault/local/"
)

type profileVaultKeyBinding struct {
	token        [32]byte
	ready        bool
	challenge    string
	challengedAt time.Time
	retryAt      time.Time
}

func newProfileVaultState() profileVaultState {
	raw := os.Getenv(profileVaultDesktopTokenEnv)
	_ = os.Unsetenv(profileVaultDesktopTokenEnv)
	token, ok := profileVaultHexToken(raw)
	return profileVaultState{
		wake:    make(chan struct{}, 1),
		binding: profileVaultKeyBinding{token: token, ready: ok && token != ([32]byte{})},
	}
}

func profileVaultHexToken(raw string) ([32]byte, bool) {
	var token [32]byte
	if len(raw) != hex.EncodedLen(len(token)) {
		return token, false
	}
	n, err := hex.Decode(token[:], []byte(raw))
	return token, err == nil && n == len(token) && hex.EncodeToString(token[:]) == raw
}

func profileVaultLocalMAC(token [32]byte, domain, challenge, csrf, suffix string) []byte {
	mac := hmac.New(sha256.New, token[:])
	mac.Write([]byte(profileVaultLocalDomain + domain + "/v1\n" + challenge + "\n" + csrf + suffix))
	return mac.Sum(nil)
}

func (a *App) profileVaultLocalAuth(r *http.Request) (string, bool) {
	challenge := r.Header.Get(profileVaultChallengeHeader)
	_, valid := profileVaultHexToken(challenge)
	return challenge, valid && r.Header.Get("Origin") == "http://"+a.address &&
		subtle.ConstantTimeCompare([]byte(r.Header.Get("X-CSRF-Token")), []byte(a.csrf)) == 1
}

func profileVaultBool(value bool) string {
	if value {
		return "1"
	}
	return "0"
}

func (a *App) getProfileVaultKey(w http.ResponseWriter, r *http.Request) {
	challenge, ok := a.profileVaultLocalAuth(r)
	now := time.Now()
	a.mu.Lock()
	b := &a.profileVault.binding
	if !ok || !b.ready {
		a.mu.Unlock()
		writeError(w, http.StatusForbidden, errors.New("could not verify the Player Sync desktop"))
		return
	}
	enabled := a.config.ProfileVaultEnabled || a.config.ProfileVaultDelete
	needsKey := enabled && !a.profileVault.hasOwner && a.config.Server == defaultService && !now.Before(b.retryAt)
	if needsKey {
		b.challenge, b.challengedAt = challenge, now
	}
	proof := profileVaultLocalMAC(b.token, "response", challenge, a.csrf, "\n"+profileVaultBool(enabled)+"\n"+profileVaultBool(needsKey))
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, struct {
		Enabled  bool   `json:"enabled"`
		NeedsKey bool   `json:"needsKey"`
		Proof    string `json:"proof"`
	}{enabled, needsKey, hex.EncodeToString(proof)})
}

type profileVaultKeyPayload struct {
	Status string `json:"status"`
	Key    string `json:"key,omitempty"`
}

func decodeProfileVaultKey(token [32]byte, challenge, csrf, sealed string) ([32]byte, bool, error) {
	var key [32]byte
	invalid := errors.New("could not verify the Player Sync desktop key")
	raw, err := base64.RawURLEncoding.Strict().DecodeString(sealed)
	if err != nil || len(raw) < 28 || len(raw) > 300 {
		return key, false, invalid
	}
	secret := profileVaultLocalMAC(token, "request", challenge, csrf, "")
	block, err := aes.NewCipher(secret)
	clear(secret)
	if err != nil {
		return key, false, invalid
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return key, false, invalid
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return key, false, invalid
	}
	defer clear(plain)
	var payload profileVaultKeyPayload
	decoder := json.NewDecoder(bytes.NewReader(plain))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&payload); err != nil {
		return key, false, invalid
	}
	var extra any
	if decoder.Decode(&extra) != io.EOF {
		return key, false, invalid
	}
	switch payload.Status {
	case "unavailable":
		if payload.Key == "" {
			return key, false, nil
		}
	case "ready":
		if len(payload.Key) != base64.RawURLEncoding.EncodedLen(len(key)) {
			return key, false, invalid
		}
		n, err := base64.RawURLEncoding.Strict().Decode(key[:], []byte(payload.Key))
		if err == nil && n == len(key) && key != ([32]byte{}) {
			return key, true, nil
		}
	}
	clear(key[:])
	return key, false, invalid
}

func (a *App) postProfileVaultKey(w http.ResponseWriter, r *http.Request) {
	challenge, authenticated := a.profileVaultLocalAuth(r)
	var form struct {
		Sealed string `json:"sealed"`
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1024)
	if !readJSON(w, r, &form) {
		return
	}
	now := time.Now()
	a.mu.Lock()
	v := &a.profileVault
	if !authenticated || !v.binding.ready || challenge != v.binding.challenge ||
		now.Sub(v.binding.challengedAt) > 15*time.Second || v.hasOwner ||
		(!a.config.ProfileVaultEnabled && !a.config.ProfileVaultDelete) || a.config.Server != defaultService {
		a.vaultCountLocked("local key handoffs rejected")
		a.mu.Unlock()
		writeError(w, http.StatusForbidden, errors.New("could not verify the Player Sync desktop"))
		return
	}
	owner, ready, err := decodeProfileVaultKey(v.binding.token, challenge, a.csrf, form.Sealed)
	defer clear(owner[:])
	if err != nil {
		a.vaultCountLocked("local key handoffs rejected")
		a.mu.Unlock()
		writeError(w, http.StatusForbidden, err)
		return
	}
	v.binding.challenge = ""
	if ready {
		v.owner = owner
		v.hasOwner = true
		v.binding.retryAt = time.Time{}
		v.status = "waiting-for-profile"
		a.vaultCountLocked("local key handoffs accepted")
		a.wakeProfileVaultLocked()
	} else {
		v.binding.retryAt = now.Add(30 * time.Second)
		v.status = "unavailable"
		a.vaultCountLocked("local key storage unavailable")
	}
	a.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}
