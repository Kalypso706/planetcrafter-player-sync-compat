//go:build windows

package desktop

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func openObservedSnapshotLeaf(root *os.Root, name string) (*os.File, error) {
	return root.Open(name)
}

func snapshotSharingViolation(err error) bool {
	return errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
}
