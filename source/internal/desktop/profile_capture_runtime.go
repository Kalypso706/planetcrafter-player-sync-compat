package desktop

import (
	"encoding/json"
	"errors"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
	"planetcrafter-player-sync/internal/profilevault"
)

const (
	vaultRuntimeFilename = "profile-state.json"
	vaultRuntimeLimit    = 192 << 10
	vaultRuntimeMaxAge   = 35 * time.Second
)

type vaultRuntimeDocument struct {
	Schema    int               `json:"schema"`
	Session   string            `json:"session"`
	Generated int64             `json:"generated"`
	Sequence  int               `json:"sequence"`
	Dropped   int               `json:"dropped"`
	Role      string            `json:"role,omitempty"`
	Mods      []vaultRuntimeMod `json:"mods"`
}

type vaultRuntimeMod struct {
	GUID    string `json:"guid"`
	Version string `json:"version"`
	Loaded  int    `json:"loaded"`
	Active  int    `json:"active"`
	Enabled int    `json:"enabled"`
	Reason  string `json:"reason,omitempty"`
}

func parseVaultRuntime(raw []byte, session string, now time.Time) (vaultRuntimeDocument, error) {
	var doc vaultRuntimeDocument
	invalid := errors.New("The running profile state could not be verified.")
	fields, exact := exactDiagnosticObject(raw)
	fieldCount := 6
	if _, ok := fields["role"]; ok {
		fieldCount++
	}
	if !exact || len(fields) != fieldCount || json.Unmarshal(raw, &doc) != nil || doc.Schema != 1 ||
		!bindingSessionID.MatchString(doc.Session) || doc.Session != session || doc.Generated <= 0 ||
		doc.Generated > now.Add(5*time.Second).UnixMilli() || now.Sub(time.UnixMilli(doc.Generated)) > vaultRuntimeMaxAge ||
		doc.Sequence <= 0 || doc.Sequence > 1<<31-1 || doc.Dropped < 0 || doc.Dropped > 1<<31-1 ||
		doc.Mods == nil || len(doc.Mods) > profilevault.MaxModsPerProfile || !knownVaultRuntimeRole(doc.Role) {
		return vaultRuntimeDocument{}, invalid
	}
	for _, name := range []string{"schema", "session", "generated", "sequence", "dropped", "mods"} {
		if len(fields[name]) == 0 || string(fields[name]) == "null" {
			return vaultRuntimeDocument{}, invalid
		}
	}
	var details []json.RawMessage
	if json.Unmarshal(fields["mods"], &details) != nil {
		return vaultRuntimeDocument{}, invalid
	}
	var previous string
	for i, mod := range doc.Mods {
		fields, exact := exactDiagnosticObject(details[i])
		expected := 5
		if _, ok := fields["reason"]; ok {
			expected++
		}
		id := strings.ToLower(mod.GUID)
		if !exact || len(fields) != expected || !vaultGUIDPattern.MatchString(id) || id <= previous ||
			!vaultVersionPattern.MatchString(mod.Version) || mod.Loaded < vaultUnknown || mod.Loaded > vaultYes ||
			mod.Active < vaultUnknown || mod.Active > vaultYes || mod.Enabled < vaultUnknown || mod.Enabled > vaultYes ||
			(mod.Loaded == vaultNo && mod.Active == vaultYes) {
			return vaultRuntimeDocument{}, invalid
		}
		for _, key := range []string{"guid", "version", "loaded", "active", "enabled"} {
			if len(fields[key]) == 0 || string(fields[key]) == "null" {
				return vaultRuntimeDocument{}, invalid
			}
		}
		switch mod.Reason {
		case "", "unknown":
		case "error", "automatic":
			if mod.Active != vaultNo && mod.Enabled != vaultNo {
				return vaultRuntimeDocument{}, invalid
			}
		default:
			return vaultRuntimeDocument{}, invalid
		}
		previous = id
	}
	return doc, nil
}

func knownVaultRuntimeRole(role string) bool {
	return role == "" || role == "unknown" || role == "menu" || playedVaultRuntimeRole(role)
}

func playedVaultRuntimeRole(role string) bool {
	return role == "host" || role == "guest" || role == "solo"
}

func observeVaultRuntime(mods map[string]vaultMod, doc vaultRuntimeDocument, receipt liverepair.Receipt, profile *vaultProfile) {
	at := min(doc.Generated, profile.ObservedAt)
	role := doc.Role
	if role == "" || role == "unknown" {
		role = receipt.Role
	}
	played := playedVaultRuntimeRole(role)
	if played {
		profile.LastPlayedAt = at
	}
	profile.runtimeSession, profile.runtimeSequence = doc.Session, doc.Sequence
	kit := make(map[string]liverepair.Build)
	if receipt.Verified && receipt.Session == doc.Session &&
		receipt.At*1000 >= doc.Generated-int64(vaultRuntimeMaxAge/time.Millisecond) {
		for _, build := range receipt.Kit {
			kit[strings.ToLower(build.GUID)] = build
		}
	}
	for _, running := range doc.Mods {
		id := strings.ToLower(running.GUID)
		if !validVaultGUID(id) {
			continue
		}
		mod, exists := mods[id]
		if !exists {
			mod = newVaultMod(id, time.UnixMilli(profile.ObservedAt))
			mod.Version = running.Version
			if settings := profile.settingsByID[id]; settings != nil {
				mod.Settings = settings
			}
		}
		mod.runtimeObserved = true
		mod.Loaded, mod.Active, mod.Enabled = running.Loaded, running.Active, running.Enabled
		if running.Reason == "error" || running.Reason == "automatic" {
			mod.Reason, mod.ReasonSource = running.Reason, "explicit-guard"
		}
		if played && mod.Loaded == vaultYes && mod.Active == vaultYes && mod.Enabled != vaultNo {
			build := kit[id]
			used := &vaultUsedState{
				At: at, Version: running.Version, Active: mod.Active, Enabled: mod.Enabled,
				Settings: []vaultSetting{},
			}
			if build.Version == running.Version {
				used.SHA256 = build.SHA256
			}
			if mod.Version == running.Version && (used.SHA256 == "" || mod.SHA256 == used.SHA256) {
				used.Settings = append(used.Settings, mod.Settings...)
			}
			mod.LastUsedAt, mod.LastUsed = at, used
		}
		mods[id] = mod
	}
}
