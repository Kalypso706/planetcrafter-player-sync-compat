package desktop

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const pinFixtureManagerProfile = "active-vortex"

func vortexBridgePinFixture(sha string) packProfile {
	prior, _ := knownVortexPrerequisiteSource(sha)
	return packProfile{
		ID: "pack-active", Name: "Saved mod list", Description: "Local test profile",
		Items: []packItem{
			{ID: "example", SHA256: strings.Repeat("a", 64), Role: "optional"},
			{ID: modpackID(bridgeDLL), Version: prior.version,
				SHA256: sha, Role: "required",
				SourceRef: "https://github.com/supere989/planetcrafter-player-sync/releases", Label: "Player Sync"},
		},
	}
}

func TestVortexBridgePinsPreserveProfileIdentity(t *testing.T) {
	for _, autoOwned := range []bool{false, true} {
		name := "user managed"
		if autoOwned {
			name = "automatically captured"
		}
		t.Run(name, func(t *testing.T) {
			root := temporaryRoot(t).Name()
			app := newPackExchangeTestApp(t, root)
			app.config.Managers[root] = "vortex"
			active := vortexBridgePinFixture(vortexPrerequisiteOldBridgeSHA)
			owner := initializedManagerProfile{
				Manager: "vortex", ManagerProfile: pinFixtureManagerProfile, ManagerMetadata: "scope",
				Profile: active.ID, Digest: initializedProfileDigest(&active),
			}
			if autoOwned {
				app.config.StartupProfiles = map[string]initializedManagerProfile{root: owner}
			}
			if err := app.save(app.config); err != nil {
				t.Fatal(err)
			}
			other := packProfile{ID: "pack-other", Name: "Other profile", Items: []packItem{active.Items[0]}}
			otherRoot := filepath.Join(t.TempDir(), "BepInEx")
			before := emptyPackLibrary()
			before.Profiles = []packProfile{active, other}
			before.Activations[root] = packActivation{Active: &active, Previous: &other}
			before.Activations[otherRoot] = packActivation{Active: &other}
			revision, err := savePackLibrary(app.dir, missingPackRevision, before)
			if err != nil {
				t.Fatal(err)
			}
			app.operations.Lock()
			defer app.operations.Unlock()
			saved, err := app.captureVortexBridgePins(root, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA)
			if err != nil || !modpackSHA256Pattern.MatchString(saved) {
				t.Fatalf("could not capture the reviewed library revision: %v", err)
			}
			if err := app.advanceVortexBridgePins(root, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA, saved); err != nil {
				t.Fatal(err)
			}
			after, changed, err := loadPackLibrary(app.dir)
			if err != nil || changed == revision {
				t.Fatalf("expected changed library revision: %v", err)
			}
			expected := active
			expected.Items = slices.Clone(expected.Items)
			expected.Items[1].Version, expected.Items[1].SHA256 = DesktopVersion, vortexPrerequisiteNewBridgeSHA
			activation := after.Activations[root]
			if activation.Active == nil || !samePackTarget(*activation.Active, expected) ||
				!samePackTarget(after.Profiles[0], expected) || len(after.Profiles) != 2 {
				t.Fatal("active or saved profile identity changed unexpectedly")
			}
			if activation.Previous == nil || !samePackTarget(*activation.Previous, other) ||
				!samePackTarget(after.Profiles[1], other) || !samePackTarget(*after.Activations[otherRoot].Active, other) {
				t.Fatal("a previous snapshot or another installation changed")
			}
			if len(after.Backups) != 1 || !samePackTarget(after.Backups[0].Profile, active) {
				t.Fatal("the original profile was not backed up")
			}
			if autoOwned {
				owner.Digest = initializedProfileDigest(&expected)
				if got := app.config.StartupProfiles[root]; got != owner {
					t.Fatal("the startup profile record did not advance exactly one digest")
				}
				raw, settingsRevision, err := readSettingsFile(filepath.Join(app.dir, "settings.json"))
				var savedConfig config
				if err != nil || settingsRevision != app.diskRevision || json.Unmarshal(raw, &savedConfig) != nil ||
					savedConfig.StartupProfiles[root] != owner {
					t.Fatal("the new startup digest was not persisted")
				}
			}
			if _, _, needed, err := app.reviewVortexPinRecovery(root, pinFixtureManagerProfile); err != nil || needed {
				t.Fatalf("an already matching profile should not need another write: needed = %v, %v", needed, err)
			}
			review, err := app.captureVortexBridgePins(root, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA)
			if err != nil {
				t.Fatal(err)
			}
			if err := app.advanceVortexBridgePins(root, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA, review); err != nil {
				t.Fatal(err)
			}
			if _, current, err := loadPackLibrary(app.dir); err != nil || current != changed {
				t.Fatal("an already matching profile should not be written or backed up again")
			}
		})
	}
}

func TestVortexBridgePinsNoProfileIsDefined(t *testing.T) {
	root := temporaryRoot(t).Name()
	app := newPackExchangeTestApp(t, root)
	app.config.Managers[root] = "vortex"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	app.operations.Lock()
	defer app.operations.Unlock()
	revision, err := app.captureVortexBridgePins(root, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA)
	if err != nil || !modpackSHA256Pattern.MatchString(revision) {
		t.Fatalf("a first-time installation has no profile pin to update: %v", err)
	}
	if err := app.advanceVortexBridgePins(root, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA, revision); err != nil {
		t.Fatal(err)
	}
	if _, current, err := loadPackLibrary(app.dir); err != nil || current != missingPackRevision {
		t.Fatal("the bridge update should not create its own profile library")
	}
}

func TestVortexBridgePinsRequireReviewForUnownedChanges(t *testing.T) {
	root := filepath.Join(t.TempDir(), "BepInEx")
	another := filepath.Join(t.TempDir(), "BepInEx")
	for _, c := range []struct {
		name   string
		change func(*packLibrary)
	}{
		{"different pin", func(library *packLibrary) {
			library.Activations[root].Active.Items[1].SHA256 = strings.Repeat("b", 64)
		}},
		{"saved definition edited", func(library *packLibrary) {
			library.Profiles[0].Name = "Unsaved activation"
		}},
		{"shared profile", func(library *packLibrary) {
			library.Activations[another] = packActivation{Active: library.Activations[root].Active}
		}},
		{"shared recovery profile", func(library *packLibrary) {
			library.Activations[another] = packActivation{Previous: library.Activations[root].Active}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			active := vortexBridgePinFixture(vortexPrerequisiteOldBridgeSHA)
			library := emptyPackLibrary()
			library.Profiles = []packProfile{active}
			library.Activations[root] = packActivation{Active: &active}
			c.change(&library)
			if _, err := planVortexBridgePins(library, root, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA); err == nil {
				t.Fatal("unsafe profile change was not refused")
			}
			if len(library.Backups) != 0 || library.Activations[root].Active.Items[1].SHA256 == vortexPrerequisiteNewBridgeSHA {
				t.Fatal("review mutated the library")
			}
		})
	}
}

func TestVortexBridgePinsRejectStaleLibraryAndOtherRoot(t *testing.T) {
	root := temporaryRoot(t).Name()
	app := newPackExchangeTestApp(t, root)
	app.config.Managers[root] = "vortex"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	active := vortexBridgePinFixture(vortexPrerequisiteOldBridgeSHA)
	library := emptyPackLibrary()
	library.Profiles = []packProfile{active}
	library.Activations[root] = packActivation{Active: &active}
	revision, err := savePackLibrary(app.dir, missingPackRevision, library)
	if err != nil {
		t.Fatal(err)
	}
	app.operations.Lock()
	defer app.operations.Unlock()
	other := filepath.Join(t.TempDir(), "BepInEx")
	if _, err := app.captureVortexBridgePins(other, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA); err == nil {
		t.Fatal("a different installation was accepted")
	}
	captured, err := app.captureVortexBridgePins(root, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA)
	if err != nil || !modpackSHA256Pattern.MatchString(captured) {
		t.Fatalf("could not capture the original revision: %v", err)
	}
	library.Profiles[0].Description = "Edited while Vortex prepared the update"
	edited, err := savePackLibrary(app.dir, revision, library)
	if err != nil {
		t.Fatal(err)
	}
	if err := app.advanceVortexBridgePins(root, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA, captured); !errors.Is(err, errPackLibraryConflict) {
		t.Fatalf("expected the edited library to be refused: %v", err)
	}
	saved, current, err := loadPackLibrary(app.dir)
	if err != nil || current != edited || len(saved.Backups) != 0 {
		t.Fatal("the stale transaction changed the library")
	}
}

func TestVortexBridgePinsRecoverInterruptedStartupRecord(t *testing.T) {
	for _, c := range []struct {
		name, managerProfile string
		alter                func(*packLibrary)
		needed               bool
	}{
		{name: "verified prior snapshot", needed: true},
		{name: "different manager profile", managerProfile: "other"},
		{name: "backup missing", alter: func(library *packLibrary) {
			library.Backups = nil
		}},
		{name: "changed saved definition", alter: func(library *packLibrary) {
			library.Profiles[0].Name = "Edited definition"
		}},
		{name: "unrelated pin changed after upgrade", alter: func(library *packLibrary) {
			profile := &library.Profiles[0]
			profile.Items[0].SHA256 = strings.Repeat("b", 64)
		}},
		{name: "used in another installation", alter: func(library *packLibrary) {
			library.Activations[filepath.Join(t.TempDir(), "BepInEx")] = packActivation{Active: &library.Profiles[0]}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			root := temporaryRoot(t).Name()
			app := newPackExchangeTestApp(t, root)
			app.config.Managers[root] = "vortex"
			old := vortexBridgePinFixture(vortexPrerequisiteOldBridgeSHA)
			owner := initializedManagerProfile{
				Manager: "vortex", ManagerProfile: pinFixtureManagerProfile, Profile: old.ID,
				Digest: initializedProfileDigest(&old),
			}
			app.config.StartupProfiles = map[string]initializedManagerProfile{root: owner}
			if err := app.save(app.config); err != nil {
				t.Fatal(err)
			}
			before := emptyPackLibrary()
			before.Profiles = []packProfile{old}
			before.Activations[root] = packActivation{Active: &old}
			interrupted, err := planVortexBridgePins(before, root, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA)
			if err != nil {
				t.Fatal(err)
			}
			if c.alter != nil {
				c.alter(&interrupted)
			}
			committed, err := savePackLibrary(app.dir, missingPackRevision, interrupted)
			if err != nil {
				t.Fatal(err)
			}

			managerProfile := c.managerProfile
			if managerProfile == "" {
				managerProfile = pinFixtureManagerProfile
			}
			app.operations.Lock()
			defer app.operations.Unlock()
			prior, token, needed, err := app.reviewVortexPinRecovery(root, managerProfile)
			if err != nil || needed != c.needed {
				t.Fatalf("recovery needed = %v, error = %v", needed, err)
			}
			if c.needed {
				app.config.Assistant = true
				if err := app.save(app.config); err != nil {
					t.Fatal(err)
				}
				if err := app.advanceVortexBridgePins(root, managerProfile, vortexPrerequisiteOldBridgeSHA, vortexPrerequisiteNewBridgeSHA, token); !errors.Is(err, errPackLibraryConflict) {
					t.Fatalf("recovery accepted stale settings revision: %v", err)
				}
				prior, token, needed, err = app.reviewVortexPinRecovery(root, managerProfile)
				if err != nil || !needed || prior.bridgeSHA != vortexPrerequisiteOldBridgeSHA {
					t.Fatalf("fresh verification failed: %v", err)
				}
				owner.Digest = initializedProfileDigest(interrupted.Activations[root].Active)
			}
			if needed {
				if err := app.advanceVortexBridgePins(root, managerProfile, prior.bridgeSHA, vortexPrerequisiteNewBridgeSHA, token); err != nil {
					t.Fatal(err)
				}
			}
			if app.config.StartupProfiles[root] != owner {
				t.Fatal("the startup record does not match the proven update")
			}
			if _, current, err := loadPackLibrary(app.dir); err != nil || current != committed {
				t.Fatal("startup record recovery rewrote the library or created a backup")
			}
			if _, _, needed, err := app.reviewVortexPinRecovery(root, managerProfile); err != nil || needed {
				t.Fatalf("recovery is not idempotent: needed = %v, error = %v", needed, err)
			}
		})
	}
}

func TestVortexBridgePinsRecoverExactLabBuild(t *testing.T) {
	root := temporaryRoot(t).Name()
	app := newPackExchangeTestApp(t, root)
	app.config.Managers[root] = "vortex"
	lab, _ := knownVortexPrerequisiteSource(vortexPrerequisiteLabBridgeSHA)
	active := vortexBridgePinFixture(lab.bridgeSHA)
	owner := initializedManagerProfile{
		Manager: "vortex", ManagerProfile: pinFixtureManagerProfile, Profile: active.ID,
		Digest: initializedProfileDigest(&active),
	}
	app.config.StartupProfiles = map[string]initializedManagerProfile{root: owner}
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	library := emptyPackLibrary()
	library.Profiles = []packProfile{active}
	library.Activations[root] = packActivation{Active: &active}
	revision, err := savePackLibrary(app.dir, missingPackRevision, library)
	if err != nil {
		t.Fatal(err)
	}
	app.operations.Lock()
	defer app.operations.Unlock()
	prior, token, needed, err := app.reviewVortexPinRecovery(root, pinFixtureManagerProfile)
	if err != nil || !needed || prior != lab {
		t.Fatalf("expected recovery from the active lab pin, got %v, %v and %v", prior, needed, err)
	}
	if err := app.advanceVortexBridgePins(root, pinFixtureManagerProfile, vortexPrerequisiteOldBridgeSHA,
		vortexPrerequisiteNewBridgeSHA, token); !errors.Is(err, errPackLibraryConflict) {
		t.Fatalf("the lab pin review could be reused for a different source: %v", err)
	}
	invalid := active
	invalid.Items = slices.Clone(invalid.Items)
	invalid.Items[1].Version = vortexPrerequisiteOldBridgeVersion
	if _, err := pendingVortexPinSource(&invalid, vortexPrerequisiteBuild{}, vortexPrerequisiteNewBridgeSHA); err == nil {
		t.Fatal("the correct lab DLL with an inconsistent version was accepted")
	}
	invalid.Items[1].Version, invalid.Items[1].SHA256 = DesktopVersion, strings.Repeat("a", 64)
	if _, err := pendingVortexPinSource(&invalid, vortexPrerequisiteBuild{}, vortexPrerequisiteNewBridgeSHA); err == nil {
		t.Fatal("an unverified same-version DLL was accepted")
	}

	// The library write landed before shutdown. Its retained backup and
	// startup digest identify exactly the same source during recovery.
	next, err := planVortexBridgePins(library, root, lab.bridgeSHA, vortexPrerequisiteNewBridgeSHA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := savePackLibrary(app.dir, revision, next); err != nil {
		t.Fatal(err)
	}
	prior, token, needed, err = app.reviewVortexPinRecovery(root, pinFixtureManagerProfile)
	if err != nil || !needed || prior != lab {
		t.Fatalf("expected recovery from the lab backup, got %v, %v and %v", prior, needed, err)
	}
	if err := app.advanceVortexBridgePins(root, pinFixtureManagerProfile, prior.bridgeSHA, vortexPrerequisiteNewBridgeSHA, token); err != nil {
		t.Fatal(err)
	}
	owner.Digest = initializedProfileDigest(next.Activations[root].Active)
	if app.config.StartupProfiles[root] != owner {
		t.Fatal("the recovered startup digest does not describe the production bridge")
	}
}
