package desktop

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const steamPresenceReadFlags = os.O_RDONLY | syscall.O_NONBLOCK

func steamPresenceClient() (steamPresenceProcess, bool) {
	home, err := os.UserHomeDir()
	if err != nil || !filepath.IsAbs(home) {
		return steamPresenceProcess{}, false
	}
	boot := steamPresenceBootTime()
	if boot.IsZero() {
		return steamPresenceProcess{}, false
	}
	roots := discoverySteamRoots()
	dirs := []string{
		filepath.Join(home, ".steam"),
		filepath.Join(home, ".var", "app", "com.valvesoftware.Steam", ".steam"),
	}
	dirs = append(dirs, roots...)
	var process steamPresenceProcess
	for _, dir := range dirs {
		pid := steamPresencePID(dir)
		if pid == 0 || pid == process.pid {
			continue
		}
		current, ok := steamPresenceLinuxProcess(pid, boot, roots)
		if !ok {
			continue
		}
		if process.pid != 0 {
			return steamPresenceProcess{}, false
		}
		process = current
	}
	return process, process.pid != 0
}

func steamPresencePID(dir string) int {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return 0
	}
	defer root.Close()
	raw, exists, err := readF7File(root, "steam.pid", 20)
	if err != nil || !exists {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
	if err != nil || pid <= 1 {
		return 0
	}
	return pid
}

func steamPresenceBootTime() time.Time {
	raw, err := os.ReadFile("/proc/stat")
	if err != nil {
		return time.Time{}
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, "btime "); ok {
			seconds, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
			if err == nil && seconds > 0 {
				return time.Unix(seconds, 0)
			}
		}
	}
	return time.Time{}
}

func steamPresenceLinuxProcess(pid int, boot time.Time, roots []string) (steamPresenceProcess, bool) {
	dir := filepath.Join("/proc", strconv.Itoa(pid))
	info, err := os.Stat(dir)
	if err != nil {
		return steamPresenceProcess{}, false
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(stat.Uid) != os.Geteuid() {
		return steamPresenceProcess{}, false
	}
	image, err := os.Readlink(filepath.Join(dir, "exe"))
	if err != nil || filepath.Base(image) != "steam" {
		return steamPresenceProcess{}, false
	}
	started := steamPresenceLinuxStart(dir, boot)
	if started.IsZero() {
		return steamPresenceProcess{}, false
	}
	for _, path := range roots {
		root, err := filepath.EvalSymlinks(path)
		if err != nil {
			continue
		}
		imageWithinRoot, err := filepath.Rel(root, image)
		if err != nil {
			continue
		}
		switch imageWithinRoot {
		case "steamrt64/steam", "ubuntu12_32/steam":
			return steamPresenceProcess{root: root, pid: pid, started: started}, true
		}
	}
	return steamPresenceProcess{}, false
}

func steamPresenceLinuxStart(dir string, boot time.Time) time.Time {
	raw, err := os.ReadFile(filepath.Join(dir, "stat"))
	if err != nil {
		return time.Time{}
	}
	// /proc/PID/stat reports field 22 (starttime) in USER_HZ, 100 ticks
	// per second on the x86 Linux clients this project ships.
	line := string(raw)
	endName := strings.LastIndexByte(line, ')')
	if endName < 0 {
		return time.Time{}
	}
	fields := strings.Fields(line[endName+1:])
	if len(fields) <= 19 || fields[0] == "Z" || fields[0] == "X" {
		return time.Time{}
	}
	ticks, err := strconv.ParseInt(fields[19], 10, 64)
	if err != nil || ticks <= 0 || ticks > int64(time.Since(boot)/(10*time.Millisecond))+100 {
		return time.Time{}
	}
	return boot.Add(time.Duration(ticks) * 10 * time.Millisecond)
}
