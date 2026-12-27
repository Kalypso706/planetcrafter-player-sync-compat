package desktop

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
)

const (
	sessionCorridorsSHA       = "09fc0f440f6105467343ffb76df823ade8d3ecff72ab461e284f7376cd697fab"
	sessionArchitectSHA       = "6c4db6b9c96af981871b3f7360f69808a9cbd6ee562f3e9646ab071d2cbe8d59"
	sessionRoverGearsSHA      = "a145ed0673e60d2c190159d8e854ea7b70204a60e217f72169237c8eb9e87fa7"
	sessionSpawnObjectSHA     = "485f90ad79f65bca9793bcf3e82b09a4c9e131a710a4c3c4a78148b682245428"
	sessionSpawnItemList      = "SpawnObject/items.txt"
	sessionBuildingUpgradeSHA = "38a5e34e9ada061bace6974654276525a5b29ddd051e26cf529830418bf1cd5b"
	sessionMenuFontLicense    = "fonts/OFL.txt"
)

// Reviewed assets are read only from beside their owning DLL. Exact digests
// and sizes prevent these paths from becoming a generic asset upload rule.
type sessionPluginAsset struct {
	pluginID, pluginSHA, leaf, sha string
	size                           int64
	required                       bool
}

var sessionPluginAssets = []sessionPluginAsset{
	{"corridorsextended", sessionCorridorsSHA, "wall_corridors", "e0701ed70aaa49308ad7c2cf5df26f507c41b6893946ef67f26f1ca330c1f37b", 8284044, true},
	{"architect", sessionArchitectSHA, "architect_hud", "e4f00f207f5edd4f201ba8651798b0bc151c04814d50193375222191dbe9e3ed", 259002, true},
	{"architect", sessionArchitectSHA, "architectcollector", "d3549920f378252327d45e71d54bc027ba577c0537bd300dc417e33b26345d15", 222165, true},
	{"architect", sessionArchitectSHA, "CompartmentRecolor_Manager.html", "45beeb259129b8e74e8c81388b0d2c295f13ba7f6b3c50f4001175e4efff9023", 111553, true},
	{"architect", sessionArchitectSHA, "Presets/CompartmentRecolor_DeepOchre.json", "eb7e3e7da8f82b4ed8b68b07e659d3c9963850a2d335f298d19b91b65bad4333", 13584, true},
	{"architect", sessionArchitectSHA, "Presets/CompartmentRecolor_DuskPlum.json", "8eaeda7914dc245857759e6d29c5759e1219f9c2f9715a71d2180b6329eb8476", 13583, true},
	{"architect", sessionArchitectSHA, "Presets/CompartmentRecolor_IronViolet.json", "0887155deea3b6bc12da025881648a3ff5e6c60849f3315efa2373ca89ca746e", 13583, true},
	{"architect", sessionArchitectSHA, "Presets/CompartmentRecolor_MossGreen.json", "309b978ccf1589bee7afb68db4bd867e6ecb532c390c41a07633c69fb81f6f7d", 13583, true},
	{"architect", sessionArchitectSHA, "Presets/CompartmentRecolor_RustRed.json", "8e74a5cd2a734dec6bf435abc11f37c0c15096f7ad195a4d04dacbc647c46125", 13583, true},
	{"architect", sessionArchitectSHA, "Presets/CompartmentRecolor_SlateTeal.json", "4bc4d4d3d9a53f8e98d78b186e8f9fb16690b64320ce97c8c2e201918f79cd6a", 13583, true},
	{"architect", sessionArchitectSHA, "Presets/CompartmentRecolor_StormGray.json", "29d6b047069941bbd5acd67de5d2e0e0763653f860d41a0d4445db15e9ef9e70", 13583, true},
	{"architect", sessionArchitectSHA, "Presets/CompartmentRecolor_StormyBlue.json", "9cd50b9cd02c8362ca03bd3616ff6373ae21cb6b1d68a8218bcf07a0fed9adf8", 13582, true},
	{"rovergears", sessionRoverGearsSHA, "icon.png", "fe191dd69396be9e8ed7b51b09d6a22985fe926986397e03dd30b65aebb38837", 96193, true},
	// SpawnObject writes this list when DumpItems first runs in the mod GUI.
	{"spawnobject", sessionSpawnObjectSHA, sessionSpawnItemList, "5e550f5785ec64c127b144b8336b9a97eeecc6c04e0fea9424c4d0de15dfc36c", 27318, false},
	{"buildingupgrade", sessionBuildingUpgradeSHA, "translation/de.cfg", "0795b586d93ae83a6987d671b2076fecf4f198fdb17ca74127bb882e6bb15501", 988, true},
	{"buildingupgrade", sessionBuildingUpgradeSHA, "translation/en.cfg", "bcb9c1507c0ed36600237c3e98faf5a16b574398717887cfccea4a35eabb068e", 932, true},
	{"buildingupgrade", sessionBuildingUpgradeSHA, "translation/es.cfg", "5de364f579a27ee57dac2cd9032850199f55006bc421f80839dcc6ea8812af9b", 994, true},
	{"buildingupgrade", sessionBuildingUpgradeSHA, "translation/fr.cfg", "9a73ff02bb4f8bca501224b2e0d4505a2c85f0ad7b144e8622e8f471a842a50a", 1044, true},
	{"buildingupgrade", sessionBuildingUpgradeSHA, "translation/ja.cfg", "71b74639aef1c745efa766d8ab8282f9a4d6293d83be50e14cb1c4fd60fd2059", 1116, true},
	{"buildingupgrade", sessionBuildingUpgradeSHA, "translation/ko.cfg", "97e0f801f85f7133f28a4a6de597c3a1c431e79cdd559858e23472f8de75b230", 1026, true},
	{"buildingupgrade", sessionBuildingUpgradeSHA, "translation/ru.cfg", "408513d1d2adfff7a5d730548d52069a59e901cb282e97652ca0addecce784ae", 1452, true},
	{"buildingupgrade", sessionBuildingUpgradeSHA, "translation/vi.cfg", "af217c26f4c228613bc9d90f0bf615153a995571d29a4e102f838e1edefa1e5d", 1069, true},
	{"buildingupgrade", sessionBuildingUpgradeSHA, "translation/zh-CN.cfg", "3c48f83f5dc3a6c2e48126453c38c5cacab3634fdf0b34aa7e66fe1eeeb882f4", 810, true},
	{"modconfmenu", sessionMenuV5SHA, sessionMenuFontLicense, "6a73f9541c2de74158c0e7cf6b0a58ef774f5a780bf191f2d7ec9cc53efe2bf2", 4301, false},
	{"planetcrafterinventorystacking", "72d47d883099f72d7c13a6b4359aa9305f4e546c81bd6b626353ba6e770de184", "ClonerIcon.png", "20ea9ff96db378014247315f707168de6f05d9c7cc15ed3ca9dd75429ffefcff", 17556, false},
	{"teleporttabletmod", "4de8333875ed7c8c4e8d1774ac96b3926c91778d328b9d9880129a3f33dfedaf", "TeleportTablet.png", "56940aef30da11b8068ff5751703f83331f8624c21c54abca371402e6de1745b", 36270, false},
}

func (a sessionPluginAsset) destination() string {
	if a.pluginID == "modconfmenu" {
		return sessionMenuDir + a.leaf
	}
	return sessionHostDir + a.leaf
}

func (a sessionPluginAsset) matchesOwner(digest string) bool {
	// Stacking 2.0.8 ships the same reviewed icon. This grants no settings or hook permissions.
	if a.pluginID == "planetcrafterinventorystacking" && a.leaf == "ClonerIcon.png" &&
		digest == "4bff561c858eb60719e103de3a5f1da32affcf713b8e228bb3d632e8c60b489f" {
		return true
	}
	return digest == a.pluginSHA || a.leaf == sessionMenuFontLicense &&
		(digest == sessionMenuLocalSHA || digest == sessionMenuNexusV5SHA)
}

func (a sessionPluginAsset) supportedBuildRequired() bool {
	return a.pluginID == "corridorsextended" || a.pluginID == "architect"
}

func (a sessionPluginAsset) requiredForOwner(digest string) bool {
	// This icon is package artwork. The reviewed Rover Gears build embeds
	// its runtime graphics. Keep existing handling for unreviewed builds.
	return a.required && !(a.pluginID == "rovergears" && a.leaf == "icon.png" && digest == sessionRoverGearsSHA)
}

func sessionPluginAssetForPath(name string) *sessionPluginAsset {
	for i := range sessionPluginAssets {
		asset := &sessionPluginAssets[i]
		if name == asset.destination() {
			return asset
		}
	}
	return nil
}

func validateSessionPluginAssets(plugins map[string]string, assets map[string]sessionFile) error {
	for _, asset := range sessionPluginAssets {
		dll := plugins[asset.pluginID]
		if asset.supportedBuildRequired() && dll != "" && !asset.matchesOwner(dll) {
			return fmt.Errorf("the host %s build has no reviewed session assets", asset.pluginID)
		}
		file, found := assets[asset.leaf]
		if found && (!asset.matchesOwner(dll) || file.SHA256 != asset.sha || file.Size != asset.size) {
			return fmt.Errorf("the host asset %s does not match the reviewed %s build", asset.leaf, asset.pluginID)
		}
		if !found && asset.requiredForOwner(dll) && asset.matchesOwner(dll) {
			return fmt.Errorf("the host %s deployment is missing required asset %s", asset.pluginID, asset.leaf)
		}
	}
	return nil
}

func collectSessionPluginAssets(root *os.Root, id, dll, digest string, add func(source, dest string, limit int64, expected string) error) error {
	for _, asset := range sessionPluginAssets {
		if asset.pluginID != id {
			continue
		}
		source := path.Join(path.Dir(dll), asset.leaf)
		if !asset.matchesOwner(digest) {
			_, err := root.Lstat(source)
			if asset.supportedBuildRequired() ||
				((asset.required || asset.leaf == sessionSpawnItemList) && !errors.Is(err, fs.ErrNotExist)) {
				return fmt.Errorf("the host %s build has no reviewed session assets", id)
			}
			continue
		}
		if _, err := root.Lstat(source); !asset.requiredForOwner(digest) && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err := add(source, asset.destination(), asset.size, asset.sha); err != nil {
			return fmt.Errorf("could not verify %s beside %s: %w", asset.leaf, path.Base(dll), err)
		}
	}
	return nil
}
