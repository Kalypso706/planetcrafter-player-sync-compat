package desktop

import (
	"os"
	"testing"

	"planetcrafter-player-sync/internal/liverepair"
)

func TestLiveRepairPrelaunchRequiresExactEnabledUnambiguousFiles(t *testing.T) {
	catalog, err := liverepair.Load()
	if err != nil {
		t.Fatal(err)
	}
	root := temporaryRoot(t)
	profile := nativeProfile{Root: root.Name()}
	const architecture = "plugins/arch/ARCHITECT.dll"
	const binary = "fixture architecture DLL"
	rule, ok := catalog.Lookup("architect-ghost")
	if !ok {
		t.Fatal("fixture needs the reviewed building preview repair")
	}
	build := rule.Requires[0]
	build.SHA256 = syncDigest([]byte(binary))
	for i := range catalog.Repairs {
		if catalog.Repairs[i].ID == rule.ID {
			catalog.Repairs[i].Requires = []liverepair.Build{build}
		}
	}
	fileInF7Fixture(t, root, architecture, binary)
	pkg := modManagerPackageEvidence{pkg: nativePackage{
		Files:   map[string]string{architecture: build.SHA256},
		Plugins: []nativePlugin{{File: architecture, ID: build.GUID, Version: build.Version}},
	}}
	enabled := modManagerSelection{Key: "enabled", Enabled: true}
	disabled := modManagerSelection{Key: "disabled", Enabled: false}
	find := func(plan modManagerRepairPlan) (liveRepairRow, bool) {
		for _, row := range plan.view(catalog)["host"] {
			if row.ID == rule.ID {
				return row, true
			}
		}
		return liveRepairRow{}, false
	}

	t.Run("exact files preview only", func(t *testing.T) {
		plan := verifyModManagerRepairPlan(t.Context(), catalog, profile, []modManagerSelection{enabled}, []modManagerPackageEvidence{pkg}, nil)
		row, present := find(plan)
		if !plan.verified || !present || row.State != "eligible" || row.CanWithdraw || row.CanRestore {
			t.Fatal("exact installed build was missing from the prelaunch plan")
		}
	})
	t.Run("desktop and F7 disabled builds excluded", func(t *testing.T) {
		desktop := verifyModManagerRepairPlan(t.Context(), catalog, profile, []modManagerSelection{disabled}, []modManagerPackageEvidence{pkg}, nil)
		game := verifyModManagerRepairPlan(t.Context(), catalog, profile, []modManagerSelection{enabled}, []modManagerPackageEvidence{pkg}, map[string]bool{build.GUID: true})
		for _, plan := range []modManagerRepairPlan{desktop, game} {
			if _, present := find(plan); present {
				t.Fatal("disabled builds cannot select a repair")
			}
		}
	})
	t.Run("unreadable metadata and duplicate GUIDs fail closed", func(t *testing.T) {
		unknown := modManagerPackageEvidence{pkg: pkg.pkg, unknown: true}
		for _, evidence := range [][]modManagerPackageEvidence{{unknown}, {pkg, pkg}} {
			selections := make([]modManagerSelection, len(evidence))
			for i := range selections {
				selections[i] = enabled
			}
			plan := verifyModManagerRepairPlan(t.Context(), catalog, profile, selections, evidence, nil)
			row, present := find(plan)
			if plan.verified || !present || row.State != "blocked" || row.Reason != "unknown-kit" {
				t.Fatal("unverified or ambiguous mod identity matched a repair")
			}
		}
	})
	t.Run("same metadata and changed deployed hash", func(t *testing.T) {
		if err := root.Remove(architecture); err != nil {
			t.Fatal(err)
		}
		// Use a fresh ordinary fixture at the previously verified path.
		f, err := root.OpenFile(architecture, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			t.Fatal(err)
		}
		_, writeErr := f.WriteString("different binary")
		if err := f.Close(); writeErr != nil || err != nil {
			t.Fatalf("cannot replace disposable profile fixture: %v %v", writeErr, err)
		}
		plan := verifyModManagerRepairPlan(t.Context(), catalog, profile, []modManagerSelection{enabled}, []modManagerPackageEvidence{pkg}, nil)
		row, present := find(plan)
		if plan.verified || !present || row.Reason != "build-mismatch" || row.State != "blocked" {
			t.Fatal("managed package metadata hid a changed deployed mod file")
		}
	})
}
