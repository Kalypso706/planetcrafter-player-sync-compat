// Package profilevault defines the profile snapshot accepted by the desktop
// uploader and the service. Validation errors deliberately omit payload values.
package profilevault

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"regexp"
	"strings"
	"unicode/utf8"
)

const (
	MaxBytes              = 2 << 20
	MaxProfiles           = 32
	MaxModsPerProfile     = 512
	MaxSettingsPerProfile = 2048

	latestTimestamp = 253402300799999 // 9999-12-31T23:59:59.999Z in Unix milliseconds
)

var (
	errInvalid     = errors.New("invalid profile snapshot")
	opaqueID       = regexp.MustCompile(`^[0-9a-f]{64}$`)
	pluginID       = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,159}$`)
	packageVersion = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.+\-]{0,78}$`)
)

type document struct {
	Schema        int       `json:"schema"`
	SupportAccess bool      `json:"supportAccess"`
	Profiles      []profile `json:"profiles"`
}

type profile struct {
	ID           string `json:"id"`
	Manager      string `json:"manager"`
	ObservedAt   int64  `json:"observedAt"`
	LastPlayedAt int64  `json:"lastPlayedAt,omitempty"`
	Mods         []mod  `json:"mods"`
}

type mod struct {
	ID             string     `json:"id"`
	Version        string     `json:"version,omitempty"`
	SHA256         string     `json:"sha256,omitempty"`
	Package        bool       `json:"package,omitempty"`
	ManagerPackage string     `json:"managerPackage,omitempty"`
	Installed      int        `json:"installed"`
	ManagerEnabled int        `json:"managerEnabled"`
	Loaded         int        `json:"loaded"`
	Active         int        `json:"active"`
	Enabled        int        `json:"enabled"`
	ObservedAt     int64      `json:"observedAt"`
	LastUsedAt     int64      `json:"lastUsedAt,omitempty"`
	Reason         string     `json:"reason"`
	ReasonSource   string     `json:"reasonSource"`
	Settings       []setting  `json:"settings"`
	LastUsed       *usedState `json:"lastUsed,omitempty"`
}

type usedState struct {
	At       int64     `json:"at"`
	Version  string    `json:"version,omitempty"`
	SHA256   string    `json:"sha256,omitempty"`
	Active   int       `json:"active"`
	Enabled  int       `json:"enabled"`
	Settings []setting `json:"settings"`
}

type setting struct {
	Section string `json:"section"`
	Key     string `json:"key"`
	Type    string `json:"type"`
	Value   string `json:"value"`
}

// Validate checks one whole JSON document with affirmative support access.
// The same checks are required for writes and stored snapshots that are read.
func Validate(data []byte) error {
	if len(data) == 0 || len(data) > MaxBytes || !utf8.Valid(data) {
		return errInvalid
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	if !checkShape(dec, reflect.TypeFor[document]()) {
		return errInvalid
	}
	if _, err := dec.Token(); err != io.EOF {
		return errInvalid
	}
	var doc document
	if json.Unmarshal(data, &doc) != nil || doc.Schema != 1 || !doc.SupportAccess ||
		len(doc.Profiles) > MaxProfiles {
		return errInvalid
	}
	profiles := make(map[string]bool, len(doc.Profiles))
	for _, p := range doc.Profiles {
		if profiles[p.ID] || !validProfile(p) {
			return errInvalid
		}
		profiles[p.ID] = true
	}
	return nil
}

// encoding/json treats differently cased field names as aliases and accepts
// duplicate keys. Walk the fixed schema first to reject both, bound the
// arrays and distinguish an explicit null from an omitted field. The schema
// itself bounds nesting and each object has at most 32 declared fields.
func checkShape(dec *json.Decoder, typ reflect.Type) bool {
	if typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	token, err := dec.Token()
	if err != nil {
		return false
	}
	switch typ.Kind() {
	case reflect.Struct:
		if token != json.Delim('{') {
			return false
		}
		var seen uint32
		for dec.More() {
			key, err := dec.Token()
			name, ok := key.(string)
			if err != nil || !ok {
				return false
			}
			index := fieldIndex(typ, name)
			if index < 0 {
				return false
			}
			mask := uint32(1) << index
			if seen&mask != 0 || !checkShape(dec, typ.Field(index).Type) {
				return false
			}
			seen |= mask
		}
		for i := 0; i < typ.NumField(); i++ {
			_, optional := strings.CutSuffix(typ.Field(i).Tag.Get("json"), ",omitempty")
			if !optional && seen&(uint32(1)<<i) == 0 {
				return false
			}
		}
		expected, err := dec.Token()
		return err == nil && expected == json.Delim('}')
	case reflect.Slice:
		if token != json.Delim('[') {
			return false
		}
		limit := sliceLimit(typ)
		for count := 0; dec.More(); count++ {
			if count == limit || !checkShape(dec, typ.Elem()) {
				return false
			}
		}
		expected, err := dec.Token()
		return err == nil && expected == json.Delim(']')
	case reflect.Int, reflect.Int64:
		_, ok := token.(json.Number)
		return ok
	case reflect.Bool:
		_, ok := token.(bool)
		return ok
	case reflect.String:
		_, ok := token.(string)
		return ok
	default:
		return false
	}
}

func fieldIndex(typ reflect.Type, name string) int {
	for i := 0; i < typ.NumField(); i++ {
		fieldName, _ := strings.CutSuffix(typ.Field(i).Tag.Get("json"), ",omitempty")
		if fieldName == name {
			return i
		}
	}
	return -1
}

func sliceLimit(typ reflect.Type) int {
	switch typ {
	case reflect.TypeFor[[]profile]():
		return MaxProfiles
	case reflect.TypeFor[[]mod]():
		return MaxModsPerProfile
	case reflect.TypeFor[[]setting]():
		return MaxSettingsPerProfile
	default:
		return 0
	}
}

func validProfile(p profile) bool {
	if !opaqueID.MatchString(p.ID) || !validManager(p.Manager) || !validTimestamp(p.ObservedAt) ||
		p.LastPlayedAt != 0 && (!validTimestamp(p.LastPlayedAt) || p.LastPlayedAt > p.ObservedAt) {
		return false
	}
	mods := make(map[string]bool, len(p.Mods))
	var settings, usedSettings int
	for _, m := range p.Mods {
		if mods[m.ID] || m.ObservedAt > p.ObservedAt || !validMod(m) {
			return false
		}
		mods[m.ID] = true
		settings += len(m.Settings)
		if m.LastUsed != nil {
			usedSettings += len(m.LastUsed.Settings)
			if p.LastPlayedAt == 0 || m.LastUsedAt > p.LastPlayedAt {
				return false
			}
		}
		if settings > MaxSettingsPerProfile || usedSettings > MaxSettingsPerProfile {
			return false
		}
	}
	return true
}

func validManager(manager string) bool {
	switch manager {
	case "unknown", "vortex", "r2modman", "thunderstore", "modconfmenu", "manual", "managed", "guest", "temporary":
		return true
	default:
		return false
	}
}

func validTimestamp(ms int64) bool {
	return ms > 0 && ms <= latestTimestamp
}

func optionalBuild(version, sha256 string) bool {
	return (version == "" || packageVersion.MatchString(version)) &&
		(sha256 == "" || opaqueID.MatchString(sha256))
}

func validMod(m mod) bool {
	id, packageRow := strings.CutPrefix(m.ID, "package:")
	if packageRow != m.Package || !pluginID.MatchString(id) ||
		!optionalBuild(m.Version, m.SHA256) || !validTimestamp(m.ObservedAt) ||
		!states(m.Installed, m.ManagerEnabled, m.Loaded, m.Active, m.Enabled) ||
		!validReason(m) || !validSettings(m.Settings) {
		return false
	}
	if m.ManagerPackage != "" {
		packageID, isPackage := strings.CutPrefix(m.ManagerPackage, "package:")
		if m.Package || !isPackage || !pluginID.MatchString(packageID) {
			return false
		}
	}
	if m.LastUsed == nil {
		return m.LastUsedAt == 0
	}
	u := m.LastUsed
	return u.At == m.LastUsedAt && validTimestamp(u.At) && u.At <= m.ObservedAt &&
		optionalBuild(u.Version, u.SHA256) && states(u.Active, u.Enabled) && validSettings(u.Settings)
}

func states(values ...int) bool {
	for _, value := range values {
		if value < 0 || value > 2 {
			return false
		}
	}
	return true
}

func validReason(m mod) bool {
	if m.Reason == "unknown" {
		return m.ReasonSource == "unknown"
	}
	if m.ManagerEnabled != 1 && m.Active != 1 && m.Enabled != 1 {
		return false
	}
	switch m.ReasonSource {
	case "manual":
		return m.Reason == "player" || m.Reason == "preference" || m.Reason == "error"
	case "explicit-guard":
		return m.Reason == "automatic" || m.Reason == "error"
	default:
		return false
	}
}

func validSettings(settings []setting) bool {
	seen := make(map[string]bool, len(settings))
	for _, s := range settings {
		id := strings.ToLower(s.Section) + "\x00" + strings.ToLower(s.Key)
		if seen[id] || !AllowedSetting(s.Section, s.Key, s.Type, s.Value) {
			return false
		}
		seen[id] = true
	}
	return true
}
