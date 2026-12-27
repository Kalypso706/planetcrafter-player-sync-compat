package desktop

import (
	"strings"
	"testing"

	"planetcrafter-player-sync/internal/liverepair"
)

func TestBridgeUpdateDistinguishesDeploymentAndRuntime(t *testing.T) {
	oldHash := strings.Repeat("a", 64)
	newHash := strings.Repeat("b", 64)
	bundle := setupBundle{Version: "1.1.2", DLLSHA: newHash}
	deployed := setupView{
		setupInspection:  setupInspection{Root: "game/BepInEx", f7View: f7View{F7FlagsVerified: true}, InstalledVersion: "1.1.2"},
		InstalledMatches: true,
	}
	if got := planBridgeUpdate(deployed, bundle, "closed", []liverepair.Build{
		{GUID: bridgeRuntimeID, Version: "1.1.1", SHA256: oldHash},
	}); got.Status != "installed" || got.Loaded != "" {
		t.Fatalf("a closed process cannot prove the loaded bridge: %+v", got)
	}
	if got := planBridgeUpdate(deployed, bundle, "running", []liverepair.Build{
		{GUID: bridgeRuntimeID, Version: "1.1.2", SHA256: oldHash},
	}); got.Status != "restart-required" || got.Loaded != "1.1.2" {
		t.Fatalf("a shared version label cannot prove a matching live assembly: %+v", got)
	}
	if got := planBridgeUpdate(deployed, bundle, "running", []liverepair.Build{
		{GUID: bridgeRuntimeID, Version: "1.1.2", SHA256: newHash},
	}); got.Status != "active" || got.Loaded != "1.1.2" {
		t.Fatalf("matching loaded bridge proof was lost: %+v", got)
	}
	deployed.InstalledMatches = false
	deployed.InstalledVersion = "1.1.1"
	deployed.Action = "export"
	if got := planBridgeUpdate(deployed, bundle, "running", nil); got.Status != "manager-import" {
		t.Fatalf("manager-owned installations must use an import handoff: %+v", got)
	}
	deployed.Action = ""
	deployed.Provision = provisionView{
		Phase: "waiting",
		Components: []provisionComponent{
			{ID: dependencyBridge, Installed: "1.1.1", Latest: "1.1.2", Status: "update"},
		},
	}
	if got := planBridgeUpdate(deployed, bundle, "running", nil); got.Status != "waiting-for-exit" {
		t.Fatalf("an owned update should wait for the current game: %+v", got)
	}
}

func TestOwnedBundledBridgeUpgradeAndPin(t *testing.T) {
	bridge := "BepInEx/" + manualSetupPath
	from, to := strings.Repeat("a", 64), strings.Repeat("b", 64)
	old := provisionRecord{Version: "1.1.1", Files: map[string]string{bridge: from}}
	next := provisionRecord{Version: "1.1.2", Files: map[string]string{bridge: to}}
	bundle := setupBundle{
		Version: next.Version, DLLSHA: to, DLL: []byte("test assembly"),
		Archives: map[string][]byte{"thunderstore": []byte("test archive")},
	}
	if !ownedBridgeUpgrade(old, bundle, next.Version) ||
		ownedBridgeUpgrade(next, bundle, next.Version) ||
		ownedBridgeUpgrade(old, bundle, "1.2.0") ||
		ownedBridgeUpgrade(provisionRecord{Version: "1.1.3", Files: old.Files}, bundle, next.Version) ||
		ownedBridgeUpgrade(provisionRecord{Version: old.Version}, bundle, next.Version) {
		t.Fatal("the automatic path must require a strictly newer bridge matching this desktop and an exact ownership record")
	}
	lib := emptyPackLibrary()
	selected := packProfile{ID: "owned", Items: []packItem{
		{ID: modpackID(bridgeDLL), Version: old.Version, SHA256: from, Role: "required"},
		{ID: "traderocketstacks", Version: "1.0.0", SHA256: from, Role: "required"},
	}}
	lib.Profiles = append(lib.Profiles, selected)
	lib.Activations["selected"] = packActivation{Active: &selected, Previous: &selected}
	lib.Activations["other"] = packActivation{Active: &selected}
	if !advanceOwnedBridgePin(&lib, "selected", old, next) || advanceOwnedBridgePin(&lib, "selected", old, next) {
		t.Fatal("the exact active bridge pin should advance exactly once")
	}
	active := lib.Activations["selected"].Active
	if active.Items[0].SHA256 != to || active.Items[0].Version != next.Version ||
		active.Items[1] != selected.Items[1] || lib.Profiles[0].Items[0].SHA256 != from ||
		lib.Activations["selected"].Previous.Items[0].SHA256 != from ||
		lib.Activations["other"].Active.Items[0].SHA256 != from {
		t.Fatal("the update altered an unrelated mod or saved profile")
	}
}
