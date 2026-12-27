package desktop

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// Exercise the native client's actual VDF dialect without changing Steam.
// Keep the original and both candidate edits in memory on the test machine.
func TestInstalledSteamOptionsReadOnly(t *testing.T) {
	if os.Getenv("PLAYER_SYNC_STEAM_READ_ONLY_TEST") != "1" {
		t.Skip("requires an installed lab copy of Steam and The Planet Crafter")
	}
	_, launcher, err := findInstalledSteamGame(t.Context(), nativeSteamRoots(), "", runtime.GOOS)
	if err != nil {
		t.Fatal("could not discover the native Steam installation")
	}
	root, err := os.OpenRoot(filepath.Dir(launcher))
	if err != nil {
		t.Fatal("could not open the native Steam installation")
	}
	defer root.Close()
	users, ok, err := readF7File(root, filepath.Join("config", "loginusers.vdf"), 1<<20)
	if err != nil || !ok {
		t.Fatal("no readable account selection")
	}
	account, err := mostRecentSteamAccount(users)
	if err != nil || account == "" {
		t.Fatal("no unambiguous Steam account")
	}
	raw, ok, err := readF7File(root, filepath.Join("userdata", account, "config", "localconfig.vdf"), 8<<20)
	if err != nil || !ok {
		t.Fatal("no readable account configuration")
	}
	option, existed, err := inspectSteamOption(raw)
	if err != nil || option != "" {
		t.Fatal("this test requires an unmodified lab launch option")
	}
	probe := `"/test install/player-sync-steam" %command%`
	if runtime.GOOS == "windows" {
		probe = `"C:\test install\player-sync-steam.exe" %command%`
	}
	next, err := editSteamOption(raw, probe, false)
	if err != nil || bytes.Equal(next, raw) {
		t.Fatal("could not prepare the in-memory launch option")
	}
	if got, found, err := inspectSteamOption(next); err != nil || !found || got != probe {
		t.Fatal("could not read back the candidate launch option")
	}
	restored, err := editSteamOption(next, "", !existed)
	if err != nil || !bytes.Equal(restored, raw) {
		t.Fatal("restoring the launch option changed unrelated data")
	}
}
