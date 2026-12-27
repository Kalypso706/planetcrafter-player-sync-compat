package desktop

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func r2BridgeManagerRunning(ctx context.Context, manager string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	processes, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, entry := range processes {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if _, err := strconv.Atoi(entry.Name()); err != nil {
			continue
		}
		name, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "comm"))
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if hostR2ManagerProcess(string(name), manager) {
			return true, nil
		}
	}
	return false, ctx.Err()
}
