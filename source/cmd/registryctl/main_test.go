package main

import (
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"planetcrafter-player-sync/internal/registry"
)

func TestSignManifest(t *testing.T) {
	seed := make([]byte, ed25519.SeedSize)
	t.Setenv(seedVariable, base64.StdEncoding.EncodeToString(seed))
	a := registry.Addon{
		ID: "player-sync", Version: "0.2.0", Name: "PlanetCrafter Player Sync",
		Plugin: "PlayerSyncPlugin.dll", PluginGUID: "local.planetcrafter.playersync",
		PluginSHA256: strings.Repeat("a", 64), Upstream: "supere989/planetcrafter-player-sync",
		VortexURL:          "https://github.com/supere989/planetcrafter-player-sync/releases/download/v0.2.0/PlayerSync-Vortex.zip",
		VortexSHA256:       strings.Repeat("b", 64),
		ThunderstoreURL:    "https://github.com/supere989/planetcrafter-player-sync/releases/download/v0.2.0/PlayerSync-Thunderstore.zip",
		ThunderstoreSHA256: strings.Repeat("c", 64),
	}
	payload, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	output := new(strings.Builder)
	if err := run([]string{"sign"}, strings.NewReader(string(payload)), output); err != nil {
		t.Fatal(err)
	}
	var signed registry.Addon
	if err := json.Unmarshal([]byte(output.String()), &signed); err != nil {
		t.Fatal(err)
	}
	if err := registry.Verify(signed, ed25519.NewKeyFromSeed(seed).Public().(ed25519.PublicKey)); err != nil {
		t.Fatal(err)
	}
}

func TestRejectInvalidInput(t *testing.T) {
	for _, input := range []string{`{"unknown":"field"}`, `{} {}`, `{"signature":"signed"}`, strings.Repeat(" ", maxManifest+1)} {
		if _, err := readAddon(strings.NewReader(input)); err == nil {
			t.Fatal("accepted invalid unsigned manifest")
		}
	}
}
