//go:build !windows

package desktop

import "os/exec"

func hideTemplateReader(cmd *exec.Cmd) {}
