package desktop

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"planetcrafter-player-sync/internal/assistant"
)

type assistantInventorySelection struct {
	ID            string `json:"id"`
	Revision      string `json:"revision"`
	OtherID       string `json:"other_id,omitempty"`
	OtherRevision string `json:"other_revision,omitempty"`
}

var assistantOpaquePackageID = regexp.MustCompile(`(?i)[0-9a-f]{32,}|[0-9]{15,}|^ps-[0-9a-f]{16,}$|^[0-9]+$`)

func (s assistantInventorySelection) valid() bool {
	if !modpackSHA256Pattern.MatchString(s.ID) || !modpackSHA256Pattern.MatchString(s.Revision) {
		return false
	}
	if s.OtherID == "" {
		return s.OtherRevision == ""
	}
	return s.OtherID != s.ID && modpackSHA256Pattern.MatchString(s.OtherID) &&
		modpackSHA256Pattern.MatchString(s.OtherRevision)
}

type assistantCloneView struct {
	Name     string `json:"name"`
	Manager  string `json:"manager"`
	Packages int    `json:"packages"`
}

type assistantCloneSource struct {
	form profileInventoryForm
	view assistantCloneView
}

func assistantInventoryRow(p profileInventoryProfile, ref string, selected bool) assistant.InventoryProfile {
	row := assistant.InventoryProfile{
		Ref: ref, Manager: p.Manager, Disposition: p.Source, Evidence: p.Evidence,
		Status: p.Status, Active: p.Active, PackageCount: len(p.Packages), Selected: selected,
	}
	seen := make(map[string]bool)
	for i, pkg := range p.Packages {
		if pkg.Status == "missing" && !pkg.Disabled {
			row.MissingSelections++
			row.PackageCount--
			continue
		}
		if pkg.Disabled {
			row.DisabledPackageCount++
		}
		if !selected {
			continue
		}
		id := assistantInventoryPackageID(pkg)
		if id == "" || seen[id] {
			id = fmt.Sprintf("package-%d", i+1)
			for alternate := 1; seen[id]; alternate++ {
				id = fmt.Sprintf("package-%d-%d", i+1, alternate)
			}
		}
		seen[id] = true
		if pkg.Disabled {
			row.DisabledPackages = append(row.DisabledPackages, id)
		} else {
			row.Packages = append(row.Packages, id)
		}
	}
	if selected {
		row.Packages = relevantAssistantPackages(row.Packages, "")
		row.DisabledPackages = relevantAssistantPackages(row.DisabledPackages, "")
		row.Cloneable = p.Cloneable
	}
	return row
}

func assistantInventoryPackageID(pkg profileInventoryPackage) string {
	for _, candidate := range []string{pkg.FileID, strings.TrimPrefix(pkg.ID, "dll:")} {
		if strings.ContainsAny(candidate, "/\\:@") {
			continue
		}
		// Manager records can use spaces or Unicode. Normalize the
		// identifier for comparison and keep an opaque alias for a
		// record with no safe portable identifier.
		var out strings.Builder
		var separator bool
		for _, r := range strings.ToLower(candidate) {
			if ('a' <= r && r <= 'z') || ('0' <= r && r <= '9') || r == '_' || r == '.' || r == '-' {
				if separator && out.Len() != 0 {
					out.WriteByte('-')
				}
				separator = false
				out.WriteByte(byte(r))
			} else {
				separator = true
			}
			if out.Len() >= 80 {
				break
			}
		}
		id := strings.Trim(out.String()[:min(out.Len(), 80)], "_.-")
		if assistantPackageID.MatchString(id) && !assistantOpaquePackageID.MatchString(id) {
			return id
		}
	}
	return ""
}

func assistantInventoryComparison(plan *packPlan, left, right assistant.InventoryProfile) *assistant.InventoryComparison {
	comparison := &assistant.InventoryComparison{Left: left.Ref, Right: right.Ref}
	if plan == nil {
		return comparison
	}
	add := func(id string, field *[]string) {
		normalized := assistantInventoryPackageID(profileInventoryPackage{FileID: id})
		if len(*field) < assistant.MaxEvidenceNames && normalized != "" && !slices.Contains(*field, normalized) {
			*field = append(*field, normalized)
		}
	}
	for _, entry := range plan.Entries {
		switch entry.Status {
		case "installed":
			if entry.SHA256 != "" && entry.SHA256 == entry.InstalledSHA256 {
				comparison.Matching++
				continue
			}
		case "missing":
			if entry.SHA256 != "" {
				comparison.Missing++
				add(entry.ID, &comparison.MissingIDs)
				continue
			}
		case "extra":
			if entry.InstalledSHA256 != "" {
				comparison.Extra++
				add(entry.ID, &comparison.ExtraIDs)
				continue
			}
		case "mismatch", "role-diff", "excluded-present", "host-only-present":
			if entry.SHA256 != "" && entry.InstalledSHA256 != "" {
				comparison.Different++
				add(entry.ID, &comparison.DifferentIDs)
				continue
			}
		case "excluded", "host-only":
			continue
		}
		comparison.Unresolved++
		add(entry.ID, &comparison.UnresolvedIDs)
	}
	comparison.Complete = comparison.Unresolved == 0 && left.Status == "ready" && right.Status == "ready"
	return comparison
}

// The model sees temporary references and scrubbed counts. Keep the revision
// and local source bindings for approval on the desktop.
func (a *App) reviewAssistantInventory(ctx context.Context, selection *assistantInventorySelection, e *assistant.Evidence) (map[string]assistantCloneSource, error) {
	catalog := a.assistantProfileInventory(ctx)
	e.InventoryCount = len(catalog.Profiles)
	e.Inventory = nil
	e.InventoryComparison = nil
	clones := make(map[string]assistantCloneSource)
	selected := make(map[string]bool, assistant.MaxSelectedProfiles)
	if selection != nil {
		form := profileInventoryForm{
			Action: "validate", ID: selection.ID, Revision: selection.Revision, LibraryRevision: catalog.LibraryRevision,
		}
		var comparison *packPlan
		var reviews []profileInventoryView
		if selection.OtherID == "" {
			result, err := a.assistantInventoryReview(ctx, form)
			if err != nil {
				return nil, err
			}
			reviews = []profileInventoryView{result}
		} else {
			form.Action, form.OtherID, form.OtherRevision = "compare", selection.OtherID, selection.OtherRevision
			result, left, right, err := a.assistantInventoryReviewPair(ctx, form)
			if err != nil {
				return nil, err
			}
			comparison, reviews = result.Plan, []profileInventoryView{left, right}
		}
		for _, result := range reviews {
			if len(result.Profiles) != 1 {
				return nil, errors.New("Profile Inventory returned incomplete source evidence. Refresh Inventory and try again.")
			}
			profile := result.Profiles[0]
			ref := fmt.Sprintf("source-%d", len(e.Inventory)+1)
			row := assistantInventoryRow(profile, ref, true)
			switch {
			case result.Plan == nil:
				row.Validation = "unavailable"
			case result.Plan.Ready:
				row.Validation = "ready"
			default:
				row.Validation = "issues"
			}
			row.Cloneable = row.Cloneable && catalog.LibraryRevision != ""
			e.Inventory = append(e.Inventory, row)
			selected[profile.ID] = true
			if row.Cloneable {
				clones[ref] = assistantCloneSource{
					form: profileInventoryForm{
						Action: "clone", ID: profile.ID, Revision: profile.Revision, LibraryRevision: catalog.LibraryRevision,
					},
					view: assistantCloneView{profile.Name, profile.Manager, len(profile.Packages)},
				}
			}
		}
		if len(reviews) == 2 {
			e.InventoryComparison = assistantInventoryComparison(comparison, e.Inventory[0], e.Inventory[1])
		}
	}
	for _, p := range catalog.Profiles {
		if len(e.Inventory) == assistant.MaxInventoryProfiles {
			break
		}
		if !selected[p.ID] {
			e.Inventory = append(e.Inventory, assistantInventoryRow(p, fmt.Sprintf("source-%d", len(e.Inventory)+1), false))
		}
	}
	return clones, nil
}

func (a *App) applyAssistantInventoryClone(j *assistantJob) (string, error) {
	form := j.proposal.clone.form
	form.Name = j.name
	result, err := a.assistantInventoryClone(j.ctx, form)
	if err != nil {
		return "", err
	}
	if result.Result != "" {
		return result.Result, nil
	}
	return "Saved an inactive ModPack copy. Validate its dependencies and launch before multiplayer.", nil
}
