package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

func nativeImport(ctx context.Context, home, tools, root, manager string) ([]string, error) {
	groups, err := readNativeImportGroups(ctx, root, manager)
	if err != nil {
		return nil, err
	}
	var keys []string
	for label, files := range groups {
		p, err := nativeStore(ctx, home, tools, label, label == "BepInEx", files)
		if err != nil {
			return nil, err
		}
		keys = append(keys, p.Key)
	}
	slices.Sort(keys)
	return keys, nil
}

type nativeImportNotes struct {
	inactiveDLLs int
}

func readNativeImportGroups(ctx context.Context, root, manager string, notes ...*nativeImportNotes) (map[string]nativeFiles, error) {
	var managerNotes *nativeImportNotes
	if len(notes) != 0 {
		managerNotes = notes[0]
	}
	loader, err := readSessionLoader(ctx, root, manager)
	if err != nil {
		return nil, err
	}
	dir, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	groups := map[string]nativeFiles{"BepInEx": loader}
	var total int64
	entries := 0
	for _, folder := range []string{"plugins", "patchers"} {
		if _, err := dir.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
			continue
		}
		err = fs.WalkDir(dir.FS(), folder, func(name string, d fs.DirEntry, e error) error {
			entries++
			if e != nil || entries > 12000 {
				return errors.New("Incomplete installation inventory")
			}
			if d.IsDir() {
				return nil
			}
			leaf := strings.ToLower(d.Name())
			if managerNotes != nil && nativeInactiveDLL(leaf) {
				managerNotes.inactiveDLLs++
				return nil
			}
			if strings.HasPrefix(leaf, "vortex.deployment.") || leaf == "__folder_managed_by_vortex" || strings.HasSuffix(leaf, ".disabled") {
				return nil
			}
			if !validLocalArchivePath(name) {
				return fmt.Errorf("Unsupported package path %s", name)
			}
			if folder == "patchers" && leaf != "modconfmenu.patcher.dll" {
				return fmt.Errorf("Review custom patcher %s before importing", name)
			}
			switch ext := strings.ToLower(path.Ext(name)); ext {
			case "", ".dll", ".txt", ".cfg", ".json", ".png", ".otf", ".ttf", ".jpg", ".md", ".xml", ".ini", ".wav", ".ogg", ".mp3", ".assetbundle", ".bundle", ".pdb", ".mdb":
			default:
				if ext != ".html" || managerNotes == nil {
					return fmt.Errorf("Review unsupported asset %s before importing", name)
				}
			}
			data, e := sessionSourceFile(ctx, dir, nil, name, (384<<20)-total)
			if e != nil {
				return fmt.Errorf("Cannot import %s: %w", name, e)
			}
			if path.Ext(name) == "" && !strings.HasPrefix(string(data[:min(8, len(data))]), "UnityFS") {
				return fmt.Errorf("Unrecognized asset %s", name)
			}
			total += int64(len(data))
			group := strings.Split(name, "/")[1]
			if folder == "patchers" {
				group = "BepInEx"
			}
			if groups[group] == nil {
				groups[group] = nativeFiles{}
			}
			groups[group][name] = data
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	for label, files := range groups {
		if label == "BepInEx" {
			continue
		}
		hasDLL := false
		for name := range files {
			if strings.HasSuffix(strings.ToLower(name), ".dll") {
				hasDLL = true
			}
		}
		if !hasDLL {
			return nil, fmt.Errorf("Unassigned asset folder %s", label)
		}
	}
	return groups, nil
}

func nativeInactiveDLL(leaf string) bool {
	return strings.HasSuffix(leaf, ".dll.old") || strings.HasSuffix(leaf, ".dll.bak") ||
		strings.HasSuffix(leaf, ".dll.orig") || strings.HasSuffix(leaf, ".dll.disabled")
}

func nativeMaterialize(ctx context.Context, home, configSource, name string, plan []nativePackage, profile nativeProfile, managerSettings ...bool) (nativeProfile, error) {
	var overrides map[string]modManagerConfigCopy
	var keybinds []byte
	var generatedKeybindPath string
	managedConfig := len(managerSettings) != 0 && managerSettings[0]
	if managedConfig {
		dll, controls := modManagerArchitectKeybindPath(plan)
		generatedKeybindPath = controls
		if configSource != "" {
			var err error
			overrides, err = readModManagerConfigs(ctx, configSource)
			if err != nil {
				return profile, err
			}
			if controls != "" {
				keybinds, err = copyModManagerKeybindFile(ctx, configSource, dll, controls)
				if err != nil {
					return profile, err
				}
			}
		}
	}
	base := filepath.Join(home, "profiles")
	if err := os.MkdirAll(base, 0700); err != nil {
		return profile, err
	}
	stage, err := os.MkdirTemp(home, "build-")
	if err != nil {
		return profile, err
	}
	defer os.RemoveAll(stage)
	root := filepath.Join(stage, "BepInEx")
	if err = os.Mkdir(root, 0700); err != nil {
		return profile, err
	}
	d, err := os.OpenRoot(root)
	if err != nil {
		return profile, err
	}
	defer d.Close()
	paths := map[string]string{}
	dlls := map[string]string{}
	total := 0
	for _, pkg := range plan {
		if err = ctx.Err(); err != nil {
			return profile, err
		}
		files, e := nativeVerify(filepath.Join(home, "packages", pkg.Key), pkg)
		if e != nil {
			return profile, e
		}
		for member, data := range files {
			lower := strings.ToLower(member)
			if _, overridden := overrides[lower]; overridden || member == generatedKeybindPath {
				continue
			}
			digest := syncDigest(data)
			if paths[lower] == digest {
				continue
			}
			if paths[lower] != "" {
				return profile, fmt.Errorf("Two packages provide different files at %s", member)
			}
			if strings.HasPrefix(lower, "plugins/") && strings.HasSuffix(lower, ".dll") {
				id := modpackID(path.Base(lower))
				if dlls[id] == digest {
					continue
				}
				if dlls[id] != "" {
					return profile, fmt.Errorf("Different DLL versions for %s", id)
				}
				dlls[id] = digest
			}
			total += len(data)
			if total > 512<<20 {
				return profile, errors.New("Profile exceeds 512 MiB")
			}
			if err = nativeWrite(d, member, data); err != nil {
				return profile, err
			}
			paths[lower] = digest
		}
		profile.Keys = append(profile.Keys, pkg.Key)
	}
	if err = d.MkdirAll("config", 0700); err != nil {
		return profile, err
	}
	if managedConfig {
		for _, cfg := range overrides {
			if err := nativeWrite(d, cfg.path, cfg.data); err != nil {
				return profile, err
			}
		}
		if keybinds != nil {
			if err := nativeWrite(d, generatedKeybindPath, keybinds); err != nil {
				return profile, err
			}
		}
	} else if configSource != "" {
		src, e := os.OpenRoot(configSource)
		if e != nil {
			return profile, e
		}
		defer src.Close()
		configs, e := fs.ReadDir(src.FS(), "config")
		if e != nil && !errors.Is(e, fs.ErrNotExist) {
			return profile, e
		}
		for _, item := range configs {
			if item.IsDir() || !strings.EqualFold(path.Ext(item.Name()), ".cfg") {
				continue
			}
			leaf := "config/" + item.Name()
			data, e := sessionSourceFile(ctx, src, nil, leaf, 2<<20)
			if e != nil {
				return profile, fmt.Errorf("Cannot copy %s", leaf)
			}
			if e = nativeWrite(d, leaf, data); e != nil {
				return profile, e
			}
		}
	}
	d.Close()
	if err = verifySteamPreloader(root); err != nil {
		return profile, err
	}
	inv, e := scanModpack(root, nil)
	if e != nil || inv.incomplete || len(inv.warnings) > 0 || len(inv.files) != len(dlls) {
		return profile, errors.New("The staged inventory is incomplete")
	}
	for id, h := range dlls {
		if h != inv.files[id].digest {
			return profile, fmt.Errorf("Verification failed for %s", id)
		}
	}
	bundle, e := checkCompiledBridge()
	if e != nil || inv.files[modpackID(bridgeDLL)].digest != bundle.DLLSHA || inv.files["modconfmenu"].digest == "" {
		return profile, errors.New("Choose the matching PlayerSync bridge and ModConfMenu")
	}
	profile.Name = name
	raw, _ := json.Marshal(profile)
	if err = os.WriteFile(filepath.Join(stage, "profile.json"), raw, 0600); err != nil {
		return profile, err
	}
	id, err := newPackProfileID()
	if err != nil {
		return profile, err
	}
	dst := filepath.Join(base, id)
	if err = publishNative(stage, dst); err != nil {
		return profile, err
	}
	profile.Root = filepath.Join(dst, "BepInEx")
	return profile, nil
}

func (a *App) nativeDeploy(ctx context.Context, source, name string, keys []string, meta ...nativeProfile) (nativeProfile, error) {
	home := filepath.Join(a.dir, "Managed")
	var p nativeProfile
	c, err := nativeList(home)
	if err != nil {
		return p, err
	}
	if len(meta) > 0 {
		c.Packages = slices.DeleteFunc(c.Packages, func(p nativePackage) bool { return !slices.Contains(keys, p.Key) })
		p = meta[0]
	}
	plan, err := resolveNative(c, keys)
	if err != nil {
		return p, err
	}
	lib, rev, err := loadPackLibrary(a.dir)
	if err != nil {
		return p, err
	}
	p, err = nativeMaterialize(ctx, home, source, name, plan, p)
	if err != nil {
		return p, err
	}
	items, warnings, err := inventoryPackItems(p.Root)
	if err != nil || len(warnings) > 0 {
		return p, errors.New("Unable to verify managed profile")
	}
	for i := range items {
		items[i].Role = capturedPackRole(items[i])
		if items[i].ID == modpackID(bridgeDLL) {
			items[i].Version = DesktopVersion
		}
	}
	if err = saveNamedPackProfile(&lib, packProfileForm{Name: name, Items: items}); err != nil {
		return p, err
	}
	lib.Activations[p.Root] = packActivation{Active: &lib.Profiles[len(lib.Profiles)-1]}
	_, err = savePackLibrary(a.dir, rev, lib)
	return p, err
}

// An isolated profile redirects only the preloader. Steam and the native
// Doorstop installation must still pass the normal game validation.
func isNativeProfile(root string) bool {
	config, err := os.UserConfigDir()
	if err != nil {
		return false
	}
	base := filepath.Join(config, "PlanetCrafterPlayerSync", "Managed", "profiles")
	dir := filepath.Dir(root)
	if filepath.Base(root) != "BepInEx" || !packProfileIDPattern.MatchString(filepath.Base(dir)) || filepath.Clean(filepath.Dir(dir)) != base {
		return false
	}
	clean, err := filepath.EvalSymlinks(root)
	if err != nil || !strings.EqualFold(clean, root) {
		return false
	}
	info, err := os.Lstat(filepath.Join(dir, "profile.json"))
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}
