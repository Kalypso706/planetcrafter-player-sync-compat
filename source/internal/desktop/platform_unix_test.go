//go:build linux

package desktop

import "testing"

func TestWinePlanetCrafterProcess(t *testing.T) {
	for _, test := range []struct {
		name    string
		cmdline string
		running bool
	}{
		{"preparing host mods", "wine64\x00Z:\\Apps\\Player Sync\\Player-Sync-Steam.exe\x00--proton-guest\x00Z:\\Games\\Planet Crafter.exe\x00ABh1234\x00", false},
		{"running game", "wine64\x00Z:\\Games\\Planet Crafter.exe\x00--doorstop-enabled\x00true\x00", true},
		{"unrelated app", "wine64\x00Z:\\Games\\Other Game.exe\x00", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := winePlanetCrafterProcess(test.cmdline); got != test.running {
				t.Fatalf("winePlanetCrafterProcess reported running=%t, want %t", got, test.running)
			}
		})
	}
}
