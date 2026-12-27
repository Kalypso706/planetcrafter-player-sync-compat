package desktop

import (
	"os"
	"syscall"
)

func openSteamLaunchLog(root *os.Root) (*os.File, error) {
	return root.OpenFile(steamLaunchLogPath, os.O_RDONLY|syscall.O_NONBLOCK, 0)
}
