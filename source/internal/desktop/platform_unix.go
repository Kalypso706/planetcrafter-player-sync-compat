//go:build linux

package desktop

import (
	"context"
	"os"
	"strconv"
	"strings"
	"syscall"
)

func gameRunning(ctx context.Context) (bool, error) {
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, p := range procs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if _, err := strconv.Atoi(p.Name()); err != nil {
			continue
		}
		base := "/proc/" + p.Name() + "/"
		comm, err := os.ReadFile(base + "comm")
		if err != nil {
			continue
		}
		if strings.Contains(strings.ToLower(string(comm)), "planet crafter") {
			return true, nil
		}
		if strings.Contains(strings.ToLower(string(comm)), "wine") {
			cmd, _ := os.ReadFile(base + "cmdline")
			if winePlanetCrafterProcess(string(cmd)) {
				return true, nil
			}
		}
	}
	return false, nil
}

func winePlanetCrafterProcess(cmdline string) bool {
	cmdline = strings.ToLower(cmdline)
	// The Proton helper receives the game path as data before it starts
	// Planet Crafter. Count the game process itself once it exists.
	if before, _, helperMode := strings.Cut(cmdline, "\x00--proton-guest\x00"); helperMode {
		arg := before[strings.LastIndexByte(before, 0)+1:]
		if arg[strings.LastIndexAny(arg, "\\/")+1:] == "player-sync-steam.exe" {
			return false
		}
	}
	return strings.Contains(cmdline, "planet crafter.exe")
}

func bridgeHardLink(_ *os.File, file os.FileInfo) (bool, error) {
	stat, ok := file.Sys().(*syscall.Stat_t)
	if !ok {
		return true, os.ErrInvalid
	}
	return stat.Nlink > 1, nil
}

func bridgeReparse(file os.FileInfo) bool { return file.Mode()&os.ModeSymlink != 0 }
