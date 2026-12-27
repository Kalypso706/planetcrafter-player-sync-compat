package desktop

import (
	"errors"

	"golang.org/x/sys/windows"
)

func sessionRecoveryOwnerGone(pid int) (bool, error) {
	if uint64(pid) > uint64(^uint32(0)) {
		return false, windows.ERROR_INVALID_PARAMETER
	}
	handle, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if errors.Is(err, windows.ERROR_INVALID_PARAMETER) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	defer windows.CloseHandle(handle)
	status, err := windows.WaitForSingleObject(handle, 0)
	return status == windows.WAIT_OBJECT_0, err
}
