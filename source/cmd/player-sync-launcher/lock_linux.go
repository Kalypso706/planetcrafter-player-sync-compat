package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

func acquire(root string) (*os.File, bool, error) {
	f, err := os.OpenFile(filepath.Join(root, "launcher.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, false, err
	}
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if err != nil {
		_ = f.Close()
		return nil, errors.Is(err, syscall.EWOULDBLOCK), err
	}
	return f, false, nil
}

func reparsePoint(info os.FileInfo) bool {
	return info.Mode()&os.ModeSymlink != 0
}

func monitorConnectionRefused(err error) bool {
	return errors.Is(err, syscall.ECONNREFUSED)
}

func hideMonitorConsole(*exec.Cmd) {}
