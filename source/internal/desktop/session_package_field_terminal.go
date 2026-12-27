package desktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

const (
	sessionFieldTerminal = "fieldterminal"
	sessionWarningSounds = "warningsounds"
)

func localSessionPackageName(id string) string {
	switch id {
	case sessionFieldTerminal:
		return "Field Terminal"
	case sessionWarningSounds:
		return "Warning Sounds"
	default:
		return ""
	}
}

func warningSoundMember(member string) string {
	name := strings.ToLower(member)
	name = strings.TrimPrefix(name, "warningsounds/")
	switch name {
	case "hunger_critical.wav", "hunger_warning.wav", "oxygen_critical.wav",
		"oxygen_warning.wav", "thirst_critical.wav", "thirst_warning.wav":
		return name
	default:
		return ""
	}
}

// Keep the original relative paths of the support files. Each player
// independently verifies the package against their own deployment.
func readLocalSessionSidecarPackage(ctx context.Context, root *os.Root, links *vortexLinkInventory, selected map[string]modpackLocal, packageID string) (map[string]sessionFile, map[string][]byte, error) {
	name := localSessionPackageName(packageID)
	if name == "" {
		return nil, nil, errors.New("the local session package is unsupported")
	}
	main := selected[packageID]
	dir := path.Dir(main.path)
	source := ""
	if links != nil {
		source = links.files[steamPathKey(filepath.FromSlash(main.path))]
	}
	if main.copies != 1 || (source == "" && dir == "plugins") ||
		(dir != "plugins" && !strings.HasPrefix(dir, "plugins/")) {
		return nil, nil, fmt.Errorf("%s needs one verified Vortex package or a dedicated plugin folder", name)
	}
	var members []string
	var err error
	switch {
	case source != "":
		members, err = vortexSessionPackageMembers(ctx, links, source, dir)
	default:
		members, err = localSessionPackageMembers(ctx, root, dir)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("the %s package could not be inventoried. %w", name, sessionManifestReadError(err))
	}
	slices.Sort(members)
	entries := make(map[string]sessionFile, len(members))
	payloads := make(map[string][]byte, len(members))
	layout := make(map[string]localMemberPath, len(members))
	dlls := make(map[string]bool)
	warnings := make(map[string]bool)
	var total int64
	var bundle bool
	for _, member := range members {
		prefix := dir + "/"
		if !strings.HasPrefix(steamPathKey(member), steamPathKey(prefix)) {
			return nil, nil, fmt.Errorf("a %s file is outside its plugin folder", name)
		}
		relative := member[len(prefix):]
		destination := sessionPackageDir + packageID + "/" + relative
		id := modpackID(path.Base(relative))
		metadata := localManifestAsset(relative)
		var reviewedAsset bool
		switch packageID {
		case sessionFieldTerminal:
			// A saved guest session can contain the radio defaults generated
			// on first launch. Keep them local to the verified build.
			if source == "" && destination == fieldRadioFile && main.digest == fieldRadioDLL {
				data, readErr := sessionSourceFile(ctx, root, nil, member, 7956)
				if readErr != nil || syncDigest(data) != fieldRadioDefault {
					return nil, nil, errors.New("Field Terminal radio settings differ from the verified local defaults")
				}
				continue
			}
			metadata = metadata || strings.EqualFold(relative, "Backgrounds/ReadMe.txt")
			reviewedAsset = vortexIndependentAsset(relative)
		case sessionWarningSounds:
			sound := warningSoundMember(relative)
			if sound != "" {
				if warnings[sound] {
					return nil, nil, errors.New("Warning Sounds contains two copies of a warning sound")
				}
				warnings[sound], reviewedAsset = true, true
			}
		}
		if !sessionManifestPath(destination) || !recordLocalMemberPath(layout, relative, false) ||
			(id == "" && !metadata && !reviewedAsset) {
			return nil, nil, fmt.Errorf("%s contains an unsupported package member", name)
		}
		pin := selected[id]
		if id != "" && (dlls[id] || pin.copies != 1 || steamPathKey(pin.path) != steamPathKey(member) ||
			!modpackSHA256Pattern.MatchString(pin.digest)) {
			return nil, nil, fmt.Errorf("%s needs one selected and verified copy of %s", name, id)
		}
		limit := min(sessionAssetLimit(destination), maxLocalZIPExpanded-total)
		var data []byte
		if source != "" {
			data, err = readVortexSessionPackageLeaf(ctx, links, member, limit)
		} else {
			data, err = sessionSourceFile(ctx, root, nil, member, limit)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("a %s package member could not be read. %w", name, sessionManifestReadError(err))
		}
		record := sessionFileRecord(destination, data)
		if !record.matches(data) || (id != "" && pin.digest != record.SHA256) {
			return nil, nil, fmt.Errorf("a %s file changed after its deployment was checked", name)
		}
		if id != "" {
			dlls[id] = true
		} else if !metadata {
			switch strings.ToLower(path.Ext(relative)) {
			case "", ".asset", ".assetbundle", ".bundle", ".unity3d":
				bundle = true
			}
		}
		total += record.Size
		entries[destination], payloads[record.SHA256] = record, data
	}
	if packageID == sessionFieldTerminal && (!dlls[packageID] || !bundle) {
		return nil, nil, errors.New("Field Terminal is missing its main DLL or adjacent asset bundle")
	}
	if packageID == sessionWarningSounds && (!dlls[packageID] || len(warnings) != 6) {
		return nil, nil, errors.New("Warning Sounds is missing its main DLL or one of the six warning sounds")
	}
	return entries, payloads, nil
}

func vortexSessionPackageMembers(ctx context.Context, links *vortexLinkInventory, source, dir string) ([]string, error) {
	owner, _, ok := strings.Cut(filepath.ToSlash(source), "/")
	if !ok {
		return nil, errVortexLink
	}
	var members []string
	for key, staged := range links.files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		packageName, _, _ := strings.Cut(filepath.ToSlash(staged), "/")
		deployed := links.paths[key]
		if steamPathKey(packageName) != steamPathKey(owner) || !strings.HasPrefix(steamPathKey(deployed), steamPathKey("plugins/")) {
			continue
		}
		if sessionPackageDeploymentMarker(deployed) {
			continue
		}
		if !strings.HasPrefix(steamPathKey(deployed), steamPathKey(dir+"/")) || len(members) == sessionMaxFiles {
			return nil, errors.New("the Vortex package extends outside its plugin folder or exceeds the file limit")
		}
		members = append(members, deployed)
	}
	return members, nil
}

func localSessionPackageMembers(ctx context.Context, root *os.Root, dir string) ([]string, error) {
	if err := verifySessionFolders(root, dir); err != nil {
		return nil, err
	}
	var members []string
	var count int
	err := fs.WalkDir(root.FS(), dir, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		count++
		if count > 2*sessionMaxFiles || len(name) > 512 {
			return errors.New("the local package folder exceeds the session inventory limit")
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if bridgeReparse(info) || (!info.IsDir() && !info.Mode().IsRegular()) {
			return errors.New("the local package folder contains an unverified file or directory")
		}
		if !info.IsDir() && !sessionPackageDeploymentMarker(name) {
			if len(members) == sessionMaxFiles {
				return errors.New("the local package folder exceeds the session file limit")
			}
			members = append(members, name)
		}
		return nil
	})
	return members, err
}

func sessionPackageDeploymentMarker(name string) bool {
	base := strings.ToLower(path.Base(name))
	return base == "__folder_managed_by_vortex" || strings.HasSuffix(base, ".dll.disabled")
}
