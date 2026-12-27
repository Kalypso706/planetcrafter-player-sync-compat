package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path"
	"slices"
	"strings"
)

const (
	sessionPackageDir        = "plugins/SessionPackages/"
	sessionArchitectSource   = "https://www.nexusmods.com/planetcrafter/mods/197"
	sessionAutoCrafterSource = "https://www.nexusmods.com/planetcrafter/mods/334"
	sessionAutoCrafterSHA    = "2723dac54cc5c4bd5f8da915fee9cb62178a1c25bb1cf9286a599b086e841ddf"
)

var (
	errSessionPackageLink    = errors.New("This profile needs independently installed mod packages. Use a Steam invitation with the same packages installed on both computers.")
	errSessionPackageReceipt = errors.New("the package has no local installation receipt")
)

type sessionPackageReview struct {
	source, dll string
	members     map[string]string
}

// These builds can prove a read-only copy using a receipt and active pins
// in the same app state. This review does not grant distribution rights.
func reviewedSessionPackage(id, digest string) sessionPackageReview {
	switch {
	case id == "architect" && digest == sessionArchitectSHA:
		review := sessionPackageReview{sessionArchitectSource, "ARCHITECT.dll", map[string]string{"ARCHITECT.dll": digest}}
		for _, asset := range sessionPluginAssets {
			if asset.pluginID == id && asset.pluginSHA == digest && asset.required {
				review.members[asset.leaf] = asset.sha
			}
		}
		return review
	case id == "autocrafterlimits" && digest == sessionAutoCrafterSHA:
		return sessionPackageReview{sessionAutoCrafterSource, "AutoCrafterLimits.dll", map[string]string{"AutoCrafterLimits.dll": digest}}
	}
	return sessionPackageReview{}
}

func sessionArchitectGeneratedLeaf(name string) bool {
	return strings.EqualFold(name, "ARCHITECT_keybinds.json") || strings.EqualFold(name, "CompartmentRecolor_targets.json")
}

func sessionPackagePath(name string) (owner, member string, ok bool) {
	rest, ok := strings.CutPrefix(name, sessionPackageDir)
	if !ok {
		return "", "", false
	}
	owner, member, ok = strings.Cut(rest, "/")
	if !ok || !validLocalInstallID(owner) || !validLocalArchivePath(member) {
		return "", "", false
	}
	if owner == "architect" && sessionArchitectGeneratedLeaf(path.Base(member)) {
		return "", "", false
	}
	switch strings.ToLower(path.Ext(member)) {
	case ".dll":
		id := modpackID(path.Base(member))
		if id != owner && (owner != sessionFieldTerminal || !validLocalInstallID(id) || path.Dir(member) != ".") {
			return "", "", false
		}
	case ".html":
		if owner != "architect" || path.Base(member) != "CompartmentRecolor_Manager.html" {
			return "", "", false
		}
	case ".wav":
		if owner != sessionWarningSounds || warningSoundMember(member) == "" {
			return "", "", false
		}
	case "", ".asset", ".assetbundle", ".bmp", ".bundle", ".cfg", ".csv", ".dds",
		".gif", ".ini", ".jpeg", ".jpg", ".json", ".md", ".otf", ".png", ".toml",
		".ttf", ".txt", ".unity3d", ".webp", ".xml", ".yaml", ".yml":
	default:
		return "", "", false
	}
	return owner, member, true
}

func hasSessionPackages(files []sessionFile) bool {
	for _, file := range files {
		if strings.HasPrefix(file.Path, sessionPackageDir) {
			return true
		}
	}
	return false
}

func validateSessionPackages(files []sessionFile, ids map[string]string) error {
	dlls := make(map[string]bool)
	owners := make(map[string]bool)
	paths := make(map[string]localMemberPath)
	independent := make(map[string]bool)
	transferable := make(map[string]bool)
	for _, file := range files {
		owner, member, ok := sessionPackagePath(file.Path)
		if !ok {
			transferable[file.SHA256] = true
			continue
		}
		independent[file.SHA256] = true
		if !recordLocalMemberPath(paths, owner+"/"+member, false) {
			return errors.New("a session package contains conflicting file or folder names")
		}
		owners[owner] = true
		if modpackID(path.Base(member)) == owner {
			dlls[owner] = true
		}
	}
	for hash := range independent {
		if transferable[hash] {
			return errors.New("an independently sourced package file also appears in the transferable session inventory")
		}
	}
	for owner := range owners {
		if !dlls[owner] || ids[owner] == "" {
			return errors.New("a session package has no matching plugin DLL")
		}
	}
	return nil
}

// The receipt is written by the local archive installer from the user's
// approved ZIP. A host offer or content-cache hit cannot supply this proof.
func readSessionPackage(ctx context.Context, appDir, rootPath string, root *os.Root, manager, id, digest, sourceRef string) (map[string]sessionFile, map[string][]byte, error) {
	receipts, err := openLocalReceiptDirectory(appDir, false)
	if err != nil {
		return nil, nil, errSessionPackageReceipt
	}
	defer receipts.Close()
	review := reviewedSessionPackage(id, digest)
	receiptName := localReceiptName(rootPath, id)
	if _, err := receipts.Lstat(receiptName); errors.Is(err, fs.ErrNotExist) {
		if manager != "r2modman" || review.source == "" {
			return nil, nil, errSessionPackageReceipt
		}
		return readClonedSessionPackage(ctx, appDir, rootPath, root, receipts, id, digest, sourceRef, review)
	} else if err != nil {
		return nil, nil, errSessionPackageReceipt
	}
	if sourceRef == "" {
		// Match the saved installation path spelling. A Root opened by
		// walking pinned directory handles may use a different spelling.
		raw, found, err := readF7File(receipts, receiptName, localReceiptLimit)
		var receipt localArchiveReceipt
		if err != nil || !found || json.Unmarshal(raw, &receipt) != nil {
			return nil, nil, errSessionPackageReceipt
		}
		_, canonical, err := canonicalPackSource(receipt.SourceRef)
		if err != nil || canonical != receipt.SourceRef {
			return nil, nil, errors.New("the package installation receipt has an invalid source")
		}
		sourceRef = canonical
	}
	receipt, err := readLocalReceipt(receipts, rootPath, sourceRef, id, digest)
	if err != nil {
		return nil, nil, err
	}
	return readSessionPackageMembers(ctx, root, receipt, review)
}

func sessionCloneActivePin(activation packActivation, id, digest string) (packItem, bool) {
	if activation.Active != nil {
		for _, item := range activation.Active.Items {
			if item.ID == id && item.SHA256 == digest && packItemEnabled(item, true) {
				return item, true
			}
		}
	}
	return packItem{}, false
}

func readClonedSessionPackage(ctx context.Context, appDir, rootPath string, root, receipts *os.Root, id, digest, sourceRef string, review sessionPackageReview) (map[string]sessionFile, map[string][]byte, error) {
	if sourceRef != "" && sourceRef != review.source {
		return nil, nil, errors.New("the reviewed package copy conflicts with the offered source")
	}
	if _, err := receipts.Lstat(localReceiptName(rootPath, id)); !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, errors.New("the reviewed package copy requires an absent target installation receipt")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	target, err := openVortexAbsoluteDirectory(rootPath)
	if err != nil {
		return nil, nil, errors.New("the reviewed package copy is outside an ordinary local deployment")
	}
	defer target.Close()
	targetInfo, err := target.Stat(".")
	currentInfo, currentErr := root.Stat(".")
	if err != nil || currentErr != nil || !os.SameFile(targetInfo, currentInfo) {
		return nil, nil, errors.New("the reviewed package copy changed during inspection")
	}
	library, revision, err := loadPackLibrary(appDir)
	if err != nil {
		return nil, nil, err
	}
	pin, ok := sessionCloneActivePin(library.Activations[rootPath], id, digest)
	if !ok || (pin.SourceRef != "" && pin.SourceRef != review.source) {
		return nil, nil, errors.New("the reviewed package copy requires a matching locally active pin and source")
	}
	var receipt localArchiveReceipt
	var originPath string
	for _, candidate := range slices.Sorted(maps.Keys(library.Activations)) {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if candidate == rootPath {
			continue
		}
		pin, pinned := sessionCloneActivePin(library.Activations[candidate], id, digest)
		if !pinned {
			continue
		}
		if _, err := receipts.Lstat(localReceiptName(candidate, id)); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, nil, errSessionPackageReceipt
		}
		if originPath != "" {
			return nil, nil, errors.New("the reviewed package copy has ambiguous original installation receipts")
		}
		if pin.SourceRef != "" && pin.SourceRef != review.source {
			return nil, nil, errors.New("the original package pin conflicts with the reviewed source")
		}
		receipt, err = readLocalReceipt(receipts, candidate, review.source, id, digest)
		if err != nil || !maps.Equal(receipt.Files, review.members) {
			return nil, nil, errors.New("the original package receipt differs from the complete reviewed package")
		}
		originPath = candidate
	}
	if originPath == "" {
		return nil, nil, errSessionPackageReceipt
	}
	origin, err := openVortexAbsoluteDirectory(originPath)
	if err != nil {
		return nil, nil, errors.New("the original package is outside an ordinary local deployment")
	}
	defer origin.Close()
	originInfo, err := origin.Stat(".")
	if err != nil || os.SameFile(targetInfo, originInfo) {
		return nil, nil, errors.New("the original package is not a distinct local deployment")
	}
	if err := inspectSessionPackage(ctx, origin, receipt, review); err != nil {
		return nil, nil, fmt.Errorf("the original package files could not be verified: %w", err)
	}
	entries, data, err := readSessionPackageMembers(ctx, target, receipt, review)
	if err != nil {
		return nil, nil, err
	}
	_, current, err := loadPackLibrary(appDir)
	if err != nil || current != revision {
		return nil, nil, errors.New("the active package pins changed during verification")
	}
	checked, err := readLocalReceipt(receipts, originPath, review.source, id, digest)
	if err != nil || !maps.Equal(checked.Files, receipt.Files) {
		return nil, nil, errors.New("the original package receipt changed during verification")
	}
	if _, err := receipts.Lstat(localReceiptName(rootPath, id)); !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, errors.New("the target package receipt changed during verification")
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	return entries, data, nil
}

func inspectSessionPackage(ctx context.Context, root *os.Root, receipt localArchiveReceipt, review sessionPackageReview) error {
	base := localArchiveDestination(receipt.ID)
	if err := verifySessionFolders(root, path.Join(base, "files")); err != nil {
		return err
	}
	var ignore func(string, fs.FileInfo) bool
	if receipt.ID == "architect" && review.source == receipt.SourceRef && maps.Equal(review.members, receipt.Files) {
		dllDir := path.Dir(path.Join(base, "files", review.dll))
		ignore = func(name string, info fs.FileInfo) bool {
			if path.Dir(name) != dllDir || !sessionArchitectGeneratedLeaf(path.Base(name)) || info.Size() <= 0 || info.Size() > 64<<10 {
				return false
			}
			file, err := setupOpenDLL(root, name, info)
			if err != nil {
				return false
			}
			defer file.Close()
			linked, err := bridgeHardLink(file, info)
			if err != nil || linked || !sessionGeneratedSetting(ctx, root, name) {
				return false
			}
			current, err := root.Lstat(name)
			if err != nil || bridgeReparse(current) || !sameVortexFile(info, current) {
				return false
			}
			linked, err = bridgeHardLink(file, current)
			return err == nil && !linked
		}
	}
	_, err := inspectLocalArchiveFilesWith(root, base, receipt, ignore)
	return err
}

func readSessionPackageMembers(ctx context.Context, root *os.Root, receipt localArchiveReceipt, review sessionPackageReview) (map[string]sessionFile, map[string][]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if len(receipt.Files) > sessionMaxFiles {
		return nil, nil, errors.New("the package exceeds the session file count limit")
	}
	if err := inspectSessionPackage(ctx, root, receipt, review); err != nil {
		return nil, nil, err
	}
	base := localArchiveDestination(receipt.ID)
	entries := make(map[string]sessionFile, len(receipt.Files))
	data := make(map[string][]byte, len(receipt.Files))
	for member, expected := range receipt.Files {
		dest := sessionPackageDir + receipt.ID + "/" + member
		if !sessionManifestPath(dest) {
			return nil, nil, errors.New("the package contains a file that temporary sessions cannot stage")
		}
		file, err := sessionSourceFile(ctx, root, nil, path.Join(base, "files", member), sessionAssetLimit(dest))
		if err != nil {
			return nil, nil, err
		}
		rec := sessionFileRecord(dest, file)
		if rec.SHA256 != expected || !rec.matches(file) {
			return nil, nil, errLocalArchiveChanged
		}
		entries[dest] = rec
		data[rec.SHA256] = file
	}
	return entries, data, nil
}

func (a *App) verifiedSessionPackageFiles(ctx context.Context, rootPath, manager string, manifest sessionManifest) (map[string][]byte, error) {
	if !hasSessionPackages(manifest.Files) {
		return nil, nil
	}
	root, err := openVortexAbsoluteDirectory(rootPath)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	expected := make(map[string]map[string]sessionFile)
	dlls := make(map[string]string)
	for _, file := range manifest.Files {
		id, member, ok := sessionPackagePath(file.Path)
		if !ok {
			continue
		}
		if expected[id] == nil {
			expected[id] = make(map[string]sessionFile)
		}
		expected[id][file.Path] = file
		if modpackID(path.Base(member)) == id {
			dlls[id] = file.SHA256
		}
	}
	have := make(map[string][]byte)
	verifiedPaths := 0
	var links *vortexLinkInventory
	var vortexDeployment modpackInventory
	var sidecarDeployment modpackInventory
	var sidecarScanOK bool
	sidecarIDs := make(map[string]bool)
	for packageID, required := range expected {
		if localSessionPackageName(packageID) == "" {
			continue
		}
		for name := range required {
			if id := modpackID(path.Base(name)); id != "" {
				sidecarIDs[id] = true
			}
		}
	}
	if len(sidecarIDs) != 0 {
		inventory, err := scanModpackWithLinks(rootPath, sidecarIDs, allowVortexRead(manager))
		if err == nil && !inventory.incomplete {
			sidecarDeployment = inventory
			sidecarScanOK = true
		}
	}
	if allowVortexRead(manager) {
		links = currentVortexLinks(root)
		defer links.close()
		if links != nil {
			required := make(map[string]bool, len(expected))
			for id := range expected {
				required[id] = true
			}
			inventory, err := scanModpackWithLinks(rootPath, required, true)
			if err == nil && !inventory.incomplete {
				vortexDeployment = inventory
			}
		}
	}
	var requirements []guestPackageRequirement
	for _, id := range slices.Sorted(maps.Keys(expected)) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		want := expected[id]
		var actual map[string]sessionFile
		var files map[string][]byte
		var err error
		if localSessionPackageName(id) != "" {
			actual, files, err = readLocalSessionSidecarPackage(ctx, root, links, sidecarDeployment.files, id)
		} else {
			actual, files, err = readSessionPackage(ctx, a.dir, rootPath, root, manager, id, dlls[id], "")
			if candidate := vortexDeployment.files[id]; err != nil && candidate.verifiedRead() && candidate.digest == dlls[id] {
				local, scopeErr := isLocalSessionPackage(ctx, root, links, id, candidate)
				if scopeErr == nil && !local {
					actual, files, err = vortexSessionPackage(ctx, links, vortexDeployment.files, id, candidate.path, candidate.digest, true)
				}
			}
		}
		reason := ""
		switch {
		case err != nil || len(actual) != len(want):
			reason = "incomplete"
			if sidecarScanOK && localSessionPackageName(id) != "" && sidecarDeployment.files[id].copies == 0 {
				reason = "missing"
			}
		case !maps.Equal(actual, want):
			reason = "changed"
		}
		if reason == "" {
			maps.Copy(have, files)
			verifiedPaths += len(want)
			continue
		}
		req := newGuestPackageRequirement(id, reason, want)
		if req.ArchiveSize > 0 {
			files, err = a.cachedGuestPackageFiles(ctx, req)
			if err == nil {
				maps.Copy(have, files)
				verifiedPaths += len(want)
				a.sessionAudit("guest archive cache hit", "info", "Verified the guest's cached publisher archive against the host manifest.")
				continue
			}
			if !errors.Is(err, fs.ErrNotExist) && ctx.Err() == nil {
				a.sessionAudit("guest archive cache rejected", "warn", "The cached publisher archive could not be verified for this session.")
			}
		}
		requirements = append(requirements, req)
		a.sessionAudit("local package blocked", "warn", "A required local package was "+reason+".")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(requirements) != 0 {
		return nil, &guestPackageRequirementsError{Requirements: requirements}
	}
	a.sessionAudit("local package verified", "info", fmt.Sprintf("Verified all %d local package files across %d packages.", verifiedPaths, len(expected)))
	return have, nil
}

func isLocalSessionPackage(ctx context.Context, root *os.Root, links *vortexLinkInventory, id string, dll modpackLocal) (bool, error) {
	base := localArchiveDestination(id)
	if strings.HasPrefix(steamPathKey(dll.path), steamPathKey(base+"/files/")) {
		return true, nil
	}
	if strings.HasPrefix(steamPathKey(dll.path), steamPathKey(base+"/")) {
		return false, errLocalArchiveChanged
	}
	info, err := root.Lstat(base)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.IsDir() || bridgeReparse(info) || dll.copies != 1 || dll.digest == "" {
		return false, errLocalArchiveChanged
	}
	// An inactive previous import can coexist with the sole active DLL.
	// Rehash that file from its verified Vortex link or ordinary deployment,
	// then check that the old tree has no active DLL or redirected path.
	active, err := root.Lstat(dll.path)
	if err != nil {
		return false, errLocalArchiveChanged
	}
	fromVortex := vortexFileSymlink(active)
	var digest string
	if fromVortex {
		digest, _, err = linkedVortexDigest(links, dll.path, addonDLLLimit)
	} else {
		var data []byte
		data, err = sessionSourceFile(ctx, root, nil, dll.path, addonDLLLimit)
		digest = syncDigest(data)
	}
	if err != nil || digest != dll.digest {
		return false, errLocalArchiveChanged
	}
	var visited int
	disabledCopy := false
	if err := fs.WalkDir(root.FS(), base, func(name string, entry fs.DirEntry, walkErr error) error {
		visited++
		if walkErr != nil || visited > 12000 || strings.HasSuffix(strings.ToLower(entry.Name()), ".dll") {
			return errLocalArchiveChanged
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		info, err := root.Lstat(name)
		if err != nil || bridgeReparse(info) || (!info.IsDir() && !info.Mode().IsRegular()) {
			return errLocalArchiveChanged
		}
		leaf, disabled := strings.CutSuffix(strings.ToLower(entry.Name()), ".disabled")
		disabledCopy = disabledCopy || info.Mode().IsRegular() && disabled && modpackID(leaf) == id
		return nil
	}); err != nil {
		return false, err
	}
	if !fromVortex && !disabledCopy {
		return false, errLocalArchiveChanged
	}
	return false, nil
}
