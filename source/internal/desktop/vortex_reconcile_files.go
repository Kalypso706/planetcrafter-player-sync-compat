package desktop

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"planetcrafter-player-sync/internal/assembly"
)

type vortexReconcileFile struct {
	member string
	data   []byte
	anchor bool
}

type vortexReconciledFiles struct {
	groups           map[string]nativeFiles
	recovered        []string
	archiveMatches   int
	archiveUnchecked int
	overlaps         int
}

type vortexReconcilePackage struct {
	stage     *os.Root
	members   map[string]string
	digests   map[string]string
	recovered []vortexReconcileFile
}

type vortexReconcilePlacement struct {
	owner, digest string
}

type vortexReconcileArchive struct {
	packageID, archiveID string
}

func reconcileVortexFiles(ctx context.Context, root string, source templateSource, game vortexGameProfiles,
	archiveIDs map[string]vortexReconcileArchive, downloads *os.Root) (vortexReconciledFiles, error) {
	out := vortexReconciledFiles{groups: make(map[string]nativeFiles)}
	staging, err := openVortexAbsoluteDirectory(game.StagingPath)
	if err != nil {
		return out, errors.New("The Vortex staging folder is unavailable or redirected.")
	}
	defer staging.Close()
	packages := make(map[string]*vortexReconcilePackage, len(source.Mods))
	for _, mod := range source.Mods {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		key := strings.ToLower(mod.Folder)
		if !vortexRelative(mod.Folder) || strings.ContainsAny(mod.Folder, "/\\:") || packages[key] != nil {
			return out, errors.New("The Vortex profile has ambiguous staging folders.")
		}
		folder, err := openVortexDirectories(staging, mod.Folder)
		if err != nil {
			return out, errors.New("An enabled Vortex staging folder is missing or redirected.")
		}
		defer folder.Close()
		packages[key] = &vortexReconcilePackage{stage: folder, members: make(map[string]string), digests: make(map[string]string)}
	}
	var total int64
	var files int
	placements := make(map[string]vortexReconcilePlacement)
	output := make(map[string]bool)
	pluginNames := make(map[string]bool)
	add := func(owner, dest string, data []byte) error {
		key := strings.ToLower(dest)
		if !validLocalArchivePath(dest) || output[key] || strings.HasSuffix(key, ".disabled") {
			return errors.New("The isolated Vortex profile has an unsupported or conflicting file destination.")
		}
		if strings.HasPrefix(key, "plugins/") && strings.HasSuffix(key, ".dll") {
			id := modpackID(path.Base(dest))
			if id == "" || pluginNames[id] {
				return errors.New("The selected Vortex packages contain conflicting plugin filenames.")
			}
			pluginNames[id] = true
		}
		output[key] = true
		if out.groups[owner] == nil {
			out.groups[owner] = nativeFiles{}
		}
		out.groups[owner][dest] = data
		return nil
	}
	for _, base := range []string{game.Path, root, filepath.Join(root, "plugins"), filepath.Join(root, "patchers")} {
		dir, err := openVortexAbsoluteDirectory(base)
		if errors.Is(err, os.ErrNotExist) && filepath.Base(base) == "patchers" {
			continue
		}
		if err != nil {
			// The patcher directory is optional. Reject redirects when present.
			info, statErr := os.Lstat(base)
			if filepath.Base(base) == "patchers" && info == nil && errors.Is(statErr, os.ErrNotExist) {
				continue
			}
			return out, errors.New("The Vortex deployment path is unavailable or redirected.")
		}
		defer dir.Close()
		names, err := vortexManifestNames(dir)
		if err != nil {
			return out, err
		}
		for _, name := range names {
			before, err := dir.Lstat(name)
			if err != nil || !before.Mode().IsRegular() || bridgeReparse(before) {
				return out, errVortexLink
			}
			manifest, err := readVortexDeployment(dir, name)
			if err != nil || manifest.GameID != game.GameID || manifest.Instance != game.Instance ||
				!sameVortexDirectory(manifest.StagingPath, game.StagingPath) || manifest.DeploymentMethod != "hardlink_activator" {
				return out, errors.New("A Vortex deployment record does not match the selected hardlink installation.")
			}
			for _, member := range manifest.Files {
				files++
				if files > vortexStagedObjectLimit {
					return out, errors.New("The Vortex deployment inventory exceeds its file limit.")
				}
				if err := ctx.Err(); err != nil {
					return out, err
				}
				owner := strings.ToLower(member.Source)
				pkg := packages[owner]
				if pkg == nil {
					continue
				}
				if !vortexRelative(member.Source) || strings.ContainsAny(member.Source, "/\\:") ||
					!vortexRelative(member.RelPath) || member.Target != "" && !vortexRelative(member.Target) {
					return out, errVortexLink
				}
				from := filepath.ToSlash(filepath.FromSlash(member.RelPath))
				rel := filepath.ToSlash(filepath.Join(member.Target, member.RelPath))
				if !vortexRelative(rel) {
					return out, errVortexLink
				}
				deployedPath := filepath.Join(base, filepath.FromSlash(rel))
				placement := strings.ToLower(filepath.Clean(deployedPath))
				fromKey := strings.ToLower(from)
				if _, placed := placements[placement]; placed || pkg.members[fromKey] != "" {
					return out, errors.New("The selected Vortex packages share an ambiguous deployment location.")
				}
				data, err := verifyVortexReconcileMember(ctx, pkg.stage, dir, from, rel, min(addonDLLLimit, (384<<20)-total))
				if err != nil {
					return out, errors.New("An enabled Vortex package file no longer matches its staged hardlink and digest.")
				}
				total += int64(len(data))
				digest := setupDigest(data)
				placements[placement] = vortexReconcilePlacement{owner, digest}
				pkg.members[fromKey] = digest
				if strings.EqualFold(path.Ext(from), ".dll") {
					leaf := strings.ToLower(path.Base(from))
					if pkg.digests[leaf] != "" {
						return out, errors.New("An enabled package has multiple staged DLLs with the same filename.")
					}
					pkg.digests[leaf] = digest
				}
				target, err := filepath.Rel(root, deployedPath)
				if err != nil {
					return out, errVortexLink
				}
				target = filepath.ToSlash(target)
				folded := strings.ToLower(target)
				switch {
				case strings.HasSuffix(folded, ".disabled"), len(data) == 0 && !strings.HasSuffix(folded, ".dll"):
					continue
				case strings.HasPrefix(folded, "plugins/"),
					strings.HasPrefix(folded, "core/") && vortexCoreLoaderLeaf(steamPathKey(filepath.FromSlash(target))),
					vortexMenuPatcherLeaf(steamPathKey(filepath.FromSlash(target))):
					if strings.HasSuffix(folded, ".dll") && !managedLocalDLL(data) {
						return out, errors.New("A selected Vortex package includes a non-managed DLL in a plugin, core, or patcher location.")
					}
					if err := add(owner, target, data); err != nil {
						return out, err
					}
				case base == game.Path && strings.HasPrefix(strings.ToLower(rel), owner+"/") && strings.HasPrefix(folded, "../"):
					candidate := vortexReconcileFile{member: "plugins/" + rel, data: data}
					if strings.EqualFold(path.Ext(from), ".dll") && managedLocalDLL(data) {
						candidate.anchor, err = assembly.Inspect(data)
						if err != nil {
							return out, errors.New("Player Sync could not establish the type of a Vortex DLL outside BepInEx.")
						}
					}
					pkg.recovered = append(pkg.recovered, candidate)
				}
			}
			after, err := dir.Lstat(name)
			if err != nil || bridgeReparse(after) || !sameVortexFile(before, after) {
				return out, errors.New("The Vortex manifest changed while Player Sync read it.")
			}
		}
	}
	gameDir, err := openVortexAbsoluteDirectory(game.Path)
	if err != nil {
		return out, err
	}
	defer gameDir.Close()
	budget := vortexStagedBudget{}
	for owner, pkg := range packages {
		if err := walkVortexStagedPackage(ctx, pkg.stage, "", &budget, 0, func(dir *os.Root, name, relative string) error {
			key := strings.ToLower(relative)
			if !strings.EqualFold(path.Ext(relative), ".dll") || pkg.members[key] != "" {
				return nil
			}
			// Vortex can deploy an identical overlapping file from one selected
			// package. Verify the other copy against that exact target and bytes
			// before counting it in the package's archive proof.
			target := strings.ToLower(filepath.Join(game.Path, filepath.FromSlash(relative)))
			placed := placements[target]
			if placed.digest == "" || placed.owner == owner {
				return errors.New("An enabled Vortex package contains a staged DLL absent from its deployment records.")
			}
			staged, err := sessionSourceFile(ctx, dir, nil, name, min(addonDLLLimit, (384<<20)-total))
			if err != nil || setupDigest(staged) != placed.digest {
				return errors.New("Overlapping enabled Vortex packages contain different staged DLL bytes.")
			}
			total += int64(len(staged))
			deployed, err := sessionSourceFile(ctx, gameDir, nil, relative, int64(len(staged)))
			if err != nil || setupDigest(deployed) != placed.digest {
				return errors.New("The matching Vortex deployment changed during duplicate verification.")
			}
			leaf := strings.ToLower(path.Base(relative))
			if pkg.digests[leaf] != "" {
				return errors.New("An enabled package has multiple staged DLLs with the same filename.")
			}
			pkg.digests[leaf], pkg.members[key] = placed.digest, placed.digest
			out.overlaps++
			return nil
		}); err != nil {
			return out, err
		}
		if len(pkg.members) == 0 {
			return out, errors.New("An enabled package has no matching Vortex deployment records.")
		}
		if archiveIDs != nil {
			matched, err := verifyVortexReconcileArchives(ctx, downloads, archiveIDs[owner], pkg.digests)
			if err != nil {
				return out, err
			}
			if matched {
				out.archiveMatches++
			} else {
				out.archiveUnchecked++
			}
		}
		anchors := make(map[string]bool)
		for _, member := range pkg.recovered {
			if member.anchor {
				anchors[strings.ToLower(path.Dir(member.member))] = true
			}
		}
		for _, member := range pkg.recovered {
			if !member.anchor && (!vortexRecoverableCompanion(member) || !vortexRecoveryOwnsCompanion(anchors, member.member)) {
				continue
			}
			if err := add(owner, member.member, member.data); err != nil {
				return out, err
			}
			if member.anchor {
				out.recovered = append(out.recovered, path.Base(member.member))
			}
		}
	}
	slices.Sort(out.recovered)
	return out, nil
}

func verifyVortexReconcileArchives(ctx context.Context, downloads *os.Root, source vortexReconcileArchive,
	staged map[string]string) (bool, error) {
	matched, err := verifyVortexArchiveDLLs(ctx, downloads, source.packageID, staged)
	if err != nil || source.archiveID == "" || strings.EqualFold(source.packageID, source.archiveID) {
		return matched, err
	}
	additional, err := verifyVortexArchiveDLLs(ctx, downloads, source.archiveID, staged)
	return matched || additional, err
}

func verifyVortexReconcileMember(ctx context.Context, stage, deployed *os.Root, from, to string, limit int64) ([]byte, error) {
	if verifySessionFolders(stage, path.Dir(from)) != nil || verifySessionFolders(deployed, path.Dir(to)) != nil {
		return nil, errVortexLink
	}
	left, leftErr := stage.Lstat(from)
	right, rightErr := deployed.Lstat(to)
	if leftErr != nil || rightErr != nil || !vortexReconcileSameMember(left, right) {
		return nil, errVortexLink
	}
	var data []byte
	if left.Size() != 0 {
		var err error
		data, err = sessionSourceFile(ctx, stage, nil, from, limit)
		if err != nil {
			return nil, err
		}
	}
	observed, err := modpackFileDigest(deployed, to, right)
	if err != nil || observed != setupDigest(data) {
		return nil, errVortexLink
	}
	newLeft, leftErr := stage.Lstat(from)
	newRight, rightErr := deployed.Lstat(to)
	if leftErr != nil || rightErr != nil || !vortexReconcileSameMember(left, newLeft) || !vortexReconcileSameMember(right, newRight) {
		return nil, errVortexLink
	}
	return data, ctx.Err()
}

func vortexReconcileSameMember(a, b fs.FileInfo) bool {
	return a.Mode().IsRegular() && b.Mode().IsRegular() && !bridgeReparse(a) && !bridgeReparse(b) && sameVortexFile(a, b)
}

func vortexRecoverableCompanion(member vortexReconcileFile) bool {
	switch strings.ToLower(path.Ext(member.member)) {
	case ".dll":
		plugin, err := assembly.Inspect(member.data)
		return err == nil && !plugin
	case ".cfg", ".ini", ".json", ".xml", ".png", ".jpg", ".jpeg", ".otf", ".ttf", ".wav", ".ogg", ".mp3", ".assetbundle", ".bundle":
		return true
	}
	return false
}

func vortexRecoveryOwnsCompanion(anchors map[string]bool, member string) bool {
	for dir := strings.ToLower(path.Dir(member)); dir != "." && dir != "plugins"; dir = path.Dir(dir) {
		if anchors[dir] {
			return true
		}
	}
	return false
}
