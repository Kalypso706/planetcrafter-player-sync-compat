package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"unsafe"
)

var lockFile = syscall.NewLazyDLL("kernel32.dll").NewProc("LockFileEx")

func acquire(root string) (*os.File, bool, error) {
	path := filepath.Join(root, "launcher.lock")
	if info, err := os.Lstat(path); err == nil && reparsePoint(info) {
		return nil, false, errors.New("desktop launch lock is a reparse point")
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, false, err
	}
	var offset syscall.Overlapped
	// LOCKFILE_EXCLUSIVE_LOCK | LOCKFILE_FAIL_IMMEDIATELY.
	ok, _, err := lockFile.Call(f.Fd(), 3, 0, 1, 0, uintptr(unsafe.Pointer(&offset)))
	if ok == 0 {
		_ = f.Close()
		const lockViolation = syscall.Errno(33)
		return nil, errors.Is(err, lockViolation), err
	}
	return f, false, nil
}

func reparsePoint(info os.FileInfo) bool {
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return info.Mode()&os.ModeSymlink != 0 || ok && data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func monitorConnectionRefused(err error) bool {
	const wsaConnectionRefused = syscall.Errno(10061)
	return errors.Is(err, wsaConnectionRefused)
}

func hideMonitorConsole(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000} // CREATE_NO_WINDOW
}
