package repair

import (
	"io/fs"
	"os"
	"syscall"
	"unsafe"
)

var lockFileEx = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func tryLock(file *os.File) error {
	var offset syscall.Overlapped
	const exclusiveAndNonblocking = 3
	r, _, err := lockFileEx.Call(file.Fd(), exclusiveAndNonblocking, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
	if r == 0 {
		return err
	}
	return nil
}

func isLink(info fs.FileInfo) bool {
	attr, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return info.Mode()&os.ModeSymlink != 0 || (ok && attr.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0)
}

// Windows cannot flush directory handles through os.File.Sync.
func syncDir(_ *os.Root, _ string) error { return nil }
