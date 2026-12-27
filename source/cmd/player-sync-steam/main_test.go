package main

import "testing"

func TestNativeInviteArgument(t *testing.T) {
	for _, test := range []struct {
		name string
		args []string
		want string
	}{
		{"library launch", nil, ""},
		{"native join", []string{"ABh1234"}, "ABh1234"},
		{"connect pair", []string{"+connect", "ABh1234"}, "ABh1234"},
		{"invalid alphabet", []string{"O1234"}, ""},
		{"overlong code", []string{"AAAAAAAAAAAAA1234"}, ""},
		{"nondecimal suffix", []string{"AAA123a"}, ""},
		{"lookalike digit", []string{"Abh１２３４"}, ""},
		{"explicit loader", []string{"--doorstop-enabled", "true", "--doorstop-target-assembly", "test.dll"}, ""},
		{"prepared join", []string{"+connect", "playersync-0123456789abcdef0123456789abcdef"}, ""},
		{"embedded shell command", []string{"ABh1234;bogus"}, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := connectFromSteam(test.args); got != test.want {
				t.Fatalf("connectFromSteam = %q, want %q", got, test.want)
			}
		})
	}
}

func TestSteamPlanetCrafterIdentity(t *testing.T) {
	if !appIsPlanetCrafter(planetCrafterAppID, planetCrafterAppID) ||
		!appIsPlanetCrafter(planetCrafterAppID, "") ||
		!appIsPlanetCrafter("", planetCrafterAppID) {
		t.Fatal("did not identify the Planet Crafter Steam app")
	}
	if appIsPlanetCrafter("", "") || appIsPlanetCrafter("1284190", "1") ||
		appIsPlanetCrafter("1", "1284190") || appIsPlanetCrafter("1", "1") {
		t.Fatal("mistook an unrelated or unknown Steam app for Planet Crafter")
	}
}
