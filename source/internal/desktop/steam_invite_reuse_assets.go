package desktop

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path"
	"strings"
)

// This is only evidence that a different verified deployment is needed. The
// normal file plan must still independently approve every file for staging.
func steamGuestObservedAssetDifference(ctx context.Context, s *guestSession, manifest sessionManifest, locs map[string]modpackLocal) (steamGuestReuseKind, string) {
	root, err := openLocalInstallRoot(s.root)
	if err != nil {
		return steamReuseDeploymentUnverified, ""
	}
	defer root.Close()
	var links *vortexLinkInventory
	if allowVortexRead(s.manager) {
		links = currentVortexLinks(root)
		defer links.close()
	}
	var observed []sessionFile
	var total int64
	kind := steamReuseDeploymentUnverified
	for _, offered := range manifest.Files {
		sources := steamGuestAssetSources(offered, locs)
		if len(sources) == 0 {
			continue
		}
		if ctx.Err() != nil || total >= sessionMaxBytes {
			return steamReuseDeploymentUnverified, ""
		}
		actual := sessionFile{Path: offered.Path}
		for _, source := range sources {
			data, err := sessionSourceFile(ctx, root, links, source, min(sessionMaxBytes-total, sessionFontLimit))
			if err != nil {
				if steamGuestAssetAbsent(root, source) {
					continue
				}
				return steamReuseDeploymentUnverified, ""
			}
			if actual.Size != 0 || offered.Path == sessionMenuPatcher && !managedLocalDLL(data) {
				return steamReuseDeploymentUnverified, ""
			}
			actual = sessionFileRecord(offered.Path, data)
			total += actual.Size
		}
		observed = append(observed, actual)
		if actual != offered && (kind == steamReuseDeploymentUnverified || offered.Path == sessionMenuPatcher) {
			kind = steamReuseAssetDifference
			if offered.Path == sessionMenuPatcher {
				kind = steamReusePluginDifference
			}
		}
	}
	if !kind.differs() {
		return kind, ""
	}
	return kind, sessionFilesDigest(observed)
}

func steamGuestAssetSources(file sessionFile, locs map[string]modpackLocal) []string {
	if !sessionManifestPath(file.Path) {
		return nil
	}
	asset := sessionPluginAssetForPath(file.Path)
	switch {
	case file.Path == sessionMenuPatcher:
		return []string{sessionMenuPatcher, "patchers/Nexus-ModConfMenu/ModConfMenu.Patcher.dll"}
	case asset != nil:
		owner := locs[asset.pluginID]
		if owner.verifiedRead() && asset.matchesOwner(owner.digest) && file.SHA256 == asset.sha && file.Size == asset.size {
			return []string{path.Join(path.Dir(owner.path), asset.leaf)}
		}
	case sessionMenuSidecarPath(file.Path):
		owner := locs["modconfmenu"]
		if owner.verifiedRead() {
			return []string{path.Join(path.Dir(owner.path), strings.TrimPrefix(file.Path, sessionMenuDir))}
		}
	}
	return nil
}

// A link, unreadable parent or failed bounded read is never proof of absence.
func steamGuestAssetAbsent(root *os.Root, name string) bool {
	parts := strings.Split(name, "/")
	var prefix string
	for i, part := range parts {
		prefix = path.Join(prefix, part)
		info, err := root.Lstat(prefix)
		if errors.Is(err, fs.ErrNotExist) {
			return true
		}
		if err != nil || bridgeReparse(info) || i < len(parts)-1 && !info.IsDir() {
			return false
		}
	}
	return false
}
