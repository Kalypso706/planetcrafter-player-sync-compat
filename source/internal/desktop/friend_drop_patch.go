package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/livemodule"
)

var errFriendDropPrivateFiles = errors.New("Share an original mod ZIP containing the plugin and packaged assets. Remove local settings, saves, logs and other personal files first.")

func inspectFriendDrop(ctx context.Context, data []byte) (managerReview, bool, error) {
	archive, _, signed, err := inspectFriendDropArchive(ctx, data)
	return archive.review, signed, err
}

func inspectFriendDropArchive(ctx context.Context, data []byte) (managerZIP, livemodule.FriendPatch, bool, error) {
	patch, signed, err := livemodule.OpenFriendPatch(data, time.Now())
	if err != nil {
		return managerZIP{}, patch, signed, err
	}
	raw := data
	if signed {
		raw = patch.ZIP
	}
	if err := verifyFriendDropMembers(ctx, raw); err != nil {
		return managerZIP{}, patch, signed, err
	}
	archive, err := inspectManagerZIP(ctx, raw)
	if err != nil {
		return managerZIP{}, patch, signed, err
	}
	if len(archive.review.ExcludedLocalSettings) > 0 {
		return managerZIP{}, patch, signed, errFriendDropPrivateFiles
	}
	if signed {
		if len(archive.pkg.Plugins) != 1 || !strings.EqualFold(archive.pkg.Plugins[0].ID, patch.PluginID) {
			return managerZIP{}, patch, signed, errors.New("The support patch must replace exactly the plugin declared in its signature.")
		}
		archive.review.Digest = syncDigest(data)
	}
	return archive, patch, signed, nil
}

// The ordinary installer may strip or preserve settings in local imports.
// A friend transfer sends the original archive, so check every member before
// any copy leaves the sender and repeat the same check at the recipient.
func verifyFriendDropMembers(ctx context.Context, data []byte) error {
	reader, err := openLocalZIP(data)
	if err != nil {
		return err
	}
	members, _, err := localArchiveMembers(reader)
	if err != nil {
		return err
	}
	for name, member := range members {
		if err := ctx.Err(); err != nil {
			return err
		}
		name = strings.ToLower(name)
		for part := range strings.SplitSeq(name, "/") {
			if strings.HasPrefix(part, ".") {
				return errFriendDropPrivateFiles
			}
			switch part {
			case "config", "configs", "settings", "userdata", "saves", "logs", "screenshots":
				return errFriendDropPrivateFiles
			}
		}
		switch path.Ext(name) {
		case ".dll", ".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp", ".ttf", ".otf",
			".wav", ".ogg", ".mp3", ".asset", ".assets", ".assetbundle", ".bundle", ".unity3d":
			continue
		}
		leaf := path.Base(name)
		if !localManifestAsset(leaf) {
			return errFriendDropPrivateFiles
		}
		if leaf == "manifest.json" {
			raw, err := readLocalArchiveFile(member)
			if err != nil {
				return err
			}
			var manifest localArchiveManifest
			d := json.NewDecoder(strings.NewReader(string(raw)))
			d.DisallowUnknownFields()
			if !isManagerZIPManifest(raw) || d.Decode(&manifest) != nil ||
				(&localArchive{}).readManifest(raw) != nil {
				return errFriendDropPrivateFiles
			}
		}
	}
	return nil
}

// The coordinator calls this only for transfers authorized to install signed
// updates. Transient launch or edit activity leaves the update in the inbox.
// Signature and installation evidence are rechecked on each attempt.
func (a *App) applyFriendDropPatch(ctx context.Context, scope profileInventoryScope, data []byte) (bool, error) {
	return a.applyFriendDropPatchGuarded(ctx, scope, data, nil)
}

func (a *App) applyFriendDropPatchGuarded(ctx context.Context, scope profileInventoryScope, data []byte,
	authorizeCommit func(context.Context) error) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if a.modManagerScope() != scope {
		return false, errors.New("The installation changed after support sharing was enabled.")
	}
	if !a.modManagerMu.TryLock() {
		return true, nil
	}
	defer a.modManagerMu.Unlock()
	if !a.launchMu.TryLock() {
		return true, nil
	}
	defer a.launchMu.Unlock()
	if err := a.modManagerLaunchIdle(ctx, scope); err != nil {
		if ctx.Err() != nil {
			return false, ctx.Err()
		}
		if a.modManagerScope() != scope {
			return false, errors.New("The installation changed after support sharing was enabled.")
		}
		return true, nil
	}
	archive, patch, signed, err := inspectFriendDropArchive(ctx, data)
	if err != nil {
		return false, err
	}
	if !signed {
		return false, errors.New("Automatic support updates require a signed patch.")
	}
	a.operations.Lock()
	scopeErr := a.verifySavedManager(scope.root, scope.manager)
	a.operations.Unlock()
	if scopeErr != nil {
		return false, scopeErr
	}
	return false, a.installVerifiedFriendDropPatchGuarded(ctx, scope, archive, patch, authorizeCommit)
}

// The caller holds launchMu and modManagerMu and has verified the patch
// signature and payload. Mod Manager commits a new immutable snapshot and
// preserves the prior selection and the player's local settings.
func (a *App) installVerifiedFriendDropPatch(ctx context.Context, scope profileInventoryScope, archive managerZIP, patch livemodule.FriendPatch) error {
	return a.installVerifiedFriendDropPatchGuarded(ctx, scope, archive, patch, nil)
}

func (a *App) installVerifiedFriendDropPatchGuarded(ctx context.Context, scope profileInventoryScope, archive managerZIP, patch livemodule.FriendPatch,
	authorizeCommit func(context.Context) error) error {
	snapshot, err := a.modManagerSnapshot(ctx, scope)
	if err != nil {
		return err
	}
	if !snapshot.view.Prepared {
		return errors.New("Prepare a Managed copy before accepting an automatic support update.")
	}
	keys := make([]string, 0, len(snapshot.record.Packages))
	for _, selection := range snapshot.record.Packages {
		keys = append(keys, selection.Key)
	}
	packages, err := a.readModManagerPackages(ctx, keys)
	if err != nil {
		return err
	}
	index, old, err := friendDropPatchTarget(snapshot, packages, archive.pkg, patch)
	if err != nil {
		return err
	}
	verifyOld := func() error {
		root, err := openVortexAbsoluteDirectory(snapshot.profile.Root)
		if err != nil {
			return errors.New("The target Managed profile could not be verified.")
		}
		defer root.Close()
		raw, err := sessionSourceFile(ctx, root, nil, old.File, 64<<20)
		if err != nil || syncDigest(raw) != patch.PreviousSHA256 {
			return errors.New("The installed plugin does not match the signed patch's base checksum.")
		}
		return nil
	}
	if err := verifyOld(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	key, err := a.modManagerImportZIP(ctx, snapshot.profile, patch.ZIP)
	if err != nil {
		return err
	}
	if key != archive.pkg.Key {
		return errors.New("The replacement mod no longer matches the reviewed package.")
	}
	selection := slices.Clone(snapshot.record.Packages)
	selection[index].Key = key
	slices.SortFunc(selection, func(x, y modManagerSelection) int { return strings.Compare(x.Key, y.Key) })
	record := modManagerRecord{Schema: 1, Packages: selection}
	profile, err := a.modManagerMaterialize(ctx, snapshot.profile, record.enabledKeys())
	if err != nil {
		return err
	}
	record.Profile = filepath.Base(filepath.Dir(profile.Root))
	if _, err := a.openModManagerProfile(ctx, record); err != nil {
		return err
	}
	return a.commitModManager(ctx, snapshot, func() error {
		if time.Now().Unix() >= patch.Expires {
			return errors.New("The support patch expired before installation.")
		}
		if err := verifyOld(); err != nil {
			return err
		}
		if authorizeCommit != nil {
			if err := authorizeCommit(ctx); err != nil {
				return err
			}
			if time.Now().Unix() >= patch.Expires {
				return errors.New("The support patch expired before installation.")
			}
			if err := verifyOld(); err != nil {
				return err
			}
		}
		return a.publishModManagerPointer(ctx, scope, snapshot.pointerDigest, record)
	})
}

func friendDropPatchTarget(snapshot modManagerSnapshot, evidence []modManagerPackageEvidence, replacement nativePackage, patch livemodule.FriendPatch) (int, nativePlugin, error) {
	var old nativePlugin
	if len(replacement.Plugins) != 1 || modManagerProtected(replacement) ||
		!strings.EqualFold(replacement.Plugins[0].ID, patch.PluginID) {
		return -1, old, errors.New("The patch does not identify one replaceable plugin.")
	}
	index := -1
	for i, item := range evidence {
		pkg := item.pkg
		for _, plugin := range pkg.Plugins {
			if !strings.EqualFold(plugin.ID, patch.PluginID) {
				continue
			}
			if index >= 0 || len(pkg.Plugins) != 1 || item.unknown || modManagerProtected(pkg) {
				return -1, old, errors.New("The installed plugin has ambiguous ownership or is protected by Mod Manager.")
			}
			if pkg.Files[plugin.File] != patch.PreviousSHA256 {
				return -1, old, errors.New("The selected package does not match the signed patch's base checksum.")
			}
			index, old = i, plugin
		}
	}
	if index < 0 {
		return -1, old, errors.New("The signed patch's target plugin is absent from this Managed profile.")
	}
	selected := snapshot.record.Packages[index]
	if !selected.Enabled || !slices.ContainsFunc(snapshot.view.Packages, func(row managerPackage) bool {
		return row.ID == selected.Key && row.Enabled && !row.Protected
	}) {
		return -1, old, errors.New("Enable the target package before accepting an automatic support update.")
	}
	previous, currentOK := nativeVersion(old.Version)
	next, nextOK := nativeVersion(replacement.Plugins[0].Version)
	if !currentOK || !nextOK || slices.Compare(next[:], previous[:]) <= 0 {
		return -1, old, errors.New("The signed patch must advance the installed plugin version.")
	}
	return index, old, nil
}
