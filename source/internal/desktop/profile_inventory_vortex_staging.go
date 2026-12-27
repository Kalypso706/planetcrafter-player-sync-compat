package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

const (
	vortexStagedObjectLimit = 12000
	vortexStagedByteLimit   = 256 << 20
)

type vortexStagedBudget struct {
	objects int
	bytes   int64
}

type vortexStagedPackage struct {
	digest, status string
	items          []packItem
	omittedFiles   bool
	unrepresented  bool
}

type vortexStagedFile struct {
	Path   string
	SHA256 string
}

func inspectVortexStagedPackage(ctx context.Context, staging *os.Root, pkg vortexProfileInventoryPackage,
	budget *vortexStagedBudget) vortexStagedPackage {
	result := vortexStagedPackage{status: "unresolved"}
	folder := pkg.InstallationPath
	if !vortexRelative(folder) || strings.ContainsAny(folder, "/\\:") || !validPackText(folder, false) || len(folder) > 255 {
		return result
	}
	before, err := staging.Lstat(folder)
	if errors.Is(err, os.ErrNotExist) {
		result.status = "missing"
		return result
	}
	if err != nil || !before.IsDir() || bridgeReparse(before) {
		return result
	}
	root, err := openVortexDirectories(staging, folder)
	if err != nil {
		return result
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil || !os.SameFile(before, info) {
		return result
	}
	var files []vortexStagedFile
	var items []packItem
	seen := make(map[string]bool)
	omittedFiles, gameplayOutsidePins := false, false
	version := pkg.Version
	if !modpackVersionPattern.MatchString(version) {
		version = ""
	}
	err = walkVortexStagedPackage(ctx, root, "", budget, 0, func(dir *os.Root, name, relative string) error {
		info, err := dir.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) ||
			info.Size() < 0 || info.Size() > addonDLLLimit || info.Size() > vortexStagedByteLimit-budget.bytes {
			return errVortexLink
		}
		budget.bytes += info.Size()
		key := strings.ToLower(relative)
		if seen[key] {
			return errVortexLink
		}
		seen[key] = true
		if info.Size() == 0 || !strings.HasSuffix(key, ".dll") {
			digest, err := modpackFileDigest(dir, name, info)
			after, statErr := dir.Lstat(name)
			if err != nil || statErr != nil || !sameVortexFile(info, after) || bridgeReparse(after) {
				return errVortexLink
			}
			files = append(files, vortexStagedFile{relative, digest})
			// The portable draft represents DLLs. Preserve explicit evidence
			// when a staged package also contains gameplay assets or config.
			if !vortexStagedDocumentation(name) {
				omittedFiles = true
				gameplayOutsidePins = gameplayOutsidePins || !vortexStagedInfrastructure(key)
			}
			return nil
		}
		data, err := sessionSourceFile(ctx, dir, nil, name, info.Size())
		after, statErr := dir.Lstat(name)
		if err != nil || statErr != nil || !sameVortexFile(info, after) || bridgeReparse(after) {
			return errVortexLink
		}
		digest := setupDigest(data)
		files = append(files, vortexStagedFile{relative, digest})
		id := modpackID(name)
		if id == "" || !managedLocalDLL(data) || vortexStagedInfrastructure(key) {
			omittedFiles = true
			gameplayOutsidePins = gameplayOutsidePins || !vortexStagedInfrastructure(key)
			return nil
		}
		item := packItem{ID: id, Version: version, SHA256: digest}
		item.Role = capturedPackRole(item)
		items = append(items, item)
		return nil
	})
	after, statErr := staging.Lstat(folder)
	if err != nil || statErr != nil || !sameVortexFile(before, after) || bridgeReparse(after) || len(files) == 0 {
		return result
	}
	slices.SortFunc(files, func(a, b vortexStagedFile) int { return strings.Compare(a.Path, b.Path) })
	manifest, err := json.Marshal(files)
	if err != nil {
		return result
	}
	return vortexStagedPackage{
		status: "verified", digest: setupDigest(manifest), items: items,
		omittedFiles: omittedFiles, unrepresented: gameplayOutsidePins && len(items) == 0,
	}
}

func vortexStagedInfrastructure(path string) bool {
	path = strings.TrimPrefix(path, "bepinex/")
	if strings.HasPrefix(path, "core/") || strings.HasPrefix(path, "patchers/") {
		return true
	}
	switch path {
	case "winhttp.dll", "doorstop_config.ini", ".doorstop_version", "config/bepinex.cfg":
		return true
	}
	return false
}

func vortexStagedDocumentation(name string) bool {
	name = strings.ToLower(name)
	switch filepath.Ext(name) {
	case ".md", ".txt", ".rtf":
		return strings.HasPrefix(name, "readme") || strings.HasPrefix(name, "license") ||
			strings.HasPrefix(name, "changelog") || strings.HasPrefix(name, "credits")
	}
	return name == "manifest.json" || name == "icon.png" || name == "license" || name == "readme"
}

// Read only directories opened under the selected package's pinned root. ReadDir
// batches enforce the shared scan limit without materializing arbitrary trees.
func walkVortexStagedPackage(ctx context.Context, dir *os.Root, prefix string, budget *vortexStagedBudget, depth int,
	visit func(*os.Root, string, string) error) error {
	if depth > 24 {
		return errVortexLink
	}
	handle, err := dir.Open(".")
	if err != nil {
		return err
	}
	defer handle.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		entries, readErr := handle.ReadDir(64)
		for _, entry := range entries {
			if err := ctx.Err(); err != nil {
				return err
			}
			name := entry.Name()
			relative := filepath.ToSlash(filepath.Join(prefix, name))
			budget.objects++
			if budget.objects > vortexStagedObjectLimit || !vortexRelative(relative) || !validPackText(relative, false) {
				return fmt.Errorf("unsupported Vortex staging tree: %w", errVortexLink)
			}
			before, err := dir.Lstat(name)
			if err != nil || bridgeReparse(before) {
				return errVortexLink
			}
			if !before.IsDir() {
				if err := visit(dir, name, relative); err != nil {
					return err
				}
				continue
			}
			child, err := openVortexDirectories(dir, name)
			if err != nil {
				return err
			}
			info, statErr := child.Stat(".")
			if statErr != nil || !os.SameFile(before, info) {
				child.Close()
				return errVortexLink
			}
			err = walkVortexStagedPackage(ctx, child, relative, budget, depth+1, visit)
			child.Close()
			after, statErr := dir.Lstat(name)
			if err != nil {
				return err
			}
			if statErr != nil || !sameVortexFile(before, after) || bridgeReparse(after) {
				return errVortexLink
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}
