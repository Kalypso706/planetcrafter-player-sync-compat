package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

const provisionReceiptName = ".player-sync-dependencies.json"
const provisionJournalName = ".player-sync-dependency-operation"
const provisionFileLimit = 32 << 20
const provisionSetLimit = 96 << 20
const provisionMemberLimit = 256

var errProvisionLoaderArchitecture = errors.New("The downloaded BepInEx loader is not compatible with Windows x64 or Proton.")

type provisionReceipt struct {
	Components map[string]provisionRecord `json:"components"`
}

type provisionRecord struct {
	Version string            `json:"version"`
	SHA256  string            `json:"sha256"`
	Files   map[string]string `json:"files"`
}

func dependencyVersion(value string) ([]int, bool) {
	parts := strings.Split(value, ".")
	if len(parts) > 4 {
		return nil, false
	}
	var result []int
	for _, part := range parts {
		n, err := strconv.Atoi(part)
		if err != nil || n < 0 || strconv.Itoa(n) != part {
			return nil, false
		}
		result = append(result, n)
	}
	return result, len(result) > 0
}

func validVersionOrder(old, next string) bool {
	from, f := dependencyVersion(old)
	to, t := dependencyVersion(next)
	if !f || !t {
		return false
	}
	for i := 0; i < max(len(from), len(to)); i++ {
		var a, b int
		if i < len(from) {
			a = from[i]
		}
		if i < len(to) {
			b = to[i]
		}
		if a != b {
			return b > a
		}
	}
	return true
}

func unpackProvisionRelease(release dependencyRelease, raw []byte) (map[string][]byte, error) {
	if !modpackSHA256Pattern.MatchString(release.SHA256) || setupDigest(raw) != release.SHA256 {
		return nil, errors.New("dependency archive checksum mismatch")
	}
	archive, err := zip.NewReader(bytes.NewReader(raw), int64(len(raw)))
	if err != nil || len(archive.File) > provisionMemberLimit {
		return nil, errors.New("invalid dependency archive")
	}
	result := make(map[string][]byte)
	seen := make(map[string]bool)
	total := 0
	for _, f := range archive.File {
		name := strings.TrimSuffix(f.Name, "/")
		key := strings.ToLower(name)
		if !validProvisionPath(name) || seen[key] {
			return nil, errors.New("invalid or duplicated dependency archive path")
		}
		seen[key] = true
		if f.Mode().IsDir() {
			continue
		}
		if !f.Mode().IsRegular() || f.Mode()&os.ModeSymlink != 0 {
			return nil, errors.New("dependency archive path must be a regular file")
		}
		if release.ID == "bridge" && name == "plugins/"+bridgeDLL {
			name = "BepInEx/" + manualSetupPath
		}
		if !provisionPackagePath(release.ID, name) {
			continue
		}
		if f.UncompressedSize64 == 0 || f.UncompressedSize64 > provisionFileLimit ||
			int(f.UncompressedSize64)+total > provisionSetLimit {
			return nil, errors.New("dependency exceeds the file size limit")
		}
		r, err := f.Open()
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(r, int64(f.UncompressedSize64)+1))
		if err = errors.Join(err, r.Close()); err != nil || uint64(len(data)) != f.UncompressedSize64 {
			return nil, errors.New("could not read a verified dependency file")
		}
		switch {
		case release.ID == dependencyBepInEx && name == "winhttp.dll":
			if validateSteamNativePE(data, true) != nil {
				return nil, errProvisionLoaderArchitecture
			}
		case release.ID == dependencyBepInEx && (name == "BepInEx/core/BepInEx.dll" || name == "BepInEx/core/BepInEx.Preloader.dll"):
			if validateSteamManagedPE(data) != nil {
				return nil, errProvisionLoaderArchitecture
			}
		case strings.HasSuffix(strings.ToLower(name), ".dll"):
			if !managedLocalDLL(data) {
				return nil, errors.New("a dependency archive contained an invalid managed DLL")
			}
		}
		if _, duplicate := result[name]; duplicate {
			return nil, errors.New("dependency archive contains conflicting file destinations")
		}
		result[name] = data
		total += len(data)
	}
	for _, name := range provisionRequiredFiles(release.ID) {
		if len(result[name]) == 0 {
			return nil, errors.New("the dependency archive is missing a required file")
		}
	}
	if release.ID == "bepinex" && !doorstopGeneralConfigured(string(result["doorstop_config.ini"])) {
		return nil, errors.New("BepInEx Doorstop configuration is incomplete")
	}
	return result, nil
}

func validProvisionPath(name string) bool {
	if !fs.ValidPath(name) || name == "." || len(name) > 175 || strings.ContainsAny(name, "\\:") {
		return false
	}
	for _, part := range strings.Split(name, "/") {
		if modpackID(part+".dll") == "" && part != ".doorstop_version" {
			return false
		}
	}
	return true
}

func provisionRequiredFiles(id string) []string {
	switch id {
	case "bepinex":
		return []string{"winhttp.dll", "doorstop_config.ini", ".doorstop_version", "BepInEx/core/BepInEx.dll", "BepInEx/core/BepInEx.Preloader.dll"}
	case "modconfmenu":
		return []string{"BepInEx/patchers/ModConfMenu.Patcher.dll", "BepInEx/plugins/ModConfMenu/ModConfMenu.dll", "BepInEx/plugins/ModConfMenu/ModConfMenu.Addon.dll"}
	case "bridge":
		return []string{"BepInEx/" + manualSetupPath}
	}
	return nil
}

func provisionPackagePath(id, name string) bool {
	if slices.Contains(provisionRequiredFiles(id), name) {
		return true
	}
	switch id {
	case "bepinex":
		file, ok := strings.CutPrefix(name, "BepInEx/core/")
		return ok && !strings.Contains(file, "/") && slices.Contains([]string{".dll", ".xml"}, path.Ext(file))
	case "modconfmenu":
		leaf, ok := strings.CutPrefix(name, "BepInEx/plugins/ModConfMenu/")
		return ok && (sessionMenuSidecar(leaf) || leaf == "fonts/OFL.txt")
	}
	return false
}

func readProvisionReceipt(root *os.Root) (provisionReceipt, bool, error) {
	var receipt provisionReceipt
	data, present, err := readF7File(root, provisionReceiptName, 128<<10)
	if err != nil || !present {
		return receipt, present, err
	}
	if json.Unmarshal(data, &receipt) != nil || !validProvisionReceipt(receipt, false) {
		return receipt, true, errors.New("The dependency ownership receipt could not be verified.")
	}
	return receipt, true, nil
}

func validProvisionReceipt(receipt provisionReceipt, allowEmpty bool) bool {
	if !allowEmpty && len(receipt.Components) == 0 || len(receipt.Components) > len(provisionIDs) {
		return false
	}
	total := 0
	for id, record := range receipt.Components {
		if _, valid := dependencyVersion(record.Version); !valid || !slices.Contains(provisionIDs, id) ||
			!modpackSHA256Pattern.MatchString(record.SHA256) {
			return false
		}
		for _, name := range provisionRequiredFiles(id) {
			if record.Files[name] == "" {
				return false
			}
		}
		for name, digest := range record.Files {
			total++
			if total > provisionMemberLimit || !validProvisionPath(name) ||
				!provisionPackagePath(id, name) || !modpackSHA256Pattern.MatchString(digest) {
				return false
			}
		}
	}
	return true
}

func verifyProvisionFiles(dir string, files map[string]string) error {
	root, err := openLocalInstallRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	if len(files) == 0 {
		return errors.New("No verified dependency files were recorded.")
	}
	for name, expected := range files {
		if err := verifySessionFolders(root, path.Dir(name)); err != nil {
			return err
		}
		if err := verifyManualSetupFile(root, name, expected); err != nil {
			return err
		}
	}
	return nil
}

func (a *App) applyProvision(ctx context.Context, previousRoot, requested string, game steamGame, old, next provisionReceipt, changes map[string][]byte) error {
	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	selection := a.config
	busy := a.sessionOwnsLaunchLocked() || a.pendingSteamLaunchLocked(time.Now()) ||
		a.hostLaunchActiveLocked() || a.initializationActiveLocked()
	a.mu.Unlock()
	a.provision.Lock()
	stillRequested := requested == a.provision.target
	a.provision.Unlock()
	if busy || selection.Root != previousRoot || !stillRequested ||
		requested == "" && previousRoot != "" && selectedManager(selection, previousRoot) != "manual" ||
		!a.lastLaunch.IsZero() && time.Since(a.lastLaunch) < modpackLaunchCooldown {
		return errors.New("Selection or game session changed before installation. Player Sync will retry.")
	}
	if previousRoot != "" {
		if err := a.verifySavedManager(previousRoot, selectedManager(selection, previousRoot)); err != nil {
			return err
		}
	}
	if excludedProvisionGame(game.dir) {
		return errors.New("Dependency deployment has third-party manager ownership.")
	}
	verified, present, err := scanSteamGame(game.library)
	if err != nil || !present || verified.dir != game.dir {
		return errors.New("The Steam installation changed during dependency setup.")
	}
	if err := verifyProvisionGameBinary(game.dir); err != nil {
		return err
	}
	gameClosed := func() error {
		if !a.desktopProvisionAllowed() {
			return errors.New(provisionDesktopConfirmation)
		}
		running, err := a.launchGameRunning(ctx)
		if err != nil || running {
			return errors.New("Planet Crafter must be closed during dependency installation.")
		}
		return nil
	}
	if err := gameClosed(); err != nil {
		return err
	}
	finalize := func() error {
		if err := gameClosed(); err != nil {
			return err
		}
		selection.Root = filepath.Join(game.dir, "BepInEx")
		if err := verifyProvisionLoaderBinaries(game.dir); err != nil {
			return err
		}
		setup := inspectSetup(selection.Root, "manual", "")
		bundle, err := checkCompiledBridge()
		if err != nil || setup.Problem != "" || !setup.BepInEx || !setup.ModConfMenu ||
			!setup.F7FlagsVerified || setup.F7Pending || setup.F7Disabled || setup.InstalledSHA256 != bundle.DLLSHA {
			return errors.New("The installed dependencies could not pass final verification.")
		}
		if selection.Root == previousRoot {
			if old.Components[dependencyBridge].Version == "" ||
				old.Components[dependencyBridge].Version == next.Components[dependencyBridge].Version {
				return nil
			}
			library, revision, err := loadPackLibrary(a.dir)
			if err != nil {
				return err
			}
			if advanceOwnedBridgePin(&library, selection.Root, old.Components[dependencyBridge], next.Components[dependencyBridge]) {
				if _, err := savePackLibrary(a.dir, revision, library); err != nil {
					return err
				}
				a.flag("Owned bridge pins advanced", "info", "Updated the active profile's matching Player Sync bridge pin.")
			}
			return nil
		}
		if err := a.ensureProvisionProfile(selection.Root); err != nil {
			return err
		}
		selection.Managers = maps.Clone(selection.Managers)
		selection.Managers[selection.Root] = "manual"
		if err := a.save(selection); err != nil {
			return err
		}
		a.mu.Lock()
		a.config = selection
		a.reconcileGuestPackageRecoveryLocked()
		a.invalidateLiveRepairScopeLocked()
		a.invalidateWorkflowReportsLocked()
		a.mods, a.events, a.drafts, a.repairs = nil, nil, nil, nil
		a.bindings, a.f7 = bindingView{}, f7View{}
		a.clearSteamInvitePresenceLocked()
		a.friendDiagnostics = friendDiagnostics{}
		a.sessionCompatibility = sessionCompatibilityView{}
		a.mu.Unlock()
		return nil
	}
	if err := installProvisionFiles(ctx, game.dir, old, next, changes, gameClosed, finalize); err != nil {
		return err
	}
	a.provision.Lock()
	if a.provision.target == requested {
		a.provision.target = ""
	}
	a.provision.Unlock()
	a.signalRefresh()
	a.flag("Dependency sets installed", "info", "Installed and read back the verified dependency set.")
	return nil
}

func installProvisionFiles(ctx context.Context, dir string, old, next provisionReceipt, changes map[string][]byte, precommit, finalize func() error) (result error) {
	root, err := openLocalInstallRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	current, present, err := readProvisionReceipt(root)
	if err != nil || present != (len(old.Components) > 0) || !sameProvisionReceipt(current, old) {
		return errors.New("Dependency ownership changed before installation.")
	}
	if !present && !cleanProvisionGame(dir) {
		return errors.New("Loader files appeared before installation.")
	}
	oldFiles, nextFiles := provisionFileMap(old), provisionFileMap(next)
	writes := maps.Clone(changes)
	for name := range oldFiles {
		if nextFiles[name] == "" {
			writes[name] = nil
		}
	}
	original := make(map[string][]byte)
	for name := range writes {
		value, exists, err := readProvisionFile(ctx, root, name)
		if err != nil {
			return errors.New("A dependency destination could not be verified.")
		}
		bridgeUpgrade := name == "BepInEx/"+manualSetupPath &&
			old.Components[dependencyBridge].Version != "" &&
			old.Components[dependencyBridge].Version != next.Components[dependencyBridge].Version
		if bridgeUpgrade && (!exists || setupDigest(value) != oldFiles[name]) {
			return errors.New("The installed Player Sync bridge changed before its update. Review the existing DLL in Game setup.")
		}
		if exists && (oldFiles[name] == "" || !strings.HasSuffix(strings.ToLower(name), ".dll") && setupDigest(value) != oldFiles[name]) {
			return errors.New("Existing dependency settings or unowned files need review before updating.")
		}
		original[name] = value
	}
	if err := precommit(); err != nil {
		return err
	}
	dirs, applied := []string{}, []string{}
	if len(changes) != 0 {
		original[provisionReceiptName], _, err = readProvisionFile(ctx, root, provisionReceiptName)
		if err != nil {
			return err
		}
		writes[provisionReceiptName], err = json.Marshal(next)
		if err != nil {
			return err
		}
	}
	journalWritten := len(writes) != 0
	if journalWritten {
		if err := writeProvisionJournal(root, old, next, original, writes); err != nil {
			return err
		}
	}
	defer func() {
		if result == nil {
			if journalWritten {
				_ = root.Remove(provisionJournalName)
			}
			return
		}
		rolledBack := true
		for i := len(applied) - 1; i >= 0; i-- {
			name := applied[i]
			if err := replaceProvisionFile(context.Background(), root, name, writes[name], original[name]); err != nil {
				rolledBack = false
				result = errors.Join(result, errors.New("A dependency changed after installation and could not be rolled back."))
			}
		}
		for i := len(dirs) - 1; i >= 0; i-- {
			_ = root.Remove(dirs[i])
		}
		if journalWritten && rolledBack {
			_ = root.Remove(provisionJournalName)
		}
	}()
	names := slices.Sorted(maps.Keys(writes))
	for _, dependency := range provisionIDs {
		if err := precommit(); err != nil {
			return err
		}
		for _, name := range names {
			if !provisionPackagePath(dependency, name) {
				continue
			}
			if err := ensureProvisionDirs(root, path.Dir(name), &dirs); err != nil {
				return err
			}
			if err := replaceProvisionFile(ctx, root, name, original[name], writes[name]); err != nil {
				return err
			}
			applied = append(applied, name)
		}
	}
	if err := ensureProvisionDirs(root, "BepInEx/plugins", &dirs); err != nil {
		return err
	}
	if err := verifyProvisionFiles(dir, nextFiles); err != nil {
		return errors.New("Dependency readback failed.")
	}
	if err := verifySetupDirectory(root, dir); err != nil {
		return err
	}
	if len(changes) != 0 {
		if err := replaceProvisionFile(ctx, root, provisionReceiptName, original[provisionReceiptName], writes[provisionReceiptName]); err != nil {
			return err
		}
		applied = append(applied, provisionReceiptName)
	}
	return finalize()
}

func sameProvisionReceipt(a, b provisionReceipt) bool {
	return maps.EqualFunc(a.Components, b.Components, func(x, y provisionRecord) bool {
		return x.Version == y.Version && x.SHA256 == y.SHA256 && maps.Equal(x.Files, y.Files)
	})
}

func provisionFileMap(r provisionReceipt) map[string]string {
	files := make(map[string]string)
	for _, record := range r.Components {
		maps.Copy(files, record.Files)
	}
	return files
}

func ensureProvisionDirs(root *os.Root, parent string, created *[]string) error {
	dir := "."
	for _, part := range strings.Split(parent, "/") {
		dir = path.Join(dir, part)
		if _, err := root.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			if err := root.Mkdir(dir, 0700); err != nil {
				return err
			}
			*created = append(*created, dir)
		}
		if err := localInstallDirectory(root, dir, false); err != nil {
			return err
		}
	}
	return nil
}

func readProvisionFile(ctx context.Context, root *os.Root, name string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	info, err := root.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if err := verifySessionFolders(root, path.Dir(name)); err != nil {
		return nil, true, err
	}
	conflict := errors.New("A dependency destination changed or is not an ordinary file.")
	if !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > provisionFileLimit {
		return nil, true, conflict
	}
	f, err := setupOpenDLL(root, name, info)
	if err != nil {
		return nil, true, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
	if err != nil || int64(len(data)) != info.Size() {
		return nil, true, conflict
	}
	after, err := f.Stat()
	if err != nil || !sameVortexFile(info, after) {
		return nil, true, conflict
	}
	linked, err := bridgeHardLink(f, after)
	if err != nil || linked {
		return nil, true, conflict
	}
	latest, err := root.Lstat(name)
	if err != nil || !sameVortexFile(info, latest) {
		return nil, true, conflict
	}
	return data, true, ctx.Err()
}

func replaceProvisionFile(ctx context.Context, root *os.Root, name string, previous, next []byte) error {
	if err := verifySessionFolders(root, path.Dir(name)); err != nil {
		return err
	}
	actual, present, err := readProvisionFile(ctx, root, name)
	if err != nil || present != (previous != nil) || !bytes.Equal(actual, previous) {
		return errors.New("A dependency changed during installation.")
	}
	if next == nil {
		if present {
			return root.Remove(name)
		}
		return nil
	}
	f, err := createUnique(root, ".playersync-dependency-", ".part")
	if err != nil {
		return err
	}
	tmp := filepath.Base(f.Name())
	defer root.Remove(tmp)
	if _, err := f.Write(next); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if !present {
		return root.Link(tmp, name)
	}
	return root.Rename(tmp, name)
}
