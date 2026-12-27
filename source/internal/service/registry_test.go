package service

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"planetcrafter-player-sync/internal/registry"
)

func TestRegistryRefreshAndStickyRetirement(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	const release = "https://github.com/supere989/planetcrafter-player-sync/releases/download/v0.2.0/"
	digest := strings.Repeat("a", 64)
	entry := registry.Addon{
		ID: "npc-menu", Version: "1.0.0", Name: "NPC menu repair",
		Target: "NPC.dll", TargetGUID: "author.npc", Before: digest,
		Plugin: "NPCRepair.dll", PluginGUID: "test.npc.repair", PluginSHA256: digest,
		Notes: "Preserve NPC menu selection.", Upstream: "Author/NPC",
		PR:        "https://github.com/Author/NPC/pull/9",
		VortexURL: release + "npc-vortex.zip", VortexSHA256: digest,
		ThunderstoreURL: release + "npc-thunderstore.zip", ThunderstoreSHA256: digest,
	}
	sign := func(addon registry.Addon) registry.Addon {
		t.Helper()
		signed, err := registry.Sign(addon, priv)
		if err != nil {
			t.Fatal(err)
		}
		return signed
	}
	signed := sign(entry)
	index := []registry.Addon{signed}
	merged := "null"
	client := &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		switch r.URL.String() {
		case registryURL:
			if r.Header.Get("Authorization") != "" {
				t.Fatal("raw mirror request included a token")
			}
			raw, err := json.Marshal(index)
			if err != nil {
				t.Fatal(err)
			}
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(raw)))}, nil
		case "https://api.github.com/repos/Author/NPC/pulls/9":
			return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(
				`{"state":"closed","merged_at":` + merged + `,"base":{"repo":{"full_name":"Author/NPC"}}}`))}, nil
		default:
			t.Fatalf("unexpected URL %s", r.URL)
			return nil, nil
		}
	})}
	opts := Options{StateDir: t.TempDir(), PublicKey: pub, HTTPClient: client, GitHubToken: "mock-test-value"}
	s, err := New(opts)
	if err != nil {
		t.Fatal(err)
	}
	refresh := func() {
		t.Helper()
		if err := s.refreshAddons(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	check := func(status string) {
		t.Helper()
		w := request(t, s.PublicHandler(), "GET", "/api/addons", "", "", "")
		statusCode(t, w, 200)
		var rows []registry.Listing
		if err := json.Unmarshal(w.Body.Bytes(), &rows); err != nil || len(rows) != 1 || rows[0].Status != status {
			t.Fatalf("expected only one %s row: %s, %v", status, w.Body.String(), err)
		}
	}
	refresh()
	check("active")
	tampered := signed
	tampered.Notes = "See unpublished notes"
	index = []registry.Addon{tampered}
	if err := s.refreshAddons(context.Background()); err == nil {
		t.Fatal("tampered signature accepted")
	}
	check("active")
	mutated := entry
	mutated.Notes = "A signed change needs its own version"
	index = []registry.Addon{sign(mutated)}
	if err := s.refreshAddons(context.Background()); err == nil {
		t.Fatal("modified existing version accepted")
	}
	check("active")
	index = []registry.Addon{signed}
	merged = `"2026-12-01T00:00:00Z"`
	refresh()
	check("revoked")
	s, err = New(opts)
	if err != nil {
		t.Fatal(err)
	}
	merged = "null"
	refresh()
	check("revoked")
	entry.Version = "1.0.1"
	index = append(index, sign(entry))
	refresh()
	if got := s.state.Addons; len(got) != 2 || got[1].Status != "active" {
		t.Fatal("new signed version did not activate")
	}
	index = []registry.Addon{}
	refresh()
	if got := s.state.Addons; len(got) != 2 || got[1].Status != "revoked" {
		t.Fatal("removal did not withdraw release")
	}
	index = []registry.Addon{sign(entry)}
	refresh()
	if s.state.Addons[1].Status != "revoked" {
		t.Fatal("removed release reactivated on replay")
	}
}
