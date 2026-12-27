package desktop

import (
	"io/fs"
	"path/filepath"
	"syscall"
	"unsafe"
)

var vortexDriveType = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDriveTypeW")

func vortexLocalVolume(path string) bool {
	volume := filepath.VolumeName(path)
	if len(volume) != 2 || volume[1] != ':' {
		return false // UNC and Windows device namespace paths.
	}
	drive, err := syscall.UTF16PtrFromString(volume + `\`)
	if err != nil {
		return false
	}
	kind, _, _ := vortexDriveType.Call(uintptr(unsafe.Pointer(drive)))
	return kind == 2 || kind == 3 || kind == 5 || kind == 6
}

func vortexFileSymlink(info fs.FileInfo) bool {
	attr, ok := info.Sys().(*syscall.Win32FileAttributeData)
	return ok && info.Mode()&fs.ModeSymlink != 0 && attr.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY == 0
}
