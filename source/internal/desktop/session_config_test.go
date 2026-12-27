package desktop

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pion/webrtc/v4"
	"planetcrafter-player-sync/internal/service"
)

const sessionConfigFixture = "[General]\nMaxStackSize = 100\n[Drones]\nDroneItemsPerTrip = 1\n" +
	"[LaunchPlatform]\nLaunchPlatformMultiRocket = true\n[RemoteCraft]\nRemoteCraftEnabled = false\nRemoteCraftRadius = 250.5\n"

const storageSessionConfig = "config/aedenthorn.StorageCustomization.cfg"

const storageSessionConfigFixture = "[General]\nEnabled = true\n[Options]\nIconScale = 0.75\n" +
	"ChestStorageSize = 15\nLockerStorageSize = 35\nLocker2StorageSize = 35\n" +
	"WaterCollectorStorageSize = 4\nGoldenChestStorageSize = 30\nBackpack1Adds = 4\n" +
	"Backpack2Adds = 8\nBackpack3Adds = 12\nBackpack4Adds = 16\nBackpack5Adds = 23\n" +
	"Backpack6Adds = 33\nBackpack7Adds = 42\n"

const autoMineSessionConfig = "config/aedenthorn.AutoMine.cfg"

const autoMineSessionConfigFixture = "[General]\nEnabled = true\n[Options]\nIntervalCheck = true\n" +
	"CheckInterval = 0.1\nIncludeGrabbables = false\nMaxRange = 500\n"

func TestSessionConfigAutoCrafterBuilds(t *testing.T) {
	s := sessionConfigForPath("config/rodikh.planetcrafter.autocrafterlimits.cfg")
	if s == nil || !s.acceptsBuild(s.pluginSHA256) || !s.acceptsBuild(autoCrafterReworked110) ||
		s.acceptsBuild(strings.Repeat("a", 64)) || sessionConfigSchemas[0].acceptsBuild(autoCrafterReworked110) {
		t.Fatal("unexpected AutoCrafterLimits settings eligibility")
	}
}

func TestSessionConfigProjection(t *testing.T) {
	schema := &sessionConfigSchemas[0]
	host := "\xef\xbb\xbf# local notes\r\n" + strings.ReplaceAll(sessionConfigFixture, "\n", "\r\n") +
		"[Controls]\nMoveStackMouseButton = Left\n[Private]\nValue = local-only\n"
	data, err := canonicalSessionConfig(schema, []byte(host))
	if err != nil || !bytes.Equal(data, []byte(sessionConfigFixture)) {
		t.Fatalf("gameplay configuration did not project to just the reviewed fields: %v", err)
	}
	good := sessionFileRecord(schema.path, data)
	unfiltered := sessionFileRecord(schema.path, []byte(host))
	if !good.matches(data) || unfiltered.matches([]byte(host)) {
		t.Fatal("session accepted a config other than the canonical gameplay projection")
	}

	for _, raw := range []string{
		strings.Replace(sessionConfigFixture, "MaxStackSize = 100", "MaxStackSize = 100\nMaxStackSize = 99", 1),
		strings.Replace(sessionConfigFixture, "RemoteCraftRadius = 250.5", "RemoteCraftRadius = 999", 1),
		strings.Replace(sessionConfigFixture, "RemoteCraftRadius = 250.5", "RemoteCraftRadius = NaN", 1),
		strings.Replace(sessionConfigFixture, "RemoteCraftEnabled = false\n", "", 1),
		strings.Repeat("#", sessionConfigLimit+1),
	} {
		if _, err := canonicalSessionConfig(schema, []byte(raw)); err == nil {
			t.Fatal("malformed gameplay setting accepted")
		}
	}
}

func TestSessionConfigStacking208Review(t *testing.T) {
	legacy := sessionConfigForPath(inventoryStackingConfig)
	reviewed := sessionConfigForBuild(inventoryStackingConfig, inventoryStacking208SHA)
	if reviewed == nil || reviewed.pluginSHA256 != inventoryStacking208SHA ||
		sessionConfigForBuild(inventoryStackingConfig, legacy.pluginSHA256) != legacy ||
		sessionConfigForBuild(inventoryStackingConfig, strings.Repeat("a", 64)) != nil {
		t.Fatal("incorrect Inventory Stacking build selection")
	}
	for _, tc := range []struct {
		count       string
		want208Pass bool
	}{
		{"1", true},
		{"999", true},
		{"1000", false},
		{"100000", false},
	} {
		raw := strings.NewReplacer("DroneItemsPerTrip = 1", "DroneItemsPerTrip = "+tc.count,
			"MaxStackSize = 100", "MaxStackSize = 200", "RemoteCraftRadius = 250.5", "RemoteCraftRadius = 500").
			Replace(sessionConfigFixture)
		config := sessionFileRecord(inventoryStackingConfig, []byte(raw))
		if !config.matchesConfig(legacy, []byte(raw)) ||
			config.matchesConfig(reviewed, []byte(raw)) != tc.want208Pass {
			t.Fatalf("incorrect validation for DroneItemsPerTrip = %s", tc.count)
		}
	}
}

func TestSessionConfigCraftingCoverage(t *testing.T) {
	m := sessionManifest{Files: []sessionFile{
		sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t)),
		sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL()),
		{Path: sessionHostDir + "PlanetCrafterInventoryStacking.dll", SHA256: inventoryStacking208SHA, Size: 1},
		{Path: sessionHostDir + "CraftFromContainers.dll", SHA256: craftFromContainers072SHA, Size: 1},
	}}
	var missing *missingSessionConfigError
	if err := validateSessionConfigCoverage(m); !errors.As(err, &missing) || missing.pluginID != "planetcrafterinventorystacking" {
		t.Fatalf("the guest must request a fresh offer from an older host: %v", err)
	}
	m.Files = append(m.Files, sessionFileRecord(inventoryStackingConfig, []byte(sessionConfigFixture)))
	if err := validateSessionConfigCoverage(m); !errors.As(err, &missing) || missing.pluginID != "craftfromcontainers" {
		t.Fatalf("the offer must include the standalone crafting switch: %v", err)
	}
	schema := sessionConfigForBuild(craftFromContainersConfig, craftFromContainers072SHA)
	host := []byte("[General]\nEnabled = False\nIsDebug = true\n[Options]\nToggleKey = <Keyboard>/home\n")
	projected, err := canonicalSessionConfig(schema, host)
	if err != nil || string(projected) != "[General]\nEnabled = false\n" {
		t.Fatalf("the host crafting switch was not isolated: %q (%v)", projected, err)
	}
	m.Files = append(m.Files, sessionFileRecord(craftFromContainersConfig, projected))
	if err := validateSessionManifest(m); err != nil {
		t.Fatalf("rejected reviewed gameplay files: %v", err)
	}
	if err := validateSessionConfigCoverage(m); err != nil {
		t.Fatalf("rejected complete crafting settings: %v", err)
	}
	m.Files[3].SHA256 = strings.Repeat("c", 64)
	if err := validateSessionManifest(m); err == nil {
		t.Fatal("an unknown mod build accepted a standalone crafting config")
	}
}

func TestSessionConfigStorageAndAutoMineProjection(t *testing.T) {
	cases := []struct {
		name, config, fixture, privateField string
		malformed                           []string
	}{
		{
			"Storage", storageSessionConfig, storageSessionConfigFixture,
			"[General]\nIsDebug = true",
			[]string{"IconScale = 0.24", "IconScale = 2.1", "IconScale = Infinity",
				"ChestStorageSize = 0", "Backpack7Adds = -1", "Backpack7Adds = 1001"},
		},
		{
			"AutoMine", autoMineSessionConfig, autoMineSessionConfigFixture,
			"IncludeList = local-only-item",
			[]string{"CheckInterval = 0", "CheckInterval = 3601", "MaxRange = 0.09",
				"MaxRange = 10001", "IntervalCheck = 1"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			schema := sessionConfigForPath(tc.config)
			host := tc.fixture + tc.privateField + "\n" +
				"[Controls]\nToggleKey = local-only-key\n"
			projected, err := canonicalSessionConfig(schema, []byte(host))
			if err != nil || string(projected) != tc.fixture {
				t.Fatalf("reviewed projection did not preserve the expected values: %v", err)
			}
			expected := sessionFileRecord(tc.config, []byte(tc.fixture))
			if !expected.matches(projected) || sessionFileRecord(tc.config, []byte(host)).matches([]byte(host)) {
				t.Fatal("reviewed configuration validation accepted unfiltered bytes or rejected the projection")
			}
			for _, value := range tc.malformed {
				key, _, _ := strings.Cut(value, " = ")
				start := strings.Index(tc.fixture, "\n"+key+" = ")
				if start < 0 {
					t.Fatalf("missing fixture field %q", key)
				}
				rest := tc.fixture[start+1:]
				end := strings.IndexByte(rest, '\n')
				for _, replacement := range []string{value + "\n", "", rest[:end+1] + rest[:end+1]} {
					input := tc.fixture[:start+1] + replacement + rest[end+1:]
					if _, err := canonicalSessionConfig(schema, []byte(input)); err == nil {
						t.Fatalf("accepted invalid, missing, or repeated field %q", key)
					}
				}
			}
		})
	}
}

func storageSessionManifestWithoutConfig(t *testing.T) sessionManifest {
	t.Helper()
	schema := sessionConfigForPath(storageSessionConfig)
	menu := sessionFile{Path: sessionMenuDir + "ModConfMenu.dll", SHA256: sessionMenuV5SHA, Size: 1}
	patcher := sessionFile{Path: sessionMenuPatcher, SHA256: sessionMenuPatchSHA, Size: 1}
	plugin := sessionFile{Path: sessionHostDir + "StorageCustomization.dll", SHA256: schema.pluginSHA256, Size: 1}
	bridge := sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t))
	return sessionManifest{Files: []sessionFile{menu, patcher, plugin, bridge}}
}

func TestSessionConfigCoverageRequiresReviewedBuildSettings(t *testing.T) {
	m := storageSessionManifestWithoutConfig(t)
	if err := validateSessionManifest(m); err != nil {
		t.Fatalf("a prelaunch snapshot can omit settings before BepInEx starts: %v", err)
	}
	var missing *missingSessionConfigError
	if err := validateSessionConfigCoverage(m); !errors.As(err, &missing) || missing.pluginID != "storagecustomization" {
		t.Fatal("an offer must include its reviewed storage configuration")
	}
	config := sessionFileRecord(storageSessionConfig, []byte(storageSessionConfigFixture))
	m.Files = append(m.Files, config)
	if err := validateSessionManifest(m); err != nil {
		t.Fatalf("the reviewed storage configuration could not be offered: %v", err)
	}
	if err := validateSessionConfigCoverage(m); err != nil {
		t.Fatalf("a covered offer with a reviewed storage build was rejected: %v", err)
	}
	m.Files[2].SHA256 = strings.Repeat("a", 64)
	if err := validateSessionManifest(m); err == nil {
		t.Fatal("an unreviewed storage build accepted a config projection")
	}
	m.Files = m.Files[:len(m.Files)-1]
	if err := validateSessionConfigCoverage(m); err != nil {
		t.Fatalf("coverage should allow an unreviewed build without projecting its config: %v", err)
	}
}

func TestSessionWireRejectsOffersMissingReviewedSettings(t *testing.T) {
	m := storageSessionManifestWithoutConfig(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	code := sessionCodePrefix + newPackInvite()
	var missing *missingSessionConfigError
	if err := sessionOffer(ctx, packExchangeHTTP{}, code, m, nil, sessionHostHooks{LocalOnly: true}); !errors.As(err, &missing) {
		t.Fatalf("host reached publication without the reviewed settings: %v", err)
	}

	// Publish a structurally valid offer as a previous desktop would and
	// check that the guest refuses it before asking to review or stage it.
	hub, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(hub.PublicHandler())
	defer server.Close()
	exchange := packExchangeHTTP{base: server.URL, client: server.Client()}
	key, err := sessionSignalKeys(code, sessionOfferDomain)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := makeSessionBinding(sessionFilesDigest(m.Files))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := publishSessionSignal(ctx, exchange, key, sessionOfferSignal{
		Version: sessionWireVersion, Binding: binding, Manifest: m, Reply: newPackInvite(),
		JoinBy: time.Now().Add(packExchangeTTL).Unix(), SDP: webrtc.SessionDescription{Type: webrtc.SDPTypeOffer},
	}); err != nil {
		t.Fatal(err)
	}
	missing = nil
	err = sessionJoin(ctx, exchange, code, sessionGuestHooks{
		LocalOnly: true,
		Review: func(context.Context, sessionManifest) ([]string, error) {
			t.Error("the incomplete manifest reached guest review")
			return nil, errSessionData
		},
		Prepare: func(context.Context, sessionManifest, map[string][]byte) (sessionPrepared, error) {
			t.Error("the incomplete manifest reached guest staging")
			return sessionPrepared{}, errSessionData
		},
	})
	if !errors.As(err, &missing) || missing.pluginID != "storagecustomization" {
		t.Fatalf("guest did not reject the incomplete manifest: %v", err)
	}
}

func TestSessionConfigManifest(t *testing.T) {
	schema := &sessionConfigSchemas[0]
	config := sessionFileRecord(schema.path, []byte(sessionConfigFixture))
	menu := sessionFile{Path: sessionMenuDir + "ModConfMenu.dll", SHA256: sessionMenuV5SHA, Size: 1}
	patcher := sessionFile{Path: sessionMenuPatcher, SHA256: sessionMenuPatchSHA, Size: 1}
	plugin := sessionFile{Path: sessionHostDir + "PlanetCrafterInventoryStacking.dll", SHA256: schema.pluginSHA256, Size: 1}
	bridge := sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t))
	if err := validateSessionManifest(sessionManifest{Files: []sessionFile{menu, patcher, plugin, bridge, config}}); err != nil {
		t.Fatal(err)
	}
	for _, files := range [][]sessionFile{
		{menu, bridge, config},
		{menu, bridge, {Path: sessionMenuPatcher, SHA256: schema.pluginSHA256, Size: 1}},
		{menu, bridge, {Path: "patchers/Other.dll", SHA256: sessionMenuPatchSHA, Size: 1}},
		{menu, bridge, {Path: "config/local.planetcrafter.playersync.cfg", SHA256: config.SHA256, Size: config.Size}},
	} {
		if err := validateSessionManifest(sessionManifest{Files: files}); err == nil {
			t.Fatal("manifest accepted an unsupported settings or patcher file")
		}
	}
}
