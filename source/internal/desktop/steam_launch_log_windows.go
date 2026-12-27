package desktop

import "os"

func openSteamLaunchLog(root *os.Root) (*os.File, error) {
	return root.Open(steamLaunchLogPath)
}
