package desktop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeClosure(t *testing.T) {
	a := nativePackage{Key: "a", Plugins: []nativePlugin{{ID: "a", Name: "A", Requires: map[string]string{"b": "1.1"}}}}
	b := nativePackage{Key: "b", Plugins: []nativePlugin{{ID: "b", Name: "B", Version: "1.2", Requires: map[string]string{"c": ""}}}}
	c := nativePackage{Key: "c", Plugins: []nativePlugin{{ID: "c", Name: "C"}}}
	lib := nativeCatalog{Packages: []nativePackage{a, b, c}}
	plan, e := resolveNative(lib, []string{"a"})
	if e != nil || len(plan) != 3 {
		t.Fatal(e, plan)
	}
	b.Plugins[0].Version = "1.0"
	if _, e = resolveNative(lib, []string{"a"}); e == nil {
		t.Fatal("accepted old dependency")
	}
	b.Plugins[0].Version = "1.2"
	c.Plugins[0].Conflicts = []string{"a"}
	if _, e = resolveNative(lib, []string{"a"}); e == nil {
		t.Fatal("ignored conflict")
	}
}
func TestNativePlanetCrafter(t *testing.T) {
	root := os.Getenv("PS_NATIVE_FIXTURE")
	tools := os.Getenv("PS_NATIVE_TOOLS")
	if root == "" || tools == "" {
		t.Skip("requires local installation and reader")
	}
	ctx := t.Context()
	temp := t.TempDir()
	t.Setenv("APPDATA", temp)
	t.Setenv("XDG_CONFIG_HOME", temp)
	a, err := New(Options{Dir: filepath.Join(temp, "PlanetCrafterPlayerSync"), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	home := filepath.Join(a.dir, "Managed")
	keys, err := nativeImport(ctx, home, tools, root, "vortex")
	if err != nil {
		t.Fatal(err)
	}
	c, err := nativeList(home)
	if err != nil {
		t.Fatal(err)
	}
	var chosen []string
	for _, pkg := range c.Packages {
		t.Log(pkg.Label, len(pkg.Files))
		menu := false
		for _, p := range pkg.Plugins {
			if strings.EqualFold(p.ID, "modconfmenu") {
				menu = true
			}
		}
		if !menu {
			chosen = append(chosen, pkg.Key)
		}
	}
	p, err := a.nativeDeploy(ctx, root, "Integration test", chosen)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Keys) != len(keys) || len(chosen)+1 != len(keys) {
		t.Fatal("dependency was not restored")
	}
	inv, e := scanModpack(p.Root, nil)
	if e != nil || len(inv.files) != 16 || len(inv.warnings) > 0 {
		t.Fatal("incomplete staged inventory", len(inv.files), e)
	}
	orig, err := scanModpackWithLinks(root, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	for id, f := range inv.files {
		if f.digest != orig.files[id].digest {
			t.Fatal(id)
		}
	}
	if report := inspectSetup(p.Root, "manual", ""); !compatibleLaunchBridge(report) {
		t.Fatalf("bridge not ready: %+v", report)
	}
	if !isNativeProfile(p.Root) {
		t.Fatal("profile not recognized")
	}
	cmd, err := resolveModpackLaunchCommand(p.Root, "manual")
	if err != nil {
		t.Fatal(err)
	}
	cmd, err = redirectSessionLaunch(cmd, p.Root, "windows")
	if err != nil {
		t.Fatal(err)
	}
	t.Log("validated launch without executing", cmd.args)
	if err = os.Remove(filepath.Join(p.Root, "plugins", "RoverGears", "RoverGears.dll")); err != nil {
		t.Fatal(err)
	}
	a.config.Root = p.Root
	a.config.Managers[p.Root] = "manual"
	l, rev, err := loadPackLibrary(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	pin := l.Activations[p.Root].Active
	wrong := filepath.Join(p.Root, "plugins", "BuildingUpgrade", "BuildingUpgrade.dll")
	if err = os.WriteFile(wrong, []byte("changed"), 0600); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err = a.nativeRepair(ctx, modpackLaunchForm{Root: p.Root, Revision: rev}, pin.ID); err != nil {
			t.Fatal(err)
		}
	}
	backups, _ := filepath.Glob(filepath.Join(filepath.Dir(p.Root), "repair-*", "plugins", "BuildingUpgrade", "BuildingUpgrade.dll"))
	if len(backups) != 1 {
		t.Fatal("missing repair backup", backups)
	}
	inv, err = scanModpack(p.Root, nil)
	if err != nil || inv.files["rovergears"].digest != orig.files["rovergears"].digest || inv.files["buildingupgrade"].digest != orig.files["buildingupgrade"].digest {
		t.Fatal("repair failed", err)
	}
	restored, err := a.nativeDeploy(ctx, p.Root, "Restored profile", p.Keys)
	if err != nil {
		t.Fatal(err)
	}
	inv, err = scanModpack(restored.Root, nil)
	if err != nil || inv.files["rovergears"].digest != orig.files["rovergears"].digest {
		t.Fatal("repair failed", err)
	}
}
