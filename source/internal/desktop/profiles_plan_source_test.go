package desktop

import (
	"strings"
	"testing"
)

const architectSourceFixture = "https://www.nexusmods.com/planetcrafter/mods/197"

func TestPackPlanSourceReferenceRemainsUnmappedUntilBuildSelected(t *testing.T) {
	reference := packItem{ID: "@nexus:197", Label: "Architect", SourceRef: architectSourceFixture}
	deployed := packTestItem("architect", "", "a")
	for _, tc := range []struct {
		role, status string
		guest, ready bool
	}{
		{role: "required", status: "unmapped"},
		{role: "required", status: "unmapped", guest: true},
		{role: "optional", status: "unmapped", ready: true},
		{role: "excluded", status: "excluded", ready: true},
		{role: "host-only", status: "unmapped"},
		{role: "host-only", status: "host-only", guest: true, ready: true},
	} {
		t.Run(tc.role+"/"+tc.status, func(t *testing.T) {
			item := reference
			item.Role = tc.role
			plan := makePackPlan([]packItem{item}, []packItem{deployed}, "r2modman", bindingView{}, tc.guest)
			if plan.Ready != tc.ready || len(plan.Entries) != 2 {
				t.Fatalf("unexpected plan: %+v", plan)
			}
			row := plan.Entries[0]
			if row.ID != reference.ID || row.Status != tc.status || row.Label != reference.Label ||
				row.SourceRef != reference.SourceRef || row.ReleaseURL != "" || row.ManagerURL != "" ||
				row.InstalledSHA256 != "" || plan.Entries[1].Status != "extra" {
				t.Fatalf("source was lost or a matching title was treated as a matching build: %+v", plan)
			}
			warnings := strings.Join(plan.Warnings, "\n")
			if strings.Contains(warnings, "matching Architect and Planet Crafter versions") != packItemEnabled(item, tc.guest) {
				t.Fatalf("unexpected Architect version guidance: %s", warnings)
			}
		})
	}
	pinned := deployed
	pinned.Role, pinned.Label, pinned.SourceRef = "required", reference.Label, reference.SourceRef
	for _, tc := range []struct {
		name, digest, status string
		ready                bool
	}{
		{"match", deployed.SHA256, "installed", true},
		{"mismatch", strings.Repeat("b", 64), "mismatch", false},
		{"unreadable", "", "ambiguous", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := deployed
			local.SHA256 = tc.digest
			plan := buildPackPlan([]packItem{pinned}, []packItem{local}, "r2modman", bindingView{})
			if plan.Ready != tc.ready || len(plan.Entries) != 1 || plan.Entries[0].Status != tc.status ||
				plan.Entries[0].SourceRef != reference.SourceRef || plan.Entries[0].ReleaseURL != "" {
				t.Fatalf("expected exact build comparison with source retained: %+v", plan)
			}
		})
	}
}

func TestPackPlanPairsSavedProfilesBySourceAfterMatchingDLLIDs(t *testing.T) {
	reference := packItem{ID: "@nexus:197", SourceRef: architectSourceFixture, Role: "required"}
	pinned := packTestItem("architect", "required", "a")
	pinned.SourceRef = architectSourceFixture
	renamed := pinned
	renamed.ID = "architectmod"
	for _, tc := range []struct {
		name, status string
		left, right  packItem
		ready        bool
	}{
		{"both unmapped", "unmapped", reference, reference, false},
		{"target unmapped", "unmapped", reference, pinned, false},
		{"compared unmapped", "unmapped", pinned, reference, false},
		{"same build", "installed", pinned, pinned, true},
		{"different DLL", "mismatch", pinned, renamed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := buildPackPlan([]packItem{tc.left}, []packItem{tc.right}, "vortex", bindingView{})
			if plan.Ready != tc.ready || len(plan.Entries) != 1 || plan.Entries[0].Status != tc.status ||
				plan.Entries[0].ID != tc.left.ID || plan.Entries[0].InstalledSHA256 != tc.right.SHA256 {
				t.Fatalf("expected one row per matched source: %+v", plan)
			}
			if tc.left.ID != tc.right.ID && plan.Entries[0].InstalledID != tc.right.ID {
				t.Fatalf("lost the compared identity: %+v", plan.Entries[0])
			}
		})
	}
	unlinked := pinned
	unlinked.SourceRef = ""
	plan := buildPackPlan([]packItem{pinned}, []packItem{unlinked, renamed}, "vortex", bindingView{})
	if !plan.Ready || len(plan.Entries) != 2 || plan.Entries[0].Status != "installed" || plan.Entries[1].Status != "extra" {
		t.Fatalf("the exact build should take precedence over a source match: %+v", plan)
	}
	reference.ID, reference.SourceRef = "@github:example/project", "https://github.com/example/project"
	pinned.SourceRef = reference.SourceRef + "/releases/tag/v1.0.0"
	plan = buildPackPlan([]packItem{reference}, []packItem{pinned}, "vortex", bindingView{})
	if plan.Ready || len(plan.Entries) != 1 || plan.Entries[0].Status != "unmapped" {
		t.Fatalf("a repository and its release can share a source identity: %+v", plan)
	}
}
