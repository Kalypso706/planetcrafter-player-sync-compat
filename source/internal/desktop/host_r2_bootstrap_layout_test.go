package desktop

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestHostR2BootstrapFlatProofRequiresExactReviewedMember(t *testing.T) {
	mode, offline := "", false
	pkg := hostR2Package{
		Name: "PlayerSync-ModConfMenu_" + menuArchiveSHA256V5[:12], ManifestVersion: 1, Enabled: true,
		InstallMode: &mode, OnlineSource: &offline, Version: &hostR2PackageVersion{Major: 5},
	}
	const version, relative, id = "5.0.0", "ModConfMenu/ModConfMenu.Addon.dll", "modconfmenu.addon"
	want := path.Join("plugins", pkg.Name, "ModConfMenu.Addon.dll")
	if actual := hostR2BootstrapFlatDestination(pkg, version, relative, id, sessionMenuNexusV5Addon); actual != want {
		t.Fatalf("reviewed bootstrap menu destination was rejected: %q", actual)
	}
	for _, tc := range []struct {
		name, packageName, version, member, digest string
		managed                                    bool
	}{
		{"public package", "Nexus-ModConfMenu", version, relative, sessionMenuNexusV5Addon, false},
		{"different native package", "PlayerSync-ModConfMenu_" + strings.Repeat("a", 12), version, relative, sessionMenuNexusV5Addon, false},
		{"different version", pkg.Name, "9.0.0", relative, sessionMenuNexusV5Addon, false},
		{"unknown wrapper", pkg.Name, version, "Extra/ModConfMenu.Addon.dll", sessionMenuNexusV5Addon, false},
		{"different member", pkg.Name, version, "ModConfMenu/Other.dll", sessionMenuNexusV5Addon, false},
		{"different bytes", pkg.Name, version, relative, strings.Repeat("a", 64), false},
		{"not a native import", pkg.Name, version, relative, sessionMenuNexusV5Addon, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate := pkg
			candidate.Name = tc.packageName
			if tc.managed {
				mode := "managed"
				candidate.InstallMode = &mode
			}
			if got := hostR2BootstrapFlatDestination(candidate, tc.version, tc.member, id, tc.digest); got != "" {
				t.Fatalf("unreviewed destination accepted: %q", got)
			}
		})
	}
}

func TestHostR2BootstrapManagerJoinAttestsFlatDeployment(t *testing.T) {
	sessionFixtureBridge(t)
	menuPath := os.Getenv("PLAYER_SYNC_TEST_MENU_ZIP")
	if menuPath == "" {
		t.Skip("provide the reviewed ModConfMenu Nexus ZIP")
	}
	bundle, err := verifiedBundledBridge()
	if err != nil {
		t.Fatal(err)
	}
	menuZIP, err := os.ReadFile(menuPath)
	if err != nil {
		t.Fatal(err)
	}
	menu, _ := approvedNexusMenuRelease("5")
	bridge := dependencyRelease{ID: dependencyBridge, Version: bundle.Version, SHA256: setupDigest(bundle.Archives["thunderstore"])}
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(base, "config")
	t.Setenv("APPDATA", config)
	t.Setenv("XDG_CONFIG_HOME", config)
	locations := discoverR2SelectionLocations("r2modman", config)
	if len(locations) == 0 {
		t.Skip("r2modman is unavailable on this platform")
	}
	for _, location := range locations[1:] {
		if _, err := os.Lstat(location.db); !os.IsNotExist(err) {
			t.Skip("a second r2modman settings location would make the fixture ambiguous")
		}
	}
	manager := filepath.Join(config, "r2modmanPlus-local", r2PlanetCrafterGame)
	const name = "Reviewed Startup"
	plan := r2BootstrapPlan{profile: path.Join("profiles", name), files: map[string][]byte{}, loader: map[string][]byte{}}
	for _, input := range []struct {
		release dependencyRelease
		archive []byte
	}{{menu, menuZIP}, {bridge, bundle.Archives["thunderstore"]}} {
		files, err := unpackProvisionRelease(input.release, input.archive)
		if err != nil {
			t.Fatal(err)
		}
		if err := plan.add(input.release, files); err != nil {
			t.Fatal(err)
		}
	}
	for name, raw := range plan.files {
		hostR2TestWrite(t, filepath.Join(manager, filepath.FromSlash(name)), raw)
	}
	records, err := yaml.Marshal(plan.records)
	if err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(manager, filepath.FromSlash(plan.profile))
	root := filepath.Join(profile, "BepInEx")
	hostR2TestWrite(t, filepath.Join(profile, "mods.yml"), records)
	hostR2TestWrite(t, filepath.Join(root, "core", "BepInEx.dll"), localArchiveTestDLL())
	db := filepath.Join(config, "r2modman", "IndexedDB", "file__0.indexeddb.leveldb")
	if err := os.MkdirAll(db, 0700); err != nil {
		t.Fatal(err)
	}
	rows := append(r2TestMetadata(),
		r2SelectionTestRow{r2TestGlobalKey(), r2TestGlobal(r2PlanetCrafterGame, ""), false},
		r2SelectionTestRow{r2TestGameKey(r2PlanetCrafterGame), r2TestGame(r2PlanetCrafterGame, name), false},
	)
	r2TestIndex(t, db, rows)
	app := newPackExchangeTestApp(t, root)
	app.config.Managers[root] = "r2modman"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	selected, err := readReadyManagerHostSelection(t.Context(), root, "r2modman", "")
	if err != nil {
		t.Fatal(err)
	}
	reviewJoin := func() error {
		// This is the same read-only review that Manager Join uses after
		// verifying its Steam route. No game or manager process is needed.
		_, err := app.reviewManagerTarget(t.Context(), root, "r2modman", selected.Selection, false)
		return err
	}
	if err := reviewJoin(); err != nil {
		t.Fatalf("Join rejected the native bootstrap deployment: %v", err)
	}
	pkgName := "PlayerSync-Bridge_" + bridge.SHA256[:12]
	cache := filepath.Join(manager, "cache", pkgName, bundle.Version)
	for _, record := range []string{
		filepath.Join(cache, "mm_v2_manifest.json"),
		filepath.Join(root, "plugins", pkgName, "mm_v2_manifest.json"),
	} {
		raw, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.Remove(record); err != nil {
			t.Fatal(err)
		}
		verifyErr := reviewJoin()
		hostR2TestWrite(t, record, raw)
		if verifyErr == nil {
			t.Fatal("Join accepted a flattened bridge missing its native package attestation")
		}
	}
	duplicate := filepath.Join(cache, "plugins", bridgeDLL)
	hostR2TestWrite(t, duplicate, bundle.DLL)
	if err := reviewJoin(); err == nil || !strings.Contains(err.Error(), "More than one enabled manager cache file") {
		t.Fatalf("Join accepted duplicate cache files: %v", err)
	}
}
