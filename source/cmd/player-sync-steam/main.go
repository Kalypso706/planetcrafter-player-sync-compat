// Command player-sync-steam runs as part of Planet Crafter's Steam launch.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

const (
	planetCrafterAppID = "1284190"
	planetCrafterExe   = "Planet Crafter.exe"
	protonGuestFlag    = "--proton-guest"
)

func main() {
	status, err := launchFromSteam(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "Player Sync:", err)
		os.Exit(1)
	}
	os.Exit(status)
}

// Accept the native code as a bare argument or in a +connect pair. Player
// Sync's own +connect marker deliberately does not match the native shape.
func connectFromSteam(args []string) string {
	switch {
	case len(args) == 1 && validInviteCode(args[0]):
		return args[0]
	case len(args) == 2 && args[0] == "+connect" && validInviteCode(args[1]):
		return args[1]
	default:
		return ""
	}
}

func validInviteCode(code string) bool {
	if len(code) < 5 || len(code) > 16 {
		return false
	}
	const alphabet = "ABCDEFGHJKMNPQRSTUVWXYZabcdefghjkmnpqrstuvxyz234"
	host, suffix := code[:len(code)-4], code[len(code)-4:]
	for _, char := range host {
		if !strings.ContainsRune(alphabet, char) {
			return false
		}
	}
	for _, char := range suffix {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

func appIsPlanetCrafter(appID, gameID string) bool {
	return (appID == planetCrafterAppID || gameID == planetCrafterAppID) &&
		(appID == "" || appID == planetCrafterAppID) && (gameID == "" || gameID == planetCrafterAppID)
}

func planetCrafterProcess() bool {
	return appIsPlanetCrafter(os.Getenv("SteamAppId"), os.Getenv("SteamGameId"))
}

func gameExecutable(path string) bool {
	return strings.EqualFold(filepath.Base(path), planetCrafterExe)
}

func validGamePath(path string) bool {
	return filepath.IsAbs(path) && !strings.ContainsAny(path, "\x00\r\n") && gameExecutable(path) && regularFile(path)
}

func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

// Reuse Steam's argument vector without parsing it as a shell command.
func waitForCommand(args []string) (int, error) {
	cmd := exec.Command(args[0], args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0, nil
	case errors.As(err, &exit):
		return exit.ExitCode(), nil
	default:
		// Process errors can contain install paths or argument text.
		return 1, errors.New("Steam's game command could not start")
	}
}
