package desktop

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
)

// A Steam invitation decides which peer may send the offer. File trust
// comes from the guest's deployment, saved pins or reviewed releases.
// Neither a matching content-cache entry nor an offered hash is a pin.
func (a *App) steamGuestFilePlan(ctx context.Context, s *guestSession, manifest sessionManifest, library packLibrary) (map[string][]byte, []string, error) {
	if err := validateSessionManifest(manifest); err != nil {
		return nil, nil, err
	}
	localPackages, err := a.verifiedSessionPackageFiles(ctx, s.root, s.manager, manifest)
	var packageErr *guestPackageRequirementsError
	if err != nil && !errors.As(err, &packageErr) {
		return nil, nil, err
	}
	files := preparationFileIndex(manifest)
	installed := preparationInstalledFiles(ctx, s.root, s.manager, files, nil)
	reviewedZIPs, missingPackages, err := a.cachedGuestLoosePackages(ctx, manifest, installed)
	if err != nil {
		return nil, nil, err
	}
	if packageErr != nil || len(missingPackages) != 0 {
		if packageErr != nil {
			missingPackages = append(missingPackages, packageErr.Requirements...)
		}
		slices.SortFunc(missingPackages, func(a, b guestPackageRequirement) int { return strings.Compare(a.ID, b.ID) })
		return nil, nil, &guestPackageRequirementsError{Requirements: missingPackages}
	}
	maps.Copy(installed, reviewedZIPs)
	if err := verifyInstalledSessionMenu(manifest.Files, files, installed); err != nil {
		a.sessionAudit("Steam local menu blocked", "warn", "The guest does not have the exact host ModConfMenu set installed.")
		return nil, nil, err
	}
	if sessionMenuHasLocalBuild(manifest.Files) {
		a.sessionAudit("Steam local menu verified", "info", "Verified the exact host ModConfMenu build in the guest deployment.")
	}
	cache, _, err := a.sessionCachePlan(ctx, manifest)
	if err != nil {
		return nil, nil, err
	}
	bundle, err := verifiedBundledBridge()
	if err != nil {
		return nil, nil, err
	}
	var publishedMenu []sessionFile
	var menuV5 bool
	for _, file := range manifest.Files {
		if modpackID(path.Base(file.Path)) == "modconfmenu" && sessionMenuPublishedV5(file.SHA256) {
			menuV5 = true
		}
		if sessionMenuSidecarPath(file.Path) && !file.matches(installed[file.SHA256]) {
			publishedMenu = append(publishedMenu, file)
		}
	}
	// The reviewed ModConfMenu 5 package may carry fonts and a theme.
	// Verify these using the independently pinned dependency archive.
	var verifiedMenu map[string][]byte
	if menuV5 && len(publishedMenu) > 0 && !a.sessionLocalOnly {
		sources := normalDependencies().withObservations(a)
		reviewed, _ := approvedNexusMenuRelease("5")
		archive, err := sources.Download(ctx, reviewed)
		if err != nil && sources.nexusKey != "" {
			if release, resolveErr := sources.resolveNexusMenu(ctx); resolveErr == nil && release.Version == "5" {
				archive, err = sources.Download(ctx, release)
			}
		}
		if err == nil {
			verifiedMenu, _ = approvedPreparationArchiveFiles(ctx, archive, publishedMenu)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	have := make(map[string][]byte)
	missing := make(map[string]bool)
	var managerPackages []preparationPackage
	for _, file := range manifest.Files {
		if _, _, local := sessionPackagePath(file.Path); local {
			have[file.SHA256] = localPackages[file.SHA256]
			continue
		}
		// The local scan indexes by digest, so it establishes source trust
		// only for the destination that was actually looked up.
		if files[file.SHA256].Path == file.Path && file.matches(installed[file.SHA256]) {
			have[file.SHA256] = installed[file.SHA256]
			continue
		}
		if sessionMenuSidecarPath(file.Path) && file.matches(verifiedMenu[file.SHA256]) {
			have[file.SHA256] = verifiedMenu[file.SHA256]
			continue
		}
		id := modpackID(path.Base(file.Path))
		if id == modpackID(bridgeDLL) && file.matches(bundle.DLL) {
			have[file.SHA256] = bundle.DLL
			continue
		}
		pin, pinned := steamGuestSavedPin(library, s.root, id, file.SHA256)
		if !pinned && !steamGuestReviewedFile(file, id) {
			a.sessionAudit("Steam guest file blocked", "warn", "A required file matched no local installation, saved pin or reviewed release.")
			return nil, nil, fmt.Errorf("Player Sync could not verify %s. Install its approved build or import a trusted profile with its exact hash, then use a fresh Steam invitation", path.Base(file.Path))
		}
		if file.matches(cache[file.SHA256]) {
			have[file.SHA256] = cache[file.SHA256]
			continue
		}
		if pkg, ok := steamGuestManagerPackage(pin, file.SHA256); ok {
			managerPackages = append(managerPackages, pkg)
		}
		missing[file.SHA256] = true
	}
	if len(managerPackages) > 0 {
		maps.Copy(have, preparationManagerFiles(ctx, s.root, s.manager, managerPackages, files, have))
	}
	for digest := range have {
		delete(missing, digest)
	}
	a.sessionAudit("Steam guest files verified", "info", fmt.Sprintf(
		"Verified %d distinct files locally and approved %d exact hashes for transfer to the temporary installation.", len(have), len(missing),
	))
	return have, slices.Sorted(maps.Keys(missing)), ctx.Err()
}

func sessionMenuSidecarPath(name string) bool {
	sidecar, ok := strings.CutPrefix(name, sessionMenuDir)
	return ok && sessionMenuSidecar(sidecar)
}

func steamGuestReviewedFile(file sessionFile, id string) bool {
	if sessionMenuLocalDigest(file.SHA256) {
		return false
	}
	if sessionMenuNexusReviewedFile(file) {
		return true
	}
	if id == "buildingupgrade" &&
		strings.EqualFold(file.Path, sessionHostDir+"BuildingUpgrade.dll") {
		return file.SHA256 == sessionBuildingUpgradeSHA
	}
	if asset := sessionPluginAssetForPath(file.Path); asset != nil {
		return file.SHA256 == asset.sha && file.Size == asset.size
	}
	if file.Path == sessionMenuPatcher {
		return file.SHA256 == sessionMenuPatchSHA
	}
	if sessionConfigForPath(file.Path) != nil {
		// The manifest verifies the owning build and every received byte
		// is checked against the canonical, typed configuration schema.
		return true
	}
	if id == "modconfmenu" && file.SHA256 == sessionMenuV5SHA {
		return true
	}
	_, reviewed := findModpackRelease(id, file.SHA256)
	return reviewed
}

func steamGuestSavedPin(library packLibrary, root, id, digest string) (packItem, bool) {
	if id == "" {
		return packItem{}, false
	}
	match := func(profile *packProfile) (packItem, bool) {
		if profile != nil {
			for _, pin := range profile.Items {
				if pin.ID == id && pin.SHA256 == digest && (pin.Role == "required" || pin.Role == "optional") {
					return pin, true
				}
			}
		}
		return packItem{}, false
	}
	activation := library.Activations[root]
	if pin, ok := match(activation.Active); ok {
		return pin, true
	}
	for i := range library.Profiles {
		if pin, ok := match(&library.Profiles[i]); ok {
			return pin, true
		}
	}
	return match(activation.Previous)
}

func steamGuestManagerPackage(pin packItem, digest string) (preparationPackage, bool) {
	source, ref, err := canonicalPackSource(pin.SourceRef)
	if err != nil || !strings.HasPrefix(source, "@thunderstore:") || !localVersionPattern.MatchString(pin.Version) {
		return preparationPackage{}, false
	}
	parts := thunderstoreModPage.FindStringSubmatch(strings.TrimPrefix(strings.TrimSuffix(ref, "/"), "https://thunderstore.io"))
	if len(parts) != 3 {
		return preparationPackage{}, false
	}
	name := parts[1] + "-" + parts[2]
	return preparationPackage{CacheName: name, Version: pin.Version, Digests: []string{digest}}, true
}
