// Package assistant describes the evidence and proposals exchanged by the desktop
// and the inference service. It has no provider dependencies.
package assistant

const (
	Path                    = "/api/assistant"
	ActionCheckDependencies = "check_dependencies"
	ActionDraftProfile      = "draft_profile"
	ActionCloneProfile      = "clone_profile"
	MaxQuestionBytes        = 2000
	MaxAnswerBytes          = 8000
	MaxHistory              = 8
	MaxEvidenceNames        = 24
	MaxPackageIDs           = 256
	MaxInventoryProfiles    = 48
	MaxSelectedProfiles     = 2
	MaxDraftChanges         = 2 * MaxPackageIDs
	MaxRequestBytes         = 160 << 10
	MaxResponseBytes        = 96 << 10
)

type Message struct {
	Role string `json:"role"`
	Text string `json:"text"`
}

type Evidence struct {
	Kind                  string               `json:"kind,omitempty"`
	Manager               string               `json:"manager,omitempty"`
	Expected              int                  `json:"expected,omitempty"`
	Loaded                int                  `json:"loaded,omitempty"`
	Missing               []string             `json:"missing,omitempty"`
	Extra                 []string             `json:"extra,omitempty"`
	Companions            []string             `json:"companions,omitempty"`
	Packages              []string             `json:"packages,omitempty"`
	PackageCount          int                  `json:"package_count,omitempty"`
	AvailablePackages     []string             `json:"available_packages,omitempty"`
	AvailablePackageCount int                  `json:"available_package_count,omitempty"`
	DependencyState       string               `json:"dependency_state,omitempty"`
	ErrorClass            string               `json:"error_class,omitempty"`
	Inventory             []InventoryProfile   `json:"inventory,omitempty"`
	InventoryCount        int                  `json:"inventory_count,omitempty"`
	InventoryComparison   *InventoryComparison `json:"inventory_comparison,omitempty"`
}

type Request struct {
	Question string    `json:"question"`
	History  []Message `json:"history,omitempty"`
	Evidence Evidence  `json:"evidence,omitempty"`
}

type Response struct {
	Answer string   `json:"answer"`
	Action string   `json:"action,omitempty"`
	Tools  []string `json:"tools,omitempty"`
	Draft  *Draft   `json:"draft,omitempty"`
	Clone  *Clone   `json:"clone,omitempty"`
}

type Draft struct {
	Include []string `json:"include,omitempty"`
	Exclude []string `json:"exclude,omitempty"`
}

// InventoryProfile contains only the assistant's opaque source reference,
// summary, and package IDs approved for the current request.
type InventoryProfile struct {
	Ref                  string   `json:"ref"`
	Manager              string   `json:"manager,omitempty"`
	Disposition          string   `json:"disposition"`
	Status               string   `json:"status"`
	Evidence             string   `json:"evidence"`
	Active               bool     `json:"active"`
	PackageCount         int      `json:"package_count"`
	MissingSelections    int      `json:"missing_selections,omitempty"`
	Selected             bool     `json:"selected"`
	Packages             []string `json:"packages,omitempty"`
	DisabledPackageCount int      `json:"disabled_package_count,omitempty"`
	DisabledPackages     []string `json:"disabled_packages,omitempty"`
	Validation           string   `json:"validation,omitempty"`
	Cloneable            bool     `json:"cloneable"`
}

// InventoryComparison is a comparison already performed by the desktop.
// Missing identifies IDs in the left reference that the right reference lacks.
// Extra identifies IDs present only in the right reference.
// No local resolution path or hash is required by the service.
type InventoryComparison struct {
	Left          string   `json:"left"`
	Right         string   `json:"right"`
	Matching      int      `json:"matching"`
	Missing       int      `json:"missing"`
	Extra         int      `json:"extra"`
	Different     int      `json:"different"`
	Unresolved    int      `json:"unresolved"`
	MissingIDs    []string `json:"missing_ids,omitempty"`
	ExtraIDs      []string `json:"extra_ids,omitempty"`
	DifferentIDs  []string `json:"different_ids,omitempty"`
	UnresolvedIDs []string `json:"unresolved_ids,omitempty"`
	Complete      bool     `json:"complete"`
}

type Clone struct {
	Ref string `json:"ref"`
}
