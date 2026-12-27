package profilevault

import (
	"math"
	"regexp"
	"strconv"
	"strings"
)

var (
	settingLabel = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._()+-]{0,159}$`)
	numberValue  = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)
)

// AllowedSetting limits uploads to typed values used for mod preferences.
// Callers still need to verify the value against the actual binding or config
// declaration because the server receives no raw config or enum definitions.
func AllowedSetting(section, key, kind, value string) bool {
	if !safeSettingLabel(section) || !safeSettingLabel(key) ||
		len(value) == 0 || len(value) > 64 || strings.TrimSpace(value) != value {
		return false
	}
	switch kind {
	case "bool":
		return value == "true" || value == "false"
	case "number":
		if !numberValue.MatchString(value) {
			return false
		}
		parsed, err := strconv.ParseFloat(value, 64)
		return err == nil && !math.IsInf(parsed, 0) && !math.IsNaN(parsed)
	case "choice":
		return member(safeChoices, strings.ToLower(value))
	case "binding":
		return safeBinding(strings.ToLower(value))
	default:
		return false
	}
}

func safeSettingLabel(label string) bool {
	return settingLabel.MatchString(label) && strings.TrimSpace(label) == label &&
		!strings.Contains(label, "  ") && !sensitiveLabel(label)
}

func sensitiveLabel(label string) bool {
	normalized := strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			return r
		}
		return -1
	}, label)
	switch normalized {
	case "auth", "username", "userid", "name", "id", "pin", "code", "key", "server", "address", "port", "endpoint",
		"path", "file", "folder", "directory", "url", "uri", "ip", "hostname":
		return true
	}
	for _, fragment := range []string{
		"secret", "token", "password", "passwd", "credential", "passphrase", "apikey", "accesskey",
		"licensekey", "privatekey", "sessionkey", "sessionid", "authkey", "authorization", "authentication",
		"proxy", "cookie", "bearer", "passcode", "invite", "pairingcode", "joincode", "connectcode", "lobbycode",
		"servercode", "serverpin", "profileid", "profilename", "steamid", "steamaccount", "connectioncode", "connectkey",
		"email", "phone", "filepath", "directorypath", "installpath", "serveraddress", "httppass",
	} {
		if strings.Contains(normalized, fragment) {
			return true
		}
	}
	return false
}

const safeChoices = " all alternate always auto automatic axis both bottom classic compact compass custom default detailed" +
	" disabled dynamic east easy empty enabled expert extended extra far fast filled flat full gamepad guest hard hidden high hold horizontal" +
	" host inactive keyboard large last left light limited local long low manual maximum medium middle minimum minimap" +
	" mixed mouse native near never none normal north off on original partial passive persistent precise quick random right" +
	" short simple slow small smooth solo south standard static strict toggle top transparent unlimited vanilla vertical visible west wrap" +
	" debug trace info warning error critical fatal ascending descending center balanced conservative aggressive seamless instant temporary "

const physicalKeys = " backspace tab enter return pause escape esc space delete insert home end pageup pagedown" +
	" leftarrow rightarrow uparrow downarrow print printscreen capslock scrolllock numlock contextmenu leftbracket" +
	" rightbracket backquote quote semicolon comma period slash backslash minus equals altgr numpadenter numpaddivide" +
	" numpadmultiply numpadplus numpadminus numpadperiod numpadequals keypadenter keypaddivide keypadmultiply" +
	" keypadplus keypadminus keypadperiod keypadequals oem1 oem2 oem3 oem4 oem5 mediaplaypause mediarewind mediaforward" +
	" [ ] - = ` "

const modifiers = " ctrl shift alt meta control command windows leftctrl rightctrl leftcontrol rightcontrol" +
	" leftshift rightshift leftalt rightalt leftmeta rightmeta leftcommand rightcommand leftwindows rightwindows" +
	" leftapple rightapple "

const mouseButtons = " left leftbutton right rightbutton middle middlebutton forwardbutton backbutton mouse0 mouse1" +
	" mouse2 mouse3 mouse4 scroll/up scroll/down "

const gamepadButtons = " lb rb lt rt ls rs leftshoulder rightshoulder lefttrigger righttrigger leftstickpress" +
	" rightstickpress a b x y buttonsouth buttoneast buttonwest buttonnorth dpadup dpaddown dpadleft dpadright" +
	" dpad/up dpad/down dpad/left dpad/right start select "

func member(words, value string) bool {
	return value != "" && !strings.Contains(value, " ") && strings.Contains(words, " "+value+" ")
}

func safeBinding(value string) bool {
	switch value {
	case "none", "disabled", "not set":
		return true
	}
	if control, ok := strings.CutPrefix(value, "<keyboard>/"); ok {
		return physicalKey(control) || member(modifiers, control)
	}
	if control, ok := strings.CutPrefix(value, "<mouse>/"); ok {
		return member(mouseButtons, control)
	}
	if control, ok := strings.CutPrefix(value, "<gamepad>/"); ok {
		return member(gamepadButtons, control)
	}
	if member(mouseButtons, value) || member(gamepadButtons, value) {
		return true
	}
	if strings.Count(value, "+") > 8 {
		return false
	}
	parts := strings.Split(value, "+")
	var regularKeys int
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if !member(modifiers, part) {
			if !physicalKey(part) {
				return false
			}
			regularKeys++
		}
	}
	return regularKeys == 1 || regularKeys == 0 && len(parts) == 1
}

func physicalKey(key string) bool {
	if len(key) == 1 && (key[0] >= 'a' && key[0] <= 'z' || digit(key[0])) ||
		member(physicalKeys, key) {
		return true
	}
	for _, prefix := range []string{"alpha", "digit", "numpad", "keypad"} {
		if tail, found := strings.CutPrefix(key, prefix); found && len(tail) == 1 && digit(tail[0]) {
			return true
		}
	}
	if len(key) >= 2 && len(key) <= 3 && key[0] == 'f' && digit(key[1]) {
		n, err := strconv.Atoi(key[1:])
		return err == nil && n >= 1 && n <= 24
	}
	return false
}

func digit(b byte) bool {
	return b >= '0' && b <= '9'
}
