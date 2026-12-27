package service

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cloudwego/eino/components/tool"

	"planetcrafter-player-sync/internal/assistant"
)

func TestAssistantInventoryInactiveSelectionIsExplicit(t *testing.T) {
	data, err := json.Marshal(assistantInventoryFixture().Inventory[1])
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"active":false`, `"selected":true`, `"cloneable":false`} {
		if !strings.Contains(string(data), field) {
			t.Fatalf("missing profile status %s", field)
		}
	}
}

func assistantInventoryFixture() assistant.Evidence {
	return assistant.Evidence{
		InventoryCount: 4,
		Inventory: []assistant.InventoryProfile{
			{
				Ref: "source-1", Manager: "vortex", Disposition: "vortex", Evidence: "deployed", Status: "ready",
				Active: true, Selected: true, Validation: "ready", Cloneable: true, PackageCount: 3,
				Packages: []string{"fieldterminal", "rovergears"}, DisabledPackageCount: 1,
				DisabledPackages: []string{"old-plugin"},
			},
			{
				Ref: "source-2", Manager: "manual", Disposition: "saved", Evidence: "saved", Status: "unverified",
				Selected: true, Validation: "issues", PackageCount: 4, Packages: []string{"fieldterminal", "quickstore"},
			},
			{
				Ref: "source-3", Manager: "r2modman", Disposition: "r2modman", Evidence: "manager", Status: "incomplete",
				Cloneable: true, PackageCount: 1,
			},
		},
		InventoryComparison: &assistant.InventoryComparison{
			Left: "source-1", Right: "source-2", Missing: 1, Extra: 1, Different: 1, Unresolved: 2,
			MissingIDs: []string{"rovergears"}, ExtraIDs: []string{"quickstore"}, DifferentIDs: []string{"fieldterminal"},
		},
	}
}

func TestAssistantInventoryToolsUseSelectedCachedEvidence(t *testing.T) {
	evidence := assistantInventoryFixture()
	if !validAssistantInventory(evidence) {
		t.Fatal("valid cached inventory failed admission")
	}
	runner := &assistantRunner{}
	turn := &assistantTurn{}
	registered, err := runner.makeInventoryTools(evidence, turn)
	if err != nil {
		t.Fatal(err)
	}
	named := make(map[string]tool.InvokableTool, len(registered))
	for _, entry := range registered {
		info, err := entry.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		named[info.Name] = entry.(tool.InvokableTool)
	}
	invoke := func(name, input string) string {
		t.Helper()
		result, err := named[name].InvokableRun(t.Context(), input)
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if listed := invoke(toolListSources, "{}"); !strings.Contains(listed, `"total":4`) ||
		!strings.Contains(listed, `"source-3"`) || strings.Contains(listed, "old-plugin") ||
		strings.Contains(listed, "fieldterminal") {
		t.Fatalf("list did not return summary-only evidence: %s", listed)
	}
	if inspected := invoke(toolInspectSource, `{"ref":"source-1"}`); !strings.Contains(inspected, `"ids":["old-plugin"]`) ||
		!strings.Contains(inspected, `"ids":["fieldterminal","rovergears"]`) {
		t.Fatalf("inspect lost enabled or disabled evidence: %s", inspected)
	}
	if refused := invoke(toolInspectSource, `{"ref":"source-3"}`); !strings.Contains(refused, "Select it") {
		t.Fatalf("inspection did not require explicit selection: %s", refused)
	}
	cacheReply := invoke(toolCompareSources, `{"left":"source-2","right":"source-1"}`)
	var cached struct {
		Basis      string
		Comparison assistant.InventoryComparison
	}
	if err := json.Unmarshal([]byte(cacheReply), &cached); err != nil {
		t.Fatal(err)
	}
	if cached.Basis != "cached_local_file_comparison" || cached.Comparison.Left != "source-2" ||
		cached.Comparison.Different != 1 || cached.Comparison.DifferentIDs[0] != "fieldterminal" ||
		cached.Comparison.MissingIDs[0] != "quickstore" || cached.Comparison.ExtraIDs[0] != "rovergears" {
		t.Fatalf("compare lost build difference or reverse direction: %s", cacheReply)
	}
	if validation := invoke(toolValidateSource, `{"ref":"source-2"}`); !strings.Contains(validation, `"status":"issues"`) ||
		!strings.Contains(validation, "Cached local validation") {
		t.Fatalf("validation omitted proof scope: %s", validation)
	}
	if denied := invoke(toolCloneSource, `{"ref":"source-3"}`); !strings.Contains(denied, "Select it") || turn.res.Clone != nil {
		t.Fatalf("unselected clone was not refused: %s", denied)
	}
	if denied := invoke(toolCloneSource, `{"ref":"source-2"}`); !strings.Contains(denied, "not currently marked cloneable") || turn.res.Clone != nil {
		t.Fatalf("unavailable clone was not refused: %s", denied)
	}
	if proposed := invoke(toolCloneSource, `{"ref":"source-1"}`); !strings.Contains(proposed, "Proposal prepared") ||
		turn.res.Action != assistant.ActionCloneProfile || turn.res.Clone == nil || turn.res.Clone.Ref != "source-1" ||
		runner.status()[toolCloneSource]["rejected"] != 2 {
		t.Fatalf("selected clone proposal or statistics lost: %+v", turn.res)
	}
}

func TestAssistantInventoryRejectsUnboundEvidence(t *testing.T) {
	for _, change := range []func(*assistant.Evidence){
		func(e *assistant.Evidence) { e.Inventory[0].Ref = "/path/to/private-profile" },
		func(e *assistant.Evidence) { e.Inventory[1].Ref = e.Inventory[0].Ref },
		func(e *assistant.Evidence) { e.Inventory[2].Packages = []string{"secret.dll"} },
		func(e *assistant.Evidence) { e.Inventory[2].DisabledPackages = []string{"private"} },
		func(e *assistant.Evidence) { e.Inventory[0].Packages = []string{"C:/home/private.dll"} },
		func(e *assistant.Evidence) { e.Inventory[2].Validation = "ready" },
		func(e *assistant.Evidence) { e.Inventory[2].Selected = true },
		func(e *assistant.Evidence) { e.Inventory[0].MissingSelections = 1 },
		func(e *assistant.Evidence) { e.Inventory[1].MissingSelections = -1 },
		func(e *assistant.Evidence) { e.InventoryComparison.Right = "source-3" },
		func(e *assistant.Evidence) { e.InventoryComparison.Different = 0 },
	} {
		e := assistantInventoryFixture()
		change(&e)
		if validAssistantInventory(e) {
			t.Errorf("invalid inventory was accepted: %+v", e)
		}
	}
}

func TestAssistantInventoryIDComparisonDoesNotVerifyBuilds(t *testing.T) {
	e := assistantInventoryFixture()
	e.InventoryComparison = nil
	got := assistantCompareSources(e, e.Inventory[0], e.Inventory[1])
	if got["basis"] != "captured_package_ids_only" || got["build_comparison_available"] != false ||
		got["observed_shared"] != 1 || got["left_partial"] != false || got["right_partial"] != true {
		t.Fatalf("ID-only comparison overclaimed the source evidence: %+v", got)
	}
}
