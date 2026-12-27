package desktop

import (
	"bytes"
	"strings"
	"testing"
)

func TestSessionPersonalSettingsKeepOnlyReviewedGuestFields(t *testing.T) {
	schema := sessionConfigForPath("config/com.frozenshtoldts.inventorystacking.cfg")
	host := []byte(sessionConfigFixture)
	local := []byte("\xef\xbb\xbf[General]\r\nMaxStackSize = 77\r\nStackCountFontSize = 16\r\n" +
		"[Controls]\r\nQuickTransferKeyboardKey = F10\r\nMoveStackMouseButton = shift\r\n" +
		"MoveStackGamepadButton = RB\r\nQuickStackNearbyRadius = 400\r\n" +
		"[Drones]\r\nDroneItemsPerTrip = 50\r\n[Private]\r\nAccessToken = LOCAL_ONLY\r\n")
	original := bytes.Clone(local)
	stage, copied, skipped := mergeSessionPersonal(schema, host, local)
	if copied != 4 || skipped != 0 || !bytes.Equal(local, original) {
		t.Fatalf("unexpected result copying personal settings: copied=%d skipped=%d", copied, skipped)
	}
	for _, expected := range []string{
		"[General]\nMaxStackSize = 100\nStackCountFontSize = 16\n",
		"[Drones]\nDroneItemsPerTrip = 1\n",
		"[Controls]\nMoveStackMouseButton = Shift\nMoveStackGamepadButton = RB\nQuickTransferKeyboardKey = F10\n",
	} {
		if !bytes.Contains(stage, []byte(expected)) {
			t.Errorf("temporary configuration did not contain the expected setting group %q", expected)
		}
	}
	for _, forbidden := range []string{"MaxStackSize = 77", "DroneItemsPerTrip = 50", "QuickStackNearbyRadius", "AccessToken", "LOCAL_ONLY"} {
		if bytes.Contains(stage, []byte(forbidden)) {
			t.Error("temporary configuration contains an unapproved guest setting")
		}
	}
	record := sessionFileRecord(schema.path, host)
	if !record.matches(host) || record.matches(stage) {
		t.Fatal("a private settings overlay must remain outside the signed host payload")
	}
}

func TestSessionPersonalSettingsRejectMalformedEntries(t *testing.T) {
	schema := sessionConfigForPath("config/com.frozenshtoldts.inventorystacking.cfg")
	host := []byte(sessionConfigFixture)
	local := []byte("[General]\nStackCountFontSize = 73\n[Controls]\n" +
		"QuickTransferKeyboardKey = LeftCtrl+F2\nMoveStackGamepadButton = RB\n" +
		"MoveStackGamepadButton = LB\nQuickTransferGamepadButton = DpadUp\n" +
		"QuickStackGamepadButton = DpadUp\n")
	stage, copied, skipped := mergeSessionPersonal(schema, host, local)
	if copied != 1 || skipped != 4 || !bytes.Contains(stage, []byte("QuickStackGamepadButton = DpadUp\n")) {
		t.Fatalf("unexpected validated controls: copied=%d skipped=%d", copied, skipped)
	}
	for _, bad := range [][]byte{nil, []byte{0}, {0xff}, bytes.Repeat([]byte("x"), sessionConfigLimit+1)} {
		data, copied, skipped := mergeSessionPersonal(schema, host, bad)
		if data != nil || copied != 0 || skipped != 1 {
			t.Fatalf("invalid local configuration produced a staged overlay")
		}
	}
}

func TestSessionPersonalAutoMineKeepsKeysAndResourceFilters(t *testing.T) {
	schema := sessionConfigForPath("config/aedenthorn.AutoMine.cfg")
	if schema == nil {
		t.Fatal("AutoMine has no approved settings schema")
	}
	host := []byte("[General]\nEnabled = true\n[Options]\nIntervalCheck = true\nCheckInterval = 1\n" +
		"IncludeGrabbables = false\nMaxRange = 500\n")
	local := []byte("[General]\nEnabled = false\nIsDebug = true\n[Options]\n" +
		"MaxRange = 10\nManualCheckKey = digit3\nSpecifyTypeKey = None\n" +
		"IntervalCheckEnableKey = LeftShift\nDisallowList = Iron, Cobalt, Ore_3\nAllowList = \n")
	stage, copied, skipped := mergeSessionPersonal(schema, host, local)
	if copied != 5 || skipped != 0 {
		t.Fatalf("unexpected AutoMine controls: copied=%d skipped=%d", copied, skipped)
	}
	for _, expected := range []string{"MaxRange = 500\n", "ManualCheckKey = Digit3\n", "SpecifyTypeKey = None\n",
		"IntervalCheckEnableKey = LeftShift\n", "DisallowList = Iron,Cobalt,Ore_3\n", "AllowList = \n"} {
		if !bytes.Contains(stage, []byte(expected)) {
			t.Errorf("temporary AutoMine configuration did not contain %q", expected)
		}
	}
	if bytes.Count(stage, []byte("[Options]")) != 1 || bytes.Contains(stage, []byte("IsDebug")) {
		t.Fatal("an unexpected AutoMine section or field was staged")
	}
	for _, value := range []string{"Iron,[General]", "Iron,path/ore", "Iron,,Cobalt", strings.Repeat("A", 81), strings.Repeat("Ore,", 512) + "Ore"} {
		if _, ok := sessionPersonalResources(value); ok {
			t.Error("accepted an invalid or excessive list of item IDs")
		}
	}
}

func TestSessionPersonalSettingsReverifyHostAndPrivateBytes(t *testing.T) {
	schema := sessionConfigForPath("config/com.frozenshtoldts.inventorystacking.cfg")
	host := []byte(sessionConfigFixture)
	expected := sessionFileRecord(schema.path, host)
	local := []byte("[Controls]\nQuickTransferKeyboardKey = F10\n")
	stage, copied, _ := mergeSessionPersonal(schema, host, local)
	if copied != 1 {
		t.Fatal("did not preserve the guest key")
	}
	private := syncDigest(stage)
	changedKey := bytes.ReplaceAll(stage, []byte("F10"), []byte("F11"))
	changedHost := bytes.ReplaceAll(stage, []byte("MaxStackSize = 100"), []byte("MaxStackSize = 200"))
	for _, tc := range []struct {
		name, private string
		launched      bool
		data          []byte
		want          bool
	}{
		{"unmodified host projection", "", false, host, true},
		{"approved staged file", private, false, stage, true},
		{"unapproved staged file", "", false, stage, false},
		{"changed private controls before launch", private, false, changedKey, false},
		{"changed private controls during play", private, true, changedKey, true},
		{"changed host settings before launch", private, false, changedHost, false},
		{"changed host settings during play", private, true, changedHost, false},
		{"valid private digest with wrong host settings", syncDigest(changedHost), false, changedHost, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if matchStagedSessionConfig(schema, expected, tc.private, tc.launched, tc.data) != tc.want {
				t.Fatal("unexpected staged config verification")
			}
		})
	}
}
