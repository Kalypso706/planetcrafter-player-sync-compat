//go:build !windows

package desktop

import (
	"os"
	"syscall"
)

func openObservedSnapshotLeaf(root *os.Root, name string) (*os.File, error) {
	return root.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
}

func snapshotSharingViolation(error) bool { return false }
