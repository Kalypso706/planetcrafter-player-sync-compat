//go:build windows

package desktop

import (
	"context"
	"errors"
	"os"
	"strings"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func gameRunning(ctx context.Context) (bool, error) {
	return windowsProcessRunning(ctx, "Planet Crafter.exe")
}

func windowsProcessRunning(ctx context.Context, name string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	if err := windows.Process32First(snapshot, &entry); err != nil {
		return false, err
	}
	for {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), name) {
			return true, nil
		}
		err := windows.Process32Next(snapshot, &entry)
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return false, ctx.Err()
		}
		if err != nil {
			return false, err
		}
	}
}

func bridgeHardLink(f *os.File, _ os.FileInfo) (bool, error) {
	var file syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &file); err != nil {
		return true, err
	}
	return file.NumberOfLinks > 1, nil
}

func bridgeReparse(file os.FileInfo) bool {
	info, ok := file.Sys().(*syscall.Win32FileAttributeData)
	return file.Mode()&os.ModeSymlink != 0 || (ok && info.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0)
}
