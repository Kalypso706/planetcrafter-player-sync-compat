package desktop

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestSteamVanillaLaunchUsesNativeArguments(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client := filepath.Join(base, ".local", "share", "Steam")
	launcher := "steam.sh"
	switch runtime.GOOS {
	case "linux":
		t.Setenv("HOME", base)
	case "windows":
		client = filepath.Join(base, "Steam")
		launcher = "steam.exe"
		t.Setenv("ProgramFiles", base)
		t.Setenv("ProgramFiles(x86)", base)
	default:
		t.Skip("Native Steam launch supports Linux and Windows.")
	}
	game := writeVanillaSteamFixture(t, client, launcher)
	discovered, command, err := discoverCleanSteamLaunch(t.Context(), game.dir)
	if err != nil || discovered != game || command.executable != filepath.Join(client, launcher) ||
		!slices.Equal(command.args, []string{"-applaunch", planetCrafterAppID}) {
		t.Fatalf("native Steam launch = %v, %v, %v", discovered, command, err)
	}
}

func TestSteamVanillaLaunchRefusesGameMods(t *testing.T) {
	for _, file := range []string{"winhttp.dll", "BepInEx/config/NewMod.cfg", "DXGI.DLL", "Mods/GameMod.dll", "vortex.deployment.json"} {
		t.Run(file, func(t *testing.T) {
			steam := t.TempDir()
			game := writeVanillaSteamFixture(t, steam, "steam.sh")
			writeSteamFixture(t, filepath.Join(game.dir, filepath.FromSlash(file)), "fixture")
			if err := verifyVanillaSteamGame(t.Context(), game, steam); err == nil {
				t.Fatal("verified a game with mod or deployment files")
			}
		})
	}
}

func TestSteamVanillaLaunchOptions(t *testing.T) {
	clean := `"UserLocalConfigStore" { "Software" { "Valve" { "Steam" { "apps" {
		"10" { "LaunchOptions" "unrelated custom command" }
		"1284190" { "LaunchOptions" "" }
	} } } } }`
	dirty := strings.Replace(clean, `"1284190" { "LaunchOptions" ""`, `"1284190" { "LaunchOptions" "WINEDLLOVERRIDES=\"n,b\" %command%"`, 1)
	tests := []struct {
		name, vdf    string
		custom, good bool
	}{
		{"clean", clean, false, true},
		{"custom", dirty, true, true},
		{"incomplete", clean[:len(clean)-1], false, false},
		{"bad-value", strings.Replace(clean, `"LaunchOptions" ""`, `"LaunchOptions" { }`, 1), false, false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			custom, valid := steamHasPlanetCrafterOptions(test.vdf)
			if custom != test.custom || valid != test.good {
				t.Fatalf("custom=%v, valid=%v", custom, valid)
			}
			client := t.TempDir()
			writeSteamFixture(t, filepath.Join(client, "userdata", "101", "config", "localconfig.vdf"), test.vdf)
			if got := verifyVanillaSteamOptions(t.Context(), client) == nil; got != (test.good && !test.custom) {
				t.Fatalf("Steam launch options allow launch=%v", got)
			}
		})
	}
}

func TestSteamVanillaRejectsAmbiguousInstallation(t *testing.T) {
	if !supportedSteamLaunchPlatform(runtime.GOOS) {
		t.Skip("Native Steam launch supports Linux and Windows.")
	}
	launcher := "steam.sh"
	if runtime.GOOS == "windows" {
		launcher = "steam.exe"
	}
	one, two := t.TempDir(), t.TempDir()
	a := writeVanillaSteamFixture(t, one, launcher)
	writeVanillaSteamFixture(t, two, launcher)
	if _, _, err := findInstalledSteamGame(t.Context(), []string{one, two}, "", runtime.GOOS); err == nil {
		t.Fatal("two verified libraries yielded an unprompted launch target")
	}
	expected, err := filepath.EvalSymlinks(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	if game, _, err := findInstalledSteamGame(t.Context(), []string{one, one, two}, a.dir, runtime.GOOS); err != nil ||
		!sameSteamFolder(game.dir, expected, runtime.GOOS) {
		t.Fatalf("explicit installation = %v, %v", game, err)
	}
}

func writeVanillaSteamFixture(t *testing.T, client, launcher string) steamGame {
	t.Helper()
	apps := filepath.Join(client, "steamapps")
	game := steamGame{client, filepath.Join(apps, "common", "The Planet Crafter")}
	writeSteamFixture(t, filepath.Join(apps, "appmanifest_"+planetCrafterAppID+".acf"),
		"\"AppState\"\n{\n \"appid\" \"1284190\"\n \"installdir\" \"The Planet Crafter\"\n}\n")
	writeSteamFixture(t, filepath.Join(game.dir, "Planet Crafter.exe"), string(steamNativePEFixture(false)))
	writeSteamFixture(t, filepath.Join(client, launcher), "launcher fixture")
	if err := os.Chmod(filepath.Join(client, launcher), 0700); err != nil {
		t.Fatal(err)
	}
	return game
}
