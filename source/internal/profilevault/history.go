package profilevault

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	MaxHistoryEntries = 128
	MaxHistoryBytes   = 64 << 10
)

// History records differences observed between accepted manager snapshots.
// ObservedAt is the server receipt time. It cannot identify the time or actor
// responsible for an underlying local edit.
type History struct {
	Entries   []ManagerChange `json:"entries"`
	Discarded uint64          `json:"discarded"`
}

type ManagerChange struct {
	ObservedAt      int64        `json:"observedAt"`
	ProfileID       string       `json:"profileId"`
	Manager         string       `json:"manager"`
	ModID           string       `json:"modId"`
	Installed       *StateChange `json:"installed,omitempty"`
	ManagerEnabled  *StateChange `json:"managerEnabled,omitempty"`
	Version         *BuildChange `json:"version,omitempty"`
	SHA256          *BuildChange `json:"sha256,omitempty"`
	ManagerPackage  *BuildChange `json:"managerPackage,omitempty"`
	SettingsChanged bool         `json:"settingsChanged,omitempty"`
}

type StateChange struct {
	Before int `json:"before"`
	After  int `json:"after"`
}

type BuildChange struct {
	Before string `json:"before"`
	After  string `json:"after"`
}

// Append compares validated snapshots and preserves the most recent entries.
// It compares only profiles and mods with usable observation evidence. A
// previously unseen mod with affirmative installed evidence is an exception.
// Omitted mods and profiles can never produce removals.
func (h *History) Append(previous, current []byte, now time.Time) (uint64, error) {
	var before, after document
	if err := json.Unmarshal(previous, &before); err != nil {
		return 0, err
	}
	if err := json.Unmarshal(current, &after); err != nil {
		return 0, err
	}
	previousProfiles := make(map[string]profile, len(before.Profiles))
	for _, p := range before.Profiles {
		previousProfiles[p.ID] = p
	}
	var count uint64
	for _, p := range after.Profiles {
		old, exists := previousProfiles[p.ID]
		if !exists || p.Manager != old.Manager || p.Manager == "guest" || p.Manager == "temporary" ||
			p.Manager == "unknown" || p.ObservedAt < old.ObservedAt {
			continue
		}
		previousMods := make(map[string]mod, len(old.Mods))
		for _, m := range old.Mods {
			previousMods[m.ID] = m
		}
		for _, m := range p.Mods {
			prior, exists := previousMods[m.ID]
			if m.Installed == 0 || exists && (prior.Installed == 0 || m.ObservedAt < prior.ObservedAt) {
				continue
			}
			change := ManagerChange{ObservedAt: now.UnixMilli(), ProfileID: p.ID, Manager: p.Manager, ModID: m.ID}
			if !exists {
				if m.Installed != 2 {
					continue
				}
				change.Installed = &StateChange{Before: 0, After: m.Installed}
			} else {
				if prior.Installed != m.Installed {
					change.Installed = &StateChange{Before: prior.Installed, After: m.Installed}
				}
				if prior.ManagerEnabled != 0 && m.ManagerEnabled != 0 && prior.ManagerEnabled != m.ManagerEnabled {
					change.ManagerEnabled = &StateChange{Before: prior.ManagerEnabled, After: m.ManagerEnabled}
				}
				change.Version = changedBuild(prior.Version, m.Version)
				change.SHA256 = changedBuild(prior.SHA256, m.SHA256)
				change.ManagerPackage = changedBuild(prior.ManagerPackage, m.ManagerPackage)
				change.SettingsChanged = !sameSettings(prior.Settings, m.Settings)
			}
			if change.Installed == nil && change.ManagerEnabled == nil && change.Version == nil &&
				change.SHA256 == nil && change.ManagerPackage == nil && !change.SettingsChanged {
				continue
			}
			h.Entries = append(h.Entries, change)
			count++
		}
	}
	if excess := len(h.Entries) - MaxHistoryEntries; excess > 0 {
		h.trim(excess)
	}
	return count, nil
}

// Encode limits the plaintext history independently of the current snapshot.
func (h *History) Encode() ([]byte, error) {
	if h.Entries == nil {
		h.Entries = []ManagerChange{}
	}
	for {
		raw, err := json.Marshal(h)
		if err != nil || len(raw) <= MaxHistoryBytes {
			return raw, err
		}
		h.trim(1)
	}
}

func (h *History) trim(count int) {
	h.Discarded += uint64(count)
	next := copy(h.Entries, h.Entries[count:])
	clear(h.Entries[next:])
	h.Entries = h.Entries[:next]
}

func changedBuild(before, after string) *BuildChange {
	if before == "" || after == "" || before == after {
		return nil
	}
	return &BuildChange{Before: before, After: after}
}

func sameSettings(before, after []setting) bool {
	if len(before) != len(after) {
		return false
	}
	if len(before) == 0 {
		return true
	}
	prior := make(map[string]setting, len(before))
	for _, s := range before {
		prior[settingIdentity(s)] = s
	}
	for _, s := range after {
		p, exists := prior[settingIdentity(s)]
		if !exists || p.Type != s.Type || p.Value != s.Value {
			return false
		}
	}
	return true
}

func settingIdentity(s setting) string {
	return strings.ToLower(s.Section) + "\x00" + strings.ToLower(s.Key)
}
