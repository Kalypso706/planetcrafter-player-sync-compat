package registry

import (
	"crypto/ed25519"
	"strings"
	"testing"
)

func testListing() Addon {
	return Addon{
		ID: "crafting-helper", Version: "1.2.3", Name: "Crafting helper",
		Target: "Example.dll", TargetGUID: "com.author.example", Before: strings.Repeat("a", 64),
		Plugin: "CraftingHelper.dll", PluginGUID: "local.planetcrafter.craftinghelper",
		PluginSHA256: strings.Repeat("b", 64), Notes: "Uses the current crafting API.",
		Upstream: "owner/repo", PR: "https://github.com/Owner/Repo/pull/12",
		VortexURL:          releaseBase + "v1.2.3/CraftingHelper-Vortex.zip",
		VortexSHA256:       strings.Repeat("c", 64),
		ThunderstoreURL:    releaseBase + "v1.2.3/CraftingHelper-Thunderstore.zip",
		ThunderstoreSHA256: strings.Repeat("d", 64),
	}
}

func TestSignedListing(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	pub := key.Public().(ed25519.PublicKey)
	listing := testListing()
	listing.VortexListing = "https://www.nexusmods.com/planetcrafter/mods/300"
	listing.ThunderstoreListing = "https://thunderstore.io/c/the-planet-crafter/p/Owner/CraftingHelper/"
	signed, err := Sign(listing, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(signed, pub); err != nil {
		t.Fatal(err)
	}
	changed := signed
	changed.Notes = "Changed public release notes"
	if err := Verify(changed, pub); err == nil {
		t.Fatal("accepted altered notes")
	}
	changed = signed
	changed.VortexListing = "https://www.nexusmods.com/planetcrafter/mods/301"
	if err := Verify(changed, pub); err == nil {
		t.Fatal("accepted altered Vortex listing")
	}
	wrong := ed25519.NewKeyFromSeed([]byte(strings.Repeat("x", ed25519.SeedSize))).Public().(ed25519.PublicKey)
	if err := Verify(signed, wrong); err == nil {
		t.Fatal("accepted the wrong public key")
	}
}

func TestRegistryValidation(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	changes := map[string]func(*Addon){
		"missing target":      func(a *Addon) { a.Target = "" },
		"target directory":    func(a *Addon) { a.Target = "plugins/Example.dll" },
		"self target":         func(a *Addon) { a.TargetGUID = a.PluginGUID },
		"missing original":    func(a *Addon) { a.Before = "" },
		"missing PR":          func(a *Addon) { a.PR = "" },
		"PR for another repo": func(a *Addon) { a.PR = "https://github.com/Owner/Other/pull/12" },
		"untrusted host":      func(a *Addon) { a.VortexURL = strings.Replace(a.VortexURL, "github.com", "github.com.example.org", 1) },
		"other release repo":  func(a *Addon) { a.VortexURL = strings.Replace(a.VortexURL, project, "owner/repo", 1) },
		"traversal":           func(a *Addon) { a.VortexURL = releaseBase + "tag/%2E%2E/example.zip" },
		"URL query":           func(a *Addon) { a.VortexURL += "?download=1" },
		"missing asset hash":  func(a *Addon) { a.ThunderstoreSHA256 = "" },
		"other game listing":  func(a *Addon) { a.VortexListing = "https://www.nexusmods.com/valheim/mods/1" },
	}
	for name, mutate := range changes {
		t.Run(name, func(t *testing.T) {
			listing := testListing()
			mutate(&listing)
			if _, err := Sign(listing, key); err == nil {
				t.Fatal("accepted an invalid listing")
			}
		})
	}
}

func TestBridgeListingWithoutTarget(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	listing := testListing()
	listing.ID = "player-sync"
	listing.Target, listing.TargetGUID, listing.Before = "", "", ""
	listing.Upstream, listing.PR = project, ""
	if _, err := Sign(listing, key); err != nil {
		t.Fatal(err)
	}
	listing.Upstream = "owner/repo"
	if _, err := Sign(listing, key); err == nil {
		t.Fatal("accepted a different player-sync upstream")
	}
}
