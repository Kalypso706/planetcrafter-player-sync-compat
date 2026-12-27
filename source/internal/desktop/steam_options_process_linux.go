package desktop

import (
	"context"
	"os"
	"strconv"
	"strings"
)

func steamSetupProcessRunning(ctx context.Context) (bool, error) {
	procs, err := os.ReadDir("/proc")
	if err != nil {
		return false, err
	}
	for _, process := range procs {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if _, err := strconv.Atoi(process.Name()); err != nil {
			continue
		}
		raw, err := os.ReadFile("/proc/" + process.Name() + "/comm")
		if err != nil {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(string(raw))) {
		case "steam", "steam.sh", "steam.exe", "steamwebhelper", "steamerrorrepor":
			return true, nil
		}
	}
	return false, ctx.Err()
}
