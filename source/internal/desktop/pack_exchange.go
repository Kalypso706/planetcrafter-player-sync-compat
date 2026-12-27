package desktop

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	packExchangePath     = "/api/pack-exchange"
	packExchangeTTL      = 10 * time.Minute
	packExchangeOverhead = 28
	packInviteLength     = 20
	packInviteAlphabet   = "ABCDEFGHIJKLMNOPQRSTUVWXYZ234567"
	packExchangeDomain   = "player-sync/pack/v1/"
)

var (
	errPackInviteInvalid = errors.New("enter the 20-character pairing code")
	errPackExchangeGone  = errors.New("this pairing code expired, was canceled, or was already used")
	errPackExchangeBusy  = errors.New("the pairing service is busy. Wait a minute and try again")
	errPackExchangeDown  = errors.New("could not reach the pairing service. Try again or share a ModPack file")
	errPackExchangeData  = errors.New("could not verify this shared ModPack. Ask your friend for a new pairing code")
)

type packExchangeForm struct {
	Action   string `json:"action"`
	Root     string `json:"root,omitempty"`
	Revision string `json:"revision,omitempty"`
	ID       string `json:"id,omitempty"`
	Invite   string `json:"invite,omitempty"`
}

type packExchangeReply struct {
	OK      bool   `json:"ok"`
	Invite  string `json:"invite,omitempty"`
	Expires int64  `json:"expires,omitempty"`
	Code    string `json:"code,omitempty"`
}

type packExchangeHTTP struct {
	base   string
	client *http.Client
}

func officialPackExchange() packExchangeHTTP {
	return packExchangeHTTP{base: defaultService, client: &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
}

func newPackInvite() string {
	var entropy [13]byte
	rand.Read(entropy[:])
	raw := base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(entropy[:])[:packInviteLength]
	return raw[:4] + "-" + raw[4:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:]
}

func canonicalPackInvite(invite string) (string, error) {
	if len(invite) > 64 {
		return "", errPackInviteInvalid
	}
	var canonical strings.Builder
	canonical.Grow(packInviteLength)
	for _, ch := range invite {
		switch {
		case ch == '-' || ch == ' ':
			continue
		case ch >= 'a' && ch <= 'z':
			ch -= 'a' - 'A'
		}
		if !strings.ContainsRune(packInviteAlphabet, ch) || canonical.Len() == packInviteLength {
			return "", errPackInviteInvalid
		}
		canonical.WriteByte(byte(ch))
	}
	if canonical.Len() != packInviteLength {
		return "", errPackInviteInvalid
	}
	return canonical.String(), nil
}

type packExchangeKeys struct {
	lookup string
	aead   cipher.AEAD
	domain string
}

func packInviteKeys(invite string) (packExchangeKeys, error) {
	canonical, err := canonicalPackInvite(invite)
	if err != nil {
		return packExchangeKeys{}, err
	}
	return deriveExchangeKeys([]byte(canonical), packExchangeDomain)
}

func deriveExchangeKeys(secret []byte, domain string) (packExchangeKeys, error) {
	// The service receives the lookup capability. Separate HKDF contexts keep
	// the encryption key on the two desktops that know the pairing code.
	lookup, err := hkdf.Key(sha256.New, secret, nil, domain+"lookup", 32)
	if err != nil {
		return packExchangeKeys{}, errPackExchangeData
	}
	key, err := hkdf.Key(sha256.New, secret, nil, domain+"aead", 32)
	if err != nil {
		return packExchangeKeys{}, errPackExchangeData
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return packExchangeKeys{}, errPackExchangeData
	}
	aead, err := cipher.NewGCMWithRandomNonce(block)
	if err != nil {
		return packExchangeKeys{}, errPackExchangeData
	}
	return packExchangeKeys{lookup: base64.RawURLEncoding.EncodeToString(lookup), aead: aead, domain: domain}, nil
}

func (k packExchangeKeys) associatedData() []byte {
	return []byte(k.domain + k.lookup)
}

func (h packExchangeHTTP) request(ctx context.Context, method, lookup string, sealed []byte, want int) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, h.base+packExchangePath, bytes.NewReader(sealed))
	if err != nil {
		return nil, errPackExchangeDown
	}
	req.Header.Set("Authorization", "Bearer "+lookup)
	req.Header.Set("Cache-Control", "no-store")
	if method == http.MethodPut {
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	resp, err := h.client.Do(req)
	if err != nil {
		return nil, errPackExchangeDown
	}
	if resp.StatusCode == want {
		return resp, nil
	}
	resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusNotFound:
		// A generic HTML 404 can come from an ingress without the endpoint.
		// The service sends a plain-text 404 for an unavailable code.
		if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/plain") && method != http.MethodPut {
			return nil, errPackExchangeGone
		}
	case http.StatusTooManyRequests, http.StatusConflict:
		return nil, errPackExchangeBusy
	}
	return nil, errPackExchangeDown
}

func (h packExchangeHTTP) publish(ctx context.Context, keys packExchangeKeys, code string) (int64, error) {
	sealed := keys.aead.Seal(nil, nil, []byte(code), keys.associatedData())
	resp, err := h.request(ctx, http.MethodPut, keys.lookup, sealed, http.StatusCreated)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 129))
	var reply struct {
		Expires int64 `json:"expires"`
	}
	if err != nil || len(raw) > 128 || json.Unmarshal(raw, &reply) != nil {
		return 0, errPackExchangeDown
	}
	life := time.Until(time.Unix(reply.Expires, 0))
	if life <= 0 || life > packExchangeTTL+5*time.Second {
		return 0, errPackExchangeDown
	}
	return reply.Expires, nil
}

func (h packExchangeHTTP) claim(ctx context.Context, keys packExchangeKeys) (string, error) {
	raw, err := h.claimPayload(ctx, keys, modpackMaxCode)
	if err != nil {
		return "", err
	}
	code := string(raw)
	if _, err := decodePackCode(code); err != nil {
		return "", errPackExchangeData
	}
	return code, nil
}

func (h packExchangeHTTP) claimPayload(ctx context.Context, keys packExchangeKeys, maxPayload int) ([]byte, error) {
	resp, err := h.request(ctx, http.MethodPost, keys.lookup, nil, http.StatusOK)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.Header.Get("Content-Type") != "application/octet-stream" {
		return nil, errPackExchangeData
	}
	limit := maxPayload + packExchangeOverhead
	sealed, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit+1)))
	if err != nil || len(sealed) < packExchangeOverhead+1 || len(sealed) > limit {
		return nil, errPackExchangeData
	}
	raw, err := keys.aead.Open(nil, nil, sealed, keys.associatedData())
	if err != nil {
		return nil, errPackExchangeData
	}
	return raw, nil
}

func (h packExchangeHTTP) cancel(ctx context.Context, keys packExchangeKeys) error {
	resp, err := h.request(ctx, http.MethodDelete, keys.lookup, nil, http.StatusNoContent)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func (a *App) reviewedPackForExchange(form packExchangeForm) (string, error) {
	if form.Root == "" || form.Revision == "" || form.ID == "" || form.Invite != "" {
		return "", errors.New("select an active ModPack profile and review what it shares")
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	if _, err := a.packEnvironment(form.Root, true); err != nil {
		return "", errors.New("the selected installation changed. Review the profile and try again")
	}
	library, revision, err := loadPackLibrary(a.dir)
	if err != nil || revision != form.Revision {
		return "", errPackLibraryChanged
	}
	active := packLibraryView(library, revision, form.Root).Active
	if active == nil || active.ID != form.ID {
		return "", errors.New("activate the ModPack profile you want to share")
	}
	return encodePackCode(active.Items)
}

func (a *App) packExchangeHandler(exchange packExchangeHTTP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		fail := func(status int, err error) {
			a.flag("ModPack exchanges blocked", "warn", "A ModPack pairing action could not be completed. Review the message before retrying.")
			writeError(w, status, err)
		}
		var form packExchangeForm
		if r.URL.RawQuery != "" || r.URL.ForceQuery {
			fail(http.StatusBadRequest, errors.New("enter the pairing code inside Player Sync"))
			return
		}
		if !readJSON(w, r, &form) {
			a.flag("ModPack exchanges blocked", "warn", "A ModPack pairing action was rejected as invalid.")
			return
		}
		var reply packExchangeReply
		var outcome, message string
		var err error
		switch form.Action {
		case "create":
			var code string
			code, err = a.reviewedPackForExchange(form)
			if err != nil {
				fail(http.StatusConflict, err)
				return
			}
			reply.Invite = newPackInvite()
			keys, keyErr := packInviteKeys(reply.Invite)
			if keyErr == nil {
				reply.Expires, err = exchange.publish(r.Context(), keys, code)
			} else {
				err = keyErr
			}
			outcome, message = "ModPack exchanges created", "A one-time pairing code was created for the reviewed ModPack."
		case "claim", "cancel":
			if form.Root != "" || form.Revision != "" || form.ID != "" {
				fail(http.StatusBadRequest, errPackInviteInvalid)
				return
			}
			keys, keyErr := packInviteKeys(form.Invite)
			if keyErr != nil {
				fail(http.StatusBadRequest, keyErr)
				return
			}
			if form.Action == "claim" {
				reply.Code, err = exchange.claim(r.Context(), keys)
				outcome, message = "ModPack exchanges received", "A shared ModPack is ready to review."
			} else {
				err = exchange.cancel(r.Context(), keys)
				outcome, message = "ModPack exchanges canceled", "A one-time pairing code was canceled."
			}
		default:
			fail(http.StatusBadRequest, errors.New("choose a ModPack pairing action"))
			return
		}
		if err != nil {
			status := http.StatusBadGateway
			switch err {
			case errPackExchangeGone:
				status = http.StatusNotFound
			case errPackExchangeBusy:
				status = http.StatusTooManyRequests
			case errPackExchangeData:
				status = http.StatusUnprocessableEntity
			}
			fail(status, err)
			return
		}
		a.flag(outcome, "info", message)
		reply.OK = true
		w.Header().Set("Content-Type", "application/json")
		if err := json.NewEncoder(w).Encode(reply); err != nil {
			a.flag("ModPack exchange responses lost", "warn", "The pairing action completed, but its response could not reach the desktop.")
		}
	}
}
