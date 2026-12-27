package desktop

import "context"

func r2BridgeManagerRunning(ctx context.Context, manager string) (bool, error) {
	return hostR2ManagerRunning(ctx, manager)
}
