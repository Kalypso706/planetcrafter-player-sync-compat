package desktop

import (
	"strings"
	"testing"
)

func TestModpackShareAndCompareDeployedDLLs(t *testing.T) {
	host := temporaryRoot(t)
	for path, contents := range map[string]string{
		"plugins/ProfileFolder/Zeta Mod.dll":         "missing from guest",
		"plugins/ProfileFolder/alpha.DLL":            "matching",
		"plugins/ProfileFolder/Beta.dll":             "old build",
		"plugins/ProfileFolder/Delta.dll":            "one host copy",
		"plugins/ProfileFolder/ignored.dll.disabled": "disabled",
		"plugins/ProfileFolder/invalid,name.dll":     "nonportable",
		"plugins/first/Duplicate.dll":                "duplicate one",
		"plugins/second/duplicate.dll":               "duplicate two",
		"patchers/PrivatePatcher.dll":                "preloader",
		"config/PlayerSync-Private.cfg":              "local preference",
	} {
		fileInF7Fixture(t, host, path, contents)
	}
	code, shared, err := generateModpack(host.Name())
	if err != nil {
		t.Fatal(err)
	}
	if len(shared.Entries) != 4 || len(shared.Warnings) != 2 {
		t.Fatalf("unexpected host plan %+v", shared)
	}
	guest := temporaryRoot(t)
	for path, contents := range map[string]string{
		"plugins/OtherFolder/ALPHA.dll": "matching",
		"plugins/Beta.dll":              "new build",
		"plugins/first/Delta.dll":       "guest duplicate one",
		"plugins/second/delta.dll":      "guest duplicate two",
		"plugins/GuestOnly.dll":         "guest extra",
	} {
		fileInF7Fixture(t, guest, path, contents)
	}
	proposed, err := compareModpack(guest.Name(), code)
	if err != nil {
		t.Fatal(err)
	}
	status := []string{"installed", "mismatch", "ambiguous", "missing"}
	ids := []string{"alpha", "beta", "delta", "zeta mod"}
	if len(proposed.Entries) != len(ids) || len(proposed.Warnings) != 1 {
		t.Fatalf("unexpected guest plan %+v", proposed)
	}
	for i, row := range proposed.Entries {
		if row.ID != ids[i] || row.Status != status[i] || row.ReleaseURL != "" || row.ManagerURL != "" ||
			row.SHA256 != shared.Entries[i].SHA256 || strings.Contains(row.ID, "profilefolder") {
			t.Fatalf("unexpected row %d in guest plan %+v", i, row)
		}
	}
}

func TestModpackEmptyAndUnreadableDLLHandling(t *testing.T) {
	root := temporaryRoot(t)
	if code, _, err := generateModpack(root.Name()); code != "" || err == nil {
		t.Fatalf("generateModpack = %q, %v", code, err)
	}
	code, err := encodeModpackCode([]modpackRecord{{ID: "sample", SHA256: strings.Repeat("a", 64)}})
	if err != nil {
		t.Fatal(err)
	}
	fileInF7Fixture(t, root, "plugins/Sample.dll", "")
	plan, err := compareModpack(root.Name(), code)
	if err != nil || len(plan.Entries) != 1 || plan.Entries[0].Status != "ambiguous" || len(plan.Warnings) != 1 {
		t.Fatalf("unverified copy should be ambiguous: %+v, %v", plan, err)
	}
}
