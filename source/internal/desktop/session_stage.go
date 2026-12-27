package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	sessionCacheDir     = "session-cache"
	sessionRunsDir      = "session-runs"
	sessionCacheCap     = 2 * sessionMaxBytes
	sessionCacheFileCap = 1024
)

var (
	sessionRunName                     = regexp.MustCompile(`^run-[0-9a-f]{24}$`)
	sessionCacheMu                     sync.Mutex
	errSessionGameplayChanged          = errors.New("reviewed gameplay settings changed in the temporary session")
	errSessionStagedSettingsChanged    = errors.New("approved settings bytes changed before launch")
	errSessionDiagnosticSettingsChange = errors.New("local diagnostics settings changed before launch")
	errSessionSettingsUnreadable       = errors.New("could not read approved settings in the temporary session")
	errSessionSettingsUnstable         = errors.New("an approved settings file was changing during verification")
	errSessionSettingsMalformed        = errors.New("approved settings in the temporary session are malformed or incomplete")
)

var sessionLoaderFiles = []string{
	"0Harmony.dll", "0Harmony20.dll", "BepInEx.Harmony.dll", "BepInEx.Preloader.dll",
	"BepInEx.dll", "HarmonyXInterop.dll", "Mono.Cecil.Mdb.dll", "Mono.Cecil.Pdb.dll",
	"Mono.Cecil.Rocks.dll", "Mono.Cecil.dll", "MonoMod.RuntimeDetour.dll", "MonoMod.Utils.dll",
}

type sessionStage struct {
	launched              bool
	Root                  string
	Digest                string
	hostManifest          string
	CacheHits             int
	CacheMisses           int
	DownloadBytes         int64
	UI                    []sessionFile
	files                 []sessionFile
	configOwners          map[string]string
	personalConfigDigests map[string]string
	diagnosticDigests     map[string]string
}

func (a *App) privateSessionDir(name string, create bool) (*os.Root, error) {
	base, err := filepath.Abs(a.dir)
	if err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if err := verifyDirectory(root, name, create); err != nil {
		return nil, err
	}
	info, err := root.Lstat(name)
	if err != nil || bridgeReparse(info) || (runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return nil, errors.New("the Player Sync session storage directory is not private")
	}
	return root.OpenRoot(name)
}

func (a *App) sessionCachePlan(ctx context.Context, m sessionManifest) (map[string][]byte, []string, error) {
	if err := validateSessionManifest(m); err != nil {
		return nil, nil, err
	}
	// Each blob is published atomically. An expired or changed entry is a
	// miss, so file inspection does not need to wait for a background write.
	cache, err := a.privateSessionDir(sessionCacheDir, true)
	if err != nil {
		return nil, nil, errors.New("the private session cache could not be opened")
	}
	defer cache.Close()
	cached := make(map[string][]byte)
	tried := make(map[string]bool)
	var missing []string
	for _, file := range m.Files {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if _, _, local := sessionPackagePath(file.Path); local {
			continue
		}
		if tried[file.SHA256] {
			continue
		}
		tried[file.SHA256] = true
		name := file.SHA256 + ".blob"
		data, err := sessionSourceFile(ctx, cache, nil, name, file.Size)
		if err == nil && file.matches(data) {
			cached[file.SHA256] = data
			continue
		}
		if !errors.Is(err, fs.ErrNotExist) {
			a.flag("Session cache invalid file", "warn", "A cached session file could not be verified and will be downloaded again.")
		}
		missing = append(missing, file.SHA256)
	}
	slices.Sort(missing)
	return cached, missing, ctx.Err()
}

func (a *App) saveSessionCache(ctx context.Context, downloaded map[string][]byte) error {
	sessionCacheMu.Lock()
	defer sessionCacheMu.Unlock()
	cache, err := a.privateSessionDir(sessionCacheDir, true)
	if err != nil {
		return err
	}
	defer cache.Close()
	for digest, data := range downloaded {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !modpackSHA256Pattern.MatchString(digest) || syncDigest(data) != digest {
			return errors.New("the session bytes differ from the cache key")
		}
		name := digest + ".blob"
		existing, err := sessionSourceFile(ctx, cache, nil, name, int64(len(data)))
		if err == nil && syncDigest(existing) == digest {
			continue
		}
		if err := putSessionBlob(cache, name, data); err != nil {
			return err
		}
	}
	return pruneSessionCache(cache)
}

func putSessionBlob(cache *os.Root, name string, data []byte) error {
	f, err := createUnique(cache, ".session-", ".partial")
	if err != nil {
		return err
	}
	temp := filepath.Base(f.Name())
	defer cache.Remove(temp)
	_, writeErr := f.Write(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return cache.Rename(temp, name)
}

func pruneSessionCache(cache *os.Root) error {
	dir, err := cache.Open(".")
	if err != nil {
		return err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(4097)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if len(entries) > 4096 {
		return errors.New("session cache scan exceeds the file count limit")
	}
	var files []os.FileInfo
	var total int64
	for _, entry := range entries {
		digest, ok := strings.CutSuffix(entry.Name(), ".blob")
		if !ok || !modpackSHA256Pattern.MatchString(digest) {
			continue
		}
		info, err := entry.Info()
		if err == nil && info.Mode().IsRegular() && !bridgeReparse(info) {
			total += info.Size()
			files = append(files, info)
		}
	}
	slices.SortFunc(files, func(a, b os.FileInfo) int {
		if c := a.ModTime().Compare(b.ModTime()); c != 0 {
			return c
		}
		return strings.Compare(a.Name(), b.Name())
	})
	for i, f := range files {
		if total <= sessionCacheCap && len(files)-i <= sessionCacheFileCap {
			break
		}
		if err := cache.Remove(f.Name()); err != nil {
			return err
		}
		total -= f.Size()
	}
	return nil
}

func (a *App) sessionUIChoices(ctx context.Context, root, manager string, m sessionManifest) []sessionFile {
	files, _ := a.sessionLocalUI(ctx, root, manager, m)
	return files
}

func (a *App) sessionLocalUI(ctx context.Context, rootPath, manager string, m sessionManifest) ([]sessionFile, map[string][]byte) {
	selected := map[string]bool{"hudmetrics": true, sessionViewerID: true}
	for _, f := range m.Files {
		delete(selected, modpackID(path.Base(f.Path)))
	}
	if len(selected) == 0 {
		return nil, nil
	}
	inv, err := scanModpackWithLinks(rootPath, selected, allowVortexRead(manager))
	if err != nil || inv.incomplete {
		a.sessionAudit("personal UI scan incomplete", "warn", "Could not verify the local personal UI plugins.")
		return nil, nil
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		a.sessionAudit("personal UI scan incomplete", "warn", "Could not reopen the local personal UI plugins for verification.")
		return nil, nil
	}
	defer root.Close()
	var links *vortexLinkInventory
	if allowVortexRead(manager) {
		links = currentVortexLinks(root)
		defer links.close()
	}
	files := make([]sessionFile, 0, len(selected))
	available := make(map[string][]byte, len(selected))
	for _, id := range sortedModpackIDs(inv.files) {
		loc := inv.files[id]
		if loc.copies != 1 || !approvedPersonalUI(id, loc.digest) {
			a.sessionAudit("personal UI build skipped", "warn", fmt.Sprintf("No single verified local build of %s was available.", id))
			continue
		}
		if id == sessionViewerID && !a.profileAllowsViewer(rootPath) {
			a.sessionAudit("personal UI profile skipped", "info", "The selected profile did not permit the local Interplanetary Inventory Viewer.")
			continue
		}
		b, err := sessionSourceFile(ctx, root, links, loc.path, addonDLLLimit)
		if err != nil || syncDigest(b) != loc.digest || !managedLocalDLL(b) {
			a.sessionAudit("personal UI build skipped", "warn", fmt.Sprintf("Could not recheck the local %s DLL.", id))
			continue
		}
		files = append(files, sessionFileRecord(sessionUIDir+path.Base(loc.path), b))
		available[id] = b
	}
	return files, available
}

func readSessionLoader(ctx context.Context, rootPath, manager string) (map[string][]byte, error) {
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return nil, errors.New("could not open the local BepInEx installation")
	}
	defer root.Close()
	var links *vortexLinkInventory
	if allowVortexRead(manager) {
		links = currentVortexLinks(root)
		defer links.close()
	}
	const loaderSizeLimit = 32 << 20
	var total int64
	files := make(map[string][]byte)
	for _, name := range sessionLoaderFiles {
		file := "core/" + name
		data, err := sessionSourceFile(ctx, root, links, file, loaderSizeLimit-total)
		if errors.Is(err, fs.ErrNotExist) {
			if name == "BepInEx.dll" || name == "BepInEx.Preloader.dll" || name == "0Harmony.dll" ||
				name == "Mono.Cecil.dll" || name == "MonoMod.RuntimeDetour.dll" || name == "MonoMod.Utils.dll" {
				return nil, fmt.Errorf("a required local BepInEx loader file is missing: %s", name)
			}
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("could not verify the local BepInEx loader file %s", name)
		}
		if name == "BepInEx.dll" || name == "BepInEx.Preloader.dll" {
			if validateSteamManagedPE(data) != nil {
				return nil, fmt.Errorf("the local BepInEx loader file %s is not compatible with Windows x64 or Proton", name)
			}
		} else if !managedLocalDLL(data) {
			return nil, fmt.Errorf("could not verify the local BepInEx loader file %s", name)
		}
		files[file] = data
		total += int64(len(data))
	}
	return files, nil
}

func (a *App) prepareSessionStage(ctx context.Context, root, manager string, m sessionManifest, cached, downloaded map[string][]byte, uiIDs []string) (sessionStage, error) {
	return a.prepareSessionStageWithUI(ctx, root, manager, m, cached, downloaded, uiIDs, false)
}

func (a *App) prepareSessionStageWithUI(ctx context.Context, root, manager string, m sessionManifest, cached, downloaded map[string][]byte, uiIDs []string, includeLocalViewer bool) (sessionStage, error) {
	stage := sessionStage{}
	if err := validateSessionManifest(m); err != nil {
		return stage, err
	}
	if err := validateSessionConfigCoverage(m); err != nil {
		a.sessionAudit("host gameplay settings missing", "warn", err.Error())
		return stage, err
	}
	stage.hostManifest = sessionFilesDigest(m.Files)
	stage.configOwners = sessionConfigOwners(m.Files)
	localPackages, err := a.verifiedSessionPackageFiles(ctx, root, manager, m)
	if err != nil {
		return stage, err
	}
	files := make(map[string][]byte)
	usedDownloads := make(map[string][]byte)
	usedCache := make(map[string]bool)
	configCount := 0
	for _, f := range m.Files {
		if _, _, local := sessionPackagePath(f.Path); local {
			files[f.Path] = localPackages[f.SHA256]
			stage.files = append(stage.files, f)
			continue
		}
		b := cached[f.SHA256]
		if f.matches(b) {
			usedCache[f.SHA256] = true
		} else {
			b = downloaded[f.SHA256]
			if !f.matches(b) {
				return stage, errors.New("a required session file did not match its approved SHA-256 and size")
			}
			usedDownloads[f.SHA256] = b
		}
		files[f.Path] = b
		stage.files = append(stage.files, f)
		if base := sessionConfigForPath(f.Path); base != nil {
			if schema := sessionConfigForOwner(f.Path, stage.configOwners); !f.matchesConfig(schema, b) {
				return stage, a.auditSessionStageSettings(base.pluginID, false, errSessionSettingsMalformed)
			}
			configCount++
		}
	}
	if len(usedDownloads) != len(downloaded) {
		return stage, errors.New("the host sent an unrequested session file")
	}
	stage.CacheHits, stage.CacheMisses = len(usedCache), len(usedDownloads)
	for _, data := range usedDownloads {
		stage.DownloadBytes += int64(len(data))
	}
	if len(uiIDs) != 0 || includeLocalViewer {
		choices, available := a.sessionLocalUI(ctx, root, manager, m)
		if includeLocalViewer && available[sessionViewerID] != nil && !slices.Contains(uiIDs, sessionViewerID) {
			uiIDs = append(slices.Clone(uiIDs), sessionViewerID)
		}
		seen := make(map[string]bool)
		for _, id := range uiIDs {
			if available[id] == nil || seen[id] {
				return stage, errors.New("a selected personal UI mod is unavailable or no longer compatible")
			}
			seen[id] = true
			for _, f := range choices {
				if modpackID(path.Base(f.Path)) == id {
					stage.UI = append(stage.UI, f)
					stage.files = append(stage.files, f)
					files[f.Path] = available[id]
				}
			}
		}
	}
	loader, err := readSessionLoader(ctx, root, manager)
	if err != nil {
		return stage, err
	}
	for name, bytes := range loader {
		files[name] = bytes
		stage.files = append(stage.files, sessionFileRecord(name, bytes))
	}
	// The disposable config may carry reviewed local controls. The signed
	// inventory, receipt and download cache keep the original host projection.
	stage.personalConfigDigests = a.overlaySessionPersonal(ctx, root, manager, m, files)
	privateDiagnostics := a.overlaySessionDiagnostics(ctx, root, manager, &stage, files)
	if err := ctx.Err(); err != nil {
		return stage, err
	}
	runs, err := a.privateSessionDir(sessionRunsDir, true)
	if err != nil {
		return stage, errors.New("private BepInEx session storage could not be opened")
	}
	defer runs.Close()
	nonce, err := newSessionRunName()
	if err != nil {
		return stage, err
	}
	temp := "." + nonce
	if err := runs.Mkdir(temp, 0700); err != nil {
		return stage, err
	}
	defer runs.RemoveAll(temp)
	dest := path.Join(temp, "BepInEx")
	for _, f := range stage.files {
		if err := ctx.Err(); err != nil {
			return stage, err
		}
		name := path.Join(dest, f.Path)
		if err := runs.MkdirAll(path.Dir(name), 0700); err != nil {
			return stage, err
		}
		if err := syncWrite(runs, name, files[f.Path]); err != nil {
			return stage, err
		}
	}
	if len(privateDiagnostics) > 0 {
		stage.diagnosticDigests = make(map[string]string, len(privateDiagnostics))
		for _, file := range slices.Sorted(maps.Keys(privateDiagnostics)) {
			if err := ctx.Err(); err != nil {
				return stage, err
			}
			name := path.Join(dest, file)
			if err := runs.MkdirAll(path.Dir(name), 0700); err != nil {
				return stage, err
			}
			data := privateDiagnostics[file]
			if err := syncWrite(runs, name, data); err != nil {
				return stage, err
			}
			stage.diagnosticDigests[file] = syncDigest(data)
		}
	}
	if err := writeSessionRecoveryReceipt(runs, temp, nonce, stage.files); err != nil {
		return stage, err
	}
	if err := runs.Rename(temp, nonce); err != nil {
		return stage, err
	}
	stage.Root = filepath.Join(runs.Name(), nonce, "BepInEx")
	stage.Digest = sessionFilesDigest(stage.files)
	if err := a.verifySessionStage(ctx, stage); err != nil {
		return sessionStage{}, errors.Join(err, a.removeSessionStage(stage))
	}
	if err := a.saveSessionCache(ctx, usedDownloads); err != nil {
		a.flag("Session cache writes failed", "warn", "The private session is ready, but the verified downloads could not be saved for reuse.")
	}
	if err := ctx.Err(); err != nil {
		return sessionStage{}, errors.Join(err, a.removeSessionStage(stage))
	}
	// Sources already available to the stage can include deployed files.
	// Retain eligible DLLs from the verified temporary copy off this worker.
	portable := guestCacheFiles(m)
	portable = slices.DeleteFunc(portable, func(file sessionFile) bool { return !usedCache[file.SHA256] })
	a.queueStagedGuestCache(stage, portable)
	if configCount > 0 {
		a.sessionAudit("gameplay settings staged", "info", fmt.Sprintf("Installed reviewed gameplay settings for %d mods in the private session.", configCount))
	}
	if len(stage.UI) != 0 {
		a.sessionAudit("personal UI files staged", "info", fmt.Sprintf("Kept %d verified local personal UI plugins in the temporary profile.", len(stage.UI)))
	}
	return stage, nil
}

func newSessionRunName() (string, error) {
	id, err := newFriendID()
	if err != nil {
		return "", err
	}
	return "run-" + id[:24], nil
}

func (a *App) sessionRunBasename(stage sessionStage) (string, error) {
	run := filepath.Base(filepath.Dir(stage.Root))
	expected, err := filepath.Abs(filepath.Join(a.dir, sessionRunsDir, run, "BepInEx"))
	if err != nil || !sessionRunName.MatchString(run) || !filepath.IsAbs(stage.Root) || filepath.Clean(stage.Root) != expected {
		return "", errors.New("the session run directory is outside Player Sync storage")
	}
	return run, nil
}

const fieldRadioDir = sessionPackageDir + sessionFieldTerminal + "/"
const fieldRadioFile = fieldRadioDir + "stations.json"
const fieldRadioDLL = "82469d78124ef77010903e40953c13a5a9b39f9fc2da204aff87c23b9571426b"
const fieldRadioDefault = "06522d9db2d9dcc04a2799ba0a31b6195ce41f104cd75dd3c2ceaf0d984e95bc"

// Field Terminal 1.1.0 creates this exact radio list at world entry.
// Check the original inventory, since the walk consumes verified DLL entries.
func verifiedFieldRadio(ctx context.Context, root *os.Root, stage sessionStage, name string) bool {
	if !stage.launched || name != fieldRadioFile {
		return false
	}
	for _, f := range stage.files {
		if f.Path == fieldRadioDir+"FieldTerminal.dll" && f.SHA256 == fieldRadioDLL {
			data, err := sessionSourceFile(ctx, root, nil, name, 7956)
			return err == nil && ctx.Err() == nil && syncDigest(data) == fieldRadioDefault
		}
	}
	return false
}

// These files are generated locally by ARCHITECT. They are never sent,
// cached or included in the signed inventory.
func sessionGeneratedSetting(ctx context.Context, root *os.Root, name string) bool {
	switch path.Base(name) {
	case "ARCHITECT_keybinds.json", "CompartmentRecolor_targets.json":
		data, err := sessionSourceFile(ctx, root, nil, name, 64<<10)
		if err != nil || ctx.Err() != nil {
			return false
		}
		data = bytes.TrimSpace(bytes.TrimPrefix(data, []byte{0xef, 0xbb, 0xbf}))
		return len(data) > 0 && data[0] == '{' && json.Valid(data)
	}
	return false
}

func (a *App) verifySessionStage(ctx context.Context, stage sessionStage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	run, err := a.sessionRunBasename(stage)
	if err != nil {
		return err
	}
	if len(stage.files) == 0 || stage.Digest != sessionFilesDigest(stage.files) {
		return errors.New("the staged session has no verified file inventory")
	}
	folder, err := a.privateSessionDir(sessionRunsDir, false)
	if err != nil {
		return err
	}
	defer folder.Close()
	if err := verifySessionFolders(folder, run+"/BepInEx"); err != nil {
		return err
	}
	root, err := folder.OpenRoot(run + "/BepInEx")
	if err != nil {
		return err
	}
	defer root.Close()
	if !stage.launched {
		for _, name := range slices.Sorted(maps.Keys(stage.diagnosticDigests)) {
			digest := stage.diagnosticDigests[name]
			data, err := readLocalDiagnosticConfig(ctx, root, name)
			if cancel := ctx.Err(); cancel != nil {
				return cancel
			}
			if err != nil {
				return a.auditSessionStageSettings("diagnostics", false, classifySessionSettingsRead(err))
			}
			if syncDigest(data) != digest {
				return a.auditSessionStageSettings("diagnostics", false, errSessionDiagnosticSettingsChange)
			}
			a.auditSessionStageSettings("diagnostics", false, nil)
		}
	}
	expect := make(map[string]sessionFile, len(stage.files))
	for _, f := range stage.files {
		expect[f.Path] = f
	}
	for _, expected := range stage.files {
		name := expected.Path
		base := sessionConfigForPath(name)
		if base == nil {
			continue
		}
		schema := sessionConfigForOwner(name, stage.configOwners)
		if schema == nil {
			return a.auditSessionStageSettings(base.pluginID, false, errSessionSettingsMalformed)
		}
		retried, err := readStagedSessionConfig(ctx, root, name, stage.launched, readStagedSessionConfigLeaf, func(data []byte) error {
			return checkStagedSessionConfig(schema, expected, stage.personalConfigDigests[name], stage.launched, data)
		})
		if err := a.auditSessionStageSettings(schema.pluginID, retried, classifySessionSettingsRead(err)); err != nil {
			return err
		}
		delete(expect, name)
	}
	architectDir := ""
	for name := range expect {
		if modpackID(path.Base(name)) == "architect" {
			architectDir = path.Dir(name)
			break
		}
	}
	for _, location := range []string{"core", "plugins", "patchers"} {
		info, err := root.Lstat(location)
		if location == "patchers" && errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil || !info.IsDir() || bridgeReparse(info) {
			return errors.New("a staged session directory is unreadable or redirected")
		}
		count := 0
		err = fs.WalkDir(root.FS(), location, func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			count++
			if count > 4096 {
				return errors.New("the staged inventory exceeds the file count limit")
			}
			info, err := entry.Info()
			if err != nil || bridgeReparse(info) {
				return errors.New("the staged session contains a redirected file")
			}
			if entry.IsDir() {
				return nil
			}
			expected, ok := expect[name]
			if !ok {
				if stage.launched && architectDir != "" && path.Dir(name) == architectDir && sessionGeneratedSetting(ctx, root, name) {
					a.noteOnce("Temporary session generated settings", "info", "Verified local ARCHITECT settings created during play.", true)
					return nil
				}
				if name == fieldRadioFile {
					if verifiedFieldRadio(ctx, root, stage, name) {
						a.noteOnce("Temporary session radio verified", "info", "Verified the default Field Terminal station list created during play.", true)
						return nil
					}
					a.noteOnce("Temporary session radio rejected", "warn", "Field Terminal station list failed local verification.", true)
					return errors.New("the Field Terminal station list does not match the verified runtime default")
				}
				return errors.New("the session contains an unapproved executable or asset")
			}
			data, err := sessionSourceFile(ctx, root, nil, name, expected.Size)
			if err != nil || !expected.matches(data) {
				return errors.New("a staged session file changed")
			}
			delete(expect, name)
			return nil
		})
		if err != nil {
			return err
		}
	}
	if len(expect) != 0 {
		return errors.New("a staged session file is missing")
	}
	return ctx.Err()
}

func readStagedSessionConfigLeaf(ctx context.Context, root *os.Root, leaf string, identity fs.FileInfo) ([]byte, error) {
	return sessionSourceFileWithIdentity(ctx, root, nil, leaf, sessionConfigLimit, identity)
}

// Keep one opened config directory through both attempts. The path in the
// active stage and the leaf must still designate those same objects.
func readStagedSessionConfig(ctx context.Context, root *os.Root, name string, launched bool,
	read func(context.Context, *os.Root, string, fs.FileInfo) ([]byte, error), check func([]byte) error) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	config, err := openVortexDirectories(root, "config")
	if err != nil {
		return false, err
	}
	defer config.Close()
	opened, err := config.Stat(".")
	if err != nil {
		return false, err
	}
	sameDirectory := func() bool {
		current, err := root.Lstat("config")
		return err == nil && current.IsDir() && !bridgeReparse(current) && os.SameFile(opened, current)
	}
	leaf := path.Base(name)
	var before fs.FileInfo
	if launched {
		before, err = config.Lstat(leaf)
		if err != nil {
			return false, err
		}
	}
	readAndCheck := func(identity fs.FileInfo) error {
		data, err := read(ctx, config, leaf, identity)
		if cancel := ctx.Err(); cancel != nil {
			return cancel
		}
		if !sameDirectory() {
			return errSessionSourceUnstable
		}
		if err != nil {
			return err
		}
		return check(data)
	}
	err = readAndCheck(before)
	if !launched {
		return false, err
	}
	// BepInEx can leave an incomplete file between truncating and writing it.
	// Allow a grace period for that window and require evidence of a write
	// before rereading a stable but malformed snapshot.
	var changed *sessionSourceInPlaceWrite
	observedWrite := errors.As(err, &changed)
	if !observedWrite && !errors.Is(err, errSessionSettingsMalformed) &&
		!(before.Size() == 0 && errors.Is(err, errSessionSourceBounds)) {
		return false, err
	}
	timer := time.NewTimer(25 * time.Millisecond)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-timer.C:
	}
	if !sameDirectory() {
		return false, errSessionSourceUnstable
	}
	current, currentErr := config.Lstat(leaf)
	if currentErr != nil || !current.Mode().IsRegular() || bridgeReparse(current) || !os.SameFile(before, current) {
		return false, errSessionSourceUnstable
	}
	if current.Size() > sessionConfigLimit {
		return false, errSessionSourceBounds
	}
	if !observedWrite && sameVortexFile(before, current) {
		return false, err
	}
	return true, readAndCheck(before)
}

func classifySessionSettingsRead(err error) error {
	switch {
	case err == nil,
		errors.Is(err, errSessionSettingsMalformed),
		errors.Is(err, errSessionGameplayChanged),
		errors.Is(err, errSessionStagedSettingsChanged):
		return err
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, errSessionSourceUnstable):
		return errSessionSettingsUnstable
	case errors.Is(err, errSessionSourceBounds):
		return errSessionSettingsMalformed
	default:
		return errSessionSettingsUnreadable
	}
}

func (a *App) auditSessionStageSettings(schema string, retried bool, err error) error {
	a.mu.Lock()
	a.counters["Temporary session settings checks"]++
	if err == nil {
		a.counters["Temporary session settings verified"]++
	}
	a.mu.Unlock()
	if retried {
		a.sessionAudit("settings reread", "info", "Repeated verification after finding a write to the same settings file.")
	}
	switch {
	case err == nil, errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	default:
		// schema is the reviewed label or "diagnostics". Uploads carry only
		// the bounded reason code chosen from the sentinel error.
		a.sessionAudit("settings verification failed", "warn", err.Error()+" ("+schema+").")
		return err
	}
}

func (a *App) removeSessionStage(stage sessionStage) error {
	run, err := a.sessionRunBasename(stage)
	if err != nil {
		return err
	}
	folder, err := a.privateSessionDir(sessionRunsDir, false)
	if err != nil {
		return err
	}
	defer folder.Close()
	if err := verifySessionFolders(folder, run); err != nil {
		return err
	}
	return folder.RemoveAll(run)
}

func verifySessionFolders(root *os.Root, dir string) error {
	rel := "."
	for _, part := range strings.Split(dir, "/") {
		rel = path.Join(rel, part)
		info, err := root.Lstat(rel)
		if err != nil || !info.IsDir() || bridgeReparse(info) {
			return errors.New("the session directory is unreadable or redirected")
		}
	}
	return nil
}
