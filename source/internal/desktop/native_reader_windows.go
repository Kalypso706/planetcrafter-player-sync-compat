package desktop

import (
	"os/exec"
	"syscall"
)

func hideTemplateReader(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true} }
