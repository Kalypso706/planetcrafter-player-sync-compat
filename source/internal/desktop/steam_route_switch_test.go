package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func switchRouteFixture(t *testing.T, manager string) (app *App, starts []string, game string, initial steamRoutePlan) {
	t.Helper()
	app, steam, game := steamRouteFixture(t, manager, "windows")
	starts = []string{steam}
	writeSteamFixture(t, filepath.Join(game, steamDoorstopName), steamRouteFixtureINI)
	plan := app.planSteamRoute(t.Context(), starts, "windows")
	if _, err := app.changeSteamRouteFor(t.Context(), "enable", plan.Revision, starts, "windows"); err != nil {
		t.Fatal(err)
	}
	return app, starts, game, app.planSteamRoute(t.Context(), starts, "windows")
}

func selectSteamRouteFixtureProfile(t *testing.T, app *App, name, manager string) string {
	t.Helper()
	profile := filepath.Join(filepath.Dir(filepath.Dir(app.config.Root)), name)
	root := filepath.Join(profile, "BepInEx")
	writeSteamFixture(t, filepath.Join(profile, "mods.yml"), "[]")
	writeSteamFixture(t, filepath.Join(root, "core", "BepInEx.Preloader.dll"), string(steamManagedPEFixture()))
	writeSteamFixture(t, filepath.Join(root, "core", "BepInEx.dll"), string(steamManagedPEFixture()))
	writeSteamFixture(t, filepath.Join(root, "plugins", "ModConfMenu", "ModConfMenu.dll"), string(localArchiveTestDLL()))
	writeSteamFixture(t, filepath.Join(root, "plugins", bridgeDLL), string(sessionFixtureBridge(t)))
	app.config.Root = root
	app.config.Managers[root] = manager
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	return root
}

func steamRouteTestSelection(token string) managerSelectionReader {
	return func(ctx context.Context, root, manager string) (managerSelection, error) {
		return managerSelection{Root: root, Manager: manager, Selection: strings.Repeat(token, 64),
			Name: filepath.Base(filepath.Dir(root)), Status: managerSelectionReady}, ctx.Err()
	}
}

func TestSteamRouteSwitchRetainsOriginalAcrossProfiles(t *testing.T) {
	for _, manager := range []string{"r2modman", "thunderstore"} {
		t.Run(manager, func(t *testing.T) {
			app, starts, game, initial := switchRouteFixture(t, manager)
			original := initial.receipt
			file := filepath.Join(app.dir, steamRouteReceiptName(game))
			if manager == "r2modman" {
				original.Manager = ""
				raw, _ := json.Marshal(original)
				writeSteamFixture(t, file, string(raw))
			}
			reader := steamRouteTestSelection("a")
			prior := filepath.Base(filepath.Dir(initial.root))
			for _, profile := range []string{"Second Profile", "Third Profile"} {
				root := selectSteamRouteFixtureProfile(t, app, profile, manager)
				plan := app.planSteamRouteWithSelection(t.Context(), starts, "windows", reader)
				if plan.State != "switch" || !plan.CanSwitch || !plan.CanRestore || plan.CanEnable ||
					plan.CurrentProfile != prior || plan.SelectedProfile != profile || plan.Manager != manager {
					t.Fatalf("route did not offer a verified switch: %+v", plan.steamRouteView)
				}
				result, err := app.changeSteamRouteWithSelection(t.Context(), "switch", plan.Revision, starts, "windows", reader)
				if err != nil || result.State != "enabled" || !result.CanRestore {
					t.Fatalf("could not switch Steam Play: %+v, %v", result, err)
				}
				settled := app.planSteamRouteWithSelection(t.Context(), starts, "windows", reader)
				if settled.receipt.Before != original.Before || settled.receipt.Enabled != original.Enabled ||
					settled.receipt.Target != original.Target || settled.receipt.Manager != original.Manager ||
					settled.rawReceipt.PendingAfter != "" || settled.rawReceipt.PendingRootHash != "" ||
					settled.options.target.text != filepath.Join(root, "core", "BepInEx.Preloader.dll") ||
					settled.receipt.RootHash != setupDigest([]byte(steamPathKey(root))) {
					t.Fatal("switch lost the original settings or did not bind the verified selected profile")
				}
				prior = profile
			}
			current := app.planSteamRouteWithSelection(t.Context(), starts, "windows", reader)
			if _, err := app.changeSteamRouteWithSelection(t.Context(), "restore", current.Revision, starts, "windows", reader); err != nil {
				t.Fatal(err)
			}
			if raw, err := os.ReadFile(filepath.Join(game, steamDoorstopName)); err != nil || string(raw) != steamRouteFixtureINI {
				t.Fatal("restore did not reproduce every original Doorstop byte")
			}
			if _, err := os.Lstat(file); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("restore did not clear the completed route record: %v", err)
			}
		})
	}
}

func TestSteamRouteSwitchInterruptedBeforeAndAfterDoorstop(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		stage := "old config"
		if confirmed {
			stage = "new config"
		}
		t.Run(stage, func(t *testing.T) {
			app, starts, game, original := switchRouteFixture(t, "r2modman")
			dest := selectSteamRouteFixtureProfile(t, app, "Second Profile", "r2modman")
			reader := steamRouteTestSelection("b")
			plan := app.planSteamRouteWithSelection(t.Context(), starts, "windows", reader)
			if !plan.CanSwitch {
				t.Fatalf("switch not offered: %s", plan.Message)
			}
			name := filepath.Join(app.dir, steamRouteReceiptName(game))
			doorstop := filepath.Join(game, steamDoorstopName)
			switchBytes := plan.options.withValues(plan.config, "true", plan.target)
			raw := original.receipt
			raw.PendingRootHash = setupDigest([]byte(steamPathKey(dest)))
			raw.PendingAfter = setupDigest(switchBytes)
			record, _ := json.Marshal(raw)
			writeSteamFixture(t, name, string(record))
			if confirmed {
				writeSteamFixture(t, doorstop, string(switchBytes))
			}
			resumed := app.planSteamRouteWithSelection(t.Context(), starts, "windows", reader)
			if !resumed.CanRestore || !bytes.Equal(resumed.receiptBytes, record) ||
				confirmed && resumed.State != "enabled" ||
				!confirmed && (resumed.State != "switch" || resumed.receipt.RootHash != original.receipt.RootHash) {
				t.Fatalf("interrupted route was not safely classified: %+v", resumed.steamRouteView)
			}
			if current, err := os.ReadFile(name); err != nil || !bytes.Equal(current, record) {
				t.Fatal("route observation rewrote the pending record")
			}
			if _, err := app.changeSteamRouteWithSelection(t.Context(), "restore", resumed.Revision, starts, "windows", reader); err != nil {
				t.Fatal(err)
			}
			if current, err := os.ReadFile(doorstop); err != nil || string(current) != steamRouteFixtureINI {
				t.Fatal("the interrupted route lost its reversible original settings")
			}
		})
	}
}

func TestSteamRouteSwitchDeclinesChangedSelectionAndUnsafeConfig(t *testing.T) {
	app, starts, game, original := switchRouteFixture(t, "r2modman")
	root := selectSteamRouteFixtureProfile(t, app, "Second Profile", "r2modman")
	readManager := steamRouteTestSelection("a")
	plan := app.planSteamRouteWithSelection(t.Context(), starts, "windows", readManager)
	if !plan.CanSwitch {
		t.Fatalf("switch not offered: %s", plan.Message)
	}
	doorstop := filepath.Join(game, steamDoorstopName)
	receipt := filepath.Join(app.dir, steamRouteReceiptName(game))
	app.checkGame = func(context.Context) (bool, error) { return true, nil }
	if _, err := app.changeSteamRouteWithSelection(t.Context(), "switch", plan.Revision, starts, "windows", readManager); err == nil {
		t.Fatal("switch accepted while the game was open")
	}
	if raw, err := os.ReadFile(receipt); err != nil || !bytes.Equal(raw, original.receiptBytes) {
		t.Fatal("a busy switch staged a new route record")
	}
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	if _, err := app.changeSteamRouteWithSelection(t.Context(), "switch", plan.Revision, starts, "windows", steamRouteTestSelection("b")); err == nil {
		t.Fatal("switch accepted a stale selection revision")
	}
	reads := 0
	if _, err := app.changeSteamRouteWithSelection(t.Context(), "switch", plan.Revision, starts, "windows",
		func(ctx context.Context, root, manager string) (managerSelection, error) {
			reads++
			if reads > 1 {
				return steamRouteTestSelection("b")(ctx, root, manager)
			}
			return readManager(ctx, root, manager)
		}); err == nil || reads < 2 {
		t.Fatalf("switch did not reject manager drift after staging: %v", err)
	}
	if raw, err := os.ReadFile(doorstop); err != nil || !bytes.Equal(raw, original.config) {
		t.Fatal("a stale or racing switch changed the verified prior Doorstop bytes")
	}
	app.config.Managers[root] = "thunderstore"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	if review := app.planSteamRouteWithSelection(t.Context(), starts, "windows", readManager); review.CanSwitch {
		t.Fatal("switch accepted a different manager")
	}
	writeSteamFixture(t, doorstop, string(original.config)+"\r\n; changed outside Player Sync")
	if review := app.planSteamRouteWithSelection(t.Context(), starts, "windows", readManager); review.CanSwitch || review.CanRestore {
		t.Fatal("a modified route was treated as a verified owned route")
	}
}
