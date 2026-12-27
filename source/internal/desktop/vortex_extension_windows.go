package desktop

import (
	"context"
	"errors"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func vortexConnectorProcessRunning(ctx context.Context) (bool, error) {
	running, err := windowsProcessRunning(ctx, "Vortex.exe")
	if err != nil && ctx.Err() == nil {
		return false, errors.New("Player Sync could not verify that Vortex has closed.")
	}
	return running, err
}

type vortexCloseWindows struct {
	pid    uint32
	window windows.HWND
	count  int
}

var (
	vortexRepairUser32    = windows.NewLazySystemDLL("user32.dll")
	vortexWindowEnabled   = vortexRepairUser32.NewProc("IsWindowEnabled")
	vortexWindowClass     = vortexRepairUser32.NewProc("GetClassNameW")
	vortexPostMessage     = vortexRepairUser32.NewProc("PostMessageW")
	vortexFindCloseWindow = windows.NewCallback(func(hwnd windows.HWND, matches *vortexCloseWindows) uintptr {
		var pid uint32
		if _, err := windows.GetWindowThreadProcessId(hwnd, &pid); err == nil && pid == matches.pid &&
			windows.IsWindowVisible(hwnd) {
			matches.window = hwnd
			matches.count++
		}
		return 1
	})
)

// Send the same close request as the window's Close button. A hidden tray
// process, open dialog or ambiguous Vortex window requires the user's Quit.
func (repair *vortexConnectorRepair) requestIdleExit(ctx context.Context, process vortexBootstrapProcess) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if process.pid == 0 || process != repair.process || runningVortexBootstrapProcess(repair.manager.Executable) != process {
		return false, errVortexConnectorChanged
	}
	matches := vortexCloseWindows{pid: process.pid}
	err := windows.EnumWindows(vortexFindCloseWindow, unsafe.Pointer(&matches))
	runtime.KeepAlive(&matches)
	if err != nil || matches.count != 1 {
		return false, nil
	}
	if enabled, _, _ := vortexWindowEnabled.Call(uintptr(matches.window)); enabled == 0 {
		return false, nil
	}
	var class [128]uint16
	count, _, _ := vortexWindowClass.Call(uintptr(matches.window), uintptr(unsafe.Pointer(&class[0])), uintptr(len(class)))
	if count == 0 || count >= uintptr(len(class)) || windows.UTF16ToString(class[:count]) != "Chrome_WidgetWin_1" {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	var pid uint32
	if _, err := windows.GetWindowThreadProcessId(matches.window, &pid); err != nil || pid != process.pid ||
		runningVortexBootstrapProcess(repair.manager.Executable) != process {
		return false, errVortexConnectorChanged
	}
	const wmClose = 0x0010
	posted, _, _ := vortexPostMessage.Call(uintptr(matches.window), wmClose, 0, 0)
	return posted != 0, nil
}
