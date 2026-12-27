package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestSteamLibraryPaths(t *testing.T) {
	raw := `"libraryfolders" {
		// Current Steam on Windows escapes each backslash in the path.
		"0" { "path" "C:\\Program Files (x86)\\Steam" "apps" { "1284190" "100" } }
		"1" { "path" "D:\\Game Library" "unknown" { "path" "ignored" } }
		"2" "/mnt/Games and Mods"
		"contentstatsid" "123"
	}`
	got, err := steamLibraryPaths(raw)
	want := []string{`C:\Program Files (x86)\Steam`, `D:\Game Library`, "/mnt/Games and Mods"}
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("parsed libraries %q, error %v", got, err)
	}
	for _, invalid := range []string{
		`"libraryfolders" { "0" { "path" "D:/Missing brace" }`,
		`"libraryfolders" { "0" "/a" } "extra" "content"`,
		`"libraryfolders" { "0" { "path" "/a" "PATH" "/b" } }`,
		`"libraryfolders" { "0" "unterminated }`,
		`"libraryfolders" { ` + strings.Repeat(`"0" "/another library" `, steamLibraryLimit+1) + "}",
		`"libraryfolders" { ` + strings.Repeat(`"nested" { `, 13) + strings.Repeat("}", 14),
	} {
		if _, err := steamLibraryPaths(invalid); err == nil {
			t.Fatalf("accepted malformed library index %q", invalid)
		}
	}
}

func TestSteamUninitializedWithSeparateProfile(t *testing.T) {
	client := t.TempDir()
	apps := filepath.Join(client, "steamapps")
	writeSteamFixture(t, filepath.Join(apps, "appmanifest_"+planetCrafterAppID+".acf"),
		"\"AppState\"\n{\n \"appid\" \"1284190\"\n \"installdir\" \"The Planet Crafter\"\n}\n")
	game := filepath.Join(apps, "common", "The Planet Crafter")
	writeSteamFixture(t, filepath.Join(game, "Planet Crafter.exe"), "fixture")
	profile := filepath.Join(t.TempDir(), "PlayerSyncGuest")
	writeSteamFixture(t, filepath.Join(profile, "BepInEx", "core", "BepInEx.dll"), "fixture")
	if err := os.MkdirAll(filepath.Join(profile, "BepInEx", "plugins"), 0700); err != nil {
		t.Fatal(err)
	}
	locations := []setupLocation{{profile, "r2modman"}}
	check := func(clean bool) {
		t.Helper()
		got, issues := scanSetupDiscovery(locations, []string{client})
		if issues != 0 || len(got) != 2 || !got[0].BepInEx || got[0].Uninitialized ||
			!got[1].GameFolder || got[1].Uninitialized != clean {
			t.Fatalf("unexpected setup discovery %+v, issues %d", got, issues)
		}
	}
	check(true)
	writeSteamFixture(t, filepath.Join(game, "BepInEx", "config", "partial.cfg"), "fixture")
	check(false)
	writeSteamGame(t, client)
	check(false)
}

func TestSteamSecondaryLibraryDiscovery(t *testing.T) {
	client, library, deployed := secondarySteamFixture(t)
	// A matching DLL path alone does not make a staging folder an installation.
	stage := filepath.Join(t.TempDir(), "Vortex Staging", "BepInEx")
	writeSteamFixture(t, filepath.Join(stage, "plugins", "Fixture.dll"), "fixture")
	games, issues := steamGames(client)
	if issues != 0 || len(games) != 1 || games[0].library != library {
		t.Fatalf("discovered games %+v, %d issues", games, issues)
	}
	root, err := filepath.EvalSymlinks(deployed)
	if err != nil {
		t.Fatal(err)
	}
	candidates, issues := scanSetupDiscovery(nil, []string{client, client})
	if issues != 0 || !slices.Equal(candidates, []setupCandidate{
		{Path: root, Manager: "unknown", BepInEx: true, GameFolder: true},
	}) {
		t.Fatalf("wanted one verified markerless game, got %+v, %d issues", candidates, issues)
	}
	writeSteamFixture(t, filepath.Join(root, "plugins", "__folder_managed_by_vortex"), "fixture")
	candidates, issues = scanSetupDiscovery(nil, []string{client})
	if issues != 0 || len(candidates) != 1 || candidates[0].Manager != "vortex" {
		t.Fatalf("did not recognize deployed Vortex directory: %+v, %d issues", candidates, issues)
	}
	writeSteamFixture(t, filepath.Join(library, "steamapps", "appmanifest_"+planetCrafterAppID+".acf"), `"appid" "123"`)
	candidates, issues = scanSetupDiscovery(nil, []string{client})
	if len(candidates) != 0 || issues != 1 {
		t.Fatalf("accepted unverified manifest: %+v, %d issues", candidates, issues)
	}
}

func TestSteamSecondaryLibraryLaunch(t *testing.T) {
	client, library, deployed := secondarySteamFixture(t)
	executable := filepath.Join(client, "steam.exe")
	writeSteamFixture(t, executable, "fixture")
	game := filepath.Dir(deployed)
	writeSteamFixture(t, filepath.Join(game, "winhttp.dll"), string(steamNativePEFixture(true)))
	writeSteamFixture(t, filepath.Join(library, "steamapps", "common", "The Planet Crafter", "doorstop_config.ini"), "[General]\nenabled=true\ntarget_assembly=fixture\n")
	preloader := filepath.Join(deployed, "core", "BepInEx.Preloader.dll")
	command, err := verifiedSteamLaunch(client, "", preloader, deployed, "windows")
	if err != nil || command.executable != executable || !slices.Contains(command.args, preloader) {
		t.Fatalf("expected original Steam client and secondary preloader: %+v, %v", command, err)
	}
	if _, err := verifiedSteamLaunch(client, "", preloader, t.TempDir(), "windows"); err == nil {
		t.Fatal("accepted a Vortex deployment unrelated to the selected game")
	}
	writeSteamFixture(t, filepath.Join(game, "winhttp.dll"), string(steamNativePEFixture(false)))
	if _, err := verifiedSteamLaunch(client, "", preloader, deployed, "windows"); err == nil || !strings.Contains(err.Error(), "winhttp.dll") {
		t.Fatalf("winhttp.dll wrong binary kind was accepted: %v", err)
	}
	writeSteamFixture(t, filepath.Join(game, "winhttp.dll"), string(steamNativePEFixture(true)))
	writeSteamFixture(t, filepath.Join(game, "Planet Crafter.exe"), string(steamNativePEFixture(true)))
	if _, err := verifiedSteamLaunch(client, "", preloader, deployed, "windows"); err == nil || !strings.Contains(err.Error(), "Planet Crafter.exe") {
		t.Fatalf("game executable wrong binary kind was accepted: %v", err)
	}
	writeSteamFixture(t, filepath.Join(game, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
	if _, err := verifiedSteamLaunch(client, "", preloader, deployed, "darwin"); err == nil {
		t.Fatal("accepted an unsupported Steam platform")
	}
	writeSteamGame(t, client)
	if _, err := verifiedSteamLaunch(client, "", preloader, deployed, "windows"); err == nil {
		t.Fatal("launched while two installations share the same Steam app ID")
	}
}

func secondarySteamFixture(t *testing.T) (client, library, deployed string) {
	t.Helper()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client = filepath.Join(parent, "Steam")
	library = filepath.Join(parent, "Secondary Games")
	writeSteamFixture(t, filepath.Join(client, "steamapps", "libraryfolders.vdf"),
		fmt.Sprintf(`"libraryfolders" { "0" { "path" %q } "1" { "path" %q "apps" { "1284190" "1" } } }`, client, library))
	deployed = writeSteamGame(t, library)
	return client, library, deployed
}

func writeSteamGame(t *testing.T, library string) string {
	t.Helper()
	apps := filepath.Join(library, "steamapps")
	writeSteamFixture(t, filepath.Join(apps, "appmanifest_"+planetCrafterAppID+".acf"),
		"\"AppState\"\n{\n \"appid\" \"1284190\"\n \"installdir\" \"The Planet Crafter\"\n}\n")
	game := filepath.Join(apps, "common", "The Planet Crafter")
	writeSteamFixture(t, filepath.Join(game, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
	root := filepath.Join(game, "BepInEx")
	writeSteamFixture(t, filepath.Join(root, "core", "BepInEx.dll"), string(steamManagedPEFixture()))
	writeSteamFixture(t, filepath.Join(root, "core", "BepInEx.Preloader.dll"), string(steamManagedPEFixture()))
	writeSteamFixture(t, filepath.Join(root, "plugins", "Fixture.dll"), "fixture")
	return root
}

func writeSteamFixture(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
