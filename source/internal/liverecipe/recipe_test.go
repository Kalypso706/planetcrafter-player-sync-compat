package liverecipe

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

var testTime = time.Unix(1798329600, 0)

func testRecipe() Recipe {
	return Recipe{
		Schema: Schema, ID: HUDPowerID, Revision: 1, Expires: 1798934400,
		Target: hudTarget, Version: hudVersion, SHA256: hudSHA256, Hook: hudHook,
		Pattern: "{0} kW - {1} kW = {2} kW", Guard: "0-1=2", Output: "{1} kW / {0} kW",
	}
}

func TestSignedRecipeAuthenticatesCanonicalPayload(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	public := key.Public().(ed25519.PublicKey)
	r := testRecipe()
	data, err := Sign(r, testTime, key)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := verifyWithKey(append(data, '\n'), public); err != nil || got != r {
		t.Fatalf("signed recipe did not round-trip: %v", err)
	}
	if got := Digest(r); got != "93b94112c31f9f25e0e15393329beff7389473ac66014254d6f687b1f5388ec3" {
		t.Fatalf("canonical v1 digest changed: %s", got)
	}
	if _, err := Verify(data, testTime); err == nil {
		t.Fatal("shipping verification accepted a fixture key")
	}
	next := r
	next.Revision++
	replaced, err := Sign(next, testTime, key)
	if err != nil {
		t.Fatal(err)
	}
	var first, second signedRecipe
	if json.Unmarshal(data, &first) != nil || json.Unmarshal(replaced, &second) != nil {
		t.Fatal("invalid test envelopes")
	}
	first.Payload = second.Payload
	tampered, _ := json.Marshal(first)
	if _, err := verifyWithKey(tampered, public); err == nil {
		t.Fatal("accepted replaced payload")
	}
	otherDomain := []byte("planetcrafter-player-sync/desktop-update/v1\n")
	if _, err := verifyWithKey(testEnvelope(key, r.canonical(), otherDomain), public); err == nil {
		t.Fatal("accepted a signature from the desktop update domain")
	}
}

func TestRecipeRequiresCanonicalJSON(t *testing.T) {
	r := testRecipe()
	payload := r.canonical()
	var pretty bytes.Buffer
	if err := json.Indent(&pretty, payload, "", "  "); err != nil {
		t.Fatal(err)
	}
	if got, err := ParseDraft(pretty.Bytes(), testTime); err != nil || got != r {
		t.Fatalf("canonical draft with whitespace was rejected: %v", err)
	}
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	public := key.Public().(ed25519.PublicKey)
	if _, err := verifyWithKey(testEnvelope(key, pretty.Bytes(), []byte(domain)), public); err == nil {
		t.Fatal("accepted noncanonical whitespace within signed payload bytes")
	}
	for _, variant := range []string{
		strings.Replace(string(payload), `"schema":1`, `"schema":1,"schema":1`, 1),
		strings.Replace(string(payload), `"revoked":false,`, "", 1),
		strings.Replace(string(payload), `"revoked":false`, `"revoked":null`, 1),
		strings.Replace(string(payload), `"hud-power"`, `"hud-p\u006fwer"`, 1),
		strings.Replace(string(payload), `"revision":1,`, `"revision":1,"path":"fixture",`, 1),
		string(payload) + "{}",
	} {
		if _, err := ParseDraft([]byte(variant), testTime); err == nil {
			t.Fatal("author accepted noncanonical fields")
		}
		if _, err := verifyWithKey(testEnvelope(key, []byte(variant), []byte(domain)), public); err == nil {
			t.Fatal("verifier accepted noncanonical signed fields")
		}
	}
	envelope := testEnvelope(key, payload, []byte(domain))
	for _, variant := range [][]byte{
		bytes.Replace(envelope, []byte(`"payload":`), []byte(`"payload":"duplicate","payload":`), 1),
		bytes.Replace(envelope, []byte(`"signature":"`), []byte(`"signature":"\n`), 1),
		append(bytes.Repeat([]byte(" "), MaxBytes), envelope...),
	} {
		if _, err := verifyWithKey(variant, public); err == nil {
			t.Fatal("accepted duplicate keys, malformed base64 or oversized envelope")
		}
	}
}

func TestRecipeRejectsUnsupportedTargetsAndBehavior(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*Recipe)
	}{
		{"wrong schema", func(r *Recipe) { r.Schema++ }},
		{"missing identity", func(r *Recipe) { r.ID = "" }},
		{"legacy build", func(r *Recipe) {
			r.SHA256 = "615231c805afc90d035e9b76da8506d0f4aa82be2f52bbd0d20541b90fde2b5a"
		}},
		{"wrong version", func(r *Recipe) { r.Version = "1.1.1" }},
		{"negative revision", func(r *Recipe) { r.Revision = -1 }},
		{"zero expiry", func(r *Recipe) { r.Expires = 0 }},
		{"wrong hook", func(r *Recipe) { r.Hook = "harmony.anything" }},
		{"wrong guard", func(r *Recipe) { r.Guard = "0*1=2" }},
		{"missing field", func(r *Recipe) { r.Pattern = "{0} - {1}" }},
		{"duplicate input field", func(r *Recipe) { r.Pattern = "{0} - {1} = {2} kW {1}" }},
		{"literal input digit", func(r *Recipe) { r.Pattern = "{0} kW - 1{1} kW = {2} kW" }},
		{"adjacent input fields", func(r *Recipe) { r.Pattern = "{0}{1} kW = {2}" }},
		{"extra field", func(r *Recipe) { r.Output = "{3}" }},
		{"all text", func(r *Recipe) { r.Output = "no readings" }},
		{"excessive substitutions", func(r *Recipe) { r.Output = "{0}{1}{2}{0}{1}" }},
		{"non ASCII", func(r *Recipe) { r.Output = "{1} kW ÷ {0} kW" }},
		{"rich text", func(r *Recipe) { r.Output = "<b>{0} kW</b>" }},
		{"long output", func(r *Recipe) { r.Output = "{0}" + strings.Repeat("a", maxText) }},
		{"risk on revoke", func(r *Recipe) { r.Revoked = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := testRecipe()
			tc.change(&r)
			if _, err := ParseDraft(r.canonical(), testTime); err == nil {
				t.Fatal("accepted an unsupported recipe")
			}
		})
	}
}

func TestRecipeRevocationAndExpiry(t *testing.T) {
	r := testRecipe()
	r.Revoked, r.Revision = true, MaxRevision
	r.Pattern, r.Guard, r.Output = "", "", ""
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	if _, err := Sign(r, time.Unix(r.Expires, 0), key); !errors.Is(err, ErrExpired) {
		t.Fatal("signed a recipe at its expiration deadline")
	}
	data, err := Sign(r, testTime, key)
	if err != nil {
		t.Fatal(err)
	}
	archived, err := verifyWithKey(data, key.Public().(ed25519.PublicKey))
	if err != nil || archived != r {
		t.Fatalf("failed to preserve the revocation revision floor: %v", err)
	}
	if err := archived.fresh(time.Unix(r.Expires+1, 0)); !errors.Is(err, ErrExpired) {
		t.Fatal("expired revision floor was eligible to activate")
	}
}

func TestPublishedRecipeFixture(t *testing.T) {
	path := os.Getenv("PLAYER_SYNC_RECIPE_FIXTURE")
	if path == "" {
		t.Skip("set PLAYER_SYNC_RECIPE_FIXTURE to a signed recipe file")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(data, time.Now()); err != nil {
		t.Fatal(err)
	}
}

func testEnvelope(key ed25519.PrivateKey, payload, tag []byte) []byte {
	data, _ := json.Marshal(signedRecipe{
		Payload:   base64.StdEncoding.EncodeToString(payload),
		Signature: base64.StdEncoding.EncodeToString(ed25519.Sign(key, append(tag, payload...))),
	})
	return data
}
