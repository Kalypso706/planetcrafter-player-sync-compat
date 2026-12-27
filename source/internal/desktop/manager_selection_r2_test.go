package desktop

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"testing"
	"unicode/utf16"

	"github.com/syndtr/goleveldb/leveldb/journal"
	"github.com/syndtr/goleveldb/leveldb/opt"
	"github.com/syndtr/goleveldb/leveldb/table"
)

type r2SelectionTestRow struct {
	key, value []byte
	delete     bool
}

func r2TestField(out, data []byte) []byte {
	return append(binary.AppendUvarint(out, uint64(len(data))), data...)
}

func r2TestIDBString(data string, prefix bool) []byte {
	units := utf16.Encode([]rune(data))
	var out []byte
	if prefix {
		out = binary.AppendUvarint(out, uint64(len(units)))
	}
	for _, unit := range units {
		out = binary.BigEndian.AppendUint16(out, unit)
	}
	return out
}

func r2TestV8String(out []byte, value string) []byte {
	return r2TestField(append(out, 'S'), []byte(value))
}

func r2TestV8Envelope() []byte {
	return []byte{1, 0xff, 21, 0xfe, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0xff, 15, 'o'}
}

func r2TestGlobal(game, path string) []byte {
	out := r2TestV8String(r2TestV8Envelope(), "id")
	out = append(out, 'I', 2)
	out = r2TestV8String(out, "settings")
	out = r2TestV8String(out, fmt.Sprintf("{\"dataDirectory\":%q,\"lastSelectedGame\":%q}", path, game))
	return append(out, '{', 2)
}

func r2TestGame(identifier, profile string) []byte {
	out := r2TestV8String(r2TestV8Envelope(), "identifier")
	out = r2TestV8String(out, identifier)
	out = r2TestV8String(out, "settings")
	out = r2TestV8String(out, fmt.Sprintf("{\"version\":2,\"lastSelectedProfile\":%q}", profile))
	return append(out, '{', 2)
}

func r2TestDBNameKey(origin string) []byte {
	key := append([]byte{0, 0, 0, 0, 201}, r2TestIDBString(origin, true)...)
	return append(key, r2TestIDBString("settings", true)...)
}

func r2TestGameKey(identifier string) []byte {
	return append([]byte{0, 1, 2, 1, 1}, r2TestIDBString(identifier, true)...)
}

func r2TestGlobalKey() []byte {
	return binary.LittleEndian.AppendUint64([]byte{0, 1, 1, 1, 3}, math.Float64bits(1))
}

func r2TestMetadata() []r2SelectionTestRow {
	return []r2SelectionTestRow{
		{r2TestDBNameKey("file__0"), []byte{1}, false},
		{[]byte{0, 1, 0, 0, 50, 1, 0}, r2TestIDBString("value", false), false},
		{[]byte{0, 1, 0, 0, 50, 2, 0}, r2TestIDBString("games", false), false},
		{[]byte{0, 1, 0, 0, 50, 1, 1}, append([]byte{0, 0, 1}, r2TestIDBString("id", true)...), false},
		{[]byte{0, 1, 0, 0, 50, 2, 1}, append([]byte{0, 0, 1}, r2TestIDBString("identifier", true)...), false},
	}
}

func r2TestBatch(seq uint64, rows ...r2SelectionTestRow) []byte {
	data := binary.LittleEndian.AppendUint64(nil, seq)
	data = binary.LittleEndian.AppendUint32(data, uint32(len(rows)))
	for _, row := range rows {
		if row.delete {
			data = r2TestField(append(data, 0), row.key)
		} else {
			data = r2TestField(append(data, 1), row.key)
			data = r2TestField(data, row.value)
		}
	}
	return data
}

func r2TestWriteFile(t *testing.T, root, name string, data []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, name), data, 0600); err != nil {
		t.Fatal(err)
	}
}

func r2TestJournal(t *testing.T, root, name string, records ...[]byte) {
	t.Helper()
	var buf bytes.Buffer
	writer := journal.NewWriter(&buf)
	for _, record := range records {
		part, err := writer.Next()
		if err == nil {
			_, err = part.Write(record)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	r2TestWriteFile(t, root, name, buf.Bytes())
}

func r2TestIndex(t *testing.T, root string, rows []r2SelectionTestRow) {
	t.Helper()
	sort.Slice(rows, func(i, j int) bool { return bytes.Compare(rows[i].key, rows[j].key) < 0 })
	var blob bytes.Buffer
	writer := table.NewWriter(&blob, &opt.Options{BlockSize: 192, Compression: opt.SnappyCompression})
	keys := make([][]byte, len(rows))
	for i, row := range rows {
		key := binary.LittleEndian.AppendUint64(bytes.Clone(row.key), uint64((i+1)<<8)|1)
		keys[i] = key
		if err := writer.Append(key, row.value); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	r2TestWriteFile(t, root, "000002.ldb", blob.Bytes())
	r2TestWriteFile(t, root, "CURRENT", []byte("MANIFEST-000001\n"))
	manifest := r2TestField([]byte{1}, []byte("idb_cmp1"))
	manifest = binary.AppendUvarint(append(manifest, 2, 3, 3, 4, 4), uint64(len(rows)))
	manifest = binary.AppendUvarint(append(manifest, 7, 0, 2), uint64(blob.Len()))
	manifest = r2TestField(manifest, keys[0])
	manifest = r2TestField(manifest, keys[len(keys)-1])
	r2TestJournal(t, root, "MANIFEST-000001", manifest)
	r2TestJournal(t, root, "000003.log")
}

func TestR2SelectionReadsOnlyCommittedPlanetCrafterRows(t *testing.T) {
	db := t.TempDir()
	rows := append(r2TestMetadata(),
		r2SelectionTestRow{r2TestGlobalKey(), r2TestGlobal(r2PlanetCrafterGame, ""), false},
		r2SelectionTestRow{r2TestGameKey(r2PlanetCrafterGame), r2TestGame(r2PlanetCrafterGame, "First"), false},
		// An unrelated row contains both selected-profile text and a broken
		// clone format. Neither should be consulted for this game's selection.
		r2SelectionTestRow{r2TestGameKey("OtherGame"), []byte("lastSelectedProfile:Unrelated"), false},
	)
	r2TestIndex(t, db, rows)
	want := func(name string) {
		t.Helper()
		state, err := readR2ProfileState(t.Context(), db)
		if err != nil || state.Game != r2PlanetCrafterGame || state.Profile != name {
			t.Fatalf("expected profile %q, got %q (%v)", name, state.Profile, err)
		}
	}
	want("First")
	r2TestJournal(t, db, "000003.log", r2TestBatch(32,
		r2SelectionTestRow{r2TestGameKey(r2PlanetCrafterGame), r2TestGame(r2PlanetCrafterGame, "Second ♫"), false}))
	want("Second ♫")
	// A new active journal can receive writes before the manifest rotates.
	r2TestJournal(t, db, "000006.log", r2TestBatch(64, r2SelectionTestRow{r2TestGameKey(r2PlanetCrafterGame), nil, true}))
	want("")
	members, err := os.ReadDir(db)
	if err != nil || len(members) != 5 {
		t.Fatalf("read created or removed database files: %v, %d", err, len(members))
	}
}

func TestR2SelectionRejectsBadJournalAndDuplicateDatabase(t *testing.T) {
	db := t.TempDir()
	rows := append(r2TestMetadata(),
		r2SelectionTestRow{r2TestGlobalKey(), r2TestGlobal(r2PlanetCrafterGame, ""), false},
		r2SelectionTestRow{r2TestGameKey(r2PlanetCrafterGame), r2TestGame(r2PlanetCrafterGame, "First"), false},
	)
	r2TestIndex(t, db, rows)
	r2TestJournal(t, db, "000003.log", r2TestBatch(32, r2SelectionTestRow{r2TestDBNameKey("other-origin"), []byte{2}, false}))
	if _, err := readR2ProfileState(t.Context(), db); !errors.Is(err, errR2SelectionDB) {
		t.Fatalf("ambiguous settings database should fail: %v", err)
	}
	r2TestWriteFile(t, db, "000003.log", []byte{0, 0, 0, 0, 8, 0, 1, 1})
	if _, err := readR2ProfileState(t.Context(), db); !errors.Is(err, errR2SelectionDB) {
		t.Fatalf("truncated batch should fail: %v", err)
	}
}

func TestR2SelectionReadsFreshManifestWithZeroLog(t *testing.T) {
	db := t.TempDir()
	r2TestWriteFile(t, db, "CURRENT", []byte("MANIFEST-000001\r\n"))
	manifest := r2TestField([]byte{1}, []byte("idb_cmp1"))
	manifest = append(manifest, 2, 0, 3, 2, 4, 0)
	r2TestJournal(t, db, "MANIFEST-000001", manifest)
	rows := append(r2TestMetadata(),
		r2SelectionTestRow{r2TestGlobalKey(), r2TestGlobal(r2PlanetCrafterGame, ""), false},
		r2SelectionTestRow{r2TestGameKey(r2PlanetCrafterGame), r2TestGame(r2PlanetCrafterGame, "Fresh"), false},
	)
	r2TestJournal(t, db, "000003.log", r2TestBatch(1, rows...))
	if state, err := readR2ProfileState(t.Context(), db); err != nil || state.Profile != "Fresh" {
		t.Fatalf("fresh manager selection missing: %v", err)
	}
}

func TestR2SelectionFollowsSafeSelectedFolder(t *testing.T) {
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	loc := r2ManagerLocation{filepath.Join(parent, "db"), filepath.Join(parent, "data")}
	if err := os.Mkdir(loc.db, 0700); err != nil {
		t.Fatal(err)
	}
	roots := make(map[string]string)
	for _, name := range []string{"First", "Second"} {
		dir := filepath.Join(loc.data, r2PlanetCrafterGame, "profiles", name)
		root := filepath.Join(dir, "BepInEx")
		roots[name] = root
		for _, folder := range []string{filepath.Join(root, "plugins"), filepath.Join(dir, "_state")} {
			if err := os.MkdirAll(folder, 0700); err != nil {
				t.Fatal(err)
			}
		}
		r2TestWriteFile(t, dir, "mods.yml", []byte("- manifestVersion: 1\n  name: Publisher-Plugin\n  enabled: true\n  versionNumber: {major: 1, minor: 0, patch: 0}\n"))
		r2TestWriteFile(t, dir, "_state/installation_state.yml", []byte("currentState: []\n"))
	}
	// Honour the explicit saved data directory, including when it differs
	// from where this installation normally stores its profiles.
	defaultLocation := r2ManagerLocation{loc.db, filepath.Join(parent, "unrelated")}
	rows := append(r2TestMetadata(),
		r2SelectionTestRow{r2TestGlobalKey(), r2TestGlobal(r2PlanetCrafterGame, loc.data), false},
		r2SelectionTestRow{r2TestGameKey(r2PlanetCrafterGame), r2TestGame(r2PlanetCrafterGame, "First"), false},
	)
	r2TestIndex(t, loc.db, rows)
	want := func(name, hint string) string {
		t.Helper()
		got, err := readR2ManagerSelectionAt(t.Context(), hint, "r2modman", []r2ManagerLocation{defaultLocation})
		if err != nil || got.Name != name || got.Root != roots[name] ||
			got.Status != managerSelectionReady || !modpackSHA256Pattern.MatchString(got.Selection) {
			t.Fatalf("profile %s not ready: %+v (%v)", name, got, err)
		}
		return got.Selection
	}
	before := want("First", "")
	r2TestJournal(t, loc.db, "000003.log", r2TestBatch(100,
		r2SelectionTestRow{r2TestGameKey(r2PlanetCrafterGame), r2TestGame(r2PlanetCrafterGame, "Second"), false}))
	if after := want("Second", roots["First"]); after == before {
		t.Fatal("manager selection token did not change on profile switch")
	}
	r2TestJournal(t, loc.db, "000007.log", r2TestBatch(120,
		r2SelectionTestRow{r2TestGameKey(r2PlanetCrafterGame), r2TestGame(r2PlanetCrafterGame, "../First"), false}))
	if _, err := readR2ManagerSelectionAt(t.Context(), roots["First"], "r2modman", []r2ManagerLocation{defaultLocation}); err == nil {
		t.Fatal("selected profile outside the manager directory must fail")
	}
}
