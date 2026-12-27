package desktop

import (
	"path"
	"strings"
)

// The BepInEx bridge reports hashes of Chainloader.PluginInfos, not all
// deployed DLLs. Known auxiliary assemblies still belong in the signed
// manifest and staged file verification, but have no BepInEx entry point.
// Require both the reviewed digest and canonical destination so a newer
// build or a similarly named gameplay DLL cannot evade the runtime check.
func sessionKnownCompanion(file sessionFile) bool {
	name := file.Path
	if _, member, ok := sessionPackagePath(name); ok {
		name = sessionHostDir + path.Base(member)
	}
	switch strings.ToLower(name) {
	case "plugins/modconfmenu/modconfmenu.addon.dll":
		// The adapter exposes ModConfMenu's translation interface.
		return file.SHA256 == sessionMenuV5AddonSHA || file.SHA256 == sessionMenuNexusV5Addon
	case "plugins/hostsession/modversioncheck.dll":
		// CorridorsExtended invokes this shared version-check library.
		return file.SHA256 == "98a9bf626e7a3f90e732390ba1a08bcd278adeae8f32bba7f1c88510aee1efb3"
	default:
		return false
	}
}

func sessionCompanionForMenu(file sessionFile, main string) bool {
	if file.SHA256 == sessionMenuNexusV5Addon || file.SHA256 == sessionMenuV5AddonSHA {
		return sessionKnownCompanion(file) && validateSessionMenuPluginPair(main, file.SHA256) == nil
	}
	return sessionKnownCompanion(file) || main == sessionMenuLocalSHA &&
		file.SHA256 == sessionMenuLocalAddon && sessionMenuLocalFile(file)
}

func sessionMenuMainDigest(files []sessionFile) string {
	for _, file := range files {
		if strings.EqualFold(file.Path, sessionMenuDir+"ModConfMenu.dll") {
			return file.SHA256
		}
	}
	return ""
}

// Only historical fixture assertions use this manifest-only projection. A
// running session uses runtimeInventoryProof with actual verified DLL bytes.
func steamInviteHashes(files []sessionFile) map[string]bool {
	expected := make(map[string]bool)
	main := sessionMenuMainDigest(files)
	for _, file := range files {
		if runtimePluginPath(file.Path) && !sessionCompanionForMenu(file, main) {
			expected[file.SHA256] = true
		}
	}
	return expected
}
