package desktop

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	managerConfigFileLimit  = 256 << 10
	managerConfigTotalLimit = 8 << 20
	managerConfigFileCount  = 256
	managerConfigDirEntries = 2048
	managerConfigRowLimit   = 2048
	managerConfigValueLimit = 1024
)

var (
	managerConfigFilename = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,155}\.cfg$`)
	managerConfigGUID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,159}$`)
	managerConfigVersion  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+-]{0,79}$`)
	errManagerConfigStale = errors.New("Mod settings changed. Refresh the Mod Manager before saving.")
	errManagerConfigValue = errors.New("The value is invalid for this setting.")
)

type managerConfigEntry struct {
	row        managerSetting
	file       string
	start, end int
	flags      bool
}

type managerConfigFile struct {
	raw  []byte
	info fs.FileInfo
}

type managerConfigSet struct {
	entries  []managerConfigEntry
	files    map[string]managerConfigFile
	digest   string
	warnings []string
}

// The caller resolves the BepInEx root from the selected Managed profile. No
// client-supplied filename, section, or key is used to open an editable file.
func readManagerSettings(ctx context.Context, root string) ([]managerSetting, string, []string, error) {
	dir, err := openManagerConfig(root)
	if err != nil {
		return nil, "", nil, err
	}
	if dir != nil {
		defer dir.Close()
	}
	set, err := scanManagerConfig(ctx, dir)
	if err != nil {
		return nil, "", nil, err
	}
	rows := make([]managerSetting, 0, len(set.entries))
	for _, entry := range set.entries {
		rows = append(rows, entry.row)
	}
	return rows, set.digest, set.warnings, nil
}

func openManagerConfig(profile string) (*os.Root, error) {
	root, err := openLocalInstallRoot(profile)
	if err != nil {
		return nil, errors.New("The mod settings profile is unavailable or redirected.")
	}
	defer root.Close()
	info, err := root.Lstat("config")
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !info.IsDir() || bridgeReparse(info) {
		return nil, errors.New("The mod configuration folder is unavailable or redirected.")
	}
	dir, err := root.OpenRoot("config")
	if err != nil {
		return nil, errors.New("The mod configuration folder could not be opened.")
	}
	current, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, current) {
		dir.Close()
		return nil, errManagerConfigStale
	}
	return dir, nil
}

func scanManagerConfig(ctx context.Context, dir *os.Root) (managerConfigSet, error) {
	var result managerConfigSet
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if dir == nil {
		result.digest = syncDigest(nil)
		return result, nil
	}
	list, err := dir.Open(".")
	if err != nil {
		return result, errors.New("The mod configuration folder could not be listed.")
	}
	defer list.Close()
	items, err := list.ReadDir(managerConfigDirEntries + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return result, errors.New("The mod configuration folder could not be listed.")
	}
	if len(items) > managerConfigDirEntries {
		return result, errors.New("There are too many files in the mod configuration folder.")
	}
	names := make([]string, 0, len(items))
	nameCount := make(map[string]int)
	for _, item := range items {
		name := item.Name()
		if !managerConfigFilename.MatchString(name) || strings.EqualFold(name, "BepInEx.cfg") ||
			managerConfigSensitive(strings.TrimSuffix(name, ".cfg")) {
			continue
		}
		names = append(names, name)
		nameCount[strings.ToLower(name)]++
	}
	if len(names) > managerConfigFileCount {
		return result, errors.New("There are too many mod configuration files to review.")
	}
	slices.Sort(names)
	result.files = make(map[string]managerConfigFile, len(names))
	hash := sha256.New()
	var total, skipped, unsupported, ambiguous int
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		file, err := readManagerConfigFile(dir, name)
		if nameCount[strings.ToLower(name)] != 1 || err != nil {
			skipped++
			fmt.Fprintf(hash, "%s\x00unavailable\x00", name)
			continue
		}
		total += len(file.raw)
		if total > managerConfigTotalLimit {
			return result, errors.New("The mod configuration files exceed the review limit.")
		}
		fmt.Fprintf(hash, "%s\x00%s\x00", name, syncDigest(file.raw))
		result.files[name] = file
		entries, unhandled, duplicates := parseManagerConfig(name, file.raw)
		unsupported += unhandled
		ambiguous += duplicates
		result.entries = append(result.entries, entries...)
		if len(result.entries) > managerConfigRowLimit {
			return result, errors.New("There are too many mod settings to review at once.")
		}
	}
	result.digest = hex.EncodeToString(hash.Sum(nil))
	if skipped != 0 {
		result.warnings = append(result.warnings, fmt.Sprintf("%d mod configuration files could not be read safely.", skipped))
	}
	if unsupported != 0 {
		result.warnings = append(result.warnings, fmt.Sprintf("%d mod settings have an unsupported or missing type. Review them in F7.", unsupported))
	}
	if ambiguous != 0 {
		result.warnings = append(result.warnings, fmt.Sprintf("%d ambiguous mod settings were hidden.", ambiguous))
	}
	return result, nil
}

func readManagerConfigFile(dir *os.Root, name string) (managerConfigFile, error) {
	var result managerConfigFile
	info, err := dir.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > managerConfigFileLimit {
		return result, errManagerConfigStale
	}
	f, err := setupOpenDLL(dir, name, info)
	if err != nil {
		return result, errManagerConfigStale
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, managerConfigFileLimit+1))
	if err != nil || int64(len(raw)) != info.Size() || len(raw) > managerConfigFileLimit || !utf8.Valid(raw) {
		return result, errManagerConfigStale
	}
	current, err := dir.Lstat(name)
	if err != nil || bridgeReparse(current) || !sameVortexFile(info, current) {
		return result, errManagerConfigStale
	}
	return managerConfigFile{raw: raw, info: current}, nil
}

type managerConfigMetadata struct {
	description string
	valueType   string
	choices     string
	valueRange  string
	flags       bool
}

func parseManagerConfig(file string, raw []byte) ([]managerConfigEntry, int, int) {
	guid := strings.TrimSuffix(file, ".cfg")
	mod, version, section := guid, "", ""
	entries := []managerConfigEntry{}
	keyCount := map[string]int{}
	var meta managerConfigMetadata
	var unhandled int
	for start := 0; start < len(raw); {
		end := len(raw)
		if newline := bytes.IndexByte(raw[start:], '\n'); newline >= 0 {
			end = start + newline
		}
		offset := start
		start = end + 1
		line := string(raw[offset:end])
		if offset == 0 && strings.HasPrefix(line, "\uFEFF") {
			line = line[len("\uFEFF"):]
			offset += len("\uFEFF")
		}
		trimmed := strings.TrimSpace(line)
		switch {
		case trimmed == "":
			meta = managerConfigMetadata{}
			continue
		case strings.HasPrefix(trimmed, "#"):
			if section == "" {
				readManagerConfigHeader(trimmed, &mod, &guid, &version)
			} else {
				meta.read(trimmed)
			}
			continue
		case strings.HasPrefix(trimmed, "["):
			section = ""
			if strings.HasSuffix(trimmed, "]") {
				section = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			}
			meta = managerConfigMetadata{}
			continue
		}
		equal := strings.IndexByte(line, '=')
		if equal < 0 || !managerConfigLabel(section) {
			meta = managerConfigMetadata{}
			continue
		}
		key, originalValue := strings.TrimSpace(line[:equal]), line[equal+1:]
		currentMeta := meta
		meta = managerConfigMetadata{}
		if !managerConfigLabel(key) || managerConfigSensitive(guid) || managerConfigSensitive(section) || managerConfigSensitive(key) {
			continue
		}
		id := syncDigest([]byte(strings.ToLower(file) + "\x00" + strings.ToLower(section) + "\x00" + strings.ToLower(key)))
		keyCount[id]++
		value := strings.TrimSpace(originalValue)
		if !safeManagerConfigValue(value) {
			continue
		}
		row := managerSetting{
			ID: id, Mod: mod, GUID: guid, Version: version,
			Section: section, Key: key, Value: value, ValueType: currentMeta.valueType,
			Category:    managerConfigCategory(guid, section, key, currentMeta.valueType),
			Description: strings.TrimSpace(currentMeta.description),
		}
		if !currentMeta.apply(&row) {
			unhandled++
			continue
		}
		valueStart := offset + equal + 1 + len(originalValue) - len(strings.TrimLeftFunc(originalValue, unicode.IsSpace))
		// Keep carriage returns and any trailing spaces. An empty entry
		// still needs the new value before its original line terminator.
		if value == "" {
			valueStart = offset + equal + 1 + len(strings.TrimSuffix(originalValue, "\r"))
		}
		entries = append(entries, managerConfigEntry{
			row: row, file: file, start: valueStart, end: valueStart + len(value), flags: currentMeta.flags,
		})
	}
	var ambiguous int
	entries = slices.DeleteFunc(entries, func(entry managerConfigEntry) bool {
		if keyCount[entry.row.ID] <= 1 {
			return false
		}
		ambiguous++
		return true
	})
	return entries, unhandled, ambiguous
}

func readManagerConfigHeader(line string, mod, guid, version *string) {
	if value, ok := strings.CutPrefix(line, "## Plugin GUID: "); ok && managerConfigGUID.MatchString(value) {
		*guid = value
	}
	if value, ok := strings.CutPrefix(line, "## Settings file was created by plugin "); ok {
		if split := strings.LastIndex(value, " v"); split > 0 &&
			managerConfigLabel(value[:split]) && managerConfigVersion.MatchString(value[split+2:]) &&
			!managerConfigSensitive(value[:split]) {
			*mod, *version = value[:split], value[split+2:]
		}
	}
}

func (meta *managerConfigMetadata) read(line string) {
	switch {
	case strings.HasPrefix(line, "## "):
		part := strings.TrimSpace(strings.TrimPrefix(line, "## "))
		if part != "" && safeManagerConfigValue(part) && len(meta.description)+len(part)+1 <= 768 {
			meta.description += " " + part
		}
	case strings.HasPrefix(line, "# Setting type:"):
		meta.valueType = strings.TrimSpace(strings.TrimPrefix(line, "# Setting type:"))
	case strings.HasPrefix(line, "# Acceptable values:"):
		meta.choices = strings.TrimSpace(strings.TrimPrefix(line, "# Acceptable values:"))
	case strings.HasPrefix(line, "# Acceptable value range:"):
		meta.valueRange = strings.TrimSpace(strings.TrimPrefix(line, "# Acceptable value range:"))
	case strings.HasPrefix(line, "# Multiple values can be set"):
		meta.flags = true
	}
}

func (meta managerConfigMetadata) apply(row *managerSetting) bool {
	if !managerConfigGUID.MatchString(meta.valueType) {
		return false
	}
	switch {
	case meta.choices != "":
		isMenuHotkey := strings.EqualFold(row.GUID, "modconfmenu") && strings.EqualFold(row.Key, "Hotkey")
		for _, choice := range strings.Split(meta.choices, ",") {
			choice = strings.TrimSpace(choice)
			if choice == "" || !safeManagerConfigValue(choice) || len(row.Options) >= 512 {
				return false
			}
			if !isMenuHotkey || validManagerBindingEdit(*row, choice) {
				row.Options = append(row.Options, choice)
			}
		}
		if len(row.Options) == 0 {
			return false
		}
		row.Kind = "choice"
		if meta.flags {
			row.Kind = "text"
		}
	case strings.EqualFold(meta.valueType, "Boolean"):
		row.Kind = "bool"
		if strings.EqualFold(row.Value, "true") || strings.EqualFold(row.Value, "false") {
			row.Value = strings.ToLower(row.Value)
		}
	case managerConfigNumberType(meta.valueType):
		row.Kind = "number"
		if meta.valueRange != "" {
			minimum, ok := strings.CutPrefix(meta.valueRange, "From ")
			minimum, maximum, found := strings.Cut(minimum, " to ")
			if !ok || !found {
				return false
			}
			_, minOK := managerConfigNumber(meta.valueType, minimum)
			_, maxOK := managerConfigNumber(meta.valueType, maximum)
			if !minOK || !maxOK || compareManagerConfigNumbers(meta.valueType, minimum, maximum) > 0 {
				return false
			}
			row.Min, row.Max = minimum, maximum
		}
	case row.Category == "binding" || slices.Contains([]string{"String", "Vector2", "Vector3", "Vector4", "Quaternion", "Color", "Color32"}, meta.valueType):
		row.Kind = "text"
	default:
		return false
	}
	return true
}

func managerConfigCategory(guid, section, key, valueType string) string {
	if strings.EqualFold(guid, bridgeGUID) && strings.EqualFold(section, "Collision guards") {
		return "guard"
	}
	switch valueType {
	case "KeyboardShortcut", "KeyCode", "Key", "MouseButton", "GamepadButton":
		return "binding"
	}
	key = normalized(key)
	if strings.Contains(key, "shortcut") || strings.Contains(key, "hotkey") || strings.Contains(key, "keybind") ||
		strings.HasSuffix(key, "key") || strings.HasSuffix(key, "binding") ||
		strings.HasSuffix(key, "mousebutton") || strings.HasSuffix(key, "gamepadbutton") {
		return "binding"
	}
	return "setting"
}

func managerConfigSensitive(label string) bool {
	label = normalized(label)
	switch label {
	case "auth", "cookie", "sessionid", "sessionkey", "sig", "signature":
		return true
	}
	for _, word := range []string{"secret", "token", "password", "passwd", "credential", "apikey", "accesskey",
		"licensekey", "privatekey", "authkey", "authorization", "authentication", "bearer", "invitecode",
		"clientsecret", "passphrase", "proxyauth"} {
		if strings.Contains(label, word) {
			return true
		}
	}
	return false
}

func managerConfigLabel(s string) bool {
	return s != "" && len(s) <= 160 && safeManagerConfigValue(s)
}

func safeManagerConfigValue(s string) bool {
	if len(s) > managerConfigValueLimit || !utf8.ValidString(s) || redact(s) != s || strings.ContainsFunc(s, unicode.IsControl) {
		return false
	}
	if strings.Contains(s, "://") {
		location, err := url.Parse(s)
		if err != nil || location.User != nil {
			return false
		}
		query, err := url.ParseQuery(location.RawQuery)
		if err != nil {
			return false
		}
		for key := range query {
			if managerConfigSensitive(key) || strings.EqualFold(key, "key") {
				return false
			}
		}
	}
	return true
}

func managerConfigNumberType(valueType string) bool {
	switch valueType {
	case "Byte", "SByte", "Int16", "Int32", "Int64", "UInt16", "UInt32", "UInt64", "Single", "Double", "Decimal":
		return true
	}
	return false
}

func managerConfigNumber(valueType, value string) (float64, bool) {
	switch valueType {
	case "SByte", "Int16", "Int32", "Int64":
		bits := map[string]int{"SByte": 8, "Int16": 16, "Int32": 32, "Int64": 64}[valueType]
		n, err := strconv.ParseInt(value, 10, bits)
		return float64(n), err == nil
	case "Byte", "UInt16", "UInt32", "UInt64":
		bits := map[string]int{"Byte": 8, "UInt16": 16, "UInt32": 32, "UInt64": 64}[valueType]
		n, err := strconv.ParseUint(value, 10, bits)
		return float64(n), err == nil
	case "Single", "Double", "Decimal":
		bits := 64
		if valueType == "Single" {
			bits = 32
		}
		if strings.Contains(strings.ToLower(value), "0x") || strings.Contains(value, "_") {
			return 0, false
		}
		n, err := strconv.ParseFloat(value, bits)
		ok := err == nil && !math.IsInf(n, 0) && !math.IsNaN(n)
		if valueType == "Decimal" {
			ok = ok && math.Abs(n) <= 7.9228162514264337593543950335e28 && !strings.ContainsAny(value, "Ee")
		}
		return n, ok
	}
	return 0, false
}

// Compare values after validating their type. The integer and decimal ranges
// must remain exact even when a float64 cannot distinguish consecutive values.
func compareManagerConfigNumbers(valueType, a, b string) int {
	switch valueType {
	case "SByte", "Int16", "Int32", "Int64":
		left, _ := strconv.ParseInt(a, 10, 64)
		right, _ := strconv.ParseInt(b, 10, 64)
		return cmp.Compare(left, right)
	case "Byte", "UInt16", "UInt32", "UInt64":
		left, _ := strconv.ParseUint(a, 10, 64)
		right, _ := strconv.ParseUint(b, 10, 64)
		return cmp.Compare(left, right)
	case "Decimal":
		left, leftOK := new(big.Rat).SetString(a)
		right, rightOK := new(big.Rat).SetString(b)
		if leftOK && rightOK {
			return left.Cmp(right)
		}
	}
	left, _ := managerConfigNumber(valueType, a)
	right, _ := managerConfigNumber(valueType, b)
	return cmp.Compare(left, right)
}

func validManagerConfigEdit(entry managerConfigEntry, value string) bool {
	row := entry.row
	if row.ReadOnly || !safeManagerConfigValue(value) || strings.TrimSpace(value) != value ||
		!validManagerBindingEdit(row, value) {
		return false
	}
	switch row.Kind {
	case "bool":
		return strings.EqualFold(value, "true") || strings.EqualFold(value, "false")
	case "choice":
		return slices.Contains(row.Options, value)
	case "number":
		_, ok := managerConfigNumber(row.ValueType, value)
		if !ok {
			return false
		}
		if row.Min != "" {
			return compareManagerConfigNumbers(row.ValueType, value, row.Min) >= 0 &&
				compareManagerConfigNumbers(row.ValueType, value, row.Max) <= 0
		}
		return true
	case "text":
		if entry.flags && len(row.Options) != 0 {
			for _, flag := range strings.Split(value, ",") {
				if !slices.Contains(row.Options, strings.TrimSpace(flag)) {
					return false
				}
			}
		}
		return true
	}
	return false
}

func setManagerSetting(ctx context.Context, profile, id, value, settingsDigest string) error {
	dir, err := openManagerConfig(profile)
	if err != nil {
		return err
	}
	if dir == nil {
		return errManagerConfigStale
	}
	defer dir.Close()
	current, err := scanManagerConfig(ctx, dir)
	if err != nil {
		return err
	}
	if current.digest != settingsDigest || !modpackSHA256Pattern.MatchString(id) {
		return errManagerConfigStale
	}
	for _, entry := range current.entries {
		if entry.row.ID != id {
			continue
		}
		if !validManagerConfigEdit(entry, value) {
			return errManagerConfigValue
		}
		if entry.row.Value == value {
			return nil
		}
		return replaceManagerConfig(ctx, profile, dir, current.files[entry.file], entry, value)
	}
	return errManagerConfigStale
}

func replaceManagerConfig(ctx context.Context, profile string, dir *os.Root, prior managerConfigFile, entry managerConfigEntry, value string) error {
	updated := make([]byte, 0, len(prior.raw)+len(value)-entry.end+entry.start)
	updated = append(updated, prior.raw[:entry.start]...)
	updated = append(updated, value...)
	updated = append(updated, prior.raw[entry.end:]...)
	if len(updated) > managerConfigFileLimit {
		return errManagerConfigValue
	}
	f, err := createUnique(dir, ".playersync-setting-", ".part")
	if err != nil {
		return errors.New("The mod setting could not be staged.")
	}
	name := filepath.Base(f.Name())
	defer dir.Remove(name)
	if err = f.Chmod(prior.info.Mode().Perm()); err == nil {
		if _, err = f.Write(updated); err == nil {
			err = f.Sync()
		}
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return errors.New("The mod setting could not be staged.")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	// A game or another program may have saved changes since this request
	// was reviewed. Check the exact file and directory at publication.
	latest, err := openManagerConfig(profile)
	if err != nil || latest == nil {
		return errManagerConfigStale
	}
	defer latest.Close()
	from, firstErr := dir.Stat(".")
	to, otherErr := latest.Stat(".")
	current, err := readManagerConfigFile(latest, entry.file)
	if firstErr != nil || otherErr != nil || !os.SameFile(from, to) ||
		err != nil || !sameVortexFile(current.info, prior.info) || !bytes.Equal(current.raw, prior.raw) {
		return errManagerConfigStale
	}
	if err := dir.Rename(name, entry.file); err != nil {
		return errors.New("The mod settings file could not be replaced.")
	}
	written, err := readManagerConfigFile(latest, entry.file)
	if err != nil || !bytes.Equal(written.raw, updated) {
		return errors.New("The updated settings could not be verified. Refresh the Mod Manager.")
	}
	return nil
}
