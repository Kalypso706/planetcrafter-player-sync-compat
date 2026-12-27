package desktop

import (
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestStacking208ReviewedIcon(t *testing.T) {
	const digest = "4bff561c858eb60719e103de3a5f1da32affcf713b8e228bb3d632e8c60b489f"
	icon := sessionPluginAssetForPath(sessionHostDir + "ClonerIcon.png")
	if icon == nil || icon.size != 17556 || icon.sha != "20ea9ff96db378014247315f707168de6f05d9c7cc15ed3ca9dd75429ffefcff" ||
		!icon.matchesOwner(digest) || !icon.matchesOwner(icon.pluginSHA) || icon.matchesOwner(strings.Repeat("0", 64)) {
		t.Fatal("unexpected stacking icon policy")
	}
	for _, a := range sessionPluginAssets {
		if a.matchesOwner(digest) && a.destination() != icon.destination() {
			t.Fatalf("unexpected asset for 2.0.8: %s", a.leaf)
		}
	}
}

func TestSessionPluginAssetsRequireExactBuildAndPair(t *testing.T) {
	base := []sessionFile{
		sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t)),
		sessionFileRecord(sessionMenuDir+"ModConfMenu.dll", localArchiveTestDLL()),
	}
	corridors := sessionFile{Path: sessionHostDir + "CorridorsExtended.dll", SHA256: sessionCorridorsSHA, Size: 1}
	architect := sessionFile{Path: sessionHostDir + "ARCHITECT.dll", SHA256: sessionArchitectSHA, Size: 1}
	rover := sessionFile{Path: sessionHostDir + "RoverGears.dll", SHA256: sessionRoverGearsSHA, Size: 1}
	spawn := sessionFile{Path: sessionHostDir + "SpawnObject.dll", SHA256: sessionSpawnObjectSHA, Size: 1}
	building := sessionFile{Path: sessionHostDir + "BuildingUpgrade.dll", SHA256: sessionBuildingUpgradeSHA, Size: 1}
	assets := make(map[string]sessionFile)
	architectAssets := []sessionFile{architect}
	buildingAssets := []sessionFile{building}
	for _, asset := range sessionPluginAssets {
		entry := sessionFile{Path: asset.destination(), SHA256: asset.sha, Size: asset.size}
		assets[asset.leaf] = entry
		if asset.pluginID == "architect" {
			architectAssets = append(architectAssets, entry)
		}
		if asset.pluginID == "buildingupgrade" {
			buildingAssets = append(buildingAssets, entry)
		}
		if preparationOwningDLL(entry) != asset.pluginID || !steamGuestReviewedFile(entry, asset.pluginID) {
			t.Fatalf("reviewed asset %s was not linked to its owner", entry.Path)
		}
	}
	bundle := assets["wall_corridors"]
	badBuild := corridors
	badBuild.SHA256 = strings.Repeat("1", 64)
	badHash, badSize, badPath := bundle, bundle, bundle
	badHash.SHA256 = strings.Repeat("2", 64)
	badSize.Size--
	badPath.Path = sessionHostDir + "Other/wall_corridors"
	badItemList := assets["SpawnObject/items.txt"]
	badItemList.SHA256 = strings.Repeat("3", 64)
	badPreset := assets["Presets/CompartmentRecolor_DeepOchre.json"]
	badPreset.Path = sessionHostDir + "Presets/../CompartmentRecolor_DeepOchre.json"
	badRoverIconSize, badRoverIconHash := assets["icon.png"], assets["icon.png"]
	badRoverIconSize.Size--
	badRoverIconHash.SHA256 = strings.Repeat("2", 64)
	for _, test := range []struct {
		name  string
		files []sessionFile
		valid bool
	}{
		{"complete CorridorsExtended", []sessionFile{corridors, bundle}, true},
		{"complete ARCHITECT", architectAssets, true},
		{"missing nested ARCHITECT preset", architectAssets[:len(architectAssets)-1], false},
		{"traversing preset path", append(slices.Clone(architectAssets), badPreset), false},
		{"complete RoverGears", []sessionFile{rover, assets["icon.png"]}, true},
		{"RoverGears without package artwork", []sessionFile{rover}, true},
		{"wrong RoverGears icon size", []sessionFile{rover, badRoverIconSize}, false},
		{"modified RoverGears icon", []sessionFile{rover, badRoverIconHash}, false},
		{"orphaned RoverGears icon", []sessionFile{assets["icon.png"]}, false},
		{"complete SpawnObject", []sessionFile{spawn, assets["SpawnObject/items.txt"]}, true},
		{"SpawnObject before the first item dump", []sessionFile{spawn}, true},
		{"changed item list", []sessionFile{spawn, badItemList}, false},
		{"complete BuildingUpgrade", buildingAssets, true},
		{"missing BuildingUpgrade translation", buildingAssets[:len(buildingAssets)-1], false},
		{"missing corridors bundle", []sessionFile{corridors}, false},
		{"missing architect bundle", []sessionFile{architect, assets["architect_hud"]}, false},
		{"orphaned corridors bundle", []sessionFile{bundle}, false},
		{"orphaned architect bundle", []sessionFile{corridors, bundle, assets["architectcollector"]}, false},
		{"unreviewed plugin build", []sessionFile{badBuild, bundle}, false},
		{"modified asset digest", []sessionFile{corridors, badHash}, false},
		{"wrong asset size", []sessionFile{corridors, badSize}, false},
		{"wrong asset path", []sessionFile{corridors, badPath}, false},
		{"duplicate asset", []sessionFile{corridors, bundle, bundle}, false},
		{"orphaned optional image", []sessionFile{assets["ClonerIcon.png"]}, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			m := sessionManifest{Files: append(slices.Clone(base), test.files...)}
			if _, err := sessionManifestDigest(m); (err == nil) != test.valid {
				t.Fatalf("unexpected plugin asset validation: %v", err)
			}
		})
	}
}

func TestSessionReviewedMenuFontsCarryLicense(t *testing.T) {
	license := sessionPluginAssetForPath(sessionMenuDir + sessionMenuFontLicense)
	if license == nil {
		t.Fatal("the ModConfMenu license has no asset rule")
	}
	for _, main := range []string{sessionMenuV5SHA, sessionMenuLocalSHA} {
		entries := []sessionFile{
			sessionFileRecord(sessionHostDir+bridgeDLL, sessionFixtureBridge(t)),
			{Path: sessionMenuDir + "ModConfMenu.dll", SHA256: main, Size: 1},
			sessionFileRecord(sessionMenuDir+"fonts/font.otf", []byte("fixture font")),
		}
		if main == sessionMenuLocalSHA {
			entries = append(entries,
				sessionFile{Path: sessionMenuDir + "ModConfMenu.Addon.dll", SHA256: sessionMenuLocalAddon, Size: 1},
				sessionFile{Path: sessionMenuPatcher, SHA256: sessionMenuLocalPatcher, Size: 1})
		}
		if err := validateSessionManifest(sessionManifest{Files: entries}); err == nil || !strings.Contains(err.Error(), "license") {
			t.Fatalf("a font without its license passed validation: %v", err)
		}
		entries = append(entries, sessionFile{Path: license.destination(), SHA256: license.sha, Size: license.size})
		if err := validateSessionManifest(sessionManifest{Files: entries}); err != nil {
			t.Fatalf("the reviewed license failed validation: %v", err)
		}
		entries[len(entries)-1].Size--
		if err := validateSessionManifest(sessionManifest{Files: entries}); err == nil {
			t.Fatal("a modified license passed validation")
		}
	}
}

func TestSessionPluginAssetSourceIsOwningDLLSibling(t *testing.T) {
	root := temporaryRoot(t)
	const dll = "plugins/Nexus-CorridorsExtended/CorridorsExtended.dll"
	fileInF7Fixture(t, root, "plugins/Unrelated/wall_corridors", "unrelated asset")
	fileInF7Fixture(t, root, dll, "fixture DLL")
	add := func(source, dest string, limit int64, digest string) error {
		asset := sessionPluginAssetForPath(dest)
		if source != path.Join(path.Dir(dll), "wall_corridors") ||
			asset == nil || limit != asset.size || digest != asset.sha {
			t.Fatal("the asset source, destination or verification changed")
		}
		_, err := sessionSourceFile(t.Context(), root, nil, source, limit)
		return err
	}
	collect := func() error {
		return collectSessionPluginAssets(root, "corridorsextended", dll, sessionCorridorsSHA, add)
	}
	if err := collect(); err == nil || !strings.Contains(err.Error(), "wall_corridors") {
		t.Fatalf("the missing sibling did not block the session: %v", err)
	}
	sibling := path.Join(path.Dir(dll), "wall_corridors")
	if err := os.Symlink(filepath.Join(root.Name(), "plugins", "Unrelated", "wall_corridors"),
		filepath.Join(root.Name(), filepath.FromSlash(sibling))); err != nil {
		t.Skipf("the fixture could not create a link: %v", err)
	}
	if err := collect(); err == nil {
		t.Fatal("an unmanaged asset link supplied the required sibling")
	}
}

func TestSessionReviewedRoverGearsDoesNotRequirePackagingArtwork(t *testing.T) {
	root := temporaryRoot(t)
	const dll = "plugins/RoverGears/RoverGears.dll"
	fileInF7Fixture(t, root, dll, "fixture DLL")
	add := func(source, dest string, limit int64, digest string) error {
		asset := sessionPluginAssetForPath(dest)
		if asset == nil || source != "plugins/RoverGears/icon.png" || limit != asset.size || digest != asset.sha {
			t.Fatal("Rover package artwork escaped its exact source and hash limits")
		}
		data, err := sessionSourceFile(t.Context(), root, nil, source, limit)
		if err != nil {
			return err
		}
		if int64(len(data)) != limit || syncDigest(data) != digest {
			return errVortexLink
		}
		return nil
	}
	if err := collectSessionPluginAssets(root, "rovergears", dll, sessionRoverGearsSHA, add); err != nil {
		t.Fatalf("missing package artwork blocked the reviewed build: %v", err)
	}
	fileInF7Fixture(t, root, "plugins/RoverGears/icon.png", "unreviewed artwork")
	if err := collectSessionPluginAssets(root, "rovergears", dll, sessionRoverGearsSHA, add); err == nil {
		t.Fatal("changed package artwork bypassed the reviewed hash or size")
	}
	if err := collectSessionPluginAssets(root, "rovergears", dll, strings.Repeat("1", 64), add); err == nil {
		t.Fatal("the optional artwork rule changed handling for an unreviewed Rover Gears build")
	}
}
