package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func launchFromSteam(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New("Steam did not pass a game command")
	}
	command, err := protonInviteCommand(args, os.Executable, planetCrafterProcess())
	if err != nil {
		return 1, err
	}
	args = command
	path, err := exec.LookPath(args[0])
	if err != nil || syscall.Exec(path, args, os.Environ()) != nil {
		return 1, errors.New("Steam's game command could not start")
	}
	return 0, nil
}

func protonInviteCommand(args []string, self func() (string, error), planetCrafter bool) ([]string, error) {
	proton := false
	for i, arg := range args {
		if filepath.Base(arg) == "proton" {
			proton = true
		}
		if !gameExecutable(arg) {
			continue
		}
		connect := connectFromSteam(args[i+1:])
		if connect == "" {
			return args, nil
		}
		if !planetCrafter {
			return nil, errors.New("Steam did not identify the Planet Crafter invitation")
		}
		if !proton || !validGamePath(arg) {
			return nil, errors.New("the Steam invitation did not specify a supported Planet Crafter installation under Proton")
		}
		helper, err := self()
		if err != nil {
			return nil, errors.New("the Player Sync Steam helper could not locate its installation")
		}
		windowsHelper := filepath.Join(filepath.Dir(helper), "player-sync-steam.exe")
		if !regularFile(windowsHelper) {
			return nil, errors.New("the Windows Steam helper is missing from the Player Sync installation")
		}
		// Keep the Steam Runtime and Proton command prefix. Proton can
		// start our helper by Unix path, and the helper sees the original
		// game as a Windows path through Wine's Unix filesystem drive.
		command := append([]string(nil), args[:i]...)
		return append(command, windowsHelper, protonGuestFlag, "Z:"+strings.ReplaceAll(arg, "/", "\\"), connect), nil
	}
	return args, nil
}
