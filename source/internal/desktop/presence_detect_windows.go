package desktop

import (
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const steamPresenceReadFlags = os.O_RDONLY

func steamPresenceClient() (steamPresenceProcess, bool) {
	key, err := registry.OpenKey(registry.CURRENT_USER, `Software\Valve\Steam\ActiveProcess`, registry.QUERY_VALUE)
	if err != nil {
		return steamPresenceProcess{}, false
	}
	defer key.Close()
	pid, pidType, pidErr := key.GetIntegerValue("pid")
	account, accountType, accountErr := key.GetIntegerValue("ActiveUser")
	if pidErr != nil || accountErr != nil || pidType != registry.DWORD ||
		accountType != registry.DWORD || pid <= 1 || account == 0 {
		return steamPresenceProcess{}, false
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return steamPresenceProcess{}, false
	}
	defer windows.CloseHandle(handle)
	status, err := windows.WaitForSingleObject(handle, 0)
	if err != nil || status != uint32(windows.WAIT_TIMEOUT) {
		return steamPresenceProcess{}, false
	}
	var buffer [32768]uint16
	size := uint32(len(buffer))
	if err := windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size); err != nil {
		return steamPresenceProcess{}, false
	}
	image := windows.UTF16ToString(buffer[:size])
	var created, exited, kernel, user windows.Filetime
	if !strings.EqualFold(filepath.Base(image), "steam.exe") ||
		windows.GetProcessTimes(handle, &created, &exited, &kernel, &user) != nil {
		return steamPresenceProcess{}, false
	}
	processRoot, err := filepath.EvalSymlinks(filepath.Dir(image))
	if err != nil {
		return steamPresenceProcess{}, false
	}
	for _, path := range registeredSteamRoots() {
		if root, err := filepath.EvalSymlinks(path); err == nil && strings.EqualFold(processRoot, root) {
			return steamPresenceProcess{root: root, pid: int(pid), started: time.Unix(0, created.Nanoseconds()), account: uint32(account)}, true
		}
	}
	return steamPresenceProcess{}, false
}
