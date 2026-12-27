package registry_test

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"testing"

	"planetcrafter-player-sync/internal/desktop"
	"planetcrafter-player-sync/internal/registry"
)

// Exercise the actual checked-in release data with the desktop's trust anchor.
func TestOfficialRegistry(t *testing.T) {
	key, err := base64.StdEncoding.DecodeString(desktop.DefaultPublicKey)
	if err != nil || len(key) != ed25519.PublicKeySize {
		t.Fatal("invalid desktop verification key")
	}
	raw, err := os.ReadFile("index.json")
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var entries []registry.Addon
	if err := decoder.Decode(&entries); err != nil || entries == nil || decoder.Decode(new(any)) != io.EOF {
		t.Fatalf("expected one JSON array of signed releases: %v", err)
	}
	seen := make(map[[2]string]bool)
	for _, entry := range entries {
		id := [2]string{entry.ID, entry.Version}
		if seen[id] {
			t.Fatalf("duplicate release %v", id)
		}
		seen[id] = true
		if err := registry.Verify(entry, key); err != nil {
			t.Errorf("%v: %v", id, err)
		}
	}
}
