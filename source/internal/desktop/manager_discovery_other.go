//go:build !windows

package desktop

func registeredManagerExecutables(_, _ string) []string { return nil }
