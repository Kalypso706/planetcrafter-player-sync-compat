//go:build !windows

package desktop

import "context"

func vortexConnectorProcessRunning(context.Context) (bool, error) {
	return false, errVortexConnectorReview
}

func (*vortexConnectorRepair) requestIdleExit(context.Context, vortexBootstrapProcess) (bool, error) {
	return false, errVortexConnectorReview
}
