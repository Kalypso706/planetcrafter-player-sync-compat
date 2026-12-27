package desktop

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

// The caller holds operations. Reuse this plan both before requesting a
// Vortex deployment and when committing the new pin. The original library
// revision is the optimistic lock across the asynchronous manager operation.
func (a *App) captureVortexBridgePins(root, managerProfile, oldSHA, newSHA string) (string, error) {
	_, revision, err := a.reviewVortexBridgePins(root, managerProfile, oldSHA, newSHA, "")
	return revision, err
}

// The caller has verified that the target bridge is already deployed. Report
// whether there is any provable pin or startup-record work left to finish.
func (a *App) reviewVortexPinRecovery(root, managerProfile string) (vortexPrerequisiteBuild, string, bool, error) {
	update, revision, err := a.reviewVortexBridgePins(root, managerProfile, "", vortexPrerequisiteNewBridgeSHA, "")
	return update.prior, revision, update.next.Activations != nil || update.settings != nil, err
}

func (a *App) advanceVortexBridgePins(root, managerProfile, oldSHA, newSHA, revision string) error {
	if revision == "" {
		return errPackLibraryConflict
	}
	update, _, err := a.reviewVortexBridgePins(root, managerProfile, oldSHA, newSHA, revision)
	if err != nil || (update.next.Activations == nil && update.settings == nil) {
		return err
	}
	if err := a.verifySavedManager(root, "vortex"); err != nil {
		return err
	}
	committed := ""
	if update.next.Activations != nil {
		committed, err = savePackLibrary(a.dir, update.libraryRevision, update.next)
		if err != nil {
			return err
		}
	} else {
		// A settings-only recovery has no library write to perform the CAS.
		// The same lock excludes another local library writer while saving it.
		packLibraryWriteMu.Lock()
		defer packLibraryWriteMu.Unlock()
		_, latest, err := loadPackLibrary(a.dir)
		if err != nil {
			return err
		}
		if latest != update.libraryRevision {
			return errPackLibraryConflict
		}
	}
	if update.settings != nil {
		// There are two files. A failed settings CAS must not leave a pin
		// update that appears to be owned by the old startup record.
		if err := a.save(*update.settings); err != nil {
			if committed == "" {
				return err
			}
			if _, rollback := savePackLibrary(a.dir, committed, update.before); rollback != nil {
				a.flag("Vortex bridge pin rollback unresolved", "warn",
					"The profile library changed after the bridge pin was saved. Review the active profile before launching.")
				return errors.New("Player Sync could not save the startup profile record or restore its previous library. Review the active profile before launching.")
			}
			a.flag("Vortex bridge pin rollback completed", "warn",
				"Restored the profile library after the startup profile record could not be saved.")
			return err
		}
	}
	a.mu.Lock()
	if update.settings != nil {
		a.config = *update.settings
	}
	a.invalidateWorkflowReportsLocked()
	a.invalidateSuggestionsLocked()
	a.resetAssistantLocked()
	a.mu.Unlock()
	if committed == "" {
		a.flag("Vortex startup profile recovered", "info", "Finished recording the verified bridge update for the selected startup profile.")
	} else {
		a.flag("Vortex bridge pins advanced", "info", "Updated only the selected profile's Player Sync bridge pin and retained its previous definition as a backup.")
	}
	a.signalRefresh()
	return nil
}

type vortexBridgePinUpdate struct {
	before          packLibrary
	next            packLibrary
	settings        *config
	libraryRevision string
	prior           vortexPrerequisiteBuild
}

func (a *App) reviewVortexBridgePins(root, managerProfile, oldSHA, newSHA, revision string) (vortexBridgePinUpdate, string, error) {
	var update vortexBridgePinUpdate
	prior, known := knownVortexPrerequisiteSource(oldSHA)
	if (oldSHA != "" && !known) || newSHA != vortexPrerequisiteNewBridgeSHA {
		return update, "", errors.New("The Player Sync bridge builds are outside the verified Vortex update.")
	}
	env, err := a.packEnvironment(root, false)
	if err != nil {
		return update, "", err
	}
	if root == "" || env.manager != "vortex" {
		return update, "", errors.New("Select the Vortex installation before updating its Player Sync bridge.")
	}
	if !vortexProfileIDPattern.MatchString(managerProfile) {
		return update, "", errors.New("The active Vortex profile could not be verified.")
	}
	library, current, err := loadPackLibrary(a.dir)
	if err != nil {
		return update, "", err
	}
	a.mu.Lock()
	selection := a.config
	a.mu.Unlock()
	active := library.Activations[root].Active
	owner := selection.StartupProfiles[root]
	owned := active != nil && owner.Manager == "vortex" &&
		owner.Profile == active.ID && owner.ManagerProfile == managerProfile
	var recovery vortexPrerequisiteBuild
	if owned {
		recovery = vortexStartupRecoveryBuild(library, root, *active, owner.Digest, newSHA)
	}
	if oldSHA == "" {
		// A deployed production bridge no longer exposes its prior build.
		// Identify it only from the exact active pin or a proven backup.
		prior, err = pendingVortexPinSource(active, recovery, newSHA)
		if err != nil || !prior.knownSource() {
			return update, "", err
		}
	}
	update.prior = prior
	token := setupDigest([]byte(root + "\x00" + managerProfile + "\x00" + current + "\x00" +
		hex.EncodeToString(env.settings.hash[:]) + "\x00" + prior.manifest + "\x00" + prior.bridgeSHA + "\x00" + prior.version))
	if revision != "" && token != revision {
		return update, "", errPackLibraryConflict
	}
	next, err := planVortexBridgePins(library, root, prior.bridgeSHA, newSHA)
	if err != nil {
		return update, "", err
	}
	update.before, update.next, update.libraryRevision = library, next, current
	if !owned {
		return update, token, nil
	}
	if next.Activations != nil {
		if owner.Digest != initializedProfileDigest(active) {
			return update, token, nil
		}
		active = next.Activations[root].Active
	} else if recovery != prior {
		return update, token, nil
	}

	owner.Digest = initializedProfileDigest(active)
	selection.StartupProfiles = maps.Clone(selection.StartupProfiles)
	selection.StartupProfiles[root] = owner
	update.settings = &selection
	return update, token, nil
}

func vortexBridgePinIndex(profile packProfile) int {
	return slices.IndexFunc(profile.Items, func(item packItem) bool { return item.ID == modpackID(bridgeDLL) })
}

var errVortexDifferentBridgePin = errors.New("The active profile pins a different Player Sync bridge. Review the active profile before updating through Vortex.")

func pendingVortexPinSource(active *packProfile, recovery vortexPrerequisiteBuild, targetSHA string) (vortexPrerequisiteBuild, error) {
	if active == nil {
		return vortexPrerequisiteBuild{}, nil
	}
	index := vortexBridgePinIndex(*active)
	if index < 0 {
		return vortexPrerequisiteBuild{}, nil
	}
	pin := active.Items[index]
	if pin.SHA256 == targetSHA && (pin.Version == "" || pin.Version == DesktopVersion) {
		return recovery, nil
	}
	prior, ok := knownVortexPrerequisiteSource(pin.SHA256)
	if !ok || !prior.matchesPin(pin) {
		return vortexPrerequisiteBuild{}, errVortexDifferentBridgePin
	}
	return prior, nil
}

// Also advance the saved definition if it is precisely the active definition
// and it belongs to this installation alone. The desktop treats disagreement
// between the two as an unactivated edit and stops before launching.
func planVortexBridgePins(library packLibrary, root, oldSHA, newSHA string) (packLibrary, error) {
	activation := library.Activations[root]
	if activation.Active == nil {
		return packLibrary{}, nil
	}
	before := *activation.Active
	pinIndex := vortexBridgePinIndex(before)
	if pinIndex < 0 {
		return packLibrary{}, nil
	}
	pin := before.Items[pinIndex]
	if pin.SHA256 == newSHA && (pin.Version == "" || pin.Version == DesktopVersion) {
		return packLibrary{}, nil
	}
	prior, ok := knownVortexPrerequisiteSource(oldSHA)
	if !ok || !prior.matchesPin(pin) {
		return packLibrary{}, errVortexDifferentBridgePin
	}
	index, err := exclusiveVortexPinDefinition(library, root, before)
	if err != nil {
		return packLibrary{}, err
	}

	next := packLibrary{
		Profiles:    slices.Clone(library.Profiles),
		Activations: maps.Clone(library.Activations),
		Backups:     slices.Clone(library.Backups),
	}
	if _, _, err := backUpPackProfile(&next, before); err != nil {
		return packLibrary{}, err
	}
	after := advanceVortexPinItem(before, pinIndex, newSHA)
	activation.Active = &after
	next.Activations[root], next.Profiles[index] = activation, after
	// Reserve space for the backup before Vortex changes the deployment.
	if raw, err := json.Marshal(next); err != nil || len(raw) > maxPackLibrarySize {
		return packLibrary{}, errors.New("The ModPack library has no room for a backup. Free space in the library before updating through Vortex.")
	}
	return next, nil
}

func advanceVortexPinItem(before packProfile, pinIndex int, newSHA string) packProfile {
	after := before
	after.Items = slices.Clone(before.Items)
	after.Items[pinIndex].Version, after.Items[pinIndex].SHA256 = DesktopVersion, newSHA
	return after
}

func exclusiveVortexPinDefinition(library packLibrary, root string, profile packProfile) (int, error) {
	index := findPackProfile(library.Profiles, profile.ID)
	if index < 0 || !samePackTarget(library.Profiles[index], profile) {
		return -1, errors.New("The saved profile differs from the active profile. Review and activate its saved definition before updating through Vortex.")
	}
	for location, use := range library.Activations {
		if location != root && (use.Active != nil && use.Active.ID == profile.ID ||
			use.Previous != nil && use.Previous.ID == profile.ID) {
			return -1, errors.New("This profile is used by another installation. Activate a separate profile here before updating through Vortex.")
		}
	}
	return index, nil
}

func vortexStartupRecoveryBuild(library packLibrary, root string, active packProfile, oldDigest, newSHA string) vortexPrerequisiteBuild {
	if oldDigest == initializedProfileDigest(&active) {
		return vortexPrerequisiteBuild{}
	}
	if _, err := exclusiveVortexPinDefinition(library, root, active); err != nil {
		return vortexPrerequisiteBuild{}
	}
	var proven vortexPrerequisiteBuild
	for _, backup := range library.Backups {
		prior := backup.Profile
		if prior.ID != active.ID || initializedProfileDigest(&prior) != oldDigest {
			continue
		}
		pin := vortexBridgePinIndex(prior)
		if pin < 0 {
			continue
		}
		build, ok := knownVortexPrerequisiteSource(prior.Items[pin].SHA256)
		if !ok || !build.matchesPin(prior.Items[pin]) || !samePackTarget(advanceVortexPinItem(prior, pin, newSHA), active) {
			continue
		}
		if proven.knownSource() && proven != build {
			return vortexPrerequisiteBuild{}
		}
		proven = build
	}
	return proven
}
