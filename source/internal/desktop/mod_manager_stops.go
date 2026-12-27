package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
)

type modManagerStopDocument struct {
	Version int      `json:"version"`
	GUIDs   []string `json:"guids"`
}

func parseModManagerStopped(raw []byte) (map[string]string, error) {
	var document modManagerStopDocument
	stopped := make(map[string]string)
	if raw == nil {
		return stopped, nil
	}
	if json.Unmarshal(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), &document) != nil ||
		document.Version != 1 || document.GUIDs == nil || len(document.GUIDs) > 1024 {
		return nil, errors.New("The ModConfMenu disabled list could not be verified.")
	}
	for _, guid := range document.GUIDs {
		key := strings.ToLower(guid)
		if len(guid) == 0 || len(guid) > 180 || !validPackText(guid, false) ||
			strings.TrimSpace(guid) != guid || stopped[key] != "" {
			return nil, errors.New("The ModConfMenu disabled list includes an invalid or repeated plugin ID.")
		}
		stopped[key] = guid
	}
	return stopped, nil
}

func readModManagerStopFile(ctx context.Context, root *os.Root) ([]byte, error) {
	if err := configDirectory(root, "config"); err != nil {
		return nil, err
	}
	raw, err := sessionSourceFile(ctx, root, nil, modManagerStopFile, 128<<10)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	return raw, err
}

func readModManagerStopped(ctx context.Context, rootPath string) (map[string]bool, string, error) {
	root, err := openVortexAbsoluteDirectory(rootPath)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	raw, err := readModManagerStopFile(ctx, root)
	if err != nil {
		return nil, "", err
	}
	values, err := parseModManagerStopped(raw)
	if err != nil {
		return nil, "", err
	}
	result := make(map[string]bool, len(values))
	for guid := range values {
		result[guid] = true
	}
	return result, syncDigest(raw), nil
}

func stopCapableModManagerPackage(p modManagerPackageEvidence) bool {
	return !p.unknown && len(p.pkg.Plugins) > 0 && !modManagerProtected(p.pkg)
}

func (a *App) managerPackageCanStop(ctx context.Context, _ nativeProfile, key string) (bool, error) {
	packages, err := a.readModManagerPackages(ctx, []string{key})
	if err != nil {
		return false, err
	}
	return stopCapableModManagerPackage(packages[0]), nil
}

func (a *App) applyModManagerStop(ctx context.Context, profile nativeProfile, key string, enable bool) error {
	if _, ok := a.modManagerProfileID(profile.Root); !ok || !slices.Contains(profile.Keys, key) {
		return errors.New("Choose an installed package in the current Mod Manager profile.")
	}
	evidence, err := a.readModManagerPackages(ctx, profile.Keys)
	if err != nil {
		return err
	}
	var affected modManagerPackageEvidence
	for _, pkg := range evidence {
		if pkg.pkg.Key == key {
			affected = pkg
			break
		}
	}
	if !stopCapableModManagerPackage(affected) {
		return errors.New("This package does not support the F7 plugin switch.")
	}
	root, err := openVortexAbsoluteDirectory(profile.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	raw, err := readModManagerStopFile(ctx, root)
	if err != nil {
		return err
	}
	stopped, err := parseModManagerStopped(raw)
	if err != nil {
		return err
	}
	for _, plugin := range affected.pkg.Plugins {
		guid := strings.ToLower(plugin.ID)
		if enable {
			delete(stopped, guid)
		} else {
			stopped[guid] = plugin.ID
		}
	}
	if err := verifyModManagerStopDependencies(evidence, stopped); err != nil {
		return err
	}
	document := modManagerStopDocument{Version: 1, GUIDs: make([]string, 0, len(stopped))}
	for _, guid := range stopped {
		document.GUIDs = append(document.GUIDs, guid)
	}
	slices.Sort(document.GUIDs)
	next, err := json.MarshalIndent(document, "", "  ")
	if err != nil || len(next) > 128<<10 || len(stopped) > 1024 {
		return errors.New("The ModConfMenu disabled list exceeds its storage limit.")
	}
	return replaceProvisionFile(ctx, root, modManagerStopFile, raw, append(next, '\n'))
}

func verifyModManagerStopDependencies(evidence []modManagerPackageEvidence, stopped map[string]string) error {
	var catalog nativeCatalog
	var keys []string
	stoppedProviders := make(map[string]string)
	activeProviders := make(map[string]bool)
	for _, item := range evidence {
		pkg := item.pkg
		pkg.Plugins = nil
		for _, plugin := range item.pkg.Plugins {
			guid := strings.ToLower(plugin.ID)
			if stopped[guid] == "" {
				pkg.Plugins = append(pkg.Plugins, plugin)
				activeProviders[guid] = true
			} else if strings.EqualFold(plugin.ID, bridgeGUID) || strings.EqualFold(plugin.ID, "modconfmenu") ||
				strings.EqualFold(plugin.ID, "modconfmenu.addon") {
				return errors.New("ModConfMenu has stopped a required loader, bridge or menu package.")
			} else {
				stoppedProviders[guid] = plugin.Name
				if stoppedProviders[guid] == "" {
					stoppedProviders[guid] = plugin.ID
				}
			}
		}
		keys = append(keys, pkg.Key)
		catalog.Packages = append(catalog.Packages, pkg)
	}
	for _, pkg := range catalog.Packages {
		for _, plugin := range pkg.Plugins {
			for _, dependency := range slices.Sorted(maps.Keys(plugin.Requires)) {
				guid := strings.ToLower(dependency)
				if required := stoppedProviders[guid]; required != "" && !activeProviders[guid] {
					return fmt.Errorf("%s requires %s. Disable %s first or keep %s enabled.", plugin.Name, required, plugin.Name, required)
				}
			}
		}
	}
	_, err := resolveNative(catalog, keys)
	return err
}

func (a *App) modManagerRuntimeProof(ctx context.Context, profile nativeProfile) (map[string]bool, string, error) {
	expected, prior, err := a.verifyIsolatedProfileFiles(ctx, profile)
	if err != nil {
		return nil, "", err
	}
	stopped, _, err := readModManagerStopped(ctx, profile.Root)
	if err != nil || len(stopped) == 0 {
		return expected, prior, err
	}
	evidence, err := a.readModManagerPackages(ctx, profile.Keys)
	if err != nil {
		return nil, "", err
	}
	stoppedGUIDs := make(map[string]string, len(stopped))
	for guid := range stopped {
		stoppedGUIDs[guid] = guid
	}
	if err := verifyModManagerStopDependencies(evidence, stoppedGUIDs); err != nil {
		return nil, "", err
	}
	// BepInEx can declare more than one plugin per DLL. A hash remains
	// expected if any declared plugin in that file is enabled.
	observed := make(map[string]bool)
	for _, item := range evidence {
		if item.unknown {
			continue
		}
		for _, plugin := range item.pkg.Plugins {
			hash := item.pkg.Files[plugin.File]
			if hash != "" && expected[hash] {
				observed[hash] = observed[hash] || !stopped[strings.ToLower(plugin.ID)]
			}
		}
	}
	for hash, active := range observed {
		if !active {
			delete(expected, hash)
		}
	}
	return expected, prior, ctx.Err()
}
