package livemodule

import (
	"archive/zip"
	"bytes"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestFriendPatchSignedEnvelope(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, KeyBits)
	if err != nil {
		t.Fatal(err)
	}
	public := func() (*rsa.PublicKey, error) { return &key.PublicKey, nil }
	expiry := testTime.Add(time.Hour)
	previous := strings.Repeat("c", 64)
	modZIP := friendPatchFixtureZIP(t, "plugins/Example.dll", []byte("fixture mod"))
	raw, err := SignFriendPatch("com.example.Mod", previous, modZIP, expiry.Unix(), testTime, key)
	if err != nil {
		t.Fatal(err)
	}
	patch, recognized, err := openFriendPatch(raw, testTime, public)
	if err != nil || !recognized || patch.PluginID != "com.example.Mod" || patch.PreviousSHA256 != previous ||
		patch.ZIPSHA256 != digest(modZIP) || patch.Expires != expiry.Unix() || !bytes.Equal(patch.ZIP, modZIP) {
		t.Fatalf("signed support patch round trip failed: recognized=%v error=%v", recognized, err)
	}
	if _, recognized, err := openFriendPatch(raw, expiry, public); !recognized || err == nil {
		t.Fatal("accepted a signed support patch at its expiry")
	}
	if publicKeyDER == "" {
		if _, recognized, err := OpenFriendPatch(raw, testTime); !recognized || !errors.Is(err, ErrUnavailable) {
			t.Fatal("a build without a public key did not reject the signed support patch")
		}
	}
	if _, recognized, err := OpenFriendPatch(modZIP, testTime); recognized || err != nil {
		t.Fatalf("ordinary mod ZIP treated as a patch: recognized=%v error=%v", recognized, err)
	}
	if _, _, err := OpenFriendPatch([]byte("invalid archive"), testTime); err == nil {
		t.Fatal("accepted malformed ZIP")
	}

	reader, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil {
		t.Fatal(err)
	}
	metadata, err := readFriendPatchMember(reader.File[0], MaxBytes)
	if err != nil {
		t.Fatal(err)
	}
	var signed envelope
	if err := json.Unmarshal(metadata, &signed); err != nil {
		t.Fatal(err)
	}
	payload, err := decodeBase64(signed.Payload)
	if err != nil {
		t.Fatal(err)
	}
	otherDomain := signedDigest(payload)
	wrongPurpose, err := rsa.SignPKCS1v15(nil, key, crypto.SHA256, otherDomain[:])
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Replace(payload, []byte("com.example.Mod"), []byte("com.example.Hijacked"), 1)
	cases := []struct {
		name string
		meta []byte
		zip  []byte
	}{
		{"forged metadata", friendPatchTestEnvelope(t, envelope{Payload: base64.StdEncoding.EncodeToString(tampered), Signature: signed.Signature}), modZIP},
		{"signature for another purpose", friendPatchTestEnvelope(t, envelope{Payload: signed.Payload, Signature: base64.StdEncoding.EncodeToString(wrongPurpose)}), modZIP},
		{"duplicate envelope field", bytes.Replace(metadata, []byte(`"payload":`), []byte(`"payload":"duplicate","payload":`), 1), modZIP},
		{"oversize metadata", bytes.Repeat([]byte(" "), MaxBytes+1), modZIP},
		{"modified mod ZIP", metadata, friendPatchFixtureZIP(t, "plugins/Example.dll", []byte("unexpected bytes"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wrapped, err := wrapFriendPatch(tc.meta, tc.zip)
			if err != nil {
				t.Fatal(err)
			}
			if _, recognized, err := openFriendPatch(wrapped, testTime, public); !recognized || err == nil {
				t.Fatal("accepted invalid support patch")
			}
		})
	}
	t.Run("wrong verifier", func(t *testing.T) {
		wrong, err := rsa.GenerateKey(rand.Reader, KeyBits)
		if err != nil {
			t.Fatal(err)
		}
		if _, recognized, err := openFriendPatch(raw, testTime, func() (*rsa.PublicKey, error) { return &wrong.PublicKey, nil }); !recognized || err == nil {
			t.Fatal("accepted a different support signer")
		}
	})
	t.Run("invalid target", func(t *testing.T) {
		if _, err := SignFriendPatch("../mod.dll", previous, modZIP, expiry.Unix(), testTime, key); err == nil {
			t.Fatal("signed a path as plugin ID")
		}
		if _, err := SignFriendPatch("com.example.Mod", "invalid", modZIP, expiry.Unix(), testTime, key); err == nil {
			t.Fatal("signed an unusable base digest")
		}
	})
}

func TestFriendPatchRejectsUnexpectedContainers(t *testing.T) {
	for _, names := range [][]string{
		{"patch.json"},
		{"mod.zip"},
		{"patch.json", "patch.json"},
		{"patch.json", "mod.zip", "unexpected"},
		{"Patch.json", "mod.zip"},
		{"patch.json", "../mod.zip"},
	} {
		var buffer bytes.Buffer
		writer := zip.NewWriter(&buffer)
		for _, name := range names {
			member, err := writer.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := member.Write([]byte("fixture")); err != nil {
				t.Fatal(err)
			}
		}
		if err := writer.Close(); err != nil {
			t.Fatal(err)
		}
		_, _, err := openFriendPatch(buffer.Bytes(), testTime, func() (*rsa.PublicKey, error) {
			t.Fatalf("invalid wrapper reached signature verification: %v", names)
			return nil, nil
		})
		if err == nil {
			t.Fatalf("accepted invalid ZIP wrapper: %v", names)
		}
	}
}

func friendPatchFixtureZIP(t *testing.T, name string, contents []byte) []byte {
	t.Helper()
	var buffer bytes.Buffer
	writer := zip.NewWriter(&buffer)
	member, err := writer.Create(name)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := member.Write(contents); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func friendPatchTestEnvelope(t *testing.T, signed envelope) []byte {
	t.Helper()
	raw, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
