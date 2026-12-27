package desktop

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInitializationRecoveryUsesDeployedVortexOwner(t *testing.T) {
	// The requested manager was absent on the test VM. Identifying the
	// actual owner is more useful than asking to install another manager.
	installed := []installedManager{{ID: "vortex"}}
	manager, err := resolveInitializationManager("unknown", "thunderstore", true, installed)
	var recovery *initializationRecovery
	if manager != "" || !errors.As(err, &recovery) || recovery.action != recoveryUseVortex {
		t.Fatalf("manager = %q, recovery = %v", manager, err)
	}
	if !strings.Contains(err.Error(), "Select Vortex") {
		t.Fatalf("missing suggested owner: %v", err)
	}
}

func TestInitializationRecoveryUsesVortexPackageOwnership(t *testing.T) {
	for _, tc := range []struct {
		name       string
		owner      string
		bridgePath string
		deployed   string
		action     string
		message    string
	}{
		{"standalone mismatch", "PlayerSync-previous", "plugins/Local-PlayerSync/PlayerSyncPlugin.dll", "active", recoveryReviewBridge, "update the existing bridge in Vortex"},
		{"combined mismatch", "PlayerSync-Prerequisites-00112233445566778899aabbccddeeff", "plugins/Local-PlayerSync/PlayerSyncPlugin.dll", "active", recoveryReviewBridge, "review the bridge update"},
		{"shared owner", "BepInEx-previous", "plugins/Local-PlayerSync/PlayerSyncPlugin.dll", "active", recoveryReviewBridge, "review the bridge update"},
		{"untracked bridge", "", "plugins/Local-PlayerSync/PlayerSyncPlugin.dll", "active", recoveryReviewDeployment, "could not verify which Vortex package"},
		{"missing bridge", "", "", "active", recoveryReviewBridge, "PlayerSyncPlugin.dll is missing"},
		{"different deployed profile", "", "", "other", recoveryReviewDeployment, "Deploy the active profile"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			game, staging := t.TempDir(), t.TempDir()
			profile := vortexGameProfiles{
				Path: game, GameID: "planetcrafter", Instance: "vortex-test",
				StagingPath: staging, ActiveID: "active", DeployedID: tc.deployed,
			}
			root := filepath.Join(game, "BepInEx")
			writeManifest := func(folder string, files []map[string]string) {
				t.Helper()
				target := filepath.Join(root, folder)
				if err := os.MkdirAll(target, 0700); err != nil {
					t.Fatal(err)
				}
				writeVortexTestJSON(t, filepath.Join(target, "vortex.deployment.test.json"), map[string]any{
					"version": 1, "instance": profile.Instance, "gameId": profile.GameID,
					"targetPath": target, "stagingPath": staging, "deploymentMethod": "hardlink_activator",
					"files": files,
				})
			}
			writeManifest("core", []map[string]string{{"source": "BepInEx-previous", "relPath": "BepInEx.dll"}})
			if tc.owner != "" {
				writeManifest("plugins", []map[string]string{{"source": tc.owner, "relPath": "Local-PlayerSync/PlayerSyncPlugin.dll"}})
			}
			view := setupInspection{
				Root: root, Manager: "vortex", BepInEx: true, ModConfMenu: true,
				f7View: f7View{
					F7Ownership: "external", F7FlagsVerified: true, F7Path: tc.bridgePath,
				},
			}
			if tc.bridgePath == "" {
				view.F7Ownership, view.F7Export = "absent", true
			}
			err := reviewVortexDependencies(view, "1.1.6", profile)
			var recovery *initializationRecovery
			if !errors.As(err, &recovery) || recovery.action != tc.action || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("want %s with %q, got %v", tc.action, tc.message, err)
			}
			if strings.Contains(err.Error(), game) || strings.Contains(err.Error(), staging) {
				t.Fatalf("recovery exposed local paths: %s", err)
			}
		})
	}
}
