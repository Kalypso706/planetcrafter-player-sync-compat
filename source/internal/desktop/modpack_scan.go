package desktop

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"sort"
	"strings"
)

type modpackLocal struct {
	path    string
	digest  string
	copies  int    // Physical count. Write operations must still require a unique destination.
	aliases string // NUL-separated verified alternate paths; comparable for launch rechecks.
}

func (f modpackLocal) verifiedRead() bool {
	return f.digest != "" && (f.copies == 1 || f.aliases != "")
}

type modpackInventory struct {
	files         map[string]modpackLocal
	warnings      []string
	incomplete    bool
	manifestLinks int
}

func generateModpack(root string) (string, modpackPlan, error) {
	local, err := scanModpack(root, nil)
	plan := modpackPlan{Entries: []modpackEntry{}, Warnings: local.warnings}
	if err != nil {
		return "", plan, err
	}
	records := make([]modpackRecord, 0, len(local.files))
	for _, id := range sortedModpackIDs(local.files) {
		file := local.files[id]
		if file.digest == "" {
			continue
		}
		var version string
		if release, ok := findModpackRelease(id, file.digest); ok {
			version = release.version
		}
		row := modpackRecord{ID: id, Version: version, SHA256: file.digest}
		records = append(records, row)
		plan.Entries = append(plan.Entries, modpackEntry{
			ID: id, Version: version, SHA256: file.digest,
			Status: "installed", InstalledSHA256: file.digest, Source: "manual",
		})
	}
	if len(records) == 0 {
		return "", plan, errors.New("there are no verified portable DLLs to share in the selected profile")
	}
	code, err := encodeModpackCode(records)
	return code, plan, err
}

func findModpackRelease(id, digest string) (modpackRelease, bool) {
	for _, release := range modpackReleases {
		if digest == release.sha256 && id == modpackID(release.dll) {
			return release, true
		}
	}
	return modpackRelease{}, false
}

func compareModpack(root, code string) (modpackPlan, error) {
	expected, err := decodeModpackCode(code)
	if err != nil {
		return modpackPlan{}, err
	}
	required := make(map[string]bool, len(expected))
	for _, record := range expected {
		required[record.ID] = true
	}
	local, err := scanModpack(root, required)
	if err != nil {
		return modpackPlan{}, err
	}
	plan := modpackPlan{Entries: make([]modpackEntry, 0, len(expected)), Warnings: local.warnings}
	for _, record := range expected {
		file := local.files[record.ID]
		status := "mismatch"
		switch {
		case local.incomplete || (file.copies > 0 && file.digest == ""):
			status = "ambiguous"
		case file.copies == 0:
			status = "missing"
		case file.digest == record.SHA256:
			status = "installed"
		}
		plan.Entries = append(plan.Entries, modpackEntry{
			ID: record.ID, Version: record.Version, SHA256: record.SHA256,
			Status: status, InstalledSHA256: file.digest, Source: "manual",
		})
	}
	return plan, nil
}

func scanModpack(rootPath string, required map[string]bool) (modpackInventory, error) {
	return scanModpackWithLinks(rootPath, required, true)
}

func scanModpackWithLinks(rootPath string, required map[string]bool, allowVortex bool) (modpackInventory, error) {
	result := modpackInventory{files: make(map[string]modpackLocal), warnings: []string{}}
	if rootPath == "" {
		return result, errors.New("select a BepInEx installation before using a modpack code")
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil || verifyDirectory(root, "plugins", false) != nil {
		if root != nil {
			root.Close()
		}
		return result, errors.New("the selected BepInEx plugins folder could not be opened")
	}
	defer root.Close()

	var links *vortexLinkInventory
	if allowVortex {
		links = currentVortexLinks(root)
		defer links.close()
	}

	paths := make(map[string][]string)
	var objects, invalid, folders int
	err = fs.WalkDir(root.FS(), "plugins", func(path string, entry fs.DirEntry, walkErr error) error {
		objects++
		if objects > 12000 {
			return errors.New("the modpack scan exceeds its file count limit")
		}
		if walkErr != nil {
			folders++
			return nil
		}
		if entry.IsDir() {
			info, err := entry.Info()
			if err != nil || bridgeReparse(info) {
				folders++
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(strings.ToLower(entry.Name()), ".dll") {
			if entry.Type()&fs.ModeSymlink != 0 {
				if link, err := entry.Info(); err == nil && links.knownLeaf(path, link) {
					return nil
				}
				info, err := root.Stat(path)
				if err != nil || info.IsDir() {
					folders++
				}
			}
			return nil
		}
		id := modpackID(entry.Name())
		if id == "" {
			invalid++
			return nil
		}
		if required == nil || required[id] {
			candidate := result.files[id]
			paths[id] = append(paths[id], path)
			candidate.path = path
			candidate.copies++
			result.files[id] = candidate
		}
		return nil
	})
	if err != nil {
		return result, err
	}

	var unreadable int
	var total int64
	const byteLimit = 256 << 20
	for _, id := range sortedModpackIDs(result.files) {
		candidate := result.files[id]
		names := paths[id]
		// Prefer a packaged DLL over a loose root copy. WalkDir orders ties.
		if len(names) > 1 {
			sort.SliceStable(names, func(i, j int) bool { return strings.Count(names[i], "/") > strings.Count(names[j], "/") })
		}
		candidate.path = names[0]
		valid := true
		for _, name := range names {
			info, statErr := root.Lstat(name)
			var digest string
			var size int64
			var readErr error
			switch {
			case statErr != nil:
				readErr = statErr
			case links != nil && vortexFileSymlink(info):
				digest, size, readErr = linkedVortexDigest(links, name, min(addonDLLLimit, byteLimit-total))
				if readErr == nil && links.deployment != nil {
					result.manifestLinks++
				}
			case !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > addonDLLLimit:
				readErr = errors.New("invalid DLL")
			default:
				size = info.Size()
				if size > byteLimit-total {
					return result, errors.New("the modpack scan exceeds its total DLL size limit")
				}
				digest, readErr = modpackFileDigest(root, name, info)
			}
			total += size
			if readErr != nil || digest == "" {
				unreadable++
				valid = false
				break
			}
			if candidate.digest != "" && digest != candidate.digest {
				result.warnings = append(result.warnings, fmt.Sprintf("Conflicting copies of %s.dll. Choose one version in your mod manager and redeploy.", id))
				valid = false
				break
			}
			candidate.digest = digest
		}
		if valid {
			candidate.aliases = strings.Join(names[1:], "\x00")
			result.files[id] = candidate
		}
	}
	result.incomplete = folders > 0
	warnings := []struct {
		count   int
		message string
	}{
		{folders, "Plugin locations skipped because they were linked or unreadable"},
		{invalid, "DLLs skipped because their names could not be represented as portable IDs"},
		{unreadable, "DLLs skipped because their contents could not be verified"},
	}
	for _, warning := range warnings {
		if warning.count > 0 {
			result.warnings = append(result.warnings, fmt.Sprintf("%s (%d).", warning.message, warning.count))
		}
	}
	return result, nil
}

func linkedVortexDigest(links *vortexLinkInventory, path string, ceiling int64) (string, int64, error) {
	hash := sha256.New()
	size, err := links.read(path, ceiling, func(f io.Reader, size int64) error {
		n, err := io.Copy(hash, io.LimitReader(f, size+1))
		if err != nil || n != size || size == 0 {
			return errVortexLink
		}
		return nil
	})
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(hash.Sum(nil)), size, nil
}

func sortedModpackIDs(files map[string]modpackLocal) []string {
	ids := make([]string, 0, len(files))
	for id := range files {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

func modpackFileDigest(root *os.Root, path string, expected fs.FileInfo) (string, error) {
	f, err := setupOpenDLL(root, path, expected)
	if err != nil {
		return "", err
	}
	defer f.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(f, expected.Size()+1))
	if err != nil || n != expected.Size() {
		return "", errors.New("the deployed DLL changed during verification")
	}
	current, err := root.Stat(path)
	if err != nil || !os.SameFile(expected, current) || current.Size() != expected.Size() ||
		!current.ModTime().Equal(expected.ModTime()) {
		return "", errors.New("the deployed DLL changed during verification")
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
