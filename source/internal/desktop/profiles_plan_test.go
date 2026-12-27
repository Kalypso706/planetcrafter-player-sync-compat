package desktop

import (
	"strings"
	"testing"
)

func packTestItem(id, role, digest string) packItem {
	return packItem{ID: id, Role: role, SHA256: strings.Repeat(digest, 64)}
}

func packPlanStatuses(plan packPlan) map[string]string {
	seen := make(map[string]string, len(plan.Entries))
	for _, row := range plan.Entries {
		seen[row.ID] = row.Status
	}
	return seen
}

func TestPackProfilesCompareRolesAndDeployment(t *testing.T) {
	target := []packItem{
		packTestItem("alpha", "required", "a"),
		packTestItem("beta", "optional", "a"),
		packTestItem("delta", "optional", "a"),
		packTestItem("epsilon", "excluded", "a"),
		packTestItem("zeta", "host-only", "a"),
	}
	actual := []packItem{
		packTestItem("alpha", "optional", "a"),
		packTestItem("delta", "", "b"),
		packTestItem("epsilon", "", "a"),
		packTestItem("gamma", "", "a"),
		packTestItem("zeta", "", "a"),
	}
	for _, tc := range []struct {
		name     string
		build    func([]packItem, []packItem, string, bindingView) packPlan
		wantZeta string
	}{
		{"host", buildPackPlan, "installed"},
		{"guest", buildGuestPackPlan, "host-only-present"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := tc.build(target, actual, "r2modman", bindingView{})
			if plan.Ready || plan.Manager != "r2modman" {
				t.Fatalf("unfinished plan reported ready %+v", plan)
			}
			want := []string{"role-diff", "missing", "mismatch", "excluded-present", "extra", tc.wantZeta}
			ids := []string{"alpha", "beta", "delta", "epsilon", "gamma", "zeta"}
			if len(plan.Entries) != len(ids) {
				t.Fatalf("unexpected rows %+v", plan.Entries)
			}
			for i, row := range plan.Entries {
				if row.ID != ids[i] || row.Status != want[i] || row.ReleaseURL != "" || row.ManagerURL != "" {
					t.Fatalf("unexpected row %+v, want %s/%s", row, ids[i], want[i])
				}
			}
			if plan.Entries[0].InstalledRole != "optional" || plan.Entries[0].Role != "required" {
				t.Fatal("saved role difference was lost")
			}
		})
	}
}

func TestPackProfilesOptionalRowsAndGuestSkips(t *testing.T) {
	target := []packItem{
		packTestItem("alpha", "required", "a"),
		packTestItem("beta", "optional", "a"),
		packTestItem("gamma", "excluded", "a"),
		packTestItem("zeta", "host-only", "a"),
	}
	actual := []packItem{packTestItem("alpha", "", "a"), packTestItem("delta", "", "a")}
	guest := buildGuestPackPlan(target, actual, "vortex", bindingView{})
	seen := packPlanStatuses(guest)
	if !guest.Ready || seen["gamma"] != "excluded" || seen["zeta"] != "host-only" {
		t.Fatalf("guest should be ready %+v", guest)
	}
	if host := buildPackPlan(target, actual, "vortex", bindingView{}); host.Ready {
		t.Fatal("host profile should require host-only DLLs")
	}
	if host := buildPackPlan(target, append(actual, packItem{ID: "zeta"}), "vortex", bindingView{}); packPlanStatuses(host)["zeta"] != "ambiguous" {
		t.Fatal("unreadable DLL should require review")
	}
	compared := buildGuestPackPlan(target, append(actual, packTestItem("zeta", "excluded", "a")), "vortex", bindingView{})
	if compared.Ready || packPlanStatuses(compared)["zeta"] != "role-diff" {
		t.Fatal("saved roles should differ even when both tell guests to leave a DLL off")
	}
}

func TestPackProfilesTrustedHandoffAndDependencies(t *testing.T) {
	bridge, ok := findModpackRelease("playersyncplugin", "04dda57cff03146c99a8413eb98b9aa8a7034c72b3b436ea18a40763dde4c688")
	if !ok {
		t.Fatal("missing reviewed bridge release")
	}
	target := []packItem{{ID: "playersyncplugin", SHA256: bridge.sha256, Version: "9.9.9", Role: "required"}}
	plan := buildPackPlan(target, nil, "vortex", bindingView{})
	got := plan.Entries[0]
	if plan.Ready || got.Source != "manager" || got.Version != bridge.version ||
		!strings.HasSuffix(got.ManagerURL, "-vortex.zip") || !strings.Contains(strings.Join(plan.Warnings, " "), "requires ModConfMenu") {
		t.Fatalf("release identity or dependency guidance missing %+v", plan)
	}
	plan = buildPackPlan(target, []packItem{{ID: got.ID, SHA256: got.SHA256}}, "vortex", bindingView{})
	if plan.Ready {
		t.Fatal("matching Player Sync requires ModConfMenu locally")
	}
	target[0].Role = "excluded"
	excluded := buildPackPlan(target, nil, "vortex", bindingView{})
	if !excluded.Ready || excluded.Entries[0].ManagerURL != "" || len(excluded.Warnings) != 0 {
		t.Fatalf("excluded dependencies should remain inactive %+v", excluded)
	}
	exclusionConflict := buildPackPlan(target, []packItem{{ID: got.ID, SHA256: got.SHA256}}, "vortex", bindingView{})
	if exclusionConflict.Ready || exclusionConflict.Entries[0].ManagerURL != "" ||
		exclusionConflict.Entries[0].Status != "excluded-present" {
		t.Fatalf("excluded local copy should be reviewed without download links %+v", exclusionConflict)
	}
}

func TestPackProfilesKnownOverlapAndBindingEvidence(t *testing.T) {
	target := []packItem{
		packTestItem("planetCrafterInventoryStacking", "required", "a"),
		packTestItem("deathbeaconmod-v1.4.0", "required", "b"),
		packTestItem("craftfromcontainers", "excluded", "c"),
	}
	target[0].ID = strings.ToLower(target[0].ID)
	bindings := bindingView{Stale: true, Status: "stale", Rows: []bindingRow{
		{ID: "com.frozenshtoldts.inventorystacking/Controls/Transfer", Mod: "Inventory Stacking", Status: "conflict"},
		{ID: "aedenthorn.CraftFromContainers/General/Toggle", Mod: "craftfromcontainers", Status: "advisory"},
	}}
	plan := buildPackPlan(target, nil, "manual", bindings)
	text := strings.Join(plan.Warnings, " ")
	for _, expected := range []string{"Death Beacon", "previous or unavailable session", "1 conflicting and 0 advisory"} {
		if !strings.Contains(text, expected) {
			t.Fatalf("missing warning %q in %v", expected, plan.Warnings)
		}
	}
	if strings.Contains(text, "remote crafting") {
		t.Fatal("excluded mod should not trigger overlap warning")
	}
}

func TestPackInventoryRetainsAmbiguousDeployments(t *testing.T) {
	root := temporaryRoot(t)
	fileInF7Fixture(t, root, "plugins/Example Mod.dll", "portable")
	fileInF7Fixture(t, root, "plugins/location-one/Duplicate.dll", "one")
	fileInF7Fixture(t, root, "plugins/location-two/Duplicate.dll", "two")
	fileInF7Fixture(t, root, "patchers/Private.dll", "preloader")
	items, warnings, err := inventoryPackItems(root.Name())
	if err != nil || len(items) != 2 || len(warnings) != 1 {
		t.Fatalf("unexpected scan %v, %v, %v", items, warnings, err)
	}
	for _, item := range items {
		if item.Role != "" || strings.Contains(item.ID, "/") {
			t.Fatalf("scan should contain only deployed IDs and verified builds %+v", item)
		}
	}
	if items[0].ID != "duplicate" || items[0].SHA256 != "" || items[1].ID != "example mod" || items[1].SHA256 == "" {
		t.Fatalf("incorrect inventory status %v", items)
	}
}
