package desktop

import (
	"encoding/json"
	"errors"
	"strconv"
)

const (
	runtimeChangesVersion = 1
	maxRuntimeModStatuses = 64
	maxRuntimeModChanges  = 8
	maxRuntimeModAgeMS    = 60_000
	maxRuntimeSequence    = 1<<31 - 1
	maxRuntimeSnapshot    = 8 << 10
)

type runtimeModSnapshot struct {
	Version  int                `json:"version"`
	Sequence int                `json:"sequence"`
	Unknown  int                `json:"unknown"`
	Dropped  int                `json:"dropped"`
	Mods     []runtimeModStatus `json:"mods"`
	Changes  []runtimeModChange `json:"changes"`
}

type runtimeModStatus struct {
	Source  string `json:"source"`
	Active  int    `json:"active"`
	Enabled int    `json:"enabled"`
}

type runtimeModChange struct {
	Source string `json:"source"`
	Kind   string `json:"kind"`
	AgeMS  int    `json:"ageMs"`
}

func runtimeModSourceAllowed(source string) bool {
	switch source {
	case "Other", "BepInEx", "Unity", "HarmonyX":
		return false
	case "Functional Vending Machine", "Interplanetary Inventory Viewer",
		"Celestial Cycle", "Field Terminal", "Save Keeper", "Warning Sounds", "Weather Impact":
		return true
	default:
		return modDiagnosticsSources[source]
	}
}

func runtimeModChangeAllowed(kind string) bool {
	switch kind {
	case "load", "unload", "activate", "deactivate", "enable", "disable", "config":
		return true
	}
	return false
}

func (s *runtimeModSnapshot) valid() bool {
	if s == nil || s.Version != runtimeChangesVersion || s.Sequence <= 0 || s.Sequence > maxRuntimeSequence ||
		!modDiagnosticsCounterBounded(s.Unknown) || !modDiagnosticsCounterBounded(s.Dropped) ||
		s.Mods == nil || len(s.Mods) > maxRuntimeModStatuses ||
		s.Changes == nil || len(s.Changes) > maxRuntimeModChanges {
		return false
	}
	seen := make(map[string]bool, len(s.Mods))
	for _, mod := range s.Mods {
		if !runtimeModSourceAllowed(mod.Source) || seen[mod.Source] ||
			mod.Active < 0 || mod.Active > 2 || mod.Enabled < 0 || mod.Enabled > 2 {
			return false
		}
		seen[mod.Source] = true
	}
	previousAgeMS := 0
	for _, change := range s.Changes {
		if !runtimeModSourceAllowed(change.Source) || !runtimeModChangeAllowed(change.Kind) ||
			change.AgeMS < previousAgeMS || change.AgeMS > maxRuntimeModAgeMS {
			return false
		}
		previousAgeMS = change.AgeMS
	}
	return true
}

// Keep presence separate from a snapshot to reject explicit null and repeated
// attachment fields. The request handler can then audit rejected evidence
// without recording any of its contents.
type runtimeModChangesField struct {
	value   *runtimeModSnapshot
	invalid bool
}

func (f runtimeModChangesField) IsZero() bool { return f.value == nil && !f.invalid }

func (f runtimeModChangesField) MarshalJSON() ([]byte, error) {
	return json.Marshal(f.value)
}

func (f *runtimeModChangesField) UnmarshalJSON(data []byte) error {
	if !f.IsZero() {
		f.value, f.invalid = nil, true
		return nil
	}
	f.value, _ = decodeRuntimeModSnapshot(data)
	f.invalid = f.value == nil
	return nil
}

func decodeRuntimeModSnapshot(data []byte) (*runtimeModSnapshot, error) {
	invalid := errors.New("the runtime mod snapshot does not match the supported format")
	if len(data) > maxRuntimeSnapshot {
		return nil, invalid
	}
	fields, ok := exactDiagnosticObject(data)
	if !ok || len(fields) != 6 {
		return nil, invalid
	}
	var s runtimeModSnapshot
	header := [...]struct {
		field string
		value *int
	}{
		{"version", &s.Version}, {"sequence", &s.Sequence},
		{"unknown", &s.Unknown}, {"dropped", &s.Dropped},
	}
	for _, entry := range header {
		number, err := runtimeModNumber(fields[entry.field])
		if err != nil {
			return nil, invalid
		}
		*entry.value = number
	}
	var mods, changes []json.RawMessage
	if json.Unmarshal(fields["mods"], &mods) != nil || mods == nil || len(mods) > maxRuntimeModStatuses ||
		json.Unmarshal(fields["changes"], &changes) != nil || changes == nil || len(changes) > maxRuntimeModChanges {
		return nil, invalid
	}
	s.Mods = make([]runtimeModStatus, 0, len(mods))
	for _, row := range mods {
		fields, ok := exactDiagnosticObject(row)
		if !ok || len(fields) != 3 {
			return nil, invalid
		}
		var status runtimeModStatus
		active, activeErr := runtimeModNumber(fields["active"])
		enabled, enabledErr := runtimeModNumber(fields["enabled"])
		if activeErr != nil || enabledErr != nil || json.Unmarshal(fields["source"], &status.Source) != nil {
			return nil, invalid
		}
		status.Active, status.Enabled = active, enabled
		s.Mods = append(s.Mods, status)
	}
	s.Changes = make([]runtimeModChange, 0, len(changes))
	for _, row := range changes {
		fields, ok := exactDiagnosticObject(row)
		if !ok || len(fields) != 3 {
			return nil, invalid
		}
		var change runtimeModChange
		age, ageErr := runtimeModNumber(fields["ageMs"])
		if ageErr != nil || json.Unmarshal(fields["source"], &change.Source) != nil ||
			json.Unmarshal(fields["kind"], &change.Kind) != nil {
			return nil, invalid
		}
		change.AgeMS = age
		s.Changes = append(s.Changes, change)
	}
	if !s.valid() {
		return nil, invalid
	}
	return &s, nil
}

func runtimeModNumber(raw json.RawMessage) (int, error) {
	number, err := strconv.ParseUint(string(raw), 10, 31)
	return int(number), err
}

// The normal report decoder preserves legacy field handling. When a new
// runtime attachment is present, require a single explicit consent field
// and a single canonical diagnostics object.
func validRuntimeChangesEnvelope(data []byte) bool {
	outer, ok := exactDiagnosticObject(data)
	if !ok || string(outer["consent"]) != "true" {
		return false
	}
	for key := range outer {
		switch key {
		case "id", "session", "server", "mod", "summary", "consent", "modDiagnostics", "gameplayContext":
		default:
			return false
		}
	}
	fields, ok := exactDiagnosticObject(outer["modDiagnostics"])
	if !ok || fields["runtimeChanges"] == nil {
		return false
	}
	for key := range fields {
		switch key {
		case "version", "loaded", "unknown", "dropped", "queueWatchdog", "queueEmpty", "miningTimeout", "sources", "runtimeChanges":
		default:
			return false
		}
	}
	return true
}
