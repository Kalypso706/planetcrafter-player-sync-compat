package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"strings"
)

type hostR2DeploymentProof struct {
	local, pruned int
}

// Every unpinned DLL must come from an exact enabled package cache, a
// root-bound local installation receipt, or a known published build in its
// verified manager package directory. This function cannot write mod files.
func attestR2DeployedPlugins(ctx context.Context, appDir, root, manager string, old, next []packItem, inventory modpackInventory) (hostR2DeploymentProof, error) {
	var proof hostR2DeploymentProof
	profile, err := hostR2ReadProfile(ctx, root, manager)
	if err != nil {
		return proof, err
	}
	managerRoot, err := openVortexAbsoluteDirectory(profile.location)
	if err != nil {
		return proof, errors.New("The manager package directory could not be verified.")
	}
	defer managerRoot.Close()
	bepinex, err := openVortexDirectories(managerRoot, filepath.FromSlash(profile.bepinex))
	if err != nil {
		return proof, errors.New("The selected manager deployment could not be verified.")
	}
	defer bepinex.Close()
	if info, err := bepinex.Stat("."); err != nil || !os.SameFile(profile.identity, info) {
		return proof, errors.New("The manager's BepInEx deployment changed during verification.")
	}
	previous := packItemsByID(old)
	cachePlan := packPlan{}
	for _, item := range next {
		if err := ctx.Err(); err != nil {
			return proof, err
		}
		if previous[item.ID].SHA256 == item.SHA256 {
			continue
		}
		file := inventory.files[item.ID]
		if file.copies != 1 || !modpackSHA256Pattern.MatchString(file.digest) || file.digest != item.SHA256 {
			return proof, fmt.Errorf("The manager deployment does not contain one verified copy of %s.", item.ID)
		}
		deployed := filepath.ToSlash(file.path)
		if strings.HasPrefix(strings.ToLower(deployed), "plugins/playersync-local-") {
			if err := attestR2LocalReceipt(ctx, appDir, root, manager, bepinex, item, deployed); err != nil {
				return proof, fmt.Errorf("The local installation receipt for %s could not be verified. Reinstall its original ZIP with Player Sync in this profile. %w", item.ID, err)
			}
			proof.local++
			continue
		}
		verified, err := attestR2PrunedPackage(ctx, managerRoot, bepinex, profile, item, deployed)
		if err != nil {
			return proof, err
		}
		if verified {
			proof.pruned++
			continue
		}
		cachePlan.Entries = append(cachePlan.Entries, packPlanEntry{modpackEntry: modpackEntry{
			ID: item.ID, Status: "mismatch", SHA256: item.SHA256, InstalledSHA256: item.SHA256,
		}})
	}
	if _, err := prepareR2HostReconcile(ctx, root, manager, next, cachePlan); err != nil {
		return proof, err
	}
	current, err := hostR2ReadProfile(ctx, root, manager)
	if err != nil || !(hostReconcileEvidence{r2: profile}).sameAs(hostReconcileEvidence{r2: current}, manager) {
		return proof, errors.New("The manager packages changed during deployment verification.")
	}
	return proof, ctx.Err()
}

func attestR2LocalReceipt(ctx context.Context, appDir, root, manager string, bepinex *os.Root, item packItem, deployed string) error {
	member, owned := strings.CutPrefix(deployed, localArchiveDestination(item.ID)+"/files/")
	if !owned || !validLocalArchivePath(member) || modpackID(path.Base(member)) != item.ID {
		return errLocalArchiveChanged
	}
	receipts, err := openLocalReceiptDirectory(appDir, false)
	if err != nil {
		return errSessionPackageReceipt
	}
	defer receipts.Close()
	raw, found, err := readF7File(receipts, localReceiptName(root, item.ID), localReceiptLimit)
	if err != nil {
		return errSessionPackageReceipt
	}
	review := reviewedSessionPackage(item.ID, item.SHA256)
	if !found {
		// The existing clone proof permits only an independently reviewed
		// package with exact local pins and a distinct original receipt.
		if manager != "r2modman" || review.source == "" {
			return errSessionPackageReceipt
		}
		entries, _, err := readClonedSessionPackage(ctx, appDir, root, bepinex, receipts, item.ID,
			item.SHA256, item.SourceRef, review)
		if err != nil {
			return err
		}
		if entries[sessionPackageDir+item.ID+"/"+member].SHA256 != item.SHA256 {
			return errLocalArchiveChanged
		}
		return nil
	}
	var claimed localArchiveReceipt
	if json.Unmarshal(raw, &claimed) != nil {
		return errSessionPackageReceipt
	}
	_, canonical, err := canonicalPackSource(claimed.SourceRef)
	if err != nil || canonical != claimed.SourceRef || item.SourceRef != "" && item.SourceRef != canonical {
		return errSessionPackageReceipt
	}
	receipt, err := readLocalReceipt(receipts, root, canonical, item.ID, item.SHA256)
	if err != nil || receipt.Files[member] != item.SHA256 {
		return errSessionPackageReceipt
	}
	if err := inspectSessionPackage(ctx, bepinex, receipt, review); err != nil {
		return err
	}
	after, err := readLocalReceipt(receipts, root, canonical, item.ID, item.SHA256)
	if err != nil || !maps.Equal(receipt.Files, after.Files) {
		return errLocalArchiveChanged
	}
	return ctx.Err()
}

func attestR2PrunedPackage(ctx context.Context, managerRoot, bepinex *os.Root, profile hostR2Profile, item packItem, deployed string) (bool, error) {
	relative, ok := strings.CutPrefix(deployed, "plugins/")
	pkgName, member, nested := strings.Cut(relative, "/")
	// Some Nexus archives keep one ModConfMenu wrapper inside the manager
	// package directory. No other nested path supplies pruned-cache proof.
	menuWrapper := strings.EqualFold(pkgName, "Nexus-ModConfMenu") &&
		path.Dir(member) == "ModConfMenu" && (item.ID == "modconfmenu" || item.ID == "modconfmenu.addon")
	if !ok || !nested || !hostR2PackageName.MatchString(pkgName) ||
		path.Base(member) != member && !menuWrapper || modpackID(path.Base(member)) != item.ID {
		return false, nil
	}
	for _, entry := range profile.packages {
		if entry.Name != pkgName {
			continue
		}
		native := entry.nativeImport()
		if !entry.Enabled || !native && (!profile.statePresent || entry.InstallMode == nil || *entry.InstallMode != "managed") {
			return false, nil
		}
		major, minor, patch := entry.Version.Major, entry.Version.Minor, entry.Version.Patch
		version := fmt.Sprintf("%d.%d.%d", major, minor, patch)
		if _, err := managerRoot.Lstat(path.Join("cache", pkgName, version)); !errors.Is(err, fs.ErrNotExist) {
			// If cache data exists, use the normal verification. Never replace
			// a failed cache proof with an inference from a folder name.
			return false, nil
		}
		if !knownPrunedR2Build(entry, version, item, native) {
			return false, fmt.Errorf("The manager cache for %s is missing and the deployed DLL has no independent build proof. Reinstall the enabled package in the mod manager.", item.ID)
		}
		if version == "9.0.0" && strings.EqualFold(entry.Name, "Nexus-ModConfMenu") {
			if !menuWrapper || verifyPrunedR2Menu9(ctx, bepinex, pkgName) != nil {
				return false, errors.New("The deployed ModConfMenu 9 plugin, add-on and patcher could not be verified together. Reinstall the reviewed package in the mod manager.")
			}
		}
		if native {
			if _, err := readHostR2NativeAttestation(ctx, bepinex, path.Join("plugins", pkgName, "mm_v2_manifest.json"), entry); err != nil {
				return false, fmt.Errorf("The deployed manager record for %s could not be verified. Reinstall the package in the mod manager.", item.ID)
			}
		}
		if err := verifyHostR2DisabledPaths(bepinex, []string{deployed}, item.ID); err != nil {
			return false, err
		}
		bytes, err := sessionSourceFile(ctx, bepinex, nil, deployed, addonDLLLimit)
		if err != nil || !managedLocalDLL(bytes) || syncDigest(bytes) != item.SHA256 {
			return false, fmt.Errorf("The deployed copy of %s no longer matches its verified build. Recheck the mod manager.", item.ID)
		}
		return true, nil
	}
	return false, nil
}

func verifyPrunedR2Menu9(ctx context.Context, bepinex *os.Root, pkgName string) error {
	for _, member := range []struct {
		name string
		hash string
	}{
		{path.Join("plugins", pkgName, "ModConfMenu", "ModConfMenu.dll"), sessionMenuLocalSHA},
		{path.Join("plugins", pkgName, "ModConfMenu", "ModConfMenu.Addon.dll"), sessionMenuLocalAddon},
		{path.Join("patchers", pkgName, "ModConfMenu.Patcher.dll"), sessionMenuLocalPatcher},
	} {
		data, err := sessionSourceFile(ctx, bepinex, nil, member.name, addonDLLLimit)
		if err != nil || syncDigest(data) != member.hash {
			return errors.New("the reviewed ModConfMenu 9 assemblies do not match")
		}
	}
	return nil
}

func knownPrunedR2Build(entry hostR2Package, version string, item packItem, native bool) bool {
	if item.ID == modpackID(bridgeDLL) {
		bundle, err := checkCompiledBridge()
		if err != nil || version != DesktopVersion || bundle.Version != version || bundle.DLLSHA != item.SHA256 {
			return false
		}
		archiveSHA := setupDigest(bundle.Archives["thunderstore"])
		return strings.EqualFold(entry.Name, "supere989-PlanetCrafterPlayerSync") ||
			native && entry.Name == "PlayerSync-Bridge_"+archiveSHA[:12]
	}
	if version == "5.0.0" &&
		(item.ID == "modconfmenu" && item.SHA256 == sessionMenuNexusV5SHA ||
			item.ID == "modconfmenu.addon" && item.SHA256 == sessionMenuNexusV5Addon) {
		return strings.EqualFold(entry.Name, "Nexus-ModConfMenu") ||
			native && entry.Name == "PlayerSync-ModConfMenu_"+menuArchiveSHA256V5[:12]
	}
	// The exact Nexus 9 package has the reviewed local menu set. Its
	// independent-install requirement remains part of Steam admission.
	if version == "9.0.0" && strings.EqualFold(entry.Name, "Nexus-ModConfMenu") {
		return item.ID == "modconfmenu" && item.SHA256 == sessionMenuLocalSHA ||
			item.ID == "modconfmenu.addon" && item.SHA256 == sessionMenuLocalAddon
	}
	if item.ID == "rovergears" && strings.EqualFold(entry.Name, "supere989-RoverGears") {
		release, found := findModpackRelease(item.ID, item.SHA256)
		return found && release.version == version
	}
	return false
}
