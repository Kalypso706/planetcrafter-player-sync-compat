package desktop

import "context"

func steamSetupProcessRunning(ctx context.Context) (bool, error) {
	// SteamService can remain running after the client closes. Only client,
	// startup and shutdown processes hold the account's launch options.
	for _, name := range []string{"steam.exe", "steamsetup.exe", "steamwebhelper.exe", "steamerrorreporter.exe", "steamerrorreporter64.exe"} {
		if running, err := windowsProcessRunning(ctx, name); running || err != nil {
			return running, err
		}
	}
	return false, ctx.Err()
}
