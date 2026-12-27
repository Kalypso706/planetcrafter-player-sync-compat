package desktop

import (
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

func registeredManagerExecutables(displayName, executable string) []string {
	const appPaths = `Software\Microsoft\Windows\CurrentVersion\App Paths\`
	const uninstall = `Software\Microsoft\Windows\CurrentVersion\Uninstall`
	var paths []string
	for _, source := range []struct {
		hive registry.Key
		view uint32
	}{
		{registry.CURRENT_USER, 0},
		{registry.LOCAL_MACHINE, registry.WOW64_64KEY},
		{registry.LOCAL_MACHINE, registry.WOW64_32KEY},
	} {
		flags := registry.QUERY_VALUE | source.view
		if key, err := registry.OpenKey(source.hive, appPaths+executable, flags); err == nil {
			path, _, _ := key.GetStringValue("")
			key.Close()
			path = strings.Trim(path, `"`)
			if strings.EqualFold(filepath.Base(path), executable) {
				paths = append(paths, path)
			}
		}
		key, err := registry.OpenKey(source.hive, uninstall, registry.ENUMERATE_SUB_KEYS|source.view)
		if err != nil {
			continue
		}
		names, _ := key.ReadSubKeyNames(1024)
		for _, name := range names {
			entry, err := registry.OpenKey(key, name, flags)
			if err != nil {
				continue
			}
			display, _, _ := entry.GetStringValue("DisplayName")
			location, _, _ := entry.GetStringValue("InstallLocation")
			entry.Close()
			if strings.EqualFold(display, displayName) && filepath.IsAbs(location) {
				paths = append(paths, filepath.Join(location, executable))
			}
		}
		key.Close()
	}
	return paths
}
