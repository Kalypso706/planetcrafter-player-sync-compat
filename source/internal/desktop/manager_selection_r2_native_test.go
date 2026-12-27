package desktop

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// This opt-in check never writes to the manager or game. It reports only
// readiness and agreement with an optional, independently observed selection.
func TestR2SelectionNativeReadOnly(t *testing.T) {
	manager := os.Getenv("PLAYER_SYNC_NATIVE_SELECTION_MANAGER")
	if manager == "" {
		t.Skip("set PLAYER_SYNC_NATIVE_SELECTION_MANAGER to run the installed manager selection check")
	}
	if manager != "thunderstore" && manager != "r2modman" {
		t.Fatal("unsupported manager in installed manager selection check")
	}
	expected := os.Getenv("PLAYER_SYNC_NATIVE_SELECTION_EXPECTED")
	selection, err := readR2ManagerSelection(t.Context(), "", manager)
	if err != nil {
		if config, configErr := os.UserConfigDir(); configErr == nil {
			for _, location := range discoverR2SelectionLocations(manager, config) {
				s, readErr := readR2ProfileState(t.Context(), location.db)
				switch {
				case readErr == nil:
					t.Logf("settings verified; Planet Crafter selected=%t; profile present=%t", s.Game == r2PlanetCrafterGame, s.Profile != "")
				case errors.Is(readErr, fs.ErrNotExist):
					t.Log("settings are absent in this location")
				case errors.Is(readErr, errR2SelectionMoving):
					t.Log("settings changed while they were being checked")
				case errors.Is(readErr, errR2SelectionDB):
					t.Log(readErr)
				default:
					t.Log("settings folder could not be securely opened")
				}
			}
		}
		t.Fatalf("%s: %v", manager, err)
	}
	matched := expected == "" || selection.Name == expected || sameManagerSelectionRoot(selection.Root, filepath.Clean(expected))
	t.Logf("%s: usable=%t", manager, selection.Status == managerSelectionReady)
	if expected != "" {
		t.Logf("independently supplied selection matched=%t", matched)
	}
	if selection.Status != managerSelectionReady || !matched {
		t.Fatalf("manager selection is %s. %s", selection.Status, selection.Message)
	}
}
