package desktop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManagerBindingNormalization(t *testing.T) {
	for _, tc := range []struct {
		name, left, leftType, right, rightType string
		overlap                                bool
	}{
		{"Unity path", "<Keyboard>/home", "String", "Home", "Key", true},
		{"legacy digit", "Alpha8", "KeyCode", "digit8", "Key", true},
		{"keypad vs number row", "Keypad0", "KeyCode", "0", "Key", false},
		{"keypad alias", "KeypadEnter", "KeyCode", "NumpadEnter", "Key", true},
		{"plain and exact chord", "X", "Key", "X + LeftShift", "KeyboardShortcut", true},
		{"exact modifiers differ", "X + LeftShift", "KeyboardShortcut", "X + RightShift", "KeyboardShortcut", false},
		{"generic and sided", "Ctrl + X", "String", "X + RightControl", "KeyboardShortcut", true},
		{"gamepad alias", "<Gamepad>/rightTrigger", "", "<Gamepad>/RT", "", true},
		{"different devices", "<Gamepad>/buttonWest", "", "X", "KeyCode", false},
		{"mouse path", "Mouse2", "KeyCode", "<Mouse>/middleButton", "", true},
		{"unbound", "None", "Key", "None", "Key", false},
		{"unknown", "<Joystick>/button14", "", "<Joystick>/button14", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := parseManagerChord(managerSetting{Value: tc.left, ValueType: tc.leftType})
			b := parseManagerChord(managerSetting{Value: tc.right, ValueType: tc.rightType})
			if got := managerChordsOverlap(a, b); got != tc.overlap {
				t.Fatalf("overlap = %v for %+v and %+v, want %v", got, a, b, tc.overlap)
			}
		})
	}
}

func TestManagerBindingEditValidatesKnownFormats(t *testing.T) {
	for _, tc := range []struct {
		name, guid, key, valueType, previous, value string
		valid                                       bool
	}{
		{"restore the F7 key", "modconfmenu", "Hotkey", "KeyCode", "F6", "F7", true},
		{"keep F7 reachable", "modconfmenu", "Hotkey", "KeyCode", "F7", "None", false},
		{"reject unhandled F7 device", "modconfmenu", "Hotkey", "KeyCode", "F7", "Mouse3", false},
		{"reject malformed F7 value", "modconfmenu", "Hotkey", "KeyCode", "F7", "F7+Alt", false},
		{"keep the declared path format", "aedenthorn.craftfromcontainers", "ToggleKey", "String", "<Keyboard>/home", "<Keyboard>/p", true},
		{"reject key when Unity path is needed", "aedenthorn.craftfromcontainers", "ToggleKey", "String", "<Keyboard>/home", "P", false},
		{"use BepInEx chord format", managerBeacon, "DismissKey", "KeyboardShortcut", "X + LeftShift", "T + RightControl", true},
		{"reject ambiguous generic modifier", managerBeacon, "DismissKey", "KeyboardShortcut", "X + LeftShift", "T + Shift", false},
		{"unsupported string form stays editable", "example.mod", "InputBinding", "String", "custom", "new custom form", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := managerSetting{GUID: tc.guid, Key: tc.key, ValueType: tc.valueType, Value: tc.previous, Category: "binding"}
			if got := validManagerBindingEdit(row, tc.value); got != tc.valid {
				t.Fatalf("accepted %q = %t, want %t", tc.value, got, tc.valid)
			}
		})
	}
}

func TestManagerBindingResolvesAfterEditing(t *testing.T) {
	options := []managerSetting{
		{ID: "store", Mod: "Quick Store", GUID: "aedenthorn.QuickStore", Version: "0.7.3", Key: "StoreItemsKey", Category: "binding", Value: "L", ValueType: "Key"},
		{ID: "scan", Mod: "Resource Scan", GUID: "aedenthorn.resourcescan", Version: "0.1.2", Key: "ToggleScanningKey", Category: "binding", Value: "<Keyboard>/l", ValueType: "String"},
		{ID: "stash", Mod: "Quick Stash Nearby", GUID: managerStash, Version: "1.0.0", Key: "StoreItemsKey", Category: "binding", Value: "L", ValueType: "Key"},
		{ID: "guard", Mod: "Player Sync", GUID: managerBridge, Version: DesktopVersion, Section: "Collision guards", Key: "PreferQuickStashHotkey", Category: "guard", Value: "true"},
		{ID: "quickstore-active", GUID: managerStore, Section: "General", Key: "Enabled", Category: "setting", Value: "true"},
		{ID: "quickstash-active", GUID: managerStash, Section: "General", Key: "Enabled", Category: "setting", Value: "true"},
	}
	rows, warnings := analyzeManagerBindings(context.Background(), "", options)
	if len(warnings) != 1 || rows[0].Status != "conflict" || rows[1].Status != "conflict" || rows[2].Status != "conflict" {
		t.Fatalf("unresolved overlap rows = %+v, warnings = %v", rows, warnings)
	}
	if options[0].Status != "" {
		t.Fatal("analysis changed the input settings")
	}
	options[1].Value = "<Keyboard>/pageUp"
	rows, warnings = analyzeManagerBindings(context.Background(), "", options)
	if len(warnings) != 1 || !strings.Contains(warnings[0], "live status in F7") ||
		rows[0].Status != "guarded" || rows[2].Status != "guarded" || rows[1].Status != "" {
		t.Fatalf("configured guard rows = %+v, warnings = %v", rows, warnings)
	}
	options[3].Value = "false"
	rows, _ = analyzeManagerBindings(context.Background(), "", options)
	if rows[0].Status != "conflict" || rows[2].Status != "conflict" {
		t.Fatalf("disabled guard rows = %+v", rows)
	}
	options[2].Value = "O"
	rows, warnings = analyzeManagerBindings(context.Background(), "", options)
	if len(warnings) != 0 || rows[0].Status != "" || rows[2].Status != "" {
		t.Fatalf("resolved overlap rows = %+v, warnings = %v", rows, warnings)
	}
}

func TestManagerBindingContextsAndVersionEvidence(t *testing.T) {
	options := []managerSetting{
		{ID: "transfer", Mod: "Inventory Stacking", GUID: managerStack, Version: "2.0.7", Key: "QuickTransferGamepadButton", Category: "binding", Value: "RT"},
		{ID: "stack", Mod: "Inventory Stacking", GUID: managerStack, Version: "2.0.7", Key: "QuickStackGamepadButton", Category: "binding", Value: "<Gamepad>/rightTrigger"},
	}
	rows, warnings := analyzeManagerBindings(context.Background(), "", options)
	if len(warnings) != 0 || rows[0].Status != "" || rows[1].Status != "" {
		t.Fatalf("separate contexts were marked as overlap: %+v %v", rows, warnings)
	}
	options[1].Version = "2.1.0"
	rows, warnings = analyzeManagerBindings(context.Background(), "", options)
	if len(warnings) != 1 || rows[0].Status != "review" || rows[1].Status != "review" {
		t.Fatalf("unknown version was not marked for review: %+v %v", rows, warnings)
	}
}

func TestManagerBindingHonorsF7StopAndNoclipGuard(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config")
	if err := os.Mkdir(config, 0700); err != nil {
		t.Fatal(err)
	}
	options := []managerSetting{
		{ID: "mine", Mod: "AutoMine", GUID: "aedenthorn.AutoMine", Version: "0.8.6", Section: "Options", Key: "ManualCheckKey", Category: "binding", Value: "C", ValueType: "Key"},
		{ID: "toggle", Mod: "AutoMine", GUID: "aedenthorn.AutoMine", Version: "0.8.6", Section: "Options", Key: "IntervalCheckEnableKey", Category: "binding", Value: "V", ValueType: "Key"},
		{ID: "transfer", Mod: "Inventory Stacking", GUID: managerStack, Version: "2.0.7", Key: "QuickTransferKeyboardKey", Category: "binding", Value: "X", ValueType: "Key"},
		{ID: "automine-active", GUID: managerMining, Section: "General", Key: "Enabled", Category: "setting", Value: "true"},
	}
	rows, warnings := analyzeManagerBindings(context.Background(), root, options)
	if len(rows) != 7 || len(warnings) != 1 || rows[0].Status != "guarded" || rows[5].Status != "guarded" || !rows[5].ReadOnly {
		t.Fatalf("built-in noclip guard rows = %+v, warnings = %v", rows, warnings)
	}
	if err := os.WriteFile(filepath.Join(config, "modconfmenu.disabled.json"), []byte(`{"version":1,"guids":["com.frozenshtoldts.inventorystacking"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	rows, warnings = analyzeManagerBindings(context.Background(), root, options)
	if len(rows) != 4 || len(warnings) != 0 || rows[0].Status != "" {
		t.Fatalf("disabled mod still contributed active rows: %+v %v", rows, warnings)
	}
}
