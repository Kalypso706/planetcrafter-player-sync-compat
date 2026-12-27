package desktop

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestManagerPlacementBindingEvidence(t *testing.T) {
	architect := nativePackage{
		Plugins: []nativePlugin{{File: "plugins/Architect/ARCHITECT.dll", ID: managerArchitectGUID, Version: "1.6.2"}},
		Files:   map[string]string{"plugins/Architect/ARCHITECT.dll": sessionArchitectSHA},
	}
	freehand := nativePackage{
		Plugins: []nativePlugin{{File: "plugins/Freehand/freehandplacement.dll", ID: managerFreehandGUID, Version: "1.0.1"}},
		Files:   map[string]string{"plugins/Freehand/freehandplacement.dll": managerFreehandSHA},
	}
	var files managerPlacementFiles
	files.collect(architect, nil)
	files.collect(freehand, map[string]bool{managerFreehandGUID: true})
	if files.seenFreehand || files.freehand != "" {
		t.Fatal("a stopped plugin contributed placement proof")
	}
	_, review := reviewManagerPlacementBindings(context.Background(), t.TempDir(), nil, files)
	if review.confirmedPair || slices.Contains(review.warnings, managerPlacementCompatibilityWarning) {
		t.Fatal("a disabled provider contributed a compatibility warning")
	}
	files.collect(freehand, nil)
	if files.architect == "" || files.freehand == "" {
		t.Fatal("matching identities and package pins did not supply the staged paths")
	}
	dir := t.TempDir()
	_, review = reviewManagerPlacementBindings(context.Background(), dir, nil, files)
	if !review.checked || !review.unresolved || review.overlaps != 0 || review.confirmedPair ||
		slices.Contains(review.warnings, managerPlacementCompatibilityWarning) {
		t.Fatal("package records alone proved placement bindings without staged DLLs")
	}
	for _, member := range []string{files.architect, files.freehand} {
		file := filepath.Join(dir, filepath.FromSlash(member))
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("different staged build"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, review = reviewManagerPlacementBindings(context.Background(), dir, nil, files)
	if !review.unresolved || review.confirmedPair || slices.Contains(review.warnings, managerPlacementCompatibilityWarning) {
		t.Fatal("staged DLLs with different hashes were accepted")
	}
	files.collect(architect, nil)
	_, review = reviewManagerPlacementBindings(context.Background(), dir, nil, files)
	if !files.ambiguous || !review.unresolved || review.confirmedPair ||
		slices.Contains(review.warnings, managerPlacementCompatibilityWarning) {
		t.Fatal("an ambiguous plugin identity was accepted")
	}
	freehand.Files[freehand.Plugins[0].File] = strings.Repeat("0", 64)
	files = managerPlacementFiles{}
	files.collect(freehand, nil)
	if files.freehand != "" {
		t.Fatal("an unsupported digest supplied a reviewed plugin path")
	}
}

func TestManagerPlacementBindingAdvisories(t *testing.T) {
	const architectDLL = "plugins/Architect/ARCHITECT.dll"
	for _, tc := range []struct {
		name, config, freehandKey, want string
		overlaps                        int
		unresolved                      bool
	}{
		{"saved keyboard and controller", `{"SD_Activate":{"kb":"LeftAlt","controller":"LeftShoulder"}}`, "LeftAlt", "Saved keyboard overlap", 2, false},
		{"configured keyboard rebind", `{"SD_Activate":{"kb":"RightAlt","controller":"LeftShoulder"}}`, "LeftAlt", "Saved controller overlap", 1, false},
		{"F6 snapping separate", `{"UA_ToggleSnapping":{"kb":"F6","controller":"LeftShoulder"},"SD_Activate":{"kb":"RightAlt","controller":"RightShoulder"}}`, "F6", "", 0, false},
		{"documented defaults only", "", "LeftAlt", "Possible default keyboard overlap", 2, false},
		{"explicitly unbound", `{"SD_Activate":{"kb":"None","controller":"None"}}`, "LeftAlt", "", 0, false},
		{"duplicate activation", `{"SD_Activate":{"kb":"LeftAlt","controller":"LeftShoulder"},"SD_Activate":{"kb":"None","controller":"None"}}`, "LeftAlt", "could not be read", 0, true},
		{"duplicate field", `{"SD_Activate":{"kb":"LeftAlt","kb":"None","controller":"LeftShoulder"}}`, "LeftAlt", "could not be read", 0, true},
		{"unknown controller", `{"SD_Activate":{"kb":"LeftAlt","controller":{"action":"LeftShoulder"}}}`, "LeftAlt", "Saved keyboard overlap", 1, true},
		{"unreadable Freehand input", `{"SD_Activate":{"kb":"RightAlt","controller":"RightShoulder"}}`, "<XRController>/trigger", "could not be read", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			folder := filepath.Join(dir, "plugins", "Architect")
			if err := os.MkdirAll(folder, 0700); err != nil {
				t.Fatal(err)
			}
			if tc.config != "" {
				if err := os.WriteFile(filepath.Join(folder, managerArchitectKeybinds), []byte(tc.config), 0600); err != nil {
					t.Fatal(err)
				}
			}
			root, err := os.OpenRoot(dir)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			rows := []managerSetting{
				{GUID: managerFreehandGUID, Section: "General", Category: "binding", Key: "HoldKey", Value: tc.freehandKey, Status: "conflict", Reason: "Other mod overlap."},
				{GUID: managerFreehandGUID, Section: "General", Category: "setting", Key: "ToggleMode", Value: "true"},
			}
			rows, review := managerPlacementAdvisories(context.Background(), root, rows, architectDLL)
			warnings := strings.Join(review.warnings, " ")
			if !review.checked || review.overlaps != tc.overlaps || review.unresolved != tc.unresolved || !strings.Contains(warnings, tc.want) {
				t.Fatalf("unexpected placement review %+v, expected %d overlaps and guidance %q", review, tc.overlaps, tc.want)
			}
			if !review.confirmedPair || strings.Count(warnings, managerPlacementCompatibilityWarning) != 1 ||
				slices.ContainsFunc(rows, func(row managerSetting) bool {
					return strings.Contains(row.Reason, managerPlacementCompatibilityWarning)
				}) {
				t.Fatal("the verified compatibility warning is independent of shortcut rows")
			}
			if tc.overlaps > 0 && (!strings.Contains(warnings, "toggles freehand mode") || !strings.Contains(warnings, managerArchitectRebind)) {
				t.Fatal("conflict guidance omitted the actual functions or native resolution path")
			}
			if rows[0].ReadOnly || rows[0].Status != "conflict" || !strings.Contains(rows[0].Reason, "Other mod overlap.") {
				t.Fatal("the advisory replaced an existing warning or made the Freehand setting read-only")
			}
			freehandController := slices.IndexFunc(rows, func(row managerSetting) bool {
				return row.GUID == managerFreehandGUID && row.Key == "HoldKey (controller)"
			})
			if freehandController < 0 || !rows[freehandController].ReadOnly || rows[freehandController].Value != "LeftShoulder" {
				t.Fatal("the reviewed fixed controller input was not shown")
			}
			if tc.config == "" && review.revision != "defaults" || tc.config != "" && review.revision != syncDigest([]byte(tc.config)) {
				t.Fatal("the binding file is missing from the advisory revision")
			}
		})
	}
}
