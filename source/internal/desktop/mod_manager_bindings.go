package desktop

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The desktop uses the applicability rules in plugin/BindingInventory.cs.
// Config headers identify the last writer. Hook and version verification
// belongs to the running bridge, so pre-launch results remain advisory.
type managerBindingContext uint8

const (
	managerWorld managerBindingContext = 1 << iota
	managerBuilding
	managerDriving
	managerInventory
	managerOtherMenu
	managerGameplay   = managerWorld | managerBuilding | managerDriving
	managerEverywhere = managerGameplay | managerInventory | managerOtherMenu
)

const (
	managerMining = "aedenthorn.automine"
	managerStore  = "aedenthorn.quickstore"
	managerStash  = "magicdasao.quickstashnearby"
	managerStack  = "com.frozenshtoldts.inventorystacking"
	managerBeacon = "com.meatsack.planetcrafter.deathbeacon"
	managerBridge = "local.planetcrafter.playersync"
)

type managerBindingRule struct {
	version string
	context managerBindingContext
	enabled bool // F7's rule consults the mod's General/Enabled setting.
}

var managerBindingRules = map[string]managerBindingRule{
	managerMining + "/IntervalCheckEnableKey":                   {"0.8.6", managerEverywhere, true},
	managerMining + "/ManualCheckKey":                           {"0.8.6", managerGameplay, true},
	managerMining + "/SpecifyTypeKey":                           {"0.8.6", managerEverywhere, true},
	managerStore + "/StoreItemsKey":                             {"0.7.3", managerGameplay, true},
	managerStash + "/StoreItemsKey":                             {"1.0.0", managerGameplay, true},
	managerStack + "/MoveStackMouseButton":                      {"2.0.7", managerInventory, false},
	managerStack + "/MoveStackGamepadButton":                    {"2.0.7", managerInventory, false},
	managerStack + "/QuickTransferKeyboardKey":                  {"2.0.7", managerGameplay | managerInventory, false},
	managerStack + "/QuickTransferGamepadButton":                {"2.0.7", managerInventory, false},
	managerStack + "/QuickStackGamepadButton":                   {"2.0.7", managerGameplay, false},
	managerBeacon + "/DismissKey":                               {"1.4.0", managerEverywhere, false},
	"aedenthorn.craftfromcontainers/ToggleKey":                  {"0.7.2", managerEverywhere, false},
	"aedenthorn.resourcescan/ToggleScanningKey":                 {"0.1.2", managerGameplay, true},
	"aedenthorn.resourcescan/ToggleSpecificResourceKey":         {"0.1.2", managerGameplay, true},
	"rodikh.planetcrafter.copybuilding/CopyBinding":             {"1.0.0", managerGameplay, false},
	managerFreehandGUID + "/HoldKey":                            {"1.0.1", managerBuilding, false},
	"deadinternet.planetcrafter.itemfinder/SearchKey":           {"1.1.0", managerEverywhere, true},
	"deadinternet.planetcrafter.itemfinder/ClearKey":            {"1.1.0", managerEverywhere, true},
	"deadinternet.planetcrafter.recycletrade/CycleKey":          {"1.0.0", managerGameplay, true},
	"deadinternet.planetcrafter.machineoutputs/ToggleKey":       {"1.0.0", managerEverywhere, true},
	"com.rjohn.planetcrafter.basestoragesearch/ToggleWindowKey": {"1.0.0", managerEverywhere, false},
	"modconfmenu/Hotkey":                                        {"1.0.0", managerEverywhere, false},
	"local.planetcrafter.rovergears/Downshift":                  {"1.1.0|1.2.0", managerDriving, true},
	"local.planetcrafter.rovergears/Upshift":                    {"1.1.0|1.2.0", managerDriving, true},
	"com.krz3w.teleporttablet/TeleportOpenKey":                  {"1.1.1", managerEverywhere, false},
	"com.krz3w.teleporttablet/RechargeKey":                      {"1.1.1", managerEverywhere, false},
}

type managerChord struct {
	device, key    string
	sides, groups  uint8
	exact, unbound bool
}

var managerKeyAliases = map[string]string{
	"return": "enter", "esc": "escape", "print": "printscreen",
	"leftcontrol": "leftctrl", "rightcontrol": "rightctrl", "control": "ctrl",
	"leftcommand": "leftmeta", "rightcommand": "rightmeta", "command": "meta",
	"leftwindows": "leftmeta", "rightwindows": "rightmeta", "windows": "meta",
	"leftapple": "leftmeta", "rightapple": "rightmeta",
	"[": "leftbracket", "]": "rightbracket", "-": "minus", "=": "equals", "`": "backquote",
}

const managerNamedKeys = " backspace tab enter pause escape space delete insert home end pageup pagedown leftarrow rightarrow uparrow downarrow printscreen capslock scrolllock numlock contextmenu leftbracket rightbracket backquote quote semicolon comma period slash backslash minus equals altgr numpadenter numpaddivide numpadmultiply numpadplus numpadminus numpadperiod numpadequals oem1 oem2 oem3 oem4 oem5 mediaplaypause mediarewind mediaforward "

var managerModifierSides = []string{"leftctrl", "rightctrl", "leftshift", "rightshift", "leftalt", "rightalt", "leftmeta", "rightmeta"}
var managerModifierGroups = []string{"ctrl", "shift", "alt", "meta"}

var managerPadButtons = map[string]string{
	"rb": "rb", "rightshoulder": "rb", "lb": "lb", "leftshoulder": "lb",
	"rt": "rt", "righttrigger": "rt", "lt": "lt", "lefttrigger": "lt",
	"rs": "rs", "rightstickpress": "rs", "ls": "ls", "leftstickpress": "ls",
	"a": "a", "buttonsouth": "a", "b": "b", "buttoneast": "b",
	"x": "x", "buttonwest": "x", "y": "y", "buttonnorth": "y",
	"dpadup": "dpad/up", "dpad/up": "dpad/up", "dpaddown": "dpad/down", "dpad/down": "dpad/down",
	"dpadleft": "dpad/left", "dpad/left": "dpad/left", "dpadright": "dpad/right", "dpad/right": "dpad/right",
	"start": "start", "select": "select",
}

var managerMouseButtons = map[string]string{
	"middle": "middle", "middlebutton": "middle", "mouse2": "middle",
	"left": "left", "leftbutton": "left", "mouse0": "left",
	"right": "right", "rightbutton": "right", "mouse1": "right",
	"forwardbutton": "forward", "mouse4": "forward", "backbutton": "back", "mouse3": "back",
	"scroll/up": "scroll/up", "scroll/down": "scroll/down",
}

func managerKeyName(value string) string {
	if key := managerKeyAliases[value]; key != "" {
		return key
	}
	if len(value) == 1 && (value[0] >= 'a' && value[0] <= 'z' || value[0] >= '0' && value[0] <= '9') {
		return value
	}
	for _, prefix := range []string{"alpha", "digit", "numpad", "keypad"} {
		tail, ok := strings.CutPrefix(value, prefix)
		if !ok {
			continue
		}
		if len(tail) == 1 && tail[0] >= '0' && tail[0] <= '9' {
			if prefix == "numpad" || prefix == "keypad" {
				return "numpad" + tail
			}
			return tail
		}
		if prefix == "keypad" && tail != "" && strings.Contains(managerNamedKeys, " numpad"+tail+" ") {
			return "numpad" + tail
		}
	}
	if len(value) >= 2 && len(value) <= 3 && value[0] == 'f' {
		if n, err := strconv.Atoi(value[1:]); err == nil && n >= 1 && n <= 24 {
			return "f" + strconv.Itoa(n)
		}
	}
	if slices.Contains(managerModifierSides, value) || slices.Contains(managerModifierGroups, value) ||
		value != "" && strings.Contains(managerNamedKeys, " "+value+" ") && !strings.Contains(value, " ") {
		return value
	}
	return ""
}

func parseManagerChord(row managerSetting) managerChord {
	value := strings.ToLower(strings.TrimSpace(row.Value))
	switch value {
	case "", "none", "disabled", "not set":
		return managerChord{unbound: true}
	}
	if tail, ok := strings.CutPrefix(value, "<gamepad>/"); ok {
		return managerChord{device: "Gamepad", key: managerPadButtons[tail]}
	}
	if tail, ok := strings.CutPrefix(value, "<mouse>/"); ok {
		return managerChord{device: "Mouse", key: managerMouseButtons[tail]}
	}
	if strings.Contains(strings.ToLower(row.Key), "gamepad") {
		return managerChord{device: "Gamepad", key: managerPadButtons[value]}
	}
	if row.Key == "MoveStackMouseButton" && strings.EqualFold(row.GUID, managerStack) {
		if group := slices.Index(managerModifierGroups[:3], value); group >= 0 {
			return managerChord{device: "Mouse", key: "left", groups: 3 << (2 * group)}
		}
		return managerChord{device: "Mouse", key: managerMouseButtons[value]}
	}
	value = strings.TrimPrefix(value, "<keyboard>/")
	if strings.HasPrefix(value, "mouse") && managerMouseButtons[value] != "" {
		return managerChord{device: "Mouse", key: managerMouseButtons[value]}
	}
	if strings.Count(value, "+") > 8 {
		return managerChord{}
	}
	keys := strings.Split(value, "+")
	main := len(keys) - 1
	exact := strings.EqualFold(row.ValueType, "KeyboardShortcut") ||
		strings.EqualFold(row.GUID, managerBeacon) && row.Key == "DismissKey"
	if exact {
		// BepInEx serializes KeyboardShortcut as the main key followed by
		// modifiers. String bindings usually place their main key last.
		main = 0
	}
	key := managerKeyName(strings.TrimSpace(keys[main]))
	if key == "" || slices.Contains(managerModifierGroups, key) {
		return managerChord{}
	}
	if len(keys) > 1 && (strings.EqualFold(row.ValueType, "Key") || strings.EqualFold(row.ValueType, "KeyCode")) {
		return managerChord{}
	}
	chord := managerChord{device: "Keyboard", key: key, exact: exact}
	for i, piece := range keys {
		if i == main {
			continue
		}
		modifier := managerKeyName(strings.TrimSpace(piece))
		if side := slices.Index(managerModifierSides, modifier); side >= 0 && modifier != key {
			chord.sides |= 1 << side
		} else if group := slices.Index(managerModifierGroups, modifier); group >= 0 {
			chord.groups |= 3 << (2 * group)
		} else {
			return managerChord{}
		}
	}
	return chord
}

func validManagerBindingEdit(row managerSetting, value string) bool {
	if row.Category != "binding" {
		return true
	}
	previous := row.Value
	row.Value = value
	chord := parseManagerChord(row)
	if strings.EqualFold(row.GUID, "modconfmenu") && strings.EqualFold(row.Key, "Hotkey") {
		// The menu must retain a physical keyboard key. The cfg reader also
		// checks the declared KeyCode choices before writing the selected value.
		return chord.device == "Keyboard" && chord.key != "" && !strings.Contains(value, "<") &&
			chord.sides|chord.groups == 0
	}
	if row.Kind == "choice" {
		// The BepInEx enum list can include native input types beyond the
		// desktop recognizer. The settings writer checks exact membership.
		return true
	}
	kind := strings.ToLower(row.ValueType)
	switch kind {
	case "key", "keycode", "keyboardshortcut":
		if chord.unbound {
			return strings.EqualFold(value, "None")
		}
		if strings.Contains(value, "<") || chord.key == "" {
			return false
		}
		if kind == "keyboardshortcut" {
			return chord.device == "Keyboard" && chord.groups == 0
		}
		return kind == "keycode" || chord.device == "Keyboard"
	default:
		prefix := "<keyboard>/"
		if strings.HasPrefix(strings.ToLower(previous), prefix) {
			return strings.HasPrefix(strings.ToLower(value), prefix) && chord.key != "" &&
				chord.device == "Keyboard" && chord.sides|chord.groups == 0
		}
	}
	// Unknown string forms stay available for mod authors' own syntaxes.
	// The inventory marks edits it cannot interpret for F7 review.
	return true
}

func managerChordsOverlap(left, right managerChord) bool {
	if left.key == "" || left.device != right.device || left.key != right.key {
		return false
	}
	var allowed uint8 = 0xff
	for _, chord := range []managerChord{left, right} {
		if chord.exact {
			allowed &= chord.sides | chord.groups
		}
	}
	if (left.sides|right.sides)&^allowed != 0 {
		return false
	}
	for group := uint8(3); group != 0; group <<= 2 {
		if (left.groups|right.groups)&group != 0 && allowed&group == 0 {
			return false
		}
	}
	return true
}

type managerBindingAnalysis struct {
	row         int
	source      string
	chord       managerChord
	context     managerBindingContext
	conditional bool
}

func managerConfigKey(guid, section, key string) string {
	return strings.ToLower(guid + "/" + section + "/" + key)
}

func managerGuardEnabled(config map[string]string, key string) bool {
	saved, ok := config[managerConfigKey(managerBridge, "Collision guards", key)]
	// All three existing input guards default on in the bridge.
	return !ok || strings.EqualFold(saved, "true")
}

func managerBindingGuard(first, second managerBindingAnalysis, config map[string]string) string {
	for _, pair := range [][2]managerBindingAnalysis{{first, second}, {second, first}} {
		left, right := pair[0], pair[1]
		switch {
		case left.source == managerStore+"/StoreItemsKey" && right.source == managerStash+"/StoreItemsKey":
			if strings.EqualFold(config[managerConfigKey(managerStore, "General", "Enabled")], "true") &&
				strings.EqualFold(config[managerConfigKey(managerStash, "General", "Enabled")], "true") &&
				managerGuardEnabled(config, "PreferQuickStashHotkey") {
				return "The configured stash guard gives Quick Stash Nearby priority if its hooks verify at launch."
			}
		case left.source == managerStack+"/QuickTransferKeyboardKey" && right.source == managerBeacon+"/DismissKey":
			// ShortcutGuard.Match accepts an alpha/digit/F1–15 main, with
			// actual left/right Ctrl, Shift or Alt modifiers.
			key := right.chord.key
			simple := len(key) == 1
			if strings.HasPrefix(key, "f") && len(key) > 1 {
				n, err := strconv.Atoi(key[1:])
				simple = err == nil && n <= 15
			}
			if simple && left.chord.sides|left.chord.groups == 0 && right.chord.sides != 0 &&
				right.chord.sides&0xc0 == 0 && right.chord.groups == 0 && managerGuardEnabled(config, "PreferDeathBeaconChord") {
				return "The configured modifier guard gives Death Beacon the chord if its hooks verify at launch."
			}
		case left.source == managerStack+"/NoclipDescendC" && right.source == managerMining+"/ManualCheckKey":
			toggle := parseManagerChord(managerSetting{Value: config[managerConfigKey(managerMining, "Options", "IntervalCheckEnableKey")]})
			if right.chord.key == "c" && toggle.key != "" && toggle.key != "c" &&
				strings.EqualFold(config[managerConfigKey(managerMining, "General", "Enabled")], "true") &&
				managerGuardEnabled(config, "PreferAutoMineManualC") {
				return "The configured descent guard leaves C for AutoMine and Left Ctrl for descent if its hooks verify at launch."
			}
		}
	}
	return ""
}

func analyzeManagerBindings(ctx context.Context, root string, rows []managerSetting) ([]managerSetting, []string) {
	settings := slices.Clone(rows)
	var warnings []string
	var stopped map[string]bool
	if root != "" {
		var err error
		stopped, _, err = readModManagerStopped(ctx, root)
		if err != nil {
			warnings = append(warnings, "F7’s disabled plugin list could not be read. Refresh before relying on this shortcut check.")
		}
	}
	config := make(map[string]string, len(settings))
	for _, row := range settings {
		config[managerConfigKey(row.GUID, row.Section, row.Key)] = row.Value
	}
	settings = appendManagerBuiltInBindings(ctx, root, settings, config, stopped)
	analyses := make([]managerBindingAnalysis, 0, min(len(settings), bindingRowLimit))
	checked, omitted := 0, 0
	for i := range settings {
		row := &settings[i]
		if row.Category != "binding" {
			continue
		}
		row.Status, row.Reason = "", ""
		if stopped[strings.ToLower(row.GUID)] {
			continue
		}
		if ctx.Err() != nil {
			return settings, []string{"The shortcut check was interrupted. Refresh to finish reviewing bindings."}
		}
		if checked == bindingRowLimit {
			row.Status, row.Reason = "review", "This binding is outside the current check."
			omitted++
			continue
		}
		checked++
		source := strings.ToLower(row.GUID) + "/" + row.Key
		rule := managerBindingRules[source]
		areas := rule.context
		if row.Version == "" || !slices.Contains(strings.Split(rule.version, "|"), row.Version) {
			areas = 0
		}
		conditional := false
		if row.ReadOnly && strings.EqualFold(row.GUID, managerStack) && row.Version == "2.0.7" {
			switch row.Key {
			case "NoclipDescendC", "NoclipDescendCtrl":
				areas, conditional = managerGameplay, true
			case "NoclipToggle":
				areas = managerEverywhere
			}
		}
		if strings.EqualFold(row.GUID, managerStack) && row.Key == "QuickStackGamepadButton" {
			if radius, err := strconv.ParseFloat(config[managerConfigKey(managerStack, "Controls", "QuickStackNearbyRadius")], 64); err == nil && radius <= 0 {
				continue
			}
		}
		if rule.enabled && strings.EqualFold(config[managerConfigKey(row.GUID, "General", "Enabled")], "false") {
			continue
		}
		chord := parseManagerChord(*row)
		if chord.unbound {
			continue
		}
		if chord.key == "" {
			row.Status, row.Reason = "review", "Check this input format in F7."
			continue
		}
		if areas == 0 {
			row.Status, row.Reason = "review", "The saved settings do not establish this action’s input context."
		}
		analyses = append(analyses, managerBindingAnalysis{row: i, source: source, chord: chord, context: areas, conditional: conditional})
	}
	for i, left := range analyses {
		for _, right := range analyses[i+1:] {
			if ctx.Err() != nil {
				return settings, []string{"The shortcut check was interrupted. Refresh to finish reviewing bindings."}
			}
			if !managerChordsOverlap(left.chord, right.chord) {
				continue
			}
			status, note := "conflict", "can respond to the same press."
			switch {
			case left.context == 0 || right.context == 0:
				status, note = "review", "shares this press. Check the input contexts in F7."
			case left.context&right.context == 0:
				continue
			default:
				if guard := managerBindingGuard(left, right, config); guard != "" {
					status, note = "guarded", guard
				} else if left.conditional || right.conditional {
					status, note = "review", "shares the press when the conditional action is active."
				}
			}
			for _, pair := range [][2]int{{left.row, right.row}, {right.row, left.row}} {
				other := settings[pair[1]]
				reason := other.Mod + " / " + other.Key + " " + note
				if status == "guarded" {
					reason = note
				}
				setManagerBindingStatus(&settings[pair[0]], status, reason)
			}
		}
	}
	counts := make(map[string]int)
	for _, row := range settings {
		if row.Category == "binding" {
			counts[row.Status]++
		}
	}
	if n := counts["conflict"]; n > 0 {
		warnings = append(warnings, fmt.Sprintf("%d bindings can respond to the same press. Assign a different input to resolve an overlap.", n))
	}
	if n := counts["guarded"]; n > 0 {
		warnings = append(warnings, fmt.Sprintf("%d bindings have a configured guard. Confirm its live status in F7.", n))
	}
	if n := counts["review"]; n > 0 {
		warnings = append(warnings, fmt.Sprintf("%d bindings need input or context review. Open F7 → Player Sync → Key bindings after launch.", n))
	}
	if omitted > 0 {
		warnings = append(warnings, fmt.Sprintf("%d bindings could not be checked because the inventory exceeded the analysis limit.", omitted))
	}
	return settings, warnings
}

func setManagerBindingStatus(row *managerSetting, status, reason string) {
	// Preserve the strongest result when one key is shared by several mods.
	severity := []string{"", "guarded", "review", "conflict"}
	if slices.Index(severity, status) >= slices.Index(severity, row.Status) {
		row.Status, row.Reason = status, reason
	}
}

func appendManagerBuiltInBindings(ctx context.Context, root string, settings []managerSetting, config map[string]string, stopped map[string]bool) []managerSetting {
	known := make(map[string]string)
	for _, row := range settings {
		guid := strings.ToLower(row.GUID)
		if row.Version != "" && !stopped[guid] && !strings.EqualFold(config[managerConfigKey(guid, "General", "Enabled")], "false") {
			known[guid] = row.Version
		}
	}
	add := func(guid, mod, key, value, description string) {
		id := syncDigest([]byte("manager-builtin/" + guid + "/" + key))
		if slices.ContainsFunc(settings, func(row managerSetting) bool { return row.ID == id }) {
			return
		}
		settings = append(settings, managerSetting{
			ID: id, GUID: guid, Version: known[guid], Mod: mod, Section: "Built-in",
			Key: key, Value: value, Kind: "text", Category: "binding", Description: description, ReadOnly: true,
		})
	}
	if known[managerStack] == "2.0.7" {
		add(managerStack, "Inventory Stacking", "NoclipToggle", "Ctrl + Shift + N", "Toggle noclip while in the game.")
		add(managerStack, "Inventory Stacking", "NoclipDescendC", "C", "Descend while noclip is enabled.")
		add(managerStack, "Inventory Stacking", "NoclipDescendCtrl", "LeftCtrl", "Descend while noclip is enabled.")
	}
	if root == "" || ctx.Err() != nil {
		return settings
	}
	dir, err := openLocalInstallRoot(root)
	if err != nil {
		return settings
	}
	defer dir.Close()
	doc, err := readBindings(dir, time.Now())
	if err != nil {
		return settings
	}
	for _, live := range doc.Rows {
		if ctx.Err() != nil || live.Editable == nil || *live.Editable || live.Section != "Built-in" ||
			live.Status == "disabled" || live.Status == "unbound" {
			continue
		}
		guid, tail, ok := strings.Cut(live.ID, "/Built-in/")
		if !ok || !managerConfigLabel(guid) || !managerConfigLabel(tail) || !managerConfigLabel(live.Mod) ||
			!safeManagerConfigValue(live.Action) || !safeManagerConfigValue(live.Context) ||
			!managerConfigLabel(live.Chord) || parseManagerChord(managerSetting{Key: tail, Value: live.Chord}).key == "" {
			continue
		}
		guid = strings.ToLower(guid)
		if known[guid] == "" {
			continue
		}
		// The bridge snapshot supplies fixed key names only. A prior "protected"
		// status is not proof about the current settings or installed package set.
		add(guid, live.Mod, tail, live.Chord, live.Action+" · "+live.Context+". Previously reported by F7.")
	}
	return settings
}
