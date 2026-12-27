package desktop

import (
	"syscall"
	"unsafe"
)

func registeredSteamRoots() []string {
	subkey := syscall.StringToUTF16Ptr(`Software\Valve\Steam`)
	var roots []string
	for _, source := range []struct {
		key   syscall.Handle
		flags uint32
		value string
	}{
		{syscall.HKEY_CURRENT_USER, 0, "SteamPath"},
		{syscall.HKEY_LOCAL_MACHINE, syscall.KEY_WOW64_32KEY, "InstallPath"},
		{syscall.HKEY_LOCAL_MACHINE, syscall.KEY_WOW64_64KEY, "InstallPath"},
	} {
		var key syscall.Handle
		if err := syscall.RegOpenKeyEx(source.key, subkey, 0, syscall.KEY_QUERY_VALUE|source.flags, &key); err != nil {
			continue
		}
		var buffer [4096]uint16
		length := uint32(len(buffer) * 2)
		var kind uint32
		err := syscall.RegQueryValueEx(key, syscall.StringToUTF16Ptr(source.value), nil, &kind, (*byte)(unsafe.Pointer(&buffer[0])), &length)
		syscall.RegCloseKey(key)
		if err == nil && kind == syscall.REG_SZ && length%2 == 0 && length <= uint32(len(buffer)*2) {
			roots = append(roots, syscall.UTF16ToString(buffer[:length/2]))
		}
	}
	return roots
}
