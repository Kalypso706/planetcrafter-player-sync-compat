package livemodule

import (
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

var testTime = time.Unix(1800000000, 0)

func testModule() Module {
	return Module{
		Schema: Schema, ID: "hud-proof", Revision: 1, Expires: testTime.Add(time.Hour).Unix(),
		Target: "fixture.target", Version: "1.0.0", SHA256: strings.Repeat("a", 64),
		ModuleSHA256: digest([]byte("fixture module")), Entry: "Fixture.Module",
		Summary: "Display the reviewed readout.",
	}
}

func TestModuleSigningAndRevocation(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, KeyBits)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	public, err := parsePublicKey(base64.StdEncoding.EncodeToString(der))
	if err != nil {
		t.Fatal(err)
	}
	m := testModule()
	signed, err := Sign(m, testTime, key)
	if err != nil {
		t.Fatal(err)
	}
	got, err := verifyWithKey(append(signed, '\n'), public)
	if err != nil || got != m || Digest(got) != Digest(m) {
		t.Fatalf("signed manifest did not round-trip: %v", err)
	}
	if publicKeyDER == "" {
		if _, err := VerifyArchived(signed); !errors.Is(err, ErrUnavailable) {
			t.Fatal("a build without a public key did not fail closed")
		}
	}
	if err := VerifyDLL(got, []byte("fixture module")); err != nil {
		t.Fatal(err)
	}
	for _, image := range [][]byte{nil, []byte("changed image"), make([]byte, MaxDLLBytes+1)} {
		if VerifyDLL(got, image) == nil {
			t.Fatal("accepted an absent, changed or oversized DLL")
		}
	}
	m.Revoked, m.Revision = true, 2
	m.Entry, m.ModuleSHA256 = "", ""
	revocation, err := Sign(m, testTime, key)
	if err != nil {
		t.Fatal(err)
	}
	revoked, err := verifyWithKey(revocation, public)
	if err != nil || revoked != m || VerifyDLL(revoked, []byte("fixture module")) == nil {
		t.Fatal("revocation did not preserve its floor without a DLL")
	}
	if _, err := Sign(m, time.Unix(m.Expires, 0), key); !errors.Is(err, ErrExpired) {
		t.Fatal("issued an expired revocation")
	}
	if err := revoked.fresh(time.Unix(m.Expires, 0)); !errors.Is(err, ErrExpired) {
		t.Fatal("expired authenticated evidence could still activate a module")
	}

	var parsed envelope
	if err := json.Unmarshal(signed, &parsed); err != nil {
		t.Fatal(err)
	}
	tampered := got
	tampered.Revision++
	body, _ := json.Marshal(tampered)
	parsed.Payload = base64.StdEncoding.EncodeToString(body)
	modified, _ := json.Marshal(parsed)
	if _, err := verifyWithKey(modified, public); err == nil {
		t.Fatal("accepted a changed signed payload")
	}
	body, _ = json.Marshal(got)
	for _, tc := range []struct {
		name    string
		tag     string
		payload []byte
	}{
		{"wrong domain", "planetcrafter-player-sync/live-recipe/v1\n", body},
		{"payload whitespace", domain, append(body, '\n')},
		{"duplicate payload field", domain, bytes.Replace(body, []byte(`"schema":1`), []byte(`"schema":2,"schema":1`), 1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sum := sha256.Sum256(append([]byte(tc.tag), tc.payload...))
			signature, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, sum[:])
			if err != nil {
				t.Fatal(err)
			}
			envelope, _ := json.Marshal(envelope{
				Payload:   base64.StdEncoding.EncodeToString(tc.payload),
				Signature: base64.StdEncoding.EncodeToString(signature),
			})
			if _, err := verifyWithKey(envelope, public); err == nil {
				t.Fatal("accepted unsupported signed bytes")
			}
		})
	}
	for _, data := range [][]byte{
		bytes.Replace(signed, []byte(`"payload":`), []byte(`"payload":"duplicate","payload":`), 1),
		bytes.Replace(signed, []byte(`"signature":"`), []byte(`"signature":"\n`), 1),
		append(bytes.Repeat([]byte(" "), MaxBytes), signed...),
	} {
		if _, err := verifyWithKey(data, public); err == nil {
			t.Fatal("accepted a duplicate key, malformed base64 or oversized envelope")
		}
	}
}

func TestModuleDraftValidatesFieldsAndExactDLL(t *testing.T) {
	desired := testModule()
	draft := desired
	draft.ModuleSHA256 = ""
	raw, _ := json.MarshalIndent(draft, "", "  ")
	if got, err := ParseDraft(raw, desired.ModuleSHA256, testTime); err != nil || got != desired {
		t.Fatalf("did not fill assembly digest in canonical draft: %v", err)
	}
	for _, tc := range []struct {
		name   string
		change func(*Module)
	}{
		{"unknown schema", func(m *Module) { m.Schema = 2 }},
		{"old recipe ID", func(m *Module) { m.ID = "hud-power" }},
		{"path as ID", func(m *Module) { m.ID = "../sample" }},
		{"unrecognized target", func(m *Module) { m.Target = "path/to/file" }},
		{"unrecognized version", func(m *Module) { m.Version = "1 2" }},
		{"oversized revision", func(m *Module) { m.Revision = maxRevision + 1 }},
		{"missing expiry", func(m *Module) { m.Expires = 0 }},
		{"bad target digest", func(m *Module) { m.SHA256 = strings.Repeat("A", 64) }},
		{"wrong assembly digest", func(m *Module) { m.ModuleSHA256 = strings.Repeat("b", 64) }},
		{"relative entry", func(m *Module) { m.Entry = "Module" }},
		{"generic entry", func(m *Module) { m.Entry = "Fixture.Module`1" }},
		{"unsafe summary text", func(m *Module) { m.Summary = "Show <b>power</b>\n" }},
		{"assembly on revocation", func(m *Module) { m.Revoked = true }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := desired
			tc.change(&m)
			raw, _ := json.Marshal(m)
			if _, err := ParseDraft(raw, desired.ModuleSHA256, testTime); err == nil {
				t.Fatal("accepted unsupported manifest content")
			}
		})
	}
	raw, _ = json.Marshal(desired)
	if _, err := ParseDraft(bytes.Replace(raw, []byte(`"revoked":false`), []byte(`"revoked":null`), 1), desired.ModuleSHA256, testTime); err == nil {
		t.Fatal("accepted a retyped manifest field")
	}
}

func TestLiveModulePublicFixture(t *testing.T) {
	path := os.Getenv("PLAYER_SYNC_LIVE_MODULE_FIXTURE")
	if path == "" {
		t.Skip("set PLAYER_SYNC_LIVE_MODULE_FIXTURE to a signed fixture manifest")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Verify(data, time.Now()); err != nil {
		t.Fatal(err)
	}
}
