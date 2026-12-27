package desktop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPreflightRequiresExactPrivateApproval(t *testing.T) {
	private := map[string][]byte{"a": {1}, "b": {2}}
	for _, test := range []struct {
		name string
		hash []string
		want bool
	}{
		{"approved both", []string{"b", "a"}, true},
		{"missing approval", []string{"a"}, false},
		{"duplicate approval", []string{"a", "a"}, false},
		{"unknown approval", []string{"b", "c"}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if preflightApproved(private, test.hash) != test.want {
				t.Fatalf("unexpected approval result for %v", test.hash)
			}
		})
	}
	if !preflightApproved(nil, nil) {
		t.Fatal("a fully published profile should need no private file approvals")
	}
}

func TestPreflightOfferNeedsAcquisitionForEveryFile(t *testing.T) {
	bridge := sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t))
	menu := sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL())
	offer := preflightOffer{
		Version:  preflightOfferVersion,
		Manifest: sessionManifest{Files: []sessionFile{bridge, menu}},
		Packages: []preparationPackage{{ID: modpackID(bridgeDLL), Version: DesktopVersion, Status: "published", Digests: []string{bridge.SHA256}}},
	}
	if _, _, err := preflightFilePlan(offer); err == nil {
		t.Fatal("offer accepted a required file with no source")
	}
	offer.Private = []string{menu.SHA256}
	files, digest, err := preflightFilePlan(offer)
	if err != nil || digest == "" || len(files) != 2 || files[0].Private || !files[1].Private {
		t.Fatalf("prepared files do not match the acquired and private split: %+v, %v", files, err)
	}
	offer.Private = slices.Concat(offer.Private, offer.Private)
	if _, _, err := preflightFilePlan(offer); err == nil {
		t.Fatal("duplicate private digest accepted")
	}
}

func TestPreflightOfferRequiresHostSettingsBeforeDownload(t *testing.T) {
	schema := sessionConfigForPath("config/com.frozenshtoldts.inventorystacking.cfg")
	bridge := sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t))
	menu := sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL())
	plugin := sessionFile{Path: sessionHostDir + "PlanetCrafterInventoryStacking.dll", SHA256: schema.pluginSHA256, Size: 1}
	offer := preflightOffer{
		Version:  preflightOfferVersion,
		Manifest: sessionManifest{Files: []sessionFile{bridge, menu, plugin}},
		Private:  []string{bridge.SHA256, menu.SHA256, plugin.SHA256},
	}
	files, digest, err := preflightFilePlan(offer)
	var missing *missingSessionConfigError
	if !errors.As(err, &missing) || missing.pluginID != schema.pluginID || files != nil || digest != "" {
		t.Fatalf("incomplete host settings yielded a usable plan or the wrong error: %v", err)
	}
	config := sessionFileRecord(schema.path, []byte(sessionConfigFixture))
	offer.Manifest.Files = append(offer.Manifest.Files, config)
	offer.Private = append(offer.Private, config.SHA256)
	files, digest, err = preflightFilePlan(offer)
	if err != nil || digest == "" || len(files) != 4 || files[3].SHA256 != config.SHA256 || !files[3].Private {
		t.Fatalf("complete settings missing from private transfer plan: %v", err)
	}
}

func TestPreflightOfferKeepsIndependentlyInstalledFilesLocal(t *testing.T) {
	bridge := sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t))
	files := []sessionFile{
		bridge,
		{Path: sessionMenuDir + "ModConfMenu.dll", SHA256: sessionMenuLocalSHA, Size: 311808},
		{Path: sessionMenuDir + "ModConfMenu.Addon.dll", SHA256: sessionMenuLocalAddon, Size: 37376},
		{Path: sessionMenuPatcher, SHA256: sessionMenuLocalPatcher, Size: 25088},
		sessionFileRecord(sessionPackageDir+"example/Nested/Example.dll", append(localArchiveTestDLL(), byte(12))),
		sessionFileRecord(sessionPackageDir+"example/Nested/data/map.json", []byte("{}")),
	}
	offer := preflightOffer{Version: preflightOfferVersion, Manifest: sessionManifest{Files: files}, Private: []string{bridge.SHA256}}
	review, _, err := preflightFilePlan(offer)
	if err != nil || len(review) != len(files) || review[0].Local || !review[0].Private {
		t.Fatalf("could not prepare a mixed session: %v", err)
	}
	for index, local := range review[1:] {
		if !local.Local || local.Private {
			t.Fatalf("%s was not kept local", local.Path)
		}
		invalid := offer
		hash := files[index+1].SHA256
		invalid.Private = []string{bridge.SHA256, hash}
		if _, _, err := preflightFilePlan(invalid); err == nil {
			t.Fatalf("accepted a private transfer for %s", local.Path)
		}
		invalid.Private = offer.Private
		invalid.Packages = []preparationPackage{{ID: "example", Status: "published", Digests: []string{hash}}}
		if _, _, err := preflightFilePlan(invalid); err == nil {
			t.Fatalf("accepted a remote source for %s", local.Path)
		}
	}
}

func TestPreflightMissingIndependentPackageKeepsGameClosed(t *testing.T) {
	guest, root := newGuestSessionFixture(t, "guest")
	bridge, menu := sessionFixtureBridge(t), localArchiveTestDLL()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if err := guest.saveSessionCache(ctx, map[string][]byte{syncDigest(bridge): bridge, syncDigest(menu): menu}); err != nil {
		t.Fatal(err)
	}
	offer := preflightOffer{Version: preflightOfferVersion, Manifest: sessionManifest{Files: []sessionFile{
		sessionFileRecord(sessionHostDir+bridgeDLL, bridge),
		sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", menu),
		sessionFileRecord(sessionPackageDir+"separate/Nested/Separate.dll", append(localArchiveTestDLL(), byte(12))),
		sessionFileRecord(sessionPackageDir+"separate/Nested/data.json", []byte("{}")),
	}}, Private: []string{syncDigest(bridge), syncDigest(menu)}}
	_, digest, err := preflightFilePlan(offer)
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Minute)
	job := &preflightJob{
		ctx: ctx, cancel: cancel, root: root.Name(), manager: "manual", expires: expires,
		view: preflightView{Phase: "preparing", Role: "guest", TimingMS: make(map[string]int64)},
	}
	guest.preparation = job
	launches := 0
	guest.startLaunch = func(modpackLaunchCommand, func(error)) error {
		launches++
		return errors.New("unexpected launch")
	}
	guest.preparePreflightGuest(job, offer, "", digest, true, expires)
	if launches != 0 || job.view.Phase != "failed" || !strings.Contains(job.view.Message, "Install the same complete local packages") {
		t.Fatalf("missing package did not keep game closed with a useful failure: launches=%d phase=%s message=%q",
			launches, job.view.Phase, job.view.Message)
	}
}

func TestPreflightHostRevalidatesSharingPolicyAndManifest(t *testing.T) {
	host, root := newGuestSessionFixture(t, "host")
	library, _, err := loadPackLibrary(host.dir)
	if err != nil {
		t.Fatal(err)
	}
	active := library.Activations[root.Name()].Active
	if active == nil {
		t.Fatal("fixture omitted its active profile")
	}
	ctx := context.Background()
	manifest, _, err := host.snapshotHostSession(ctx, root.Name(), "manual", active.Items)
	if err != nil {
		t.Fatal(err)
	}
	offer := preflightOffer{Manifest: manifest, RequiresShare: true}
	if err := host.verifyPreflightHost(ctx, root.Name(), "manual", active, offer); err != nil {
		t.Fatalf("initial host validation failed: %v", err)
	}
	fileInF7Fixture(t, root, guestPolicyName, "[Multiplayer]\nEnforceModCompatibility = false\n")
	if err := host.verifyPreflightHost(ctx, root.Name(), "manual", active, offer); err == nil {
		t.Fatal("changed sharing requirements passed host validation")
	}
	offer.RequiresShare = false
	if err := host.verifyPreflightHost(ctx, root.Name(), "manual", active, offer); err != nil {
		t.Fatalf("updated host validation failed: %v", err)
	}
	offer.Manifest.Files = slices.Clone(offer.Manifest.Files)
	offer.Manifest.Files[0].Size++
	if err := host.verifyPreflightHost(ctx, root.Name(), "manual", active, offer); err == nil {
		t.Fatal("changed reviewed game files passed host validation")
	}
}
