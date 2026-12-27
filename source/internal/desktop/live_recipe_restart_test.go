package desktop

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSignedRecipeRevocationAfterRestart(t *testing.T) {
	dir := os.Getenv("PLAYER_SYNC_TEST_RECIPE_DIR")
	if dir == "" {
		t.Skip("requires two signed offers and a revocation")
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	var first verifiedLiveRecipe
	for i := 1; i <= 3; i++ {
		data, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("revision-%d.json", i)))
		if err != nil {
			t.Fatal(err)
		}
		entry, err := archivedLiveRecipe(data)
		if err != nil || entry.recipe.Revision != i || entry.recipe.Revoked != (i == 3) {
			t.Fatalf("bad signed fixture %d: %v", i, err)
		}
		if i == 1 {
			first = entry
		}
		a, _, _ := repairChannelFixture(t, "guest")
		if changed, err := a.acceptLiveRecipe(root, entry); err != nil || !changed {
			t.Fatalf("import %d failed: %v", i, err)
		}
	}
	book, err := readLiveRecipeRegistry(root)
	if err != nil || book.revokedThrough() != 3 {
		t.Fatalf("revocation floor lost: %v", err)
	}
	if _, ok := book.offer(time.Now()); ok {
		t.Fatal("offered a revoked repair")
	}
	if _, changed, err := book.importOffer(first); err == nil || changed {
		t.Fatal("accepted a replay after restarting")
	}
}
