package desktop

import (
	"context"
	"maps"
	"slices"
)

func ownedBridgeUpgrade(old provisionRecord, bundle setupBundle, desktopVersion string) bool {
	path := "BepInEx/" + manualSetupPath
	return bundle.Version == desktopVersion && old.Version != "" && old.Version != bundle.Version &&
		validVersionOrder(old.Version, bundle.Version) && len(old.Files) == 1 &&
		modpackSHA256Pattern.MatchString(old.Files[path]) &&
		modpackSHA256Pattern.MatchString(bundle.DLLSHA) && old.Files[path] != bundle.DLLSHA &&
		len(bundle.DLL) != 0 && len(bundle.Archives["thunderstore"]) != 0
}

func (a *App) reconcileBundledBridgeUpgrade(ctx context.Context, root, requested string, game steamGame, old provisionReceipt, components []provisionComponent) bool {
	bundle, err := checkCompiledBridge()
	if err != nil || !ownedBridgeUpgrade(old.Components[dependencyBridge], bundle, DesktopVersion) {
		return false
	}
	for i := range components {
		component := &components[i]
		component.Installed = old.Components[component.ID].Version
		component.Status = "current"
		if component.ID == dependencyBridge {
			component.Latest, component.Status = bundle.Version, "update"
		}
	}
	if err := verifyProvisionFiles(game.dir, provisionFileMap(old)); err != nil {
		a.publishProvision("blocked", "An owned dependency changed on disk. Review the installation before applying the bundled Player Sync bridge update.", components)
		return true
	}
	if running, err := a.launchGameRunning(ctx); err != nil || running {
		a.publishProvision("waiting", "The matching Player Sync bridge is ready. It will install after Planet Crafter closes.", components)
		return true
	}
	path := "BepInEx/" + manualSetupPath
	next := provisionReceipt{Components: maps.Clone(old.Components)}
	next.Components[dependencyBridge] = provisionRecord{
		Version: bundle.Version,
		SHA256:  setupDigest(bundle.Archives["thunderstore"]),
		Files:   map[string]string{path: bundle.DLLSHA},
	}
	a.publishProvision("applying", "Installing and verifying the bundled Player Sync bridge.", components)
	if err := a.applyProvision(ctx, root, requested, game, old, next, map[string][]byte{path: bundle.DLL}); err != nil {
		a.publishProvision("failed", err.Error(), components)
		return true
	}
	for i := range components {
		if components[i].ID == dependencyBridge {
			components[i].Installed, components[i].Status = bundle.Version, "current"
		}
	}
	a.flag("Bundled bridge upgrades completed", "info", "Installed the verified Player Sync "+bundle.Version+" bridge for the next game launch.")
	a.publishProvisionReady(root, components)
	return true
}

// Preserve explicit pins, named snapshots and previous activations. Only
// advance the selected owned installation's matching bridge pin. A changed
// active snapshot will still require a fresh host/guest inventory.
func advanceOwnedBridgePin(lib *packLibrary, root string, before, after provisionRecord) bool {
	path := "BepInEx/" + manualSetupPath
	oldHash, newHash := before.Files[path], after.Files[path]
	if before.Version == "" || after.Version == "" || before.Version == after.Version ||
		!validVersionOrder(before.Version, after.Version) || oldHash == "" || newHash == "" || oldHash == newHash {
		return false
	}
	activation := lib.Activations[root]
	if activation.Active == nil {
		return false
	}
	profile := *activation.Active
	index := slices.IndexFunc(profile.Items, func(item packItem) bool {
		return item.ID == modpackID(bridgeDLL) && item.SHA256 == oldHash &&
			(item.Version == "" || item.Version == before.Version)
	})
	if index == -1 {
		return false
	}
	profile.Items = slices.Clone(profile.Items)
	profile.Items[index].Version, profile.Items[index].SHA256 = after.Version, newHash
	activation.Active = &profile
	lib.Activations[root] = activation
	return true
}
