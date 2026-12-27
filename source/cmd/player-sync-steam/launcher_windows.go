package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const invitePreparationTimeout = 6 * time.Minute

func launchFromSteam(args []string) (int, error) {
	if len(args) == 0 {
		return 1, errors.New("Steam did not pass a game command")
	}
	wrappedByProton := args[0] == protonGuestFlag
	if wrappedByProton {
		args = args[1:]
	}
	if len(args) == 0 || !gameExecutable(args[0]) {
		if wrappedByProton {
			return 1, errors.New("the Proton launch did not identify the Planet Crafter Steam session")
		}
		return waitForCommand(args)
	}
	connect := connectFromSteam(args[1:])
	if connect == "" {
		if wrappedByProton {
			return 1, errors.New("Proton did not pass a Planet Crafter invitation")
		}
		return waitForCommand(args)
	}
	if !planetCrafterProcess() {
		return 1, errors.New("Steam did not identify the Planet Crafter invitation")
	}
	return runInvitedGame(args[0], connect)
}

func runInvitedGame(game, connect string) (int, error) {
	if !validGamePath(game) {
		return 1, errors.New("the Steam invitation did not specify an installed Planet Crafter executable")
	}
	ctx, cancel := context.WithTimeout(context.Background(), invitePreparationTimeout)
	defer cancel()
	fmt.Fprintln(os.Stderr, "Player Sync: preparing the host's mods before launch.")
	assembly, generation, err := prepareGuest(ctx, game, connect)
	if err != nil {
		return 1, errors.New("could not prepare the guest profile. Check the Player Sync desktop for details")
	}
	if !validStagedPreloader(assembly) || !validPreparationID(generation) {
		return 1, errors.New("Player Sync did not provide a staged profile")
	}
	if err := ctx.Err(); err != nil {
		return 1, errors.New("the Steam invitation expired before the game started")
	}
	cancel()
	fmt.Fprintln(os.Stderr, "Player Sync: host mods ready. Starting Planet Crafter.")
	return waitForCommand([]string{game, "--doorstop-enabled", "true", "--doorstop-target-assembly", assembly,
		"+connect", "playersync-" + generation})
}

func validStagedPreloader(path string) bool {
	return filepath.IsAbs(path) && !strings.ContainsAny(path, "\x00\r\n") &&
		strings.EqualFold(filepath.Base(path), "BepInEx.Preloader.dll") &&
		strings.EqualFold(filepath.Base(filepath.Dir(path)), "core") && regularFile(path)
}

func validPreparationID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, char := range id {
		if (char < '0' || char > '9') && (char < 'a' || char > 'f') {
			return false
		}
	}
	return true
}
