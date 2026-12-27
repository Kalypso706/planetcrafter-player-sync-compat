package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestProtonInviteCommandKeepsSteamRuntime(t *testing.T) {
	base := t.TempDir()
	exe := filepath.Join(base, "Planet Crafter.exe")
	linuxHelper := filepath.Join(base, "player-sync-steam")
	windowsHelper := filepath.Join(base, "player-sync-steam.exe")
	for _, file := range []string{exe, windowsHelper} {
		if err := os.WriteFile(file, []byte{0}, 0600); err != nil {
			t.Fatal(err)
		}
	}
	self := func() (string, error) { return linuxHelper, nil }
	prefix := []string{"/path with spaces/steam-runtime-launch-client", "--", "/path with spaces/Proton/proton", "waitforexitandrun"}
	command := append(slices.Clone(prefix), exe, "ABh1234")
	got, err := protonInviteCommand(command, self, true)
	want := append(slices.Clone(prefix), windowsHelper, protonGuestFlag, "Z:"+strings.ReplaceAll(exe, "/", "\\"), "ABh1234")
	if err != nil || !slices.Equal(got, want) {
		t.Fatalf("rewritten command = %q, %v, want %q", got, err, want)
	}
	if command[len(prefix)] != exe {
		t.Fatal("rewriting changed the source command")
	}
	ordinary := append(slices.Clone(prefix), exe, "--doorstop-enabled", "true", "--doorstop-target-assembly", "prior.dll")
	got, err = protonInviteCommand(ordinary, func() (string, error) {
		t.Fatal("ordinary launch should not resolve the helper")
		return "", nil
	}, true)
	if err != nil || !slices.Equal(got, ordinary) {
		t.Fatalf("ordinary command changed: %q, %v", got, err)
	}
}

func TestProtonNativeInviteFailsWithoutHelper(t *testing.T) {
	base := t.TempDir()
	exe := filepath.Join(base, "Planet Crafter.exe")
	if err := os.WriteFile(exe, []byte{0}, 0600); err != nil {
		t.Fatal(err)
	}
	self := func() (string, error) { return filepath.Join(base, "player-sync-steam"), nil }
	args := []string{"/proton", "waitforexitandrun", exe, "ABh1234"}
	if got, err := protonInviteCommand(args, self, true); got != nil || err == nil {
		t.Fatalf("missing helper did not stop the invited launch: %q, %v", got, err)
	}
	if got, err := protonInviteCommand(args[2:], self, true); got != nil || err == nil {
		t.Fatalf("missing Proton did not stop the invited launch: %q, %v", got, err)
	}
	if got, err := protonInviteCommand(args, self, false); got != nil || err == nil {
		t.Fatalf("missing Planet Crafter Steam identity did not stop the invited launch: %q, %v", got, err)
	}
}
