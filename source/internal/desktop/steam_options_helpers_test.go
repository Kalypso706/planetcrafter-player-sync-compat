package desktop

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSteamHelperInstallAndRefresh(t *testing.T) {
	for _, platform := range []string{"windows", "linux"} {
		t.Run(platform, func(t *testing.T) {
			if platform == "linux" && runtime.GOOS == "windows" {
				t.Skip("Windows does not expose the Linux executable permission bit")
			}
			state, resources := steamHelperFixture(t, platform)
			stable := filepath.Join(state, steamHelperFolder)
			name := steamHelperNames(platform)[0]
			commandPath := filepath.Join(stable, name)
			// Steam's option syntax quotes the path without escaping the
			// Windows path separators as a Go string.
			want := "\"" + commandPath + "\" %command%"
			option, err := installSteamHelpersFrom(t.Context(), state, resources, platform)
			if err != nil || option != want || steamOptionsFromStateDir(state, platform) != want {
				t.Fatalf("stable options = %q, error = %v, want %q", option, err, want)
			}
			initial, err := os.Stat(commandPath)
			if err != nil {
				t.Fatal(err)
			}
			if next, err := installSteamHelpersFrom(t.Context(), state, resources, platform); err != nil || next != option {
				t.Fatalf("existing install should keep its option: %q, %v", next, err)
			}
			again, err := os.Stat(commandPath)
			if err != nil || !os.SameFile(initial, again) {
				t.Fatalf("idempotent install replaced the helper: %v", err)
			}
			for _, helper := range steamHelperNames(platform) {
				writeSteamHelperFixture(t, filepath.Join(resources, helper), "updated "+helper, 0700)
			}
			if next, err := installSteamHelpersFrom(t.Context(), state, resources, platform); err != nil || next != option {
				t.Fatalf("updated install should keep its option: %q, %v", next, err)
			}
			for _, helper := range steamHelperNames(platform) {
				data, err := os.ReadFile(filepath.Join(stable, helper))
				if err != nil || string(data) != "updated "+helper {
					t.Fatalf("update staged wrong helper %s: %v", helper, err)
				}
			}
			if platform == "linux" {
				info, err := os.Stat(commandPath)
				if err != nil || info.Mode().Perm()&0100 == 0 {
					t.Fatalf("native helper must remain executable: %v", err)
				}
			}
			children, err := os.ReadDir(state)
			if err != nil || len(children) != 1 || children[0].Name() != steamHelperFolder {
				t.Fatalf("installation retained scratch directories: %v, %v", children, err)
			}
		})
	}
}

func TestSteamHelperRefusesUnownedAndMixedInstalls(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux fixtures cover the native helper and Proton companion")
	}
	for _, tc := range []struct {
		name   string
		change func(*testing.T, string)
	}{
		{"unowned", func(t *testing.T, stable string) {
			removeSteamHelperFixture(t, filepath.Join(stable, steamHelperReceipt))
		}},
		{"missing companion", func(t *testing.T, stable string) {
			removeSteamHelperFixture(t, filepath.Join(stable, "player-sync-steam.exe"))
		}},
		{"mixed pair", func(t *testing.T, stable string) {
			writeSteamHelperFixture(t, filepath.Join(stable, "player-sync-steam.exe"), "unknown build", 0700)
		}},
		{"extra file", func(t *testing.T, stable string) {
			writeSteamHelperFixture(t, filepath.Join(stable, "notes.txt"), "my files", 0600)
		}},
		{"nonexecutable", func(t *testing.T, stable string) {
			if err := os.Chmod(filepath.Join(stable, "player-sync-steam"), 0600); err != nil {
				t.Fatal(err)
			}
		}},
		{"linked companion", func(t *testing.T, stable string) {
			companion := filepath.Join(stable, "player-sync-steam.exe")
			outside := filepath.Join(t.TempDir(), "PlayerSync.exe")
			if err := os.Rename(companion, outside); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, companion); err != nil {
				t.Fatal(err)
			}
		}},
		{"hardlinked companion", func(t *testing.T, stable string) {
			if err := os.Link(filepath.Join(stable, "player-sync-steam.exe"), filepath.Join(filepath.Dir(stable), "copy.exe")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, resources := steamHelperFixture(t, "linux")
			if _, err := installSteamHelpersFrom(t.Context(), state, resources, "linux"); err != nil {
				t.Fatal(err)
			}
			stable := filepath.Join(state, steamHelperFolder)
			tc.change(t, stable)
			before, err := os.Stat(stable)
			if err != nil {
				t.Fatal(err)
			}
			if option, err := installSteamHelpersFrom(t.Context(), state, resources, "linux"); option != "" || !errors.Is(err, errSteamHelperLocal) ||
				steamOptionsFromStateDir(state, "linux") != "" {
				t.Fatalf("untrusted helper set passed: %q, %v", option, err)
			}
			after, err := os.Stat(stable)
			if err != nil || !os.SameFile(before, after) {
				t.Fatalf("unexpected helper directory was replaced: %v", err)
			}
		})
	}
}

func TestSteamHelperMissingOrLinkedBundleFiles(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux fixture requires file mode and link support")
	}
	for _, mode := range []string{"missing", "symbolic link", "nonexecutable"} {
		t.Run(mode, func(t *testing.T) {
			state, resources := steamHelperFixture(t, "linux")
			helper := filepath.Join(resources, "player-sync-steam")
			companion := filepath.Join(resources, "player-sync-steam.exe")
			switch mode {
			case "missing":
				removeSteamHelperFixture(t, companion)
			case "symbolic link":
				target := filepath.Join(t.TempDir(), "PlayerSync.exe")
				if err := os.Rename(companion, target); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(target, companion); err != nil {
					t.Fatal(err)
				}
			case "nonexecutable":
				if err := os.Chmod(helper, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if option, err := installSteamHelpersFrom(t.Context(), state, resources, "linux"); option != "" || !errors.Is(err, errSteamHelperBundle) {
				t.Fatalf("incomplete source got published: %q, %v", option, err)
			}
			if _, err := os.Lstat(filepath.Join(state, steamHelperFolder)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("incomplete source wrote the destination: %v", err)
			}
		})
	}
}

func TestSteamHelperRecoversInterruptedSwap(t *testing.T) {
	state, resources := steamHelperFixture(t, "windows")
	option, err := installSteamHelpersFrom(t.Context(), state, resources, "windows")
	if err != nil {
		t.Fatal(err)
	}
	stable, prior := filepath.Join(state, steamHelperFolder), filepath.Join(state, steamHelperPrior)
	if err := os.Rename(stable, prior); err != nil {
		t.Fatal(err)
	}
	got, err := installSteamHelpersFrom(t.Context(), state, resources, "windows")
	if err != nil || got != option {
		t.Fatalf("next run did not recover the finished pair: %q, %v", got, err)
	}
	if _, err := os.Lstat(prior); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("recovery retained the previous helper directory: %v", err)
	}
	// An interruption just after publication leaves two complete sets.
	if err := os.Mkdir(prior, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"player-sync-steam.exe", steamHelperReceipt} {
		data, err := os.ReadFile(filepath.Join(stable, name))
		if err != nil {
			t.Fatal(err)
		}
		writeSteamHelperFixture(t, filepath.Join(prior, name), string(data), 0600)
	}
	if got, err := installSteamHelpersFrom(t.Context(), state, resources, "windows"); err != nil || got != option {
		t.Fatalf("an already published install should keep its option: %q, %v", got, err)
	}
	if _, err := os.Lstat(prior); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("idempotent recovery retained the previous helper directory: %v", err)
	}
}

func TestSteamVanillaRecognizesDefaultStableHelper(t *testing.T) {
	if len(steamHelperNames(runtime.GOOS)) == 0 {
		t.Skip("unsupported Steam platform")
	}
	config, resources := steamHelperFixture(t, runtime.GOOS)
	t.Setenv("APPDATA", config)
	t.Setenv("XDG_CONFIG_HOME", config)
	state := filepath.Join(config, "PlanetCrafterPlayerSync")
	option, err := installSteamHelpersFrom(t.Context(), state, resources, runtime.GOOS)
	if err != nil {
		t.Fatal(err)
	}
	vdf := func(value string) string {
		return fmt.Sprintf(`"UserLocalConfigStore" {"Software" {"Valve" {"Steam" {"apps" {"1284190" {"LaunchOptions" %q}}}}}}`, value)
	}
	if custom, valid := steamHasPlanetCrafterOptions(vdf(option)); !valid || custom {
		t.Fatal("the exact installed stable option should pass through")
	}
	if custom, valid := steamHasPlanetCrafterOptions(vdf(option + " -extra")); !valid || !custom {
		t.Fatal("a modified option is still a custom command")
	}
	writeSteamHelperFixture(t, filepath.Join(state, steamHelperFolder, "player-sync-steam.exe"), "unknown", 0700)
	if custom, valid := steamHasPlanetCrafterOptions(vdf(option)); !valid || !custom {
		t.Fatal("an unverified stable helper should count as a custom command")
	}
}

func steamHelperFixture(t *testing.T, platform string) (string, string) {
	t.Helper()
	state := filepath.Join(t.TempDir(), "Player Sync State")
	resources := t.TempDir()
	for _, name := range steamHelperNames(platform) {
		writeSteamHelperFixture(t, filepath.Join(resources, name), "original "+name, 0700)
	}
	return state, resources
}

func writeSteamHelperFixture(t *testing.T, path, value string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(value), mode); err != nil {
		t.Fatal(err)
	}
}

func removeSteamHelperFixture(t *testing.T, path string) {
	t.Helper()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
}
