package desktop

import (
	"context"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Exercise the connector and ordinary review code against WinLab's actual
// selections. The only output files belong to a disposable ModPack library.
func TestProfileInventoryWinLab(t *testing.T) {
	if runtime.GOOS != "windows" || os.Getenv("PLAYER_SYNC_TEST_LIVE_INVENTORY") != "1" {
		t.Skip("enable on the Windows lab with PLAYER_SYNC_TEST_LIVE_INVENTORY=1")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	app := &App{dir: t.TempDir(), counters: make(map[string]uint64)}
	scope := app.profileInventoryScopeLocked()
	raw, warnings := app.scanVortexProfileInventory(ctx, scope)
	for _, issue := range warnings {
		t.Logf("inventory issue %s", issue)
	}
	identities, names := make(map[string]int), make(map[string]int)
	for _, row := range raw {
		identities[inventoryProfileIdentity(row)]++
		names[strings.ToLower(strings.TrimSpace(row.Name))]++
	}
	duplicateIDs, duplicateNames := winLabDuplicateCount(identities), winLabDuplicateCount(names)
	t.Logf("live profiles=%d duplicate identity pairs=%d duplicate name pairs=%d", len(raw), duplicateIDs, duplicateNames)
	entries, normalizationIssues := normalizeInventoryProfiles(raw)
	for _, issue := range normalizationIssues {
		t.Logf("normalization issue %s", issue)
	}
	if duplicateIDs != 0 || len(entries) < 2 {
		t.Fatal("the live connector must report at least two profiles with distinct identities")
	}
	var active, copySource profileInventoryEntry
	var inactive []profileInventoryEntry
	staged := 0
	for _, row := range entries {
		var enabled, disabled, missing, unknown, metadataMissing int
		for _, pkg := range row.Packages {
			if pkg.Disabled {
				disabled++
				continue
			}
			if pkg.Status == "missing" {
				missing++
				continue
			}
			enabled++
			if pkg.Status != "verified" || pkg.SHA256 == "" {
				unknown++
			}
			if pkg.Version == "" || pkg.Source == "" || pkg.ModID == "" || pkg.FileID == "" {
				metadataMissing++
			}
		}
		if row.Evidence == "staged" {
			staged++
		}
		t.Logf("profile %s name=%q active=%t deployed=%t enabled=%d disabled=%d missing_selections=%d unverified_enabled=%d missing_release_metadata=%d DLLs=%d cloneable=%t status=%s evidence=%s",
			winLabInventoryRef(row.ID), winLabInventoryName(row.Name), row.Active, row.Deployed, enabled, disabled,
			missing, unknown, metadataMissing, row.FileCount, row.Cloneable, row.Status, row.Evidence)
		if row.Note != "" {
			t.Logf("profile %s issue %s", winLabInventoryRef(row.ID), row.Note)
		}
		if row.Active && (active.ID == "" || row.FileCount > active.FileCount) {
			active = row
		}
		if !row.Active {
			inactive = append(inactive, row)
			if row.Cloneable && (copySource.ID == "" || row.FileCount > copySource.FileCount) {
				copySource = row
			}
		}
	}
	if ctx.Err() != nil || active.ID == "" || len(inactive) == 0 {
		t.Fatal("live profile inspection did not establish both active and inactive selections")
	}
	if staged == 0 {
		t.Fatal("live profile names were visible but the connector did not supply complete staging evidence")
	}
	app.profileInventory = profileInventoryState{scope: scope, entries: entries}
	for _, other := range inactive {
		t.Run("compare_"+winLabInventoryRef(other.ID), func(t *testing.T) {
			compareWinLabInventory(t, ctx, app, scope, active, other)
		})
		if !other.Cloneable {
			t.Run("refuse_copy_"+winLabInventoryRef(other.ID), func(t *testing.T) {
				refuseWinLabInventoryCopy(t, ctx, app, scope, other)
			})
		}
	}
	if copySource.ID == "" {
		t.Log("no inactive selection qualified for a copy")
		return
	}
	const copyName = "WinLab inventory test copy"
	clone := profileInventoryForm{
		Action: "clone", ID: copySource.ID, Revision: copySource.Revision, LibraryRevision: missingPackRevision, Name: copyName,
	}
	copyView, err := app.cloneInventoryProfile(ctx, clone, scope, false)
	if err != nil {
		t.Fatalf("could not copy inactive selection into the disposable library: %v", err)
	}
	library, revision, err := loadPackLibrary(app.dir)
	if err != nil || revision != copyView.LibraryRevision || len(library.Activations) != 0 || len(library.Profiles) != 1 ||
		library.Profiles[0].Name != copyName || !slices.Equal(library.Profiles[0].Items, copySource.items) {
		t.Fatal("the temporary copy did not preserve the reviewed DLL pins as an inactive ModPack")
	}
	t.Logf("saved and reloaded %d DLL pins from %s in the temporary library with zero activations",
		len(library.Profiles[0].Items), winLabInventoryRef(copySource.ID))
}

func compareWinLabInventory(t *testing.T, ctx context.Context, app *App, scope profileInventoryScope, active, other profileInventoryEntry) {
	t.Helper()
	compare := profileInventoryForm{
		Action: "compare", ID: active.ID, Revision: active.Revision, OtherID: other.ID, OtherRevision: other.Revision,
		LibraryRevision: missingPackRevision,
	}
	result, err := app.reviewProfileInventory(ctx, compare, scope)
	if err != nil || result.Plan == nil {
		t.Fatalf("could not compare fresh live profile selections: %v", err)
	}
	counts := make(map[string]int)
	for _, row := range result.Plan.Entries {
		counts[row.Status]++
	}
	t.Logf("comparison %s versus %s DLL_rows=%d status_counts=%v issues=%d",
		winLabInventoryRef(active.ID), winLabInventoryRef(other.ID), len(result.Plan.Entries), counts, len(result.Plan.Warnings))
	for i, issue := range result.Plan.Warnings[:min(8, len(result.Plan.Warnings))] {
		safe := redact(issue)
		if len(safe) > 240 || !validPackText(safe, false) || strings.ContainsAny(safe, "/\\:") {
			safe = "[details omitted]"
		}
		t.Logf("comparison warning %d %s", i+1, safe)
	}
	if other.Status != "ready" {
		if counts["missing"] != 0 || result.Plan.Ready {
			t.Fatal("incomplete profile evidence was presented as definitive absence or readiness")
		}
		if other.FileCount == 0 && active.FileCount != 0 && counts["unresolved"] != active.FileCount {
			t.Fatalf("expected %d unresolved DLL comparisons, got %d", active.FileCount, counts["unresolved"])
		}
	}
}

func refuseWinLabInventoryCopy(t *testing.T, ctx context.Context, app *App, scope profileInventoryScope, source profileInventoryEntry) {
	t.Helper()
	clone := profileInventoryForm{
		Action: "clone", ID: source.ID, Revision: source.Revision, LibraryRevision: missingPackRevision, Name: "Refused WinLab copy",
	}
	_, err := app.cloneInventoryProfile(ctx, clone, scope, false)
	if err == nil || err.Error() != "This source does not have a complete portable profile to copy." {
		t.Fatalf("expected the normal non-cloneable source refusal: %v", err)
	}
	files, readErr := os.ReadDir(app.dir)
	library, revision, libraryErr := loadPackLibrary(app.dir)
	if readErr != nil || libraryErr != nil || len(files) != 0 || revision != missingPackRevision ||
		len(library.Profiles) != 0 || len(library.Activations) != 0 {
		t.Fatal("refusing the copy changed the disposable library")
	}
	t.Logf("copy refused for %s, with zero writes or activations", winLabInventoryRef(source.ID))
}

func winLabDuplicateCount(counts map[string]int) int {
	duplicates := 0
	for _, n := range counts {
		duplicates += n * (n - 1) / 2
	}
	return duplicates
}

func winLabInventoryRef(id string) string {
	return id[max(0, len(id)-10):]
}

func winLabInventoryName(name string) string {
	if !validPackText(name, false) || len(name) > 120 || strings.ContainsAny(name, "/\\:") {
		return "[name omitted]"
	}
	return name
}
