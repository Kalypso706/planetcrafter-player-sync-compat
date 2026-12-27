//go:build windows

package desktop

import (
	"os"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestObservedSnapshotWindowsRetriesOnlyExactShareOrLockErrors(t *testing.T) {
	now := time.Now()
	for _, test := range []struct {
		name           string
		openError      error
		alwaysFail     bool
		attempts       uint64
		retry, failure snapshotReadIssue
	}{
		{"sharing", windows.ERROR_SHARING_VIOLATION, false, 2, snapshotSharing, ""},
		{"lock", windows.ERROR_LOCK_VIOLATION, false, 2, snapshotSharing, ""},
		{"persistent sharing", windows.ERROR_SHARING_VIOLATION, true, 2, snapshotSharing, snapshotSharing},
		{"permission", windows.ERROR_ACCESS_DENIED, true, 1, "", snapshotIO},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, _ := observedSnapshotFixture(t, "bindings.json", bindingFixture(t, now, 1))
			opens := 0
			leaf := snapshotLeafIO{
				open: func(root *os.Root, name string) (*os.File, error) {
					opens++
					if opens == 1 || test.alwaysFail {
						return nil, &os.PathError{Op: "open", Path: name, Err: test.openError}
					}
					return openObservedSnapshotLeaf(root, name)
				},
				lstat: (*os.Root).Lstat,
			}
			doc, err, read := readObservedSnapshotWith(root, "bindings.json", bindingFileLimit,
				func(data []byte) (bindingDocument, error) { return parseBindings(data, now) }, leaf)
			if read != (snapshotReadObservation{attempts: test.attempts, retry: test.retry, terminal: test.failure}) ||
				(err == nil) != (test.failure == "") || (doc.Session == bindingTestSession) != (test.failure == "") {
				t.Fatalf("unexpected leaf contention classification: %+v, %v", read, err)
			}
		})
	}
}
