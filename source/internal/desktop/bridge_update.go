package desktop

import (
	"slices"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

const bridgeRuntimeID = "local.planetcrafter.playersync"

type bridgeUpdateView struct {
	Status    string `json:"status"`
	Message   string `json:"message"`
	Available string `json:"available,omitempty"`
	Installed string `json:"installed,omitempty"`
	Loaded    string `json:"loaded,omitempty"`
}

func (a *App) bridgeUpdateStatus(setup setupView, bundle setupBundle, now time.Time) bridgeUpdateView {
	a.mu.Lock()
	defer a.mu.Unlock()
	// The setup inspection is from disk. Only current scoped runtime evidence
	// can tell us which binary the game has actually loaded.
	receipt, root := a.liveRepairScopeAtLocked(now)
	gameState := a.gameState
	if a.gameOpen && gameState != "running" {
		gameState = "unknown"
	}
	if setup.Root == "" || setup.Root != root || !receipt.Verified {
		receipt = liverepair.Receipt{}
	}
	return planBridgeUpdate(setup, bundle, gameState, receipt.Kit)
}

func planBridgeUpdate(setup setupView, bundle setupBundle, gameState string, kit []liverepair.Build) bridgeUpdateView {
	view := bridgeUpdateView{Available: bundle.Version, Installed: setup.InstalledVersion}
	set := func(status, message string) bridgeUpdateView {
		view.Status, view.Message = status, message
		return view
	}
	if setup.Root == "" || bundle.Version == "" || bundle.DLLSHA == "" {
		return set("unavailable", "Select a BepInEx installation to check the matching bridge.")
	}
	if setup.Action == "update-vortex" || setup.Action == "confirm-vortex" || setup.Action == "finish-vortex" {
		return set("vortex-update", setup.Reason)
	}
	if setup.vortexReview {
		return set("vortex-review", setup.Reason)
	}
	loaded := slices.IndexFunc(kit, func(build liverepair.Build) bool { return build.GUID == bridgeRuntimeID })
	if gameState == "running" && loaded >= 0 {
		view.Loaded = kit[loaded].Version
		if view.Loaded == bundle.Version && kit[loaded].SHA256 == bundle.DLLSHA && setup.InstalledMatches {
			return set("active", "The installed and loaded Player Sync bridge matches this desktop.")
		}
	}
	if setup.Problem != "" || setup.F7Disabled || setup.F7Pending || !setup.F7FlagsVerified {
		return set("review", "Check Game setup to resolve the bridge deployment before updating.")
	}
	if setup.InstalledMatches {
		if gameState == "running" && view.Loaded != "" {
			return set("restart-required", "The matching bridge is installed. Restart Planet Crafter to load it.")
		}
		return set("installed", "The matching bridge is installed. Game startup confirms the loaded build.")
	}
	if setup.Action == "export" {
		return set("manager-import", "Prepare the matching ZIP, then update the bridge through your mod manager after leaving the game.")
	}
	if setup.Provision.Phase == "waiting" && slices.ContainsFunc(setup.Provision.Components, func(component provisionComponent) bool {
		return component.ID == dependencyBridge && component.Installed != bundle.Version &&
			component.Latest == bundle.Version && component.Status == "update"
	}) {
		return set("waiting-for-exit", "The matching bridge is ready. Player Sync will install it after Planet Crafter closes.")
	}
	if setup.Action == "apply" {
		return set("install", "Close Planet Crafter before installing the matching bridge.")
	}
	return set("review", "Check Game setup to review the matching bridge and its mod manager.")
}
