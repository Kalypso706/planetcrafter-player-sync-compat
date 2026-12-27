package desktop

import (
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func runningVortexBootstrapProcess(executable string) vortexBootstrapProcess {
	var session uint32
	if !filepath.IsAbs(executable) || windows.ProcessIdToSessionId(windows.GetCurrentProcessId(), &session) != nil {
		return vortexBootstrapProcess{}
	}
	snapshot, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return vortexBootstrapProcess{}
	}
	defer windows.CloseHandle(snapshot)
	var entry windows.ProcessEntry32
	entry.Size = uint32(unsafe.Sizeof(entry))
	var primary vortexBootstrapProcess
	for err = windows.Process32First(snapshot, &entry); err == nil; err = windows.Process32Next(snapshot, &entry) {
		if !strings.EqualFold(windows.UTF16ToString(entry.ExeFile[:]), filepath.Base(executable)) {
			continue
		}
		process := readVortexBootstrapProcess(entry.ProcessID, session, executable)
		// Electron runs several processes from the same executable. The
		// manager process precedes its renderers and GPU helpers.
		if process.pid != 0 && (primary.pid == 0 || process.started.Before(primary.started)) {
			primary = process
		}
	}
	return primary
}

func readVortexBootstrapProcess(pid, session uint32, executable string) vortexBootstrapProcess {
	var observedSession uint32
	if windows.ProcessIdToSessionId(pid, &observedSession) != nil || observedSession != session {
		return vortexBootstrapProcess{}
	}
	handle, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.SYNCHRONIZE, false, pid)
	if err != nil {
		return vortexBootstrapProcess{}
	}
	defer windows.CloseHandle(handle)
	var buffer [32768]uint16
	size := uint32(len(buffer))
	if windows.QueryFullProcessImageName(handle, 0, &buffer[0], &size) != nil {
		return vortexBootstrapProcess{}
	}
	image := windows.UTF16ToString(buffer[:size])
	if !strings.EqualFold(filepath.Base(image), filepath.Base(executable)) ||
		!sameVortexDirectory(filepath.Dir(image), filepath.Dir(executable)) {
		return vortexBootstrapProcess{}
	}
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(handle, &created, &exited, &kernel, &user) != nil {
		return vortexBootstrapProcess{}
	}
	status, err := windows.WaitForSingleObject(handle, 0)
	if err != nil || status != uint32(windows.WAIT_TIMEOUT) {
		return vortexBootstrapProcess{}
	}
	return vortexBootstrapProcess{pid: pid, started: time.Unix(0, created.Nanoseconds())}
}
