package desktop

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestAssignedTemplate(t *testing.T) {
	root, tools := os.Getenv("PS_NATIVE_FIXTURE"), os.Getenv("PS_NATIVE_TOOLS")
	if root == "" || tools == "" {
		t.Skip("requires Vortex profile fixture")
	}
	cfg, _ := os.UserConfigDir()
	cfg = filepath.Join(cfg, "PlanetCrafterPlayerSync")
	dir := t.TempDir()
	for _, file := range []string{"settings.json", "modpack-profiles.json", "vortex-template.json"} {
		raw, e := os.ReadFile(filepath.Join(cfg, file))
		if e != nil {
			t.Fatal(e)
		}
		if e = os.WriteFile(filepath.Join(dir, file), raw, 0600); e != nil {
			t.Fatal(e)
		}
	}
	app, e := New(Options{Dir: dir, Root: root, Address: "127.0.0.1:48120"})
	if e != nil {
		t.Fatal(e)
	}
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	p, e := app.captureTemplate(t.Context(), root, tools)
	if e != nil {
		t.Fatal(e)
	}
	inv, e := scanModpack(p.Root, nil)
	if e != nil {
		t.Fatal(e)
	}
	if len(inv.files) != 18 || len(p.Mods) != 14 || len(p.Recovered) != 2 || inv.files["quickstore"].copies != 1 || inv.files["storagecustomization"].copies != 1 || inv.files["rovergears"].copies != 1 {
		t.Fatalf("unexpected snapshot: %d %d %v", len(inv.files), len(p.Mods), p.Recovered)
	}
	if !compatibleLaunchBridge(inspectSetup(p.Root, "manual", "")) {
		t.Fatal("bridge unavailable")
	}
	again, e := app.captureTemplate(t.Context(), root, tools)
	if e != nil || p.Root != again.Root {
		t.Fatal("duplicate template", e)
	}
	app.config.StartupProfiles[root] = initializedManagerProfile{Manager: "vortex", ManagerProfile: "different"}
	if _, e := app.captureTemplate(t.Context(), root, tools); e == nil {
		t.Fatal("accepted wrong assigned profile")
	}
	t.Log("14 enabled packages, 18 DLLs, both misplaced plugins recovered, repeat stable, wrong profile rejected")
}
