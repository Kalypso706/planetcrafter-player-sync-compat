package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

func observedSnapshotFixture(t *testing.T, name string, contents []byte) (*os.Root, string) {
	t.Helper()
	root := temporaryRoot(t)
	dir := filepath.Join(root.Name(), "PlayerSync")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, contents, 0600); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func replaceObservedFixture(t *testing.T, path string, contents []byte) {
	t.Helper()
	temp, err := os.CreateTemp(filepath.Dir(path), "fixture-update-")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := temp.Write(contents); err != nil {
		_ = temp.Close()
		t.Fatal(err)
	}
	if err := temp.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		t.Fatal(err)
	}
}

func TestObservedSnapshotRetriesOrdinaryReplacements(t *testing.T) {
	for _, point := range []string{"before open", "after read"} {
		t.Run(point, func(t *testing.T) {
			now := time.Now()
			root, path := observedSnapshotFixture(t, "bindings.json", bindingFixture(t, now, 1))
			next := bindingFixture(t, now, 2)
			opens, stats, decodes := 0, 0, 0
			leaf := snapshotLeafIO{
				open: func(dir *os.Root, name string) (*os.File, error) {
					opens++
					if point == "before open" && opens == 1 {
						replaceObservedFixture(t, path, next)
					}
					return openObservedSnapshotLeaf(dir, name)
				},
				lstat: func(dir *os.Root, name string) (os.FileInfo, error) {
					stats++
					if point == "after read" && stats == 2 {
						replaceObservedFixture(t, path, next)
					}
					return dir.Lstat(name)
				},
			}
			doc, err, read := readObservedSnapshotWith(root, "bindings.json", bindingFileLimit,
				func(data []byte) (bindingDocument, error) {
					decodes++
					return parseBindings(data, now)
				}, leaf)
			if err != nil || read != (snapshotReadObservation{attempts: 2, retry: snapshotReplacement}) ||
				opens != 2 || decodes != 1 || len(doc.Rows) != 2 {
				t.Fatalf("replacement did not return one current decoded snapshot: %+v, %v", read, err)
			}
		})
	}
}

func TestObservedSnapshotDoesNotRetryInvalidDataOrExhaustedReplacement(t *testing.T) {
	now := time.Now()
	for _, test := range []struct {
		label       string
		replacement []byte
		repeat      bool
		want        snapshotReadIssue
		decodes     int
	}{
		{"invalid JSON after replacement", []byte(`{"schema":`), false, snapshotInvalid, 1},
		{"invalid UTF-8 after replacement", []byte{0xff}, false, snapshotEncoding, 0},
		{"second replacement", bindingFixture(t, now, 2), true, snapshotReplacement, 0},
	} {
		t.Run(test.label, func(t *testing.T) {
			root, path := observedSnapshotFixture(t, "bindings.json", bindingFixture(t, now, 1))
			opens, decodes := 0, 0
			leaf := snapshotLeafIO{
				open: func(dir *os.Root, name string) (*os.File, error) {
					opens++
					if opens == 1 || test.repeat {
						replaceObservedFixture(t, path, test.replacement)
					}
					return openObservedSnapshotLeaf(dir, name)
				},
				lstat: (*os.Root).Lstat,
			}
			doc, err, read := readObservedSnapshotWith(root, "bindings.json", bindingFileLimit,
				func(data []byte) (bindingDocument, error) {
					decodes++
					return parseBindings(data, now)
				}, leaf)
			if err == nil || read != (snapshotReadObservation{attempts: 2, retry: snapshotReplacement, terminal: test.want}) ||
				opens != 2 || decodes != test.decodes || doc.Session != "" {
				t.Fatalf("invalid snapshot returned or retried incorrectly: %+v, %v", read, err)
			}
		})
	}
}

func TestObservedSnapshotNeverRetriesMissingUnsafeOrMalformedLeaf(t *testing.T) {
	now := time.Now()
	const limit = 1024
	for _, test := range []struct {
		label   string
		content []byte
		change  func(*testing.T, string)
		want    snapshotReadIssue
	}{
		{"missing", nil, func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
		}, snapshotMissing},
		{"directory", nil, func(t *testing.T, path string) {
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(path, 0700); err != nil {
				t.Fatal(err)
			}
		}, snapshotMode},
		{"symbolic link", bindingFixture(t, now, 1), func(t *testing.T, path string) {
			old := path + ".target"
			if err := os.Rename(path, old); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Base(old), path); err != nil {
				t.Skipf("symbolic links unavailable: %v", err)
			}
		}, snapshotRedirect},
		{"oversized", make([]byte, limit+1), nil, snapshotSize},
		{"UTF-8", []byte{0xff}, nil, snapshotEncoding},
		{"JSON", []byte(`{"broken"`), nil, snapshotInvalid},
	} {
		t.Run(test.label, func(t *testing.T) {
			root, path := observedSnapshotFixture(t, "bindings.json", test.content)
			if test.change != nil {
				test.change(t, path)
			}
			_, err, read := readObservedSnapshot(root, "bindings.json", limit, func(data []byte) (bindingDocument, error) {
				return parseBindings(data, now)
			})
			if err == nil || read != (snapshotReadObservation{attempts: 1, terminal: test.want}) ||
				(errors.Is(err, os.ErrNotExist) != (test.want == snapshotMissing)) {
				t.Fatalf("unsafe leaf did not fail without a retry: %+v, %v", read, err)
			}
		})
	}
}

func TestObservedSnapshotDoesNotFollowReplacementDirectory(t *testing.T) {
	now := time.Now()
	const name = "bindings.json"
	root, path := observedSnapshotFixture(t, name, bindingFixture(t, now, 1))
	oldDir := filepath.Dir(path)
	stagedDir := filepath.Join(root.Name(), "incoming")
	if err := os.Mkdir(stagedDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stagedDir, name), bindingFixture(t, now, 2), 0600); err != nil {
		t.Fatal(err)
	}
	opens := 0
	leaf := snapshotLeafIO{
		open: func(pinned *os.Root, name string) (*os.File, error) {
			opens++
			if opens == 1 {
				if err := os.Rename(oldDir, oldDir+"-moved"); err != nil {
					if runtime.GOOS == "windows" {
						t.Skipf("filesystem cannot rename an open directory: %v", err)
					}
					t.Fatal(err)
				}
				if err := os.Rename(stagedDir, oldDir); err != nil {
					t.Fatal(err)
				}
			}
			return openObservedSnapshotLeaf(pinned, name)
		},
		lstat: (*os.Root).Lstat,
	}
	doc, err, read := readObservedSnapshotWith(root, name, bindingFileLimit,
		func(data []byte) (bindingDocument, error) { return parseBindings(data, now) }, leaf)
	if err == nil || read != (snapshotReadObservation{attempts: 1, terminal: snapshotDirectory}) || opens != 1 || doc.Session != "" {
		t.Fatalf("reader followed or accepted a replaced PlayerSync directory: %+v, %v", read, err)
	}
}

func TestObservedSnapshotBackgroundRetainsNoStaleRepairAuthority(t *testing.T) {
	now := time.Now()
	root := temporaryRoot(t)
	app := newPackExchangeTestApp(t, root.Name())
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	fileInF7Fixture(t, root, "PlayerSync/bindings.json", string(bindingFixture(t, now, 0)))
	receipt := liveRepairTestReceipt(t, app, now)
	encode := func(r liverepair.Receipt) []byte {
		t.Helper()
		out, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	fileInF7Fixture(t, root, "PlayerSync/"+liveRepairSnapshot, string(encode(receipt)))
	path := filepath.Join(root.Name(), "PlayerSync", liveRepairSnapshot)
	app.scanSessionState(t.Context())
	if _, current := app.liveRepairScopeAtLocked(time.Now()); current != root.Name() {
		t.Fatal("fixture did not begin with a verified receipt")
	}

	// A real replacement can leave a durable syntax error. Neither a retry
	// nor the former valid bytes may keep the repair scope current.
	replaceObservedFixture(t, path, []byte(`{"schema":`))
	app.scanSessionState(t.Context())
	if _, current := app.liveRepairScopeAtLocked(time.Now()); current != "" ||
		app.counters["Live repair snapshot read rejected invalid data"] != 1 ||
		app.counters["Live repair snapshot read attempts"] != 2 ||
		app.counters["Live repair snapshot read retries attempted"] != 0 ||
		app.counters["Live repair snapshots rejected"] != 1 {
		t.Fatal("invalid current evidence was hidden or retained old authority")
	}
	replaceObservedFixture(t, path, encode(receipt))
	app.scanSessionState(t.Context())
	if _, current := app.liveRepairScopeAtLocked(time.Now()); current != "" {
		t.Fatal("an earlier receipt restored authority after rejection")
	}
	receipt.Sequence++
	replaceObservedFixture(t, path, encode(receipt))
	// A root switch during a scan invalidates the captured scope even if the
	// same path becomes selected before the reader has finished.
	another := temporaryRoot(t)
	before := app.counters["Live repair snapshot read attempts"]
	app.checkGame = func(context.Context) (bool, error) {
		app.mu.Lock()
		defer app.mu.Unlock()
		app.setSessionRuntimeRootLocked(another.Name())
		app.setSessionRuntimeRootLocked("")
		return true, nil
	}
	app.scanSessionState(t.Context())
	if _, current := app.liveRepairScopeAtLocked(time.Now()); current != "" ||
		app.counters["Live repair snapshot read attempts"] != before {
		t.Fatal("superseded scan published authority or counters to the current root")
	}
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	app.scanSessionState(t.Context())
	if _, current := app.liveRepairScopeAtLocked(time.Now()); current != root.Name() {
		t.Fatal("fresh verified observation did not recover after rejection")
	}
}
