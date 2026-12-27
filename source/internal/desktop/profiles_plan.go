package desktop

import (
	"fmt"
	"sort"
	"strings"
)

type packPlanEntry struct {
	modpackEntry
	Role          string `json:"role"`
	InstalledRole string `json:"installed_role"`
	InstalledID   string `json:"installed_id,omitempty"`
	SourceRef     string `json:"source_ref,omitempty"`
	Label         string `json:"label,omitempty"`
}

type packPlan struct {
	Entries  []packPlanEntry `json:"entries"`
	Warnings []string        `json:"warnings"`
	Ready    bool            `json:"ready"`
	Manager  string          `json:"manager"`
}

// Scan the same deployed DLLs as the share-code workflow. Retain unknown
// checksums for comparison so an unreadable copy is never treated as missing.
func inventoryPackItems(root string) ([]packItem, []string, error) {
	inventory, err := scanModpack(root, nil)
	if err != nil {
		return nil, nil, err
	}
	return inventoryPackRows(inventory), inventory.warnings, nil
}

func inventoryPackRows(inventory modpackInventory) []packItem {
	items := make([]packItem, 0, len(inventory.files))
	for _, id := range sortedModpackIDs(inventory.files) {
		item := packItem{ID: id, SHA256: inventory.files[id].digest}
		if release, ok := findModpackRelease(id, item.SHA256); ok {
			item.Version = release.version
		}
		items = append(items, item)
	}
	return items
}

func buildPackPlan(target, actual []packItem, manager string, bindings bindingView) packPlan {
	return makePackPlan(target, actual, manager, bindings, false)
}

func buildGuestPackPlan(target, actual []packItem, manager string, bindings bindingView) packPlan {
	return makePackPlan(target, actual, manager, bindings, true)
}

func packItemEnabled(item packItem, guest bool) bool {
	return item.Role != "excluded" && !(guest && item.Role == "host-only")
}

func packItemsByID(items []packItem) map[string]packItem {
	byID := make(map[string]packItem, len(items))
	for _, item := range items {
		byID[item.ID] = item
	}
	return byID
}

func packItemUnmapped(item packItem) bool {
	return item.SourceRef != "" && item.SHA256 == ""
}

// Preserve exact DLL identities when possible. Saved profiles can also match
// by source when one side has yet to choose a build. Deployed DLLs carry no
// source references, so a source-only row cannot stand in for a local match.
func pairPackItems(wanted, installed map[string]packItem) (map[string]packItem, map[string]bool) {
	pairs := make(map[string]packItem, len(wanted))
	used := make(map[string]bool, len(installed))
	bySource := make(map[string]packItem)
	for id, item := range installed {
		if _, exact := wanted[id]; exact {
			pairs[id], used[id] = item, true
		} else if item.SourceRef != "" {
			if sourceID, _, err := canonicalPackSource(item.SourceRef); err == nil {
				bySource[sourceID] = item
			}
		}
	}
	for id, item := range wanted {
		if _, exact := pairs[id]; exact || item.SourceRef == "" {
			continue
		}
		sourceID, _, err := canonicalPackSource(item.SourceRef)
		if err != nil {
			continue
		}
		if compared, sameSource := bySource[sourceID]; sameSource && !used[compared.ID] {
			pairs[id], used[compared.ID] = compared, true
		}
	}
	return pairs, used
}

func packComparisonStatus(wanted, installed packItem, guest bool) string {
	if wanted.ID == "" {
		return "extra"
	}
	if installed.ID != "" && installed.SHA256 == "" && !packItemUnmapped(installed) {
		return "ambiguous"
	}
	if !packItemEnabled(wanted, guest) {
		if installed.ID != "" && packItemEnabled(installed, guest) {
			if wanted.Role == "host-only" {
				return "host-only-present"
			}
			return "excluded-present"
		}
		if installed.Role != "" && wanted.Role != installed.Role {
			return "role-diff"
		}
		return wanted.Role
	}
	if packItemUnmapped(wanted) || packItemUnmapped(installed) {
		return "unmapped"
	}
	if installed.ID == "" {
		return "missing"
	}
	if wanted.ID != installed.ID || wanted.SHA256 != installed.SHA256 {
		return "mismatch"
	}
	if installed.Role != "" && wanted.Role != installed.Role {
		return "role-diff"
	}
	return "installed"
}

func makePackPlan(target, actual []packItem, manager string, bindings bindingView, guest bool) packPlan {
	wanted, installed := packItemsByID(target), packItemsByID(actual)
	pairs, used := pairPackItems(wanted, installed)
	ids := make([]string, 0, len(wanted)+len(installed))
	for id := range wanted {
		ids = append(ids, id)
	}
	for id := range installed {
		if !used[id] {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	plan := packPlan{Entries: make([]packPlanEntry, 0, len(ids)), Warnings: []string{}, Ready: true, Manager: manager}
	candidates := modpackPlan{}
	var releaseRows []int
	var unmapped, optionalUnmapped int
	var checkArchitectVersions bool
	for _, id := range ids {
		desired, deployed := wanted[id], pairs[id]
		if desired.ID == "" {
			deployed = installed[id]
		}
		if guest && desired.Role == "required" && approvedViewer(id, desired.SHA256) {
			desired.Role = "optional"
		}
		if guest && deployed.Role == "required" && approvedViewer(deployed.ID, deployed.SHA256) {
			deployed.Role = "optional"
		}
		version := desired.Version
		if release, ok := findModpackRelease(id, desired.SHA256); ok {
			version = release.version
		}
		row := packPlanEntry{
			modpackEntry: modpackEntry{
				ID: id, Version: version, SHA256: desired.SHA256,
				InstalledSHA256: deployed.SHA256, Source: "manual",
				Status: packComparisonStatus(desired, deployed, guest),
			},
			Role: desired.Role, InstalledRole: deployed.Role,
			SourceRef: desired.SourceRef, Label: desired.Label,
		}
		if deployed.ID != "" && deployed.ID != id {
			row.InstalledID = deployed.ID
		}
		if desired.SourceRef == "https://www.nexusmods.com/planetcrafter/mods/197" && packItemEnabled(desired, guest) {
			checkArchitectVersions = true
		}
		switch row.Status {
		case "extra":
			row.Version = deployed.Version
			row.SourceRef, row.Label = deployed.SourceRef, deployed.Label
		case "ambiguous", "mismatch", "role-diff", "excluded-present", "host-only-present":
			plan.Ready = false
		case "missing":
			if desired.Role != "optional" {
				plan.Ready = false
			}
		case "unmapped":
			if desired.Role == "optional" {
				optionalUnmapped++
			} else {
				unmapped++
				plan.Ready = false
			}
		}
		if row.Status == "missing" || row.Status == "mismatch" {
			releaseRows = append(releaseRows, len(plan.Entries))
			candidates.Entries = append(candidates.Entries, row.modpackEntry)
		}
		plan.Entries = append(plan.Entries, row)
	}
	resolveModpackSources(&candidates, manager)
	for i, index := range releaseRows {
		plan.Entries[index].modpackEntry = candidates.Entries[i]
	}
	plan.Warnings = append(plan.Warnings, candidates.Warnings...)
	if unmapped > 0 || optionalUnmapped > 0 {
		plan.Warnings = append(plan.Warnings, fmt.Sprintf(
			"Choose builds for %d required and %d optional mods added by link. Open each source page and agree on the build to use.", unmapped, optionalUnmapped))
	}
	if checkArchitectVersions {
		plan.Warnings = append(plan.Warnings, "All players using Architect need matching Architect and Planet Crafter versions.")
	}
	checkPackDependencies(&plan, wanted, installed, guest)
	plan.Warnings = append(plan.Warnings, packFeatureWarnings(wanted, guest)...)
	plan.Warnings = append(plan.Warnings, packBindingWarnings(wanted, bindings, guest)...)
	return plan
}

// Keep this list to dependencies verified in the plugin's code or packaging.
// BepInEx is a loader outside the plugins inventory and is checked in Setup.
func checkPackDependencies(plan *packPlan, target, actual map[string]packItem, guest bool) {
	for _, plugin := range []string{"playersyncplugin", "modconfmenu.addon"} {
		item, found := target[plugin]
		if !found || !packItemEnabled(item, guest) {
			continue
		}
		required, planned := target["modconfmenu"]
		if !planned || !packItemEnabled(required, guest) || (required.Role == "optional" && item.Role != "optional") {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s requires ModConfMenu. Include it in the profile with a compatible role.", plugin))
		}
		if item.Role == "optional" && actual[plugin].ID == "" {
			continue
		}
		deployed := actual["modconfmenu"]
		excluded := planned && !packItemEnabled(required, guest)
		if deployed.SHA256 == "" || !packItemEnabled(deployed, guest) || excluded {
			plan.Ready = false
			plan.Warnings = append(plan.Warnings, fmt.Sprintf("%s needs a verified ModConfMenu copy in the compared profile.", plugin))
		}
	}
}

// These are documented feature overlaps. They can depend on mod version,
// settings, and the active game context.
func packFeatureWarnings(items map[string]packItem, guest bool) []string {
	stacks := "planetcrafterinventorystacking"
	rules := []struct {
		left, right []string
		message     string
	}{
		{[]string{stacks}, []string{"craftfromcontainers"}, "Inventory Stacking and Craft From Containers can both handle remote crafting. Check the ModConfMenu collision guards."},
		{[]string{"quickstore"}, []string{"quickstashnearby"}, "Quick Store and Quick Stash Nearby can share a stash shortcut. Review Key bindings or the ModConfMenu collision guards."},
		{[]string{stacks}, []string{"deathbeacon", "deathbeaconmod", "deathbeaconmod-v1.4.0"}, "Inventory Stacking and Death Beacon can overlap on quick transfer and marker dismissal. Review Key bindings or the ModConfMenu collision guards."},
		{[]string{stacks}, []string{"automine"}, "Inventory Stacking and Auto Mine can overlap on noclip descent and the mining shortcut. Review Key bindings or the ModConfMenu collision guards."},
		{[]string{stacks}, []string{"storagecustomization"}, "Inventory Stacking and Storage Customization can both adjust inventory icon scale. Check the ModConfMenu collision guards."},
	}
	selected := func(ids []string) bool {
		for _, id := range ids {
			if item, exists := items[id]; exists && packItemEnabled(item, guest) {
				return true
			}
		}
		return false
	}
	var warnings []string
	for _, rule := range rules {
		if selected(rule.left) && selected(rule.right) {
			warnings = append(warnings, rule.message)
		}
	}
	return warnings
}

func packBindingWarnings(items map[string]packItem, bindings bindingView, guest bool) []string {
	active := make(map[string]bool, len(items))
	for id, item := range items {
		if packItemEnabled(item, guest) && !packItemUnmapped(item) {
			active[id] = true
		}
	}
	if len(active) == 0 {
		return nil
	}
	if len(bindings.Rows) == 0 {
		return []string{"Key binding data is unavailable. Launch this installation modded and open Key bindings to check shortcuts."}
	}
	// ModConfMenu publishes display names and GUIDs. Translate only known differences
	// from DLL IDs. Leave other collisions visible in the existing bindings view.
	var conflicts, advisories int
	for _, row := range bindings.Rows {
		guid, _, _ := strings.Cut(strings.ToLower(row.ID), "/")
		name := strings.ToLower(row.Mod)
		seen := active[name] || active[strings.ReplaceAll(name, " ", "")] || active[guid]
		for _, id := range packBindingAliases[guid] {
			seen = seen || active[id]
		}
		if !seen {
			continue
		}
		switch row.Status {
		case "conflict":
			conflicts++
		case "advisory":
			advisories++
		}
	}
	var warnings []string
	if bindings.Stale || bindings.Status != "ready" {
		warnings = append(warnings, "Key bindings are from a previous or unavailable session. Launch modded to check the current configuration.")
	}
	if conflicts != 0 || advisories != 0 {
		warnings = append(warnings, fmt.Sprintf("The available key binding snapshot has %d conflicting and %d advisory bindings for mods in this profile. Review Key bindings for details.", conflicts, advisories))
	}
	return warnings
}

var packBindingAliases = map[string][]string{
	"com.frozenshtoldts.inventorystacking":   {"planetcrafterinventorystacking"},
	"com.krz3w.teleporttablet":               {"teleporttabletmod"},
	"com.meatsack.planetcrafter.deathbeacon": {"deathbeaconmod", "deathbeaconmod-v1.4.0"},
	"com.rjohn.planetcrafter.basestoragesearch": {
		"basestoragesearchpc",
	},
	"davemuziek.theplanetcraftermods.freehandplacement": {"freehandplacement"},
	"local.planetcrafter.playersync":                    {"playersyncplugin"},
}
