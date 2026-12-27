package desktop

import (
	"context"
	"slices"
	"strings"

	"planetcrafter-player-sync/internal/liverepair"
)

type modManagerRepairPlan struct {
	kit      []liverepair.Build
	refused  map[string]string
	verified bool
}

// Preflight uses the managed package's already-verified metadata and then
// checks the exact enabled DLL in the staged profile. A claim from an archive
// manifest, an F7-disabled participant, or a filename does not prove a match.
func verifyModManagerRepairPlan(ctx context.Context, catalog *liverepair.Catalog, profile nativeProfile, selections []modManagerSelection, packages []modManagerPackageEvidence, stopped map[string]bool) modManagerRepairPlan {
	plan := modManagerRepairPlan{refused: make(map[string]string)}
	if catalog == nil || len(selections) != len(packages) {
		return plan
	}
	needed := make(map[string]bool)
	for _, rule := range catalog.Repairs {
		for _, required := range rule.Requires {
			needed[strings.ToLower(required.GUID)] = true
		}
	}
	root, err := openLocalInstallRoot(profile.Root)
	if err != nil {
		return plan
	}
	defer root.Close()
	plan.verified = true
	seen := make(map[string]bool)
	var total int64
	for i, item := range packages {
		if !selections[i].Enabled {
			continue
		}
		if item.unknown {
			plan.verified = false
		}
		for _, plugin := range item.pkg.Plugins {
			id := strings.ToLower(plugin.ID)
			if !needed[id] || stopped[id] {
				continue
			}
			first := !seen[id]
			seen[id] = true
			if item.unknown || !first {
				plan.refused[id] = "unknown-kit"
				plan.verified = false
				continue
			}
			digest := item.pkg.Files[plugin.File]
			if !runtimePluginPath(plugin.File) || !validLocalArchivePath(plugin.File) ||
				!modpackSHA256Pattern.MatchString(digest) {
				plan.refused[id] = "unknown-kit"
				plan.verified = false
				continue
			}
			limit := min(int64(addonDLLLimit), int64(sessionMaxBytes)-total)
			if ctx.Err() != nil || limit <= 0 {
				plan.kit = nil
				plan.verified = false
				return plan
			}
			data, err := sessionSourceFile(ctx, root, nil, plugin.File, limit)
			total += int64(len(data))
			if err != nil || len(data) == 0 || syncDigest(data) != digest {
				plan.refused[id] = "build-mismatch"
				plan.verified = false
				continue
			}
			plan.kit = append(plan.kit, liverepair.Build{GUID: id, Version: plugin.Version, SHA256: digest})
		}
	}
	plan.kit = slices.DeleteFunc(plan.kit, func(build liverepair.Build) bool { return plan.refused[build.GUID] != "" })
	return plan
}

func (p modManagerRepairPlan) view(catalog *liverepair.Catalog) map[string][]liveRepairRow {
	if catalog == nil {
		return nil
	}
	plans := make(map[string][]liveRepairRow)
	for _, role := range []string{"host", "guest", "solo"} {
		decisions := catalog.Match(p.kit, role)
		for _, rule := range catalog.Repairs {
			if rule.Revoked {
				continue
			}
			for _, build := range rule.Requires {
				reason := p.refused[strings.ToLower(build.GUID)]
				if reason == "" {
					continue
				}
				blocked := liverepair.Decision{ID: rule.ID, Revision: rule.Revision, State: "blocked", Reason: reason}
				if i := slices.IndexFunc(decisions, func(prev liverepair.Decision) bool { return prev.ID == rule.ID }); i >= 0 {
					decisions[i] = blocked
				} else {
					decisions = append(decisions, blocked)
				}
				break
			}
		}
		plans[role] = liveRepairRows(catalog, decisions, false)
	}
	return plans
}
