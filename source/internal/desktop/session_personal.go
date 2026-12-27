package desktop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strconv"
	"strings"
	"unicode/utf8"
)

type sessionPersonalField struct {
	section, key string
	validate     func(string) (string, bool)
}

// These fields belong to the guest. A schema change needs review against
// the mod build in sessionConfigSchemas and the host fields in that schema.
var sessionPersonalFields = map[string][]sessionPersonalField{
	"automine": {
		{"Options", "IntervalCheckEnableKey", sessionPersonalKey},
		{"Options", "ManualCheckKey", sessionPersonalKey},
		{"Options", "SpecifyTypeKey", sessionPersonalKey},
		{"Options", "AllowList", sessionPersonalResources},
		{"Options", "DisallowList", sessionPersonalResources},
	},
	"planetcrafterinventorystacking": {
		{"General", "StackCountFontSize", sessionPersonalStackFontSize},
		{"Controls", "MoveStackMouseButton", sessionPersonalChoice("None Middle Shift Ctrl Alt")},
		{"Controls", "MoveStackGamepadButton", sessionPersonalChoice("None RB LB Y X")},
		{"Controls", "QuickTransferKeyboardKey", sessionPersonalKey},
		{"Controls", "QuickTransferGamepadButton", sessionPersonalChoice("None RT LT RB LB")},
		{"Controls", "QuickStackGamepadButton", sessionPersonalChoice("None RB LB RT LT Y X LS RS DpadUp DpadDown DpadLeft DpadRight")},
	},
	"rovergears": {
		{"Controls", "Downshift", sessionPersonalKey},
		{"Controls", "Upshift", sessionPersonalKey},
		{"Controls", "MouseWheel", sessionPersonalChoice("Off Normal Inverted")},
	},
}

func sessionPersonalChoice(allowed string) func(string) (string, bool) {
	choices := strings.Fields(allowed)
	return func(value string) (string, bool) {
		for _, choice := range choices {
			if strings.EqualFold(value, choice) {
				return choice, true
			}
		}
		return "", false
	}
}

// These are Unity InputSystem.Key names for the reviewed builds. In
// particular, a key alias, a numeric enum value, or a chord is a different
// representation and cannot be copied as a Key-valued ConfigEntry.
var sessionPersonalNamedKey = sessionPersonalChoice(
	"None Space Enter Tab Backquote Quote Semicolon Comma Period Slash Backslash LeftBracket RightBracket Minus Equals " +
		"LeftShift RightShift LeftAlt RightAlt AltGr LeftCtrl RightCtrl LeftMeta LeftWindows LeftApple LeftCommand " +
		"RightMeta RightWindows RightApple RightCommand ContextMenu Escape LeftArrow RightArrow UpArrow DownArrow " +
		"Backspace PageDown PageUp Home End Insert Delete CapsLock NumLock PrintScreen ScrollLock Pause NumpadEnter " +
		"NumpadDivide NumpadMultiply NumpadPlus NumpadMinus NumpadPeriod NumpadEquals OEM1 OEM2 OEM3 OEM4 OEM5 " +
		"IMESelected MediaPlayPause MediaRewind MediaForward")

func sessionPersonalKey(value string) (string, bool) {
	lower := strings.ToLower(value)
	if len(lower) == 1 && lower[0] >= 'a' && lower[0] <= 'z' {
		return strings.ToUpper(lower), true
	}
	if number, ok := strings.CutPrefix(lower, "f"); ok {
		if n, err := strconv.Atoi(number); err == nil && n >= 1 && n <= 24 && strconv.Itoa(n) == number {
			return "F" + number, true
		}
	}
	for _, prefix := range []string{"Digit", "Numpad"} {
		if digit, ok := strings.CutPrefix(lower, strings.ToLower(prefix)); ok &&
			len(digit) == 1 && digit[0] >= '0' && digit[0] <= '9' {
			return prefix + digit, true
		}
	}
	return sessionPersonalNamedKey(value)
}

func sessionPersonalStackFontSize(value string) (string, bool) {
	n, err := strconv.Atoi(value)
	if err != nil || n < 6 || n > 72 {
		return "", false
	}
	return strconv.Itoa(n), true
}

func sessionPersonalResources(value string) (string, bool) {
	if value == "" {
		return "", true
	}
	if len(value) > 8192 {
		return "", false
	}
	ids := strings.Split(value, ",")
	if len(ids) > 512 {
		return "", false
	}
	for i, id := range ids {
		id = strings.TrimSpace(id)
		if len(id) == 0 || len(id) > 80 {
			return "", false
		}
		for _, c := range id {
			if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_') {
				return "", false
			}
		}
		ids[i] = id
	}
	return strings.Join(ids, ","), true
}

// mergeSessionPersonal overlays small, known settings onto already verified
// canonical host data. It never appends comments or unrecognized assignments.
func mergeSessionPersonal(schema *sessionConfigSchema, host, local []byte) (merged []byte, copied, skipped int) {
	fields := sessionPersonalFields[schema.pluginID]
	if len(local) == 0 || len(local) > sessionConfigLimit || !utf8.Valid(local) || bytes.IndexByte(local, 0) >= 0 {
		return nil, 0, 1
	}
	type setting struct{ section, key string }
	index := make(map[setting]int, len(fields))
	for i, field := range fields {
		index[setting{field.section, field.key}] = i
	}
	values := make([]string, len(fields))
	seen, valid := make([]bool, len(fields)), make([]bool, len(fields))
	section := ""
	for _, raw := range strings.Split(string(bytes.TrimPrefix(local, []byte{0xef, 0xbb, 0xbf})), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "#") || line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = line[1 : len(line)-1]
			continue
		}
		key, value, assignment := strings.Cut(line, "=")
		i, selected := index[setting{section, strings.TrimSpace(key)}]
		if !assignment || !selected {
			continue
		}
		if seen[i] {
			valid[i] = false
			continue
		}
		seen[i] = true
		values[i], valid[i] = fields[i].validate(strings.TrimSpace(value))
	}
	section = ""
	var output strings.Builder
	writeFields := func() {
		for i, field := range fields {
			if valid[i] && field.section == section {
				fmt.Fprintf(&output, "%s = %s\n", field.key, values[i])
				valid[i] = false
			}
		}
	}
	for i := range seen {
		if valid[i] {
			copied++
		} else if seen[i] {
			skipped++
		}
	}
	if copied == 0 {
		return nil, 0, skipped
	}
	for _, line := range strings.Split(strings.TrimSuffix(string(host), "\n"), "\n") {
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			writeFields()
			section = line[1 : len(line)-1]
		}
		output.WriteString(line)
		output.WriteByte('\n')
	}
	writeFields()
	for i, field := range fields {
		if valid[i] {
			section = field.section
			fmt.Fprintf(&output, "[%s]\n", section)
			writeFields()
		}
	}
	merged = []byte(output.String())
	projected, err := canonicalSessionConfig(schema, merged)
	if err != nil || !bytes.Equal(projected, host) {
		return nil, 0, skipped + copied
	}
	return merged, copied, skipped
}

func (a *App) overlaySessionPersonal(ctx context.Context, rootPath, manager string, manifest sessionManifest, files map[string][]byte) map[string]string {
	required := make(map[string]bool)
	for _, file := range manifest.Files {
		if schema := sessionConfigForPath(file.Path); schema != nil && len(sessionPersonalFields[schema.pluginID]) != 0 {
			required[schema.pluginID] = true
		}
	}
	if len(required) == 0 {
		return nil
	}
	guest, err := openVortexAbsoluteDirectory(rootPath)
	if err != nil {
		a.sessionAudit("personal settings source unavailable", "warn", "Player Sync could not verify the original profile for personal controls.")
		return nil
	}
	defer guest.Close()
	inventory, err := scanModpackWithLinks(rootPath, required, allowVortexRead(manager))
	if err != nil || inventory.incomplete {
		a.sessionAudit("personal settings owner unavailable", "warn", "Player Sync could not verify local plugin builds for personal controls.")
		return nil
	}
	owners := sessionConfigOwners(manifest.Files)
	privateDigests := make(map[string]string)
	copied, skipped := 0, 0
	for _, file := range manifest.Files {
		schema := sessionConfigForOwner(file.Path, owners)
		if schema == nil || !required[schema.pluginID] || ctx.Err() != nil {
			continue
		}
		owner := inventory.files[schema.pluginID]
		if owner.copies == 0 {
			continue
		}
		if !owner.verifiedRead() || owner.digest != owners[schema.pluginID] {
			skipped++
			continue
		}
		local, err := sessionSourceFile(ctx, guest, nil, file.Path, sessionConfigLimit)
		if err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				skipped++
			}
			continue
		}
		merged, kept, ignored := mergeSessionPersonal(schema, files[file.Path], local)
		copied += kept
		skipped += ignored
		if kept > 0 {
			files[file.Path] = merged
			privateDigests[file.Path] = syncDigest(merged)
		}
	}
	if copied > 0 {
		a.sessionAudit("personal settings copied", "info", fmt.Sprintf("Kept %d reviewed personal settings in the temporary profile.", copied))
	}
	if skipped > 0 {
		a.sessionAudit("personal settings skipped", "warn", fmt.Sprintf("Skipped %d personal settings entries or files that could not be verified. The temporary profile uses the mod defaults for those settings.", skipped))
	}
	return privateDigests
}

func matchStagedSessionConfig(schema *sessionConfigSchema, host sessionFile, privateDigest string, launched bool, data []byte) bool {
	return checkStagedSessionConfig(schema, host, privateDigest, launched, data) == nil
}

func checkStagedSessionConfig(schema *sessionConfigSchema, host sessionFile, privateDigest string, launched bool, data []byte) error {
	projected, err := canonicalSessionConfig(schema, data)
	if err != nil {
		return errSessionSettingsMalformed
	}
	if !host.matchesConfig(schema, projected) {
		return errSessionGameplayChanged
	}
	if !launched {
		if privateDigest == "" {
			privateDigest = host.SHA256
		}
		if syncDigest(data) != privateDigest {
			return errSessionStagedSettingsChanged
		}
	}
	return nil
}
