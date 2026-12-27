package desktop

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"strings"
)

// Vortex records bind each deployed leaf to a specific staging package.
// Group only the selected package’s runtime members. The package folder
// name, the staging root, and contents never enter a host offer.
func vortexSessionPackage(ctx context.Context, links *vortexLinkInventory, selected map[string]modpackLocal, id, dll, digest string, requireFull bool) (map[string]sessionFile, map[string][]byte, error) {
	if links == nil {
		return nil, nil, nil
	}
	source := links.files[steamPathKey(filepath.FromSlash(dll))]
	owner, _, ok := strings.Cut(filepath.ToSlash(source), "/")
	if !ok {
		return nil, nil, nil
	}
	dir := path.Dir(dll)
	members := make(map[string]string)
	unknown := false
	dllCount := 0
	unsupported := false
	for key, entry := range links.files {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		packageName, _, _ := strings.Cut(filepath.ToSlash(entry), "/")
		target := links.paths[key]
		if steamPathKey(packageName) != steamPathKey(owner) || !strings.HasPrefix(target, "plugins/") {
			continue
		}
		// Vortex directory markers and disabled plugin DLLs have no active
		// payload and aren’t promoted into a temporary runtime.
		base := strings.ToLower(path.Base(target))
		if base == "__folder_managed_by_vortex" || strings.HasSuffix(base, ".dll.disabled") {
			continue
		}
		if modpackID(base) != "" {
			dllCount++
			if steamPathKey(target) != steamPathKey(dll) {
				continue
			}
		}
		if !requireFull && vortexReviewedSiblingMember(links, selected, owner, id, target) {
			// The exact selected sibling's collector verifies and emits
			// this asset. Do not claim it again under the auxiliary DLL.
			continue
		}
		if !strings.HasPrefix(steamPathKey(target), steamPathKey(dir+"/")) {
			unknown, unsupported = true, true
			continue
		}
		member := target[len(dir)+1:]
		if modpackID(base) == "" && !reviewedVortexSessionMember(id, member, digest) {
			unknown = true
		}
		members[member] = target
	}
	if !requireFull && !unknown {
		return nil, nil, nil
	}
	if unsupported || dllCount != 1 || !validLocalInstallID(id) || len(members) > sessionMaxFiles {
		return nil, nil, errors.New("the active Vortex package has unsupported or ambiguous runtime members")
	}
	paths := make(map[string]localMemberPath, len(members))
	for member := range members {
		dest := sessionPackageDir + id + "/" + member
		if !sessionManifestPath(dest) || !recordLocalMemberPath(paths, member, false) ||
			!reviewedVortexSessionMember(id, member, digest) && !vortexIndependentAsset(member) {
			return nil, nil, errors.New("the active Vortex package has a member without a supported verification route")
		}
	}
	entries := make(map[string]sessionFile, len(members))
	payload := make(map[string][]byte, len(members))
	var total int64
	for member, target := range members {
		dest := sessionPackageDir + id + "/" + member
		data, err := readVortexSessionPackageLeaf(ctx, links, target, min(sessionAssetLimit(dest), maxLocalZIPExpanded-total))
		if err != nil {
			return nil, nil, fmt.Errorf("could not verify an active file of the Vortex package for %s. %w", id, sessionManifestReadError(err))
		}
		file := sessionFileRecord(dest, data)
		if !file.matches(data) || modpackID(path.Base(member)) == id && file.SHA256 != digest {
			return nil, nil, errVortexLink
		}
		total += file.Size
		entries[dest], payload[file.SHA256] = file, data
	}
	return entries, payload, nil
}

func reviewedVortexSessionMember(id, member, digest string) bool {
	if modpackID(path.Base(member)) == id {
		return true
	}
	if id == "modconfmenu" {
		return sessionMenuSidecar(member)
	}
	asset := sessionPluginAssetForPath(sessionHostDir + member)
	return asset != nil && asset.pluginID == id && asset.matchesOwner(digest)
}

func readVortexSessionPackageLeaf(ctx context.Context, links *vortexLinkInventory, target string, limit int64) ([]byte, error) {
	var data []byte
	_, err := links.readLeaf(target, limit, true, func(r io.Reader, size int64) error {
		if size <= 0 {
			return errVortexLink
		}
		var err error
		data, err = io.ReadAll(io.LimitReader(r, size+1))
		if err != nil || int64(len(data)) != size {
			return errVortexLink
		}
		return ctx.Err()
	})
	return data, err
}

func vortexReviewedSiblingMember(links *vortexLinkInventory, selected map[string]modpackLocal, owner, currentID, target string) bool {
	for id, candidate := range selected {
		if id == currentID || candidate.copies != 1 || !modpackSHA256Pattern.MatchString(candidate.digest) {
			continue
		}
		if id == "modconfmenu" && !sessionMenuPublishedV5(candidate.digest) && candidate.digest != sessionMenuLocalSHA {
			continue
		}
		source := links.files[steamPathKey(filepath.FromSlash(candidate.path))]
		siblingOwner, _, ok := strings.Cut(filepath.ToSlash(source), "/")
		if !ok || steamPathKey(siblingOwner) != steamPathKey(owner) {
			continue
		}
		prefix := path.Dir(candidate.path) + "/"
		if strings.HasPrefix(steamPathKey(target), steamPathKey(prefix)) &&
			reviewedVortexSessionMember(id, target[len(prefix):], candidate.digest) {
			return true
		}
	}
	return false
}

// These names may appear in the manifest only when the corresponding
// verified file was deployed with the plugin. Arbitrary configs, scripts,
// credentials, and binaries cannot opt into the generic Vortex path.
func vortexIndependentAsset(member string) bool {
	if sessionPluginAssetForPath(sessionHostDir+member) != nil || sessionPluginAssetForPath(sessionMenuDir+member) != nil {
		// A reviewed path stays bound to its exact owning build.
		return false
	}
	switch strings.ToLower(path.Ext(member)) {
	case "", ".asset", ".assetbundle", ".bmp", ".bundle", ".dds", ".gif",
		".jpeg", ".jpg", ".otf", ".png", ".ttf", ".unity3d", ".webp":
		return true
	case ".cfg":
		return strings.HasPrefix(member, "translation/")
	}
	return false
}
