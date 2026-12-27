package desktop

import (
	"errors"
	"strings"
)

const (
	sessionMenuV5AddonSHA   = "e41f27a4aac309755102d10ead932840428616f2933c031c30567f089d3db93b"
	sessionMenuNexusV5SHA   = "78c3777b5aed2bee0ee41e968d93d40f59b4d1077daf6f846e67a11fb1bc27bc"
	sessionMenuNexusV5Addon = "24cc8616eee9e95eae81f976397daa09ad2f2365c3f47e1a35e7c9d73f1741eb"
	sessionMenuLocalSHA     = "1b41661ce6b6ab9ea549fe4ace7894369bd55e6a497ab58eb01f495fa23e964e"
	sessionMenuLocalAddon   = "76bd08de6ad60202669d75bab779f6903b2678610a290e56e2cae7a0118a410a"
	sessionMenuLocalPatcher = "40a68e2d26ff2d691a342e2aae6ce840935ed205626174a5f4c2263961b3f158"
)

func sessionMenuPublishedV5(main string) bool {
	return main == sessionMenuV5SHA || main == sessionMenuNexusV5SHA
}

func validateSessionMenuPluginPair(main, addon string) error {
	switch {
	case main == sessionMenuLocalSHA || addon == sessionMenuLocalAddon:
		if main != sessionMenuLocalSHA || addon != sessionMenuLocalAddon {
			return errors.New("the deployed local ModConfMenu plugin and add-on are from different builds")
		}
	case main == sessionMenuNexusV5SHA || addon == sessionMenuNexusV5Addon:
		if main != sessionMenuNexusV5SHA || addon != sessionMenuNexusV5Addon {
			return errors.New("the deployed ModConfMenu plugin and add-on do not match the reviewed Nexus package")
		}
	case addon == sessionMenuV5AddonSHA || main == sessionMenuV5SHA && addon != "":
		if main != sessionMenuV5SHA || addon != sessionMenuV5AddonSHA {
			return errors.New("the deployed ModConfMenu plugin and add-on are from different reviewed builds")
		}
	}
	return nil
}

var errSessionMenuLocalInstall = errors.New("Install the host’s matching ModConfMenu files locally before accepting a fresh Steam invitation.")
var errSessionMenuLocalInvite = errors.New("This ModConfMenu build requires a Steam invitation and the same files installed on both computers.")

// The local set identifies three matching assemblies observed together in a
// deployment. It has no independently pinned publisher archive for transfer.
func sessionMenuLocalDigest(digest string) bool {
	switch digest {
	case sessionMenuLocalSHA, sessionMenuLocalAddon, sessionMenuLocalPatcher:
		return true
	default:
		return false
	}
}

func sessionMenuHasLocalBuild(files []sessionFile) bool {
	for _, file := range files {
		if sessionMenuLocalDigest(file.SHA256) {
			return true
		}
	}
	return false
}

func sessionMenuExpectedPatcher(main string) string {
	if main == sessionMenuLocalSHA {
		return sessionMenuLocalPatcher
	}
	return sessionMenuPatchSHA
}

func validateSessionMenuBuild(main, addon, patcher string) error {
	if err := validateSessionMenuPluginPair(main, addon); err != nil {
		return err
	}
	if main == sessionMenuLocalSHA || addon == sessionMenuLocalAddon || patcher == sessionMenuLocalPatcher {
		if main != sessionMenuLocalSHA || addon != sessionMenuLocalAddon || patcher != sessionMenuLocalPatcher {
			return errors.New("the host needs one matching local ModConfMenu plugin, add-on and patcher set")
		}
		return nil
	}
	if main == sessionMenuNexusV5SHA && patcher != sessionMenuPatchSHA ||
		patcher != "" && (!sessionMenuPublishedV5(main) || patcher != sessionMenuPatchSHA) {
		return errors.New("the host ModConfMenu patcher does not match the reviewed menu build")
	}
	return nil
}

// These files are the canonical dependency members of the pinned Nexus ZIP.
// Package paths, sizes, and digests make the byte trust independent of its
// filename, availability, and presence in the guest's cache.
var sessionMenuNexusMembers = [...]sessionFile{
	{Path: sessionMenuDir + "ModConfMenu.dll", SHA256: sessionMenuNexusV5SHA, Size: 273408},
	{Path: sessionMenuDir + "ModConfMenu.Addon.dll", SHA256: sessionMenuNexusV5Addon, Size: 37376},
	{Path: sessionMenuPatcher, SHA256: sessionMenuPatchSHA, Size: 25088},
	{Path: sessionMenuDir + "theme.json", SHA256: "4e8ecdee9f96714ce37116a3166a74b8428ff988c0d4cf84b4e563c314c667fb", Size: 919},
	{Path: sessionMenuDir + "fonts/NotoSansCJKsc-Regular.otf", SHA256: "2c76254f6fc379fddfce0a7e84fb5385bb135d3e399294f6eeb6680d0365b74b", Size: 16437364},
	{Path: sessionMenuDir + sessionMenuFontLicense, SHA256: "6a73f9541c2de74158c0e7cf6b0a58ef774f5a780bf191f2d7ec9cc53efe2bf2", Size: 4301},
	{Path: sessionMenuDir + "translation/aedenthorn.AutoMine/en.cfg", SHA256: "2c8f637dac5cebfcb03b8c72e69f1b5961b803546dcc0230d9787c7874772cac", Size: 710},
	{Path: sessionMenuDir + "translation/aedenthorn.AutoMine/zh-CN.cfg", SHA256: "48ca73d3ee129c804c944b6a5f13515455227ebc93c02bf6f1663a1cb2fe132b", Size: 707},
	{Path: sessionMenuDir + "translation/aedenthorn.ResourceScan/zh-CN.cfg", SHA256: "5cbe18cc571f683549111b14582e0cb78c8e41f22cc809f4718d9ad21da8a533", Size: 633},
	{Path: sessionMenuDir + "translation/magicdasao.quickstashnearby/zh-CN.cfg", SHA256: "d71765c1727655a45c7ea10bda88b6bfe2e43270fa545e13f7dcc2bdeef6f3c5", Size: 909},
	{Path: sessionMenuDir + "translation/sangbigye.planetcrafter.hudmetrics/zh-CN.cfg", SHA256: "387cca65f8aa6e09c0c9112c03dd3857a74d1b2028a66138b8eda0cbc8ebd3c1", Size: 2315},
}

func sessionMenuNexusReviewedFile(file sessionFile) bool {
	for _, expected := range sessionMenuNexusMembers {
		if file.SHA256 == expected.SHA256 && file.Size == expected.Size && strings.EqualFold(file.Path, expected.Path) {
			return true
		}
	}
	return false
}

func sessionMenuLocalFile(file sessionFile) bool {
	switch file.SHA256 {
	case sessionMenuLocalSHA:
		return strings.EqualFold(file.Path, sessionMenuDir+"ModConfMenu.dll")
	case sessionMenuLocalAddon:
		return strings.EqualFold(file.Path, sessionMenuDir+"ModConfMenu.Addon.dll")
	case sessionMenuLocalPatcher:
		return file.Path == sessionMenuPatcher
	default:
		return false
	}
}

func verifyInstalledSessionMenu(files []sessionFile, indexed map[string]sessionFile, installed map[string][]byte) error {
	for _, file := range files {
		if sessionMenuLocalFile(file) && (indexed[file.SHA256].Path != file.Path || !file.matches(installed[file.SHA256])) {
			return errSessionMenuLocalInstall
		}
	}
	return nil
}
