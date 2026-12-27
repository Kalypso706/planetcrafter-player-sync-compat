package desktop

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

func TestSteamHostInventorySeparatesLoadedProofFromGuestFiles(t *testing.T) {
	app, host := newGuestSessionFixture(t, "host")
	ctx := t.Context()
	hostOnly := append(localArchiveTestDLL(), byte(81))
	optional := append(localArchiveTestDLL(), byte(82))
	fileInF7Fixture(t, host, "plugins/HostDiagnostics.dll", string(hostOnly))
	fileInF7Fixture(t, host, "plugins/OptionalOverlay.dll", string(optional))
	library, _, err := loadPackLibrary(app.dir)
	if err != nil {
		t.Fatal(err)
	}
	items := append(slices.Clone(library.Activations[host.Name()].Active.Items),
		packItem{ID: "hostdiagnostics", Role: "host-only", SHA256: syncDigest(hostOnly)},
		packItem{ID: "optionaloverlay", Role: "optional", SHA256: syncDigest(optional)})
	manifest, _, err := snapshotSessionManifest(ctx, host.Name(), "manual", items, false)
	if err != nil {
		t.Fatal(err)
	}
	guest := steamInviteHashes(manifest.Files)
	loaded, err := snapshotSteamHostHashes(ctx, host.Name(), "manual", items)
	if err != nil {
		t.Fatal(err)
	}
	want := maps.Clone(guest)
	want[syncDigest(hostOnly)], want[syncDigest(optional)] = true, true
	if len(guest) != 3 || !maps.Equal(loaded, want) {
		t.Fatal("host proof did not include host-only and optional plugins separately")
	}
	hashes := slices.Collect(maps.Keys(loaded))
	if !steamInviteMatches(hashes, loaded) || steamInviteMatches(hashes, guest) ||
		steamInviteMatches(slices.Collect(maps.Keys(guest)), loaded) {
		t.Fatal("host and guest did not enforce their exact plugin sets")
	}
	if err := host.Remove("plugins/OptionalOverlay.dll"); err != nil {
		t.Fatal(err)
	}
	current, err := snapshotSteamHostHashes(ctx, host.Name(), "manual", items)
	if err != nil || current[syncDigest(optional)] || maps.Equal(loaded, current) {
		t.Fatalf("optional removal should change the reviewed proof set: %v", err)
	}
}

func TestSteamHostInventoryRejectsUnauthorizedDeployment(t *testing.T) {
	required := packItem{ID: "inventorylayout", Role: "required", SHA256: strings.Repeat("a", 64)}
	local := packItem{ID: "monitor", Role: "host-only", SHA256: strings.Repeat("b", 64)}
	addon := packItem{ID: "modconfmenu.addon", SHA256: "e41f27a4aac309755102d10ead932840428616f2933c031c30567f089d3db93b"}
	baseline := []packItem{required, local, addon,
		{ID: "modconfmenu", SHA256: sessionMenuV5SHA},
		{ID: modpackID(bridgeDLL), SHA256: sessionFixtureBridgeSHA(t)}}
	profile := []packItem{required, local}
	want, err := steamHostInventoryHashes(profile, baseline)
	if err != nil || want[addon.SHA256] || !want[local.SHA256] || len(want) != 4 {
		t.Fatalf("only the reviewed companion may lack a Chainloader entry: %v", err)
	}
	for _, tc := range []struct {
		name     string
		profile  []packItem
		deployed []packItem
	}{
		{"unknown extra", profile, append(slices.Clone(baseline), packItem{ID: "extra", SHA256: strings.Repeat("d", 64)})},
		{"excluded extra", []packItem{required, {ID: local.ID, Role: "excluded", SHA256: local.SHA256}}, baseline},
		{"required drift", profile, append([]packItem{{ID: required.ID, SHA256: strings.Repeat("d", 64)}}, baseline[1:]...)},
		{"host-only missing", profile, append([]packItem{required}, baseline[2:]...)},
		{"companion drift", profile, append([]packItem{required, local, {ID: addon.ID, SHA256: strings.Repeat("d", 64)}}, baseline[3:]...)},
		{"mixed menu builds", profile, append([]packItem{required, local, addon, {ID: "modconfmenu", SHA256: sessionMenuNexusV5SHA}}, baseline[4:]...)},
		{"duplicate deployed ID", profile, append(slices.Clone(baseline), required)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := steamHostInventoryHashes(tc.profile, tc.deployed); err == nil {
				t.Fatal("unexpected authorization of deployed plugins")
			}
		})
	}
}
