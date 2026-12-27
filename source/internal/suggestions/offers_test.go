package suggestions

import (
	"strings"
	"testing"

	"planetcrafter-player-sync/internal/repair"
)

func TestViewerOfferExactIdentity(t *testing.T) {
	official := Viewer()
	if err := official.Validate(); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*Offer){
		"identifier": func(o *Offer) { o.ID = "other-viewer" },
		"version":    func(o *Offer) { o.Version = "1.0.1" },
		"digest":     func(o *Offer) { o.SHA256 = strings.Repeat("a", 64) },
		"title":      func(o *Offer) { o.Name = "Misleading name" },
		"source":     func(o *Offer) { o.URL = "https://example.invalid/" },
		"kind":       func(o *Offer) { o.Kind = KindPatch },
	} {
		t.Run(name, func(t *testing.T) {
			modified := official
			change(&modified)
			if err := modified.Validate(); err == nil {
				t.Fatal("accepted modified Viewer reference")
			}
		})
	}
}

func TestRepairOfferReference(t *testing.T) {
	p := repair.Patch{ID: "npc-menu", Mod: "NPC.dll", Version: "2.0.1", After: strings.Repeat("a", 64)}
	o, err := Patch(p)
	if err != nil || o != (Offer{ID: p.ID, Name: p.Mod, Kind: KindPatch, Version: p.Version, URL: PatchCatalogue, SHA256: p.After}) {
		t.Fatalf("reference = %+v, %v", o, err)
	}
	o.URL = "https://example.invalid/patch"
	if err := o.Validate(); err == nil {
		t.Fatal("accepted external repair destination")
	}
	p.Mod = "../NPC.dll"
	if _, err := Patch(p); err == nil {
		t.Fatal("accepted non-basename repair name")
	}
}
