package service

import (
	"context"
	"regexp"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"

	"planetcrafter-player-sync/internal/assistant"
)

const (
	toolListSources    = "list_inventory_sources"
	toolInspectSource  = "inspect_inventory_source"
	toolCompareSources = "compare_inventory_sources"
	toolValidateSource = "validate_inventory_source"
	toolCloneSource    = "propose_inventory_clone"
)

var (
	assistantSourceRef = regexp.MustCompile(`^source-[1-9][0-9]{0,8}$`)
	assistantSourceID  = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,79}$`)
)

func validAssistantInventory(e assistant.Evidence) bool {
	if len(e.Inventory) > assistant.MaxInventoryProfiles || e.InventoryCount < 0 ||
		(e.InventoryCount != 0 && e.InventoryCount < len(e.Inventory)) {
		return false
	}
	refs := make(map[string]bool, len(e.Inventory))
	selections := 0
	for _, profile := range e.Inventory {
		if _, seen := refs[profile.Ref]; seen || !assistantSourceRef.MatchString(profile.Ref) ||
			(profile.Manager != "" && !assistantStage.MatchString(profile.Manager)) ||
			profile.DisabledPackageCount < len(profile.DisabledPackages) ||
			profile.DisabledPackageCount > profile.PackageCount ||
			profile.PackageCount-profile.DisabledPackageCount < len(profile.Packages) ||
			len(profile.Packages) > assistant.MaxPackageIDs || len(profile.DisabledPackages) > assistant.MaxPackageIDs ||
			profile.MissingSelections < 0 || profile.MissingSelections > 4096-profile.PackageCount ||
			(profile.MissingSelections > 0 && (profile.Cloneable || profile.Status == "ready")) ||
			profile.PackageCount > 4096 {
			return false
		}
		switch profile.Disposition {
		case "saved", "r2modman", "thunderstore", "vortex", "managed":
		default:
			return false
		}
		switch profile.Evidence {
		case "saved", "staged", "deployed", "manager":
		default:
			return false
		}
		switch profile.Status {
		case "ready", "unverified", "incomplete":
		default:
			return false
		}
		if profile.Selected {
			selections++
			switch profile.Validation {
			case "", "ready", "issues", "unavailable":
			default:
				return false
			}
			if !validInventoryIDs(profile.Packages) || !validInventoryIDs(profile.DisabledPackages) {
				return false
			}
		} else if len(profile.Packages) != 0 || len(profile.DisabledPackages) != 0 || profile.Validation != "" {
			return false
		}
		refs[profile.Ref] = profile.Selected
	}
	if selections > assistant.MaxSelectedProfiles {
		return false
	}
	c := e.InventoryComparison
	if c == nil {
		return true
	}
	if c.Left == c.Right || !refs[c.Left] || !refs[c.Right] {
		return false
	}
	for _, row := range []struct {
		count int
		ids   []string
	}{
		{c.Matching, nil}, {c.Missing, c.MissingIDs}, {c.Extra, c.ExtraIDs},
		{c.Different, c.DifferentIDs}, {c.Unresolved, c.UnresolvedIDs},
	} {
		if row.count < len(row.ids) || row.count > 4096 ||
			len(row.ids) > assistant.MaxPackageIDs || !validInventoryIDs(row.ids) {
			return false
		}
	}
	return true
}

func validInventoryIDs(ids []string) bool {
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !assistantSourceID.MatchString(id) || seen[strings.ToLower(id)] {
			return false
		}
		seen[strings.ToLower(id)] = true
	}
	return true
}

type assistantSourceArg struct {
	Ref string `json:"ref" jsonschema:"description=Exact opaque reference from list_inventory_sources,required"`
}

func inventorySource(e assistant.Evidence, ref string) (assistant.InventoryProfile, string) {
	for _, p := range e.Inventory {
		if p.Ref == ref {
			if p.Selected {
				return p, ""
			}
			return p, "This source is listed. Select it in the Inventory view before requesting details."
		}
	}
	return assistant.InventoryProfile{}, "This source reference is absent from the current inventory snapshot."
}

func inventorySourcePage(e assistant.Evidence, disposition string, offset int) map[string]any {
	summary := make([]assistant.InventoryProfile, 0, len(e.Inventory))
	for _, p := range e.Inventory {
		if disposition != "" && !strings.EqualFold(p.Disposition, disposition) {
			continue
		}
		p.Packages = nil
		p.DisabledPackages = nil
		p.Validation = ""
		summary = append(summary, p)
	}
	const pageSize = 16
	offset = min(max(0, offset), len(summary))
	end := min(offset+pageSize, len(summary))
	out := map[string]any{
		"sources": summary[offset:end], "matches": len(summary),
		"captured": len(e.Inventory), "total": max(e.InventoryCount, len(e.Inventory)),
	}
	if end < len(summary) {
		out["next_offset"] = end
	}
	return out
}

func assistantCompareSources(e assistant.Evidence, left, right assistant.InventoryProfile) map[string]any {
	if c := e.InventoryComparison; c != nil {
		comparison := *c
		if comparison.Left == right.Ref && comparison.Right == left.Ref {
			comparison.Left, comparison.Right = comparison.Right, comparison.Left
			comparison.Missing, comparison.Extra = comparison.Extra, comparison.Missing
			comparison.MissingIDs, comparison.ExtraIDs = comparison.ExtraIDs, comparison.MissingIDs
		}
		if comparison.Left == left.Ref && comparison.Right == right.Ref {
			comparison.MissingIDs = inventoryExamples(comparison.MissingIDs)
			comparison.ExtraIDs = inventoryExamples(comparison.ExtraIDs)
			comparison.DifferentIDs = inventoryExamples(comparison.DifferentIDs)
			comparison.UnresolvedIDs = inventoryExamples(comparison.UnresolvedIDs)
			return map[string]any{
				"basis": "cached_local_file_comparison", "comparison": comparison,
				"scope": "This compares local profile files. The cached result does not establish publisher integrity or successful runtime loading. Lists show up to 24 examples.",
			}
		}
	}
	difference := func(a, b []string) (int, []string) {
		ids := make(map[string]bool, len(b))
		for _, id := range b {
			ids[strings.ToLower(id)] = true
		}
		var only []string
		for _, id := range a {
			if !ids[strings.ToLower(id)] {
				only = append(only, id)
			}
		}
		return len(only), inventoryExamples(only)
	}
	leftCount, leftOnly := difference(left.Packages, right.Packages)
	rightCount, rightOnly := difference(right.Packages, left.Packages)
	return map[string]any{
		"basis": "captured_package_ids_only", "build_comparison_available": false, "left": left.Ref, "right": right.Ref,
		"left_partial":       len(left.Packages) < left.PackageCount-left.DisabledPackageCount,
		"right_partial":      len(right.Packages) < right.PackageCount-right.DisabledPackageCount,
		"observed_shared":    len(left.Packages) - leftCount,
		"left_only_observed": leftCount, "left_only_examples": leftOnly,
		"right_only_observed": rightCount, "right_only_examples": rightOnly,
		"scope": "No cached file comparison is available for this pair. This compares enabled IDs. Shared package IDs do not confirm matching builds. An ID absent from a partial capture might still be present in the profile.",
	}
}

func inventoryExamples(ids []string) []string {
	return ids[:min(len(ids), assistant.MaxEvidenceNames)]
}

func (r *assistantRunner) makeInventoryTools(e assistant.Evidence, turn *assistantTurn) ([]tool.BaseTool, error) {
	list, err := utils.InferTool(toolListSources,
		"List cached profiles across managers. Selected means chosen for discussion. Only active=true identifies an active profile. Missing selections are unavailable requests excluded from installed and enabled counts. References are valid for this request. Use next_offset to see more.",
		func(_ context.Context, args struct {
			Disposition string `json:"disposition,omitempty" jsonschema:"description=Optional saved r2modman thunderstore vortex or managed filter"`
			Offset      int    `json:"offset,omitempty" jsonschema:"description=Optional next_offset from a previous page"`
		}) (map[string]any, error) {
			return inventorySourcePage(e, args.Disposition, args.Offset), nil
		})
	if err != nil {
		return nil, err
	}
	inspect, err := utils.InferTool(toolInspectSource,
		"Inspect package IDs for a user-selected cached source. Filter by case-insensitive substring or page using next_offset.",
		func(_ context.Context, args struct {
			Ref    string `json:"ref" jsonschema:"description=Exact opaque reference from list_inventory_sources,required"`
			Query  string `json:"query,omitempty" jsonschema:"description=Optional package ID substring"`
			Offset int    `json:"offset,omitempty" jsonschema:"description=Optional next_offset from a previous page"`
		}) (map[string]any, error) {
			p, reason := inventorySource(e, args.Ref)
			if reason != "" {
				r.rejectTool(toolInspectSource, "source_missing_or_unselected")
				return map[string]any{"status": "unavailable", "detail": reason}, nil
			}
			enabled := assistantPage(p.Packages, p.PackageCount-p.DisabledPackageCount, args.Query, args.Offset)
			disabled := assistantPage(p.DisabledPackages, p.DisabledPackageCount, args.Query, args.Offset)
			p.Packages = nil
			p.DisabledPackages = nil
			return map[string]any{"profile": p, "enabled_packages": enabled, "disabled_packages": disabled}, nil
		})
	if err != nil {
		return nil, err
	}
	compare, err := utils.InferTool(toolCompareSources,
		"Compare two selected sources using cached file-level results when available, with matching IDs and build differences distinguished.",
		func(_ context.Context, args struct {
			Left  string `json:"left" jsonschema:"description=Exact first selected opaque source reference,required"`
			Right string `json:"right" jsonschema:"description=Exact second selected opaque source reference,required"`
		}) (map[string]any, error) {
			if args.Left == args.Right {
				r.rejectTool(toolCompareSources, "same_source")
				return map[string]any{"status": "unavailable", "detail": "Choose two distinct sources to compare."}, nil
			}
			left, lreason := inventorySource(e, args.Left)
			right, rreason := inventorySource(e, args.Right)
			if lreason != "" || rreason != "" {
				r.rejectTool(toolCompareSources, "source_missing_or_unselected")
				return map[string]any{"status": "unavailable", "detail": "Select both sources from the current Inventory view before comparing them."}, nil
			}
			return assistantCompareSources(e, left, right), nil
		})
	if err != nil {
		return nil, err
	}
	validate, err := utils.InferTool(toolValidateSource,
		"Read the cached local validation outcome for a selected source. This tool cannot run the game or download files.",
		func(_ context.Context, args assistantSourceArg) (map[string]any, error) {
			p, reason := inventorySource(e, args.Ref)
			if reason != "" {
				r.rejectTool(toolValidateSource, "source_missing_or_unselected")
				return map[string]any{"status": "unavailable", "detail": reason}, nil
			}
			status := p.Validation
			if status == "" {
				status = "unavailable"
			}
			return map[string]any{
				"ref": p.Ref, "status": status, "inventory_status": p.Status, "evidence": p.Evidence,
				"package_count": p.PackageCount, "captured_packages": len(p.Packages) + len(p.DisabledPackages),
				"scope": "Cached local validation covers the selected source. Publisher authenticity and successful runtime loading require separate verification.",
			}, nil
		})
	if err != nil {
		return nil, err
	}
	clone, err := utils.InferTool(toolCloneSource,
		"Propose a new inactive saved copy of a user-selected cloneable source. The player names and confirms the copy locally.",
		func(_ context.Context, args assistantSourceArg) (string, error) {
			p, reason := inventorySource(e, args.Ref)
			if reason != "" {
				r.rejectTool(toolCloneSource, "source_missing_or_unselected")
				return reason, nil
			}
			if !p.Cloneable {
				r.rejectTool(toolCloneSource, "source_not_cloneable")
				return "This selected source is not currently marked cloneable. Check its cached validation or select a verified source.", nil
			}
			return turn.proposed(assistant.Response{Action: assistant.ActionCloneProfile,
				Clone: &assistant.Clone{Ref: p.Ref}}), nil
		})
	if err != nil {
		return nil, err
	}
	return []tool.BaseTool{list, inspect, compare, validate, clone}, nil
}

// Keep the runtime choice list usable by the status sampler even when only
// baseline desktop evidence exists.
const assistantInventoryToolCount = 5
