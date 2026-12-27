package desktop

import (
	"cmp"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/profilevault"
)

const (
	vaultUnknown = 0
	vaultNo      = 1
	vaultYes     = 2
)

type vaultDocument struct {
	Schema        int            `json:"schema"`
	SupportAccess bool           `json:"supportAccess"`
	Profiles      []vaultProfile `json:"profiles"`
}

type vaultProfile struct {
	ID           string     `json:"id"`
	Manager      string     `json:"manager"`
	ObservedAt   int64      `json:"observedAt"`
	LastPlayedAt int64      `json:"lastPlayedAt,omitempty"`
	Mods         []vaultMod `json:"mods"`

	filesComplete    bool
	packagesComplete bool
	settingsComplete bool
	settingsByID     map[string][]vaultSetting
	runtimeSession   string
	runtimeSequence  int
}

type vaultMod struct {
	ID             string          `json:"id"`
	Version        string          `json:"version,omitempty"`
	SHA256         string          `json:"sha256,omitempty"`
	Package        bool            `json:"package,omitempty"`
	ManagerPackage string          `json:"managerPackage,omitempty"`
	Installed      int             `json:"installed"`
	ManagerEnabled int             `json:"managerEnabled"`
	Loaded         int             `json:"loaded"`
	Active         int             `json:"active"`
	Enabled        int             `json:"enabled"`
	ObservedAt     int64           `json:"observedAt"`
	LastUsedAt     int64           `json:"lastUsedAt,omitempty"`
	Reason         string          `json:"reason"`
	ReasonSource   string          `json:"reasonSource"`
	Settings       []vaultSetting  `json:"settings"`
	LastUsed       *vaultUsedState `json:"lastUsed,omitempty"`

	runtimeObserved bool
}

type vaultUsedState struct {
	At       int64          `json:"at"`
	Version  string         `json:"version,omitempty"`
	SHA256   string         `json:"sha256,omitempty"`
	Active   int            `json:"active"`
	Enabled  int            `json:"enabled"`
	Settings []vaultSetting `json:"settings"`
}

type vaultSetting struct {
	Section string `json:"section"`
	Key     string `json:"key"`
	Type    string `json:"type"`
	Value   string `json:"value"`
}

func (d vaultDocument) valid(_ time.Time) bool {
	data, err := json.Marshal(d)
	return err == nil && profilevault.Validate(data) == nil
}

func newVaultMod(id string, now time.Time) vaultMod {
	return vaultMod{ID: id, ObservedAt: now.UnixMilli(), Reason: "unknown", ReasonSource: "unknown", Settings: []vaultSetting{}}
}

func mergeVaultProfile(previous, observed vaultProfile) vaultProfile {
	if previous.ID != observed.ID || previous.Manager != observed.Manager {
		return observed
	}
	if observed.ObservedAt < previous.ObservedAt {
		return previous
	}
	merged := observed
	staleRuntime := observed.runtimeSession != "" && observed.runtimeSession == previous.runtimeSession &&
		observed.runtimeSequence <= previous.runtimeSequence
	if staleRuntime || observed.runtimeSession == "" {
		merged.runtimeSession, merged.runtimeSequence = previous.runtimeSession, previous.runtimeSequence
	}
	merged.LastPlayedAt = max(previous.LastPlayedAt, observed.LastPlayedAt)
	merged.Mods = make([]vaultMod, 0, max(len(previous.Mods), len(observed.Mods)))
	old := make(map[string]vaultMod, len(previous.Mods))
	for _, mod := range previous.Mods {
		old[mod.ID] = mod
	}
	packages := make(map[string]vaultMod)
	for _, mod := range observed.Mods {
		if mod.Package {
			packages[mod.ID] = mod
		}
	}
	for _, mod := range observed.Mods {
		if staleRuntime {
			mod.runtimeObserved = false
			mod.Loaded, mod.Active, mod.Enabled = vaultUnknown, vaultUnknown, vaultUnknown
			mod.LastUsedAt, mod.LastUsed = 0, nil
			mod.Reason, mod.ReasonSource = "unknown", "unknown"
		}
		if prior, exists := old[mod.ID]; exists {
			mod = mergeVaultMod(prior, mod, observed, packages)
			delete(old, mod.ID)
		}
		merged.Mods = append(merged.Mods, mod)
	}
	var historical []vaultMod
	for _, mod := range old {
		complete := observed.filesComplete
		if mod.Package {
			complete = observed.packagesComplete
		}
		if complete {
			mod.Installed, mod.ObservedAt = vaultNo, observed.ObservedAt
		}
		if !mod.Package {
			if settings := observed.settingsByID[mod.ID]; settings != nil {
				if observed.settingsComplete {
					mod.Settings = settings
				} else {
					mod.Settings = mergeVaultSettings(mod.Settings, settings)
				}
			} else if observed.settingsComplete {
				mod.Settings = []vaultSetting{}
			}
		}
		mod = mergeVaultPackageSelection(mod, observed, packages)
		historical = append(historical, mod)
	}
	// Current data takes precedence if older uninstalled rows have filled
	// the stored roster. Keep the most recently used historical rows first.
	slices.SortFunc(historical, func(a, b vaultMod) int {
		return cmp.Or(cmp.Compare(b.LastUsedAt, a.LastUsedAt), cmp.Compare(b.ObservedAt, a.ObservedAt), cmp.Compare(a.ID, b.ID))
	})
	for _, mod := range historical {
		if len(merged.Mods) >= profilevault.MaxModsPerProfile {
			break
		}
		merged.Mods = append(merged.Mods, mod)
	}
	boundVaultSettings(merged.Mods)
	slices.SortFunc(merged.Mods, func(a, b vaultMod) int { return cmp.Compare(a.ID, b.ID) })
	return merged
}

func mergeVaultMod(prior, mod vaultMod, profile vaultProfile, packages map[string]vaultMod) vaultMod {
	if mod.Installed == vaultUnknown {
		mod.Installed = prior.Installed
	}
	if mod.Version == "" {
		mod.Version = prior.Version
	}
	if mod.SHA256 == "" && mod.Version == prior.Version {
		mod.SHA256 = prior.SHA256
	}
	if mod.ManagerPackage == "" {
		mod.ManagerPackage = prior.ManagerPackage
	}
	if mod.ManagerEnabled == vaultUnknown && !profile.packagesComplete {
		mod.ManagerEnabled = prior.ManagerEnabled
	}
	mod = mergeVaultPackageSelection(mod, profile, packages)
	if !mod.runtimeObserved {
		mod.Loaded, mod.Active, mod.Enabled = prior.Loaded, prior.Active, prior.Enabled
	}
	if !profile.settingsComplete && mod.Version == prior.Version && mod.SHA256 == prior.SHA256 {
		mod.Settings = mergeVaultSettings(prior.Settings, mod.Settings)
	}
	if prior.LastUsedAt > mod.LastUsedAt {
		mod.LastUsedAt, mod.LastUsed = prior.LastUsedAt, prior.LastUsed
	} else if !profile.settingsComplete && prior.LastUsed != nil && mod.LastUsed != nil &&
		prior.LastUsed.Version == mod.LastUsed.Version && prior.LastUsed.SHA256 == mod.LastUsed.SHA256 {
		used := *mod.LastUsed
		used.Settings = mergeVaultSettings(prior.LastUsed.Settings, used.Settings)
		mod.LastUsed = &used
	}
	if mod.Reason == "unknown" && prior.Reason != "unknown" && mod.vaultDisabled() &&
		mod.Version == prior.Version && mod.SHA256 == prior.SHA256 {
		mod.Reason, mod.ReasonSource = prior.Reason, prior.ReasonSource
	}
	return mod
}

func mergeVaultPackageSelection(mod vaultMod, profile vaultProfile, packages map[string]vaultMod) vaultMod {
	if mod.Package {
		if _, present := packages[mod.ID]; !present && profile.packagesComplete {
			mod.ManagerEnabled = vaultUnknown
		}
	} else if mod.ManagerPackage != "" {
		if owner, present := packages[mod.ManagerPackage]; present {
			mod.ManagerEnabled = owner.ManagerEnabled
		} else if profile.packagesComplete {
			mod.ManagerEnabled = vaultUnknown
		}
	}
	if !mod.vaultDisabled() {
		mod.Reason, mod.ReasonSource = "unknown", "unknown"
	}
	return mod
}

func (m vaultMod) vaultDisabled() bool {
	return m.ManagerEnabled == vaultNo || m.Active == vaultNo || m.Enabled == vaultNo
}

func annotateVaultMod(profile *vaultProfile, id, reason string) bool {
	switch reason {
	case "unknown", "player", "preference", "error":
	default:
		return false
	}
	for i, mod := range profile.Mods {
		if mod.ID != id || (!mod.vaultDisabled() && reason != "unknown") {
			continue
		}
		profile.Mods = slices.Clone(profile.Mods)
		source := "manual"
		if reason == "unknown" {
			source = "unknown"
		}
		profile.Mods[i].Reason, profile.Mods[i].ReasonSource = reason, source
		return true
	}
	return false
}

func mergeVaultSettings(prior, current []vaultSetting) []vaultSetting {
	result := make([]vaultSetting, 0, len(prior)+len(current))
	index := make(map[[2]string]int, len(prior))
	for _, values := range [][]vaultSetting{prior, current} {
		for _, value := range values {
			key := [2]string{strings.ToLower(value.Section), strings.ToLower(value.Key)}
			if i, exists := index[key]; exists {
				result[i] = value
			} else {
				index[key] = len(result)
				result = append(result, value)
			}
		}
	}
	sortVaultSettings(result)
	return result
}

func sortVaultSettings(values []vaultSetting) {
	slices.SortFunc(values, func(a, b vaultSetting) int {
		return cmp.Or(cmp.Compare(a.Section, b.Section), cmp.Compare(a.Key, b.Key))
	})
}

func boundVaultSettings(mods []vaultMod) (omitted int) {
	current, lastUsed := profilevault.MaxSettingsPerProfile, profilevault.MaxSettingsPerProfile
	for i := range mods {
		mod := &mods[i]
		keep := min(len(mod.Settings), current)
		omitted += len(mod.Settings) - keep
		mod.Settings = mod.Settings[:keep:keep]
		current -= keep
		if mod.LastUsed != nil {
			used := *mod.LastUsed
			keep := min(len(used.Settings), lastUsed)
			omitted += len(used.Settings) - keep
			used.Settings = used.Settings[:keep:keep]
			lastUsed -= keep
			mod.LastUsed = &used
		}
	}
	return omitted
}
