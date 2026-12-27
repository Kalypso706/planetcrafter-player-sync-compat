package desktop

import (
	"maps"
	"os"
	"strings"
	"testing"
)

func TestSteamCachedFriendsOnlyReadsRosterPersonas(t *testing.T) {
	input := "\uFEFF" + `
	"UserLocalConfigStore"
	{
		// Only the top-level Friends section represents the cache.
		"Software"
		{
			"Friends"
			{
				"300" { "Name" "Unrelated nested cache" }
			}
		}
		"IgnoredValue" "{ \"Friends\" { \"400\" { \"Name\" \"Unrelated text\" } } }"
		"Friends"
		{
			"100" { "Name" "Local persona" }
			"200"
			{
				"Name" "Friend \"quoted\""
				"Nickname" "Other value"
				"IgnoredFields" { "Name" "Unrelated field" }
			}
			"201" { "Nickname" "Other value" }
			"4141414141414" { "Name" "Overflow" }
		}
	}
	`
	got := parseSteamCachedFriends(t.Context(), strings.NewReader(input), steamID64ForAccount(100))
	want := map[string]string{
		steamID64ForAccount(200): `Friend "quoted"`,
		steamID64ForAccount(201): "",
	}
	if !maps.Equal(got, want) {
		t.Fatal("roster parser returned an unexpected result")
	}
}

func TestSteamCachedFriendsRejectsMalformedRoster(t *testing.T) {
	for _, input := range []string{
		`"WrongRoot" { "Friends" { "200" { "Name" "Friend" } } }`,
		`"UserLocalConfigStore" { "Friends" { "200" { "Name" "Friend" }`,
		`"UserLocalConfigStore" { "Friends" { "200" { "Name" "One" "Name" "Two" } } }`,
		`"UserLocalConfigStore" { "Friends" { "200" { "Name" "One" } "200" { "Name" "Two" } } }`,
		`"UserLocalConfigStore" { "Friends" { "200" "missing persona object" } }`,
	} {
		if parseSteamCachedFriends(t.Context(), strings.NewReader(input), steamID64ForAccount(100)) != nil {
			t.Fatal("malformed Steam roster was accepted")
		}
	}
}

func TestSteamCachedFriendsSanitizesNames(t *testing.T) {
	input := `"UserLocalConfigStore" { "Friends" { "200" { "Name" "` + strings.Repeat("x", 257) + `" }
		"201" { "Name" "unsafe ` + "\u202E" + `name" } "202" { "Name" "  Álix  " } } }`
	got := parseSteamCachedFriends(t.Context(), strings.NewReader(input), steamID64ForAccount(100))
	want := map[string]string{steamID64ForAccount(200): "", steamID64ForAccount(201): "", steamID64ForAccount(202): "Álix"}
	if !maps.Equal(got, want) {
		t.Fatal("roster parser did not sanitize persona names")
	}
}

func TestDetectSteamFriendsLive(t *testing.T) {
	if os.Getenv("PLAYER_SYNC_TEST_STEAM_ACCOUNT") != "1" {
		t.Skip("requires a locally signed-in Steam client")
	}
	id, err := detectSteamAccount(t.Context())
	if err != nil {
		t.Fatal("no connected Steam account detected")
	}
	friends := detectSteamFriends(t.Context(), id)
	if len(friends) == 0 {
		t.Fatal("local cached Steam roster is unavailable or empty")
	}
	t.Logf("%d cached Steam personas detected", len(friends))
}
