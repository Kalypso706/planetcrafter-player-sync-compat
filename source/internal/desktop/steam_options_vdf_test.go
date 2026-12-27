package desktop

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

func steamOptionsFixture(apps string) []byte {
	return []byte(`"UserLocalConfigStore"{"Software"{"Valve"{"Steam"{"apps"{` + apps + `}}}}}`)
}

func TestSteamOptionReplacePreservesConfig(t *testing.T) {
	raw := []byte("\uFEFF// configuration\r\n" + `"USERLOCALCONFIGSTORE" { "SOFTWARE" { "VALVE" { "STEAM" { "APPS" {` + "\r\n" +
		"\t" + `"1284190" { "LaunchOptions" "" // keep this comment` + "\r\n" +
		"\t" + `"OtherSetting" "unrelated" } "1" { "LaunchOptions" "unchanged" } } } } } }` + "\r\n")
	if got, present, err := inspectSteamOption(raw); got != "" || !present || err != nil {
		t.Fatalf("empty launch option was not identified: %q %v %v", got, present, err)
	}
	for _, tc := range []struct {
		name, installed, encoded string
	}{
		{"Windows", `"C:\Program Files\Player Sync\player-sync-steam.exe" %command%`, `"\"C:\\Program Files\\Player Sync\\player-sync-steam.exe\" %command%"`},
		{"Linux", `"/opt/Player Sync/player-sync-steam" %command%`, `"\"/opt/Player Sync/player-sync-steam\" %command%"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			next, err := editSteamOption(raw, tc.installed, false)
			expected := bytes.Replace(raw, []byte(`"LaunchOptions" ""`), []byte(`"LaunchOptions" `+tc.encoded), 1)
			if err != nil || !bytes.Equal(next, expected) {
				t.Fatalf("option replacement changed other bytes: %q, %v", next, err)
			}
			if got, present, err := inspectSteamOption(next); got != tc.installed || !present || err != nil {
				t.Fatalf("option did not round-trip: %q %v %v", got, present, err)
			}
			unset, err := editSteamOption(next, "", false)
			if err != nil || !bytes.Equal(unset, raw) {
				t.Fatalf("restoring prior empty option changed bytes: %q, %v", unset, err)
			}
		})
	}
}

func TestSteamOptionInsertAndRemove(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"inline key", steamOptionsFixture(`"1284190" { "autocloud" {} } "1" { "LaunchOptions" "foreign" }`)},
		{"empty app", steamOptionsFixture(`"1284190"	{}`)},
		{"missing app", steamOptionsFixture(`"7"{}`)},
		{"multiline key", steamOptionsFixture("\r\n\t\"1284190\"\r\n\t{\r\n\t\t// keep\r\n\t}\r\n")},
		{"multiline app", steamOptionsFixture("\r\n\t// keep\r\n\t")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, present, err := inspectSteamOption(tc.raw); got != "" || present || err != nil {
				t.Fatalf("expected no option: %q %v %v", got, present, err)
			}
			const value = `"/opt/Player Sync/player-sync-steam" %command%`
			next, err := editSteamOption(tc.raw, value, false)
			if err != nil {
				t.Fatal(err)
			}
			if got, present, err := inspectSteamOption(next); got != value || !present || err != nil {
				t.Fatalf("could not read new option: %q %v %v", got, present, err)
			}
			restored, err := editSteamOption(next, "", true)
			if err != nil || !bytes.Equal(restored, tc.raw) {
				t.Fatalf("removing inserted option did not restore input: %q %v", restored, err)
			}
		})
	}
}

func TestSteamOptionRemovalPreservesNewAppFields(t *testing.T) {
	raw := steamOptionsFixture("")
	next, err := editSteamOption(raw, "owned", false)
	if err != nil {
		t.Fatal(err)
	}
	next = bytes.Replace(next, []byte("\"owned\"\t}"), []byte("\"owned\"\t\"new-setting\" \"keep\"}"), 1)
	restored, err := editSteamOption(next, "", true)
	if err != nil || !bytes.Contains(restored, []byte(`"new-setting" "keep"`)) {
		t.Fatalf("removing option lost another field: %q %v", restored, err)
	}
	if _, present, err := inspectSteamOption(restored); present || err != nil {
		t.Fatalf("option remained after removal: %v %v", present, err)
	}
}

func TestSteamOptionRejectsAmbiguousOrMalformedVDF(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
	}{
		{"root", []byte(`"other" {}`)},
		{"duplicate root", append(steamOptionsFixture(""), steamOptionsFixture("")...)},
		{"duplicate ancestor", []byte(`"UserLocalConfigStore"{"Software"{} "SOFTWARE"{}}`)},
		{"scalar ancestor", []byte(`"UserLocalConfigStore"{"Software" "scalar"}`)},
		{"duplicate app", steamOptionsFixture(`"1284190"{} 1284190 {}`)},
		{"scalar app", steamOptionsFixture(`"1284190" "other"`)},
		{"duplicate option", steamOptionsFixture(`"1284190" { "LaunchOptions" "one" "launchoptions" "" }`)},
		{"object value", steamOptionsFixture(`"1284190" { "LaunchOptions" {} }`)},
		{"unterminated value", steamOptionsFixture(`"1284190" { "LaunchOptions" "broken`)},
		{"embedded NUL", steamOptionsFixture("\x00")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := inspectSteamOption(tc.raw); !errors.Is(err, errSteamOptionsVDF) {
				t.Fatalf("expected rejection, got %v", err)
			}
			if next, err := editSteamOption(tc.raw, "new", false); next != nil || !errors.Is(err, errSteamOptionsVDF) {
				t.Fatalf("expected edit to fail, got %q %v", next, err)
			}
		})
	}
	if _, err := editSteamOption([]byte(`"UserLocalConfigStore" {}`), "new", false); !errors.Is(err, errSteamOptionsVDF) {
		t.Fatalf("expected refusal without an apps object, got %v", err)
	}
}

func TestMostRecentSteamAccount(t *testing.T) {
	const (
		one = "76561197960265729"
		two = "76561197960265730"
	)
	for _, tc := range []struct {
		name, accounts, want string
	}{
		{"single", one + ` { "MostRecent" "1" "PersonaName" "Private" }`, "1"},
		{"two accounts", one + ` { "MostRecent" "0" } ` + two + ` { "mostrecent" "1" }`, "2"},
		{"ignore nested flag", one + ` { "Nested" { "MostRecent" "1" } } ` + two + ` { MostRecent 1 }`, "2"},
		{"no most-recent selected", one + ` { "MostRecent" "0" }`, ""},
		{"sole account with no hints", one + ` { "AccountName" "example" "Timestamp" "10" }`, "1"},
		{"linux auto-login", one + ` { "AutoLogin" "0" "Timestamp" "100" } ` + two + ` { "AutoLogin" "1" "Timestamp" "10" }`, "2"},
		{"matching flags", one + ` { "MostRecent" "1" "AutoLogin" "1" } ` + two + ` { "AutoLogin" "0" }`, "1"},
		{"conflicting flags", one + ` { "MostRecent" "1" } ` + two + ` { "AutoLogin" "1" }`, ""},
		{"ambiguous auto-login", one + ` { "AutoLogin" "1" } ` + two + ` { "AutoLogin" "1" }`, ""},
		{"no hints across multiple accounts", one + ` { "Timestamp" "10" } ` + two + ` { "Timestamp" "20" }`, ""},
		{"ambiguous flag", one + ` { "MostRecent" "1" } ` + two + ` { "MostRecent" "1" }`, ""},
		{"duplicate field", one + ` { "MostRecent" "1" "mostrecent" "0" }`, ""},
		{"duplicate account", one + ` { "MostRecent" "1" } ` + one + ` { "MostRecent" "0" }`, ""},
		{"noncanonical account", "0" + one + ` { "MostRecent" "1" }`, ""},
		{"base account", `76561197960265728 { "MostRecent" "1" }`, ""},
		{"out of range", `18446744073709551615 { "MostRecent" "1" }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := []byte("\uFEFF\"users\"\r\n{\r\n" + tc.accounts + "\r\n}\r\n// comment")
			got, err := mostRecentSteamAccount(data)
			if got != tc.want || (err == nil) != (tc.want != "") {
				t.Fatalf("most recent account = %q, %v, want %q", got, err, tc.want)
			}
			if err != nil && strings.Contains(err.Error(), one) {
				t.Fatal("error exposes account data")
			}
		})
	}
}
