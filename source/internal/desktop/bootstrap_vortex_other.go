//go:build !windows

package desktop

func runningVortexBootstrapProcess(string) vortexBootstrapProcess {
	return vortexBootstrapProcess{}
}
