package desktop

// Manager requests identify the selected installation by its server revision.
// Paths and package storage keys are resolved by the monitor.
type managerRequest struct {
	Action   string `json:"action"`
	Revision string `json:"revision"`
	ID       string `json:"id"`
	Value    string `json:"value"`
	Digest   string `json:"digest"`
	Archive  []byte `json:"-"`
}

type managerView struct {
	Name        string           `json:"name"`
	Revision    string           `json:"revision"`
	Prepared    bool             `json:"prepared"`
	Busy        bool             `json:"busy"`
	CanPlay     bool             `json:"can_play"`
	Message     string           `json:"message"`
	Packages    []managerPackage `json:"packages"`
	Settings    []managerSetting `json:"settings"`
	Warnings    []string         `json:"warnings"`
	Review      *managerReview   `json:"review,omitempty"`
	LiveRepairs liveRepairView   `json:"liveRepairs"`
}

type managerPackage struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Version   string   `json:"version,omitempty"`
	Files     []string `json:"files"`
	Enabled   bool     `json:"enabled"`
	Protected bool     `json:"protected"`
	Reason    string   `json:"reason,omitempty"`
}

type managerReview struct {
	ExcludedLocalSettings []string `json:"excluded_local_settings,omitempty"`
	Version               string   `json:"version,omitempty"`
	Dependencies          []string `json:"dependencies,omitempty"`
	PackageSHA256         string   `json:"package_sha256,omitempty"`
	Name                  string   `json:"name"`
	Digest                string   `json:"digest"`
	Files                 []string `json:"files"`
}

type managerSetting struct {
	ID          string   `json:"id"`
	Mod         string   `json:"mod"`
	Section     string   `json:"section"`
	Key         string   `json:"key"`
	Value       string   `json:"value"`
	Kind        string   `json:"kind"`     // bool, number, choice, text
	Category    string   `json:"category"` // setting, binding, guard
	Description string   `json:"description,omitempty"`
	Options     []string `json:"options,omitempty"`
	Min         string   `json:"min,omitempty"`
	Max         string   `json:"max,omitempty"`
	ReadOnly    bool     `json:"read_only,omitempty"`
	Status      string   `json:"status,omitempty"` // conflict, review, guarded
	Reason      string   `json:"reason,omitempty"`
	GUID        string   `json:"-"`
	Version     string   `json:"-"`
	ValueType   string   `json:"-"`
}
