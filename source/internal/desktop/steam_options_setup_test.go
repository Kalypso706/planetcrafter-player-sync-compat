package desktop

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

type steamOptionsSetupFixture struct {
	app          *App
	root, config string
	options      string
	deps         steamOptionsDeps
	steam, game  bool
}

func newSteamOptionsSetupFixture(t *testing.T, raw []byte) *steamOptionsSetupFixture {
	t.Helper()
	root := t.TempDir()
	config := filepath.Join(root, "userdata", "1", "config", "localconfig.vdf")
	f := &steamOptionsSetupFixture{app: &App{dir: t.TempDir()}, root: root, config: config}
	name := "player-sync-steam"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	f.options = "\"" + filepath.Join(f.app.dir, name) + "\" %command%"
	f.deps = steamOptionsDeps{
		discover: func(context.Context) (string, error) { return root, nil },
		steam:    func(context.Context) (bool, error) { return f.steam, nil },
		game:     func(context.Context) (bool, error) { return f.game, nil },
		allowed:  func() bool { return true },
	}
	writeSteamOptionsSetupFixture(t, filepath.Join(root, "config", "loginusers.vdf"),
		[]byte(`"users" {"76561197960265729" {"AutoLogin" "1"}}`))
	writeSteamOptionsSetupFixture(t, config, raw)
	return f
}

func writeSteamOptionsSetupFixture(t *testing.T, file string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func (f *steamOptionsSetupFixture) check(t *testing.T, action steamOptionsAction, want string) (steamOptionsView, string) {
	t.Helper()
	view, account := f.app.reconcileSteamOptions(t.Context(), f.deps, f.options, action)
	if view.State != want {
		t.Fatalf("Steam setup state %s, want %s (%s)", view.State, want, view.Message)
	}
	return view, account
}

func (f *steamOptionsSetupFixture) read(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile(f.config)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestSteamOptionsSetupInstallRestoreAndResume(t *testing.T) {
	raw := append([]byte{0xef, 0xbb, 0xbf}, steamOptionsFixture(`"1284190" {"LaunchOptions" "" "note" "keep"} "7" {"LaunchOptions" "other game"}`)...)
	f := newSteamOptionsSetupFixture(t, raw)
	f.steam = true
	f.check(t, steamOptionsAction{}, "waiting")
	if !bytes.Equal(f.read(t), raw) {
		t.Fatal("Steam settings changed before Steam closed")
	}
	f.steam = false
	view, account := f.check(t, steamOptionsAction{}, "ready")
	if !view.CanRestore || !view.Available || view.Options != f.options {
		t.Fatal("the exact installed value did not receive a restore receipt")
	}
	installed := f.read(t)
	if !bytes.HasPrefix(installed, []byte{0xef, 0xbb, 0xbf}) {
		t.Fatal("installation removed the file’s BOM")
	}
	if option, present, err := inspectSteamOption(installed); option != f.options || !present || err != nil {
		t.Fatal("the installed launch option could not be read back")
	}
	before, err := os.Stat(f.config)
	if err != nil {
		t.Fatal(err)
	}
	f.steam = true
	view, _ = f.check(t, steamOptionsAction{}, "ready")
	after, err := os.Stat(f.config)
	if err != nil || !os.SameFile(before, after) || !view.CanRestore {
		t.Fatal("checking a configured launcher with Steam open made a change or requested an exit")
	}
	restore := steamOptionsAction{kind: "restore", account: account}
	f.check(t, restore, "waiting")
	f.steam, f.game = false, true
	f.check(t, restore, "waiting")
	if !bytes.Equal(f.read(t), installed) {
		t.Fatal("a queued restore touched launch options before both apps closed")
	}
	f.game = false
	view, _ = f.check(t, restore, "disabled")
	if !view.CanEnable || !bytes.Equal(f.read(t), raw) {
		t.Fatal("restore did not return the file to its original bytes")
	}
	// New application state still honors the stored disabled choice.
	f.app = &App{dir: f.app.dir}
	f.check(t, steamOptionsAction{}, "disabled")
	enable := steamOptionsAction{kind: "enable", account: account}
	f.steam = true
	f.check(t, enable, "waiting")
	f.steam = false
	f.check(t, enable, "ready")
}

func TestSteamOptionsSetupPreservesManualChangesAndOtherAccounts(t *testing.T) {
	raw := steamOptionsFixture(`"1284190" {"note" "keep"}`)
	f := newSteamOptionsSetupFixture(t, raw)
	_, first := f.check(t, steamOptionsAction{}, "ready")
	writeSteamOptionsSetupFixture(t, f.config, raw)
	f.check(t, steamOptionsAction{}, "disabled")
	if !bytes.Equal(raw, f.read(t)) {
		t.Fatal("automatic setup reinstalled an option the player removed")
	}
	custom := steamOptionsFixture(`"1284190" {"LaunchOptions" "-custom"}`)
	writeSteamOptionsSetupFixture(t, f.config, custom)
	f.steam = true
	view, _ := f.check(t, steamOptionsAction{}, "custom")
	if view.CanEnable || view.CanRestore || !bytes.Equal(custom, f.read(t)) {
		t.Fatal("manual settings were not left under the player’s control")
	}
	f.steam = false
	other := filepath.Join(f.root, "userdata", "2", "config", "localconfig.vdf")
	writeSteamOptionsSetupFixture(t, other, raw)
	login := filepath.Join(f.root, "config", "loginusers.vdf")
	writeSteamOptionsSetupFixture(t, login, []byte(`"users" {"76561197960265729" {"MostRecent" "1"} "76561197960265730" {"MostRecent" "1"}}`))
	f.check(t, steamOptionsAction{}, "unavailable")
	writeSteamOptionsSetupFixture(t, login, []byte(`"users" {"76561197960265729" {"MostRecent" "0"} "76561197960265730" {"MostRecent" "1"}}`))
	f.check(t, steamOptionsAction{kind: "restore", account: first}, "error")
	current, err := os.ReadFile(other)
	if err != nil || !bytes.Equal(raw, current) || !bytes.Equal(custom, f.read(t)) {
		t.Fatal("an ambiguous or changed account allowed a stale request to change Steam settings")
	}
	_, second := f.check(t, steamOptionsAction{}, "ready")
	if second == first || !bytes.Equal(custom, f.read(t)) {
		t.Fatal("setup wrote to a Steam account other than the selected one")
	}
}

func TestSteamOptionsSetupRechecksSteamAndFileBeforeReplacement(t *testing.T) {
	for _, name := range []string{"Steam reopens", "file is edited"} {
		t.Run(name, func(t *testing.T) {
			raw := steamOptionsFixture(`"1284190" {"LaunchOptions" ""}`)
			f := newSteamOptionsSetupFixture(t, raw)
			replacement := steamOptionsFixture(`"1284190" {"LaunchOptions" "-custom"}`)
			probes := 0
			f.deps.steam = func(context.Context) (bool, error) {
				probes++
				if probes != 2 {
					return false, nil
				}
				if name == "Steam reopens" {
					return true, nil
				}
				writeSteamOptionsSetupFixture(t, f.config, replacement)
				return false, nil
			}
			if name == "Steam reopens" {
				f.check(t, steamOptionsAction{}, "waiting")
				if !bytes.Equal(raw, f.read(t)) {
					t.Fatal("setup replaced the file while Steam was reopening")
				}
				f.check(t, steamOptionsAction{}, "ready")
			} else {
				f.check(t, steamOptionsAction{}, "error")
				if !bytes.Equal(replacement, f.read(t)) {
					t.Fatal("setup replaced an intervening user edit")
				}
				f.check(t, steamOptionsAction{}, "custom")
			}
		})
	}
}
