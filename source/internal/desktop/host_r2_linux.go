package desktop

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

func hostR2CanonicalRoot(root string) (string, os.FileInfo, error) {
	resolved, err := filepath.EvalSymlinks(root)
	if err != nil || resolved != root {
		return "", nil, errors.New("The selected directory is missing or redirected.")
	}
	dir, err := openVortexAbsoluteDirectory(root)
	if err != nil {
		return "", nil, err
	}
	defer dir.Close()
	info, err := dir.Stat(".")
	return root, info, err
}

func hostR2ManagerRunning(ctx context.Context, manager string) (bool, error) {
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
		if err == nil && hostR2ManagerProcess(string(name), manager) {
			return true, nil
		}
	}
	return false, nil
}
