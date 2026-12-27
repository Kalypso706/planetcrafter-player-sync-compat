package desktop

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const sessionInboxConfigName = "session-inbox.json"
const sessionInboxReceiptName = ".playersync-inbox.json"
const sessionInboxMetadataLimit = 16 << 10

type sessionInboxReceipt struct {
	Version int    `json:"version"`
	Binding string `json:"binding"`
	Before  string `json:"before"`
	Payload string `json:"payload"`
}

func (a *App) startSessionInbox(ctx context.Context) {
	// Start from the local configuration. No HTTP request or Steam peer
	// can enroll a destination or supply either helper.
	go func() {
		root, err := os.OpenRoot(a.dir)
		if err != nil {
			return
		}
		data, err := sessionSourceFile(ctx, root, nil, sessionInboxConfigName, sessionInboxMetadataLimit)
		if errors.Is(err, fs.ErrNotExist) {
			root.Close()
			return
		}
		configPath := filepath.Join(root.Name(), sessionInboxConfigName)
		info, infoErr := root.Lstat(sessionInboxConfigName)
		root.Close()
		var config sessionInboxConfig
		if err != nil || infoErr != nil || !sessionInboxPrivate(info) ||
			!sessionInboxLocalFile(configPath, false) ||
			!decodeSessionJSON(data, sessionInboxMetadataLimit, &config) ||
			config.Version != 1 || !modpackSHA256Pattern.MatchString(config.PeerDigest) ||
			!sessionInboxLocalFile(config.Materializer, false) || !sessionInboxLocalFile(config.Archive, true) {
			a.flag("Session inbox enrollment refused", "warn", "The local session inbox enrollment or helpers could not be verified.")
			return
		}
		if _, err := hostR2ReadProfile(ctx, config.Root, "r2modman"); err != nil {
			a.flag("Session inbox enrollment refused", "warn", "The local session inbox profile could not be verified.")
			return
		}
		inbox := &sessionInboxRuntime{config: config, queue: make(chan sessionInboxCapture, 1)}
		a.mu.Lock()
		a.sessionInbox = inbox
		a.mu.Unlock()
		a.flag("Session inbox enrolled", "info", "One trusted Steam host can update the selected r2modman inbox after a verified guest session.")
		a.runSessionInbox(ctx, inbox, a.captureSessionInbox, a.publishSessionInbox)
	}()
}

func sessionInboxPrivate(info fs.FileInfo) bool {
	return info != nil && info.Mode().Perm()&0077 == 0 && !bridgeReparse(info)
}

func sessionInboxLocalFile(name string, executable bool) bool {
	if !filepath.IsAbs(name) || filepath.Clean(name) != name {
		return false
	}
	resolved, err := filepath.EvalSymlinks(name)
	if err != nil || resolved != name {
		return false
	}
	var stat unix.Stat_t
	if err := unix.Lstat(name, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFREG ||
		stat.Uid != uint32(os.Geteuid()) || stat.Nlink != 1 || stat.Mode&0022 != 0 {
		return false
	}
	return !executable || stat.Mode&0100 != 0
}

func sessionInboxBinding(config sessionInboxConfig) string {
	return syncDigest([]byte(config.Root + "\n" + config.PeerDigest))
}

func sessionInboxWorkspace(config sessionInboxConfig) (*os.Root, string, error) {
	profile := filepath.Dir(config.Root)
	game := filepath.Dir(filepath.Dir(profile))
	dir, err := openVortexAbsoluteDirectory(game)
	if err != nil {
		return nil, "", err
	}
	defer dir.Close()
	name := ".playersync-inbox-" + sessionInboxBinding(config)[:24]
	if err := dir.Mkdir(name, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return nil, "", err
	}
	info, err := dir.Lstat(name)
	if err != nil || !info.IsDir() || !sessionInboxPrivate(info) {
		return nil, "", errors.New("local session spool is redirected or not private")
	}
	workspace, err := dir.OpenRoot(name)
	return workspace, filepath.Join("profiles", filepath.Base(profile)), err
}

func (a *App) captureSessionInbox(ctx context.Context, config sessionInboxConfig, stage sessionStage) error {
	if err := a.verifySessionStage(ctx, stage); err != nil {
		return err
	}
	profile, err := hostR2ReadProfile(ctx, config.Root, "r2modman")
	if err != nil {
		return err
	}
	workspace, _, err := sessionInboxWorkspace(config)
	if err != nil {
		return err
	}
	defer workspace.Close()
	base, err := openVortexAbsoluteDirectory(filepath.Dir(config.Root))
	if err != nil {
		return err
	}
	defer base.Close()
	before, err := sessionInboxTreeDigest(ctx, base)
	if err != nil {
		return err
	}
	temp, err := os.MkdirTemp(workspace.Name(), "capture-")
	if err != nil {
		return err
	}
	leaf := filepath.Base(temp)
	defer workspace.RemoveAll(leaf)
	target, err := workspace.OpenRoot(leaf)
	if err != nil {
		return err
	}
	defer target.Close()
	if err := sessionInboxStage(ctx, stage, base, target); err != nil {
		return err
	}
	if !sessionInboxLocalFile(config.Materializer, false) {
		return errors.New("the local inbox materializer is unavailable")
	}
	if err := exec.CommandContext(ctx, "/usr/bin/python3", "-I", config.Materializer,
		"--stage", temp, "--base", base.Name(), "--session", temp, "--apply").Run(); err != nil {
		return errors.New("the admitted profile could not be represented in r2modman")
	}
	if err := target.Remove(sessionRecoveryReceiptName); err != nil {
		return err
	}
	if err := target.Remove("BepInEx/LogOutput.log"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err := sessionInboxVerifyPayload(ctx, target, stage); err != nil {
		return err
	}
	nowProfile, err := hostR2ReadProfile(ctx, config.Root, "r2modman")
	if err != nil || nowProfile.metadata != profile.metadata || !os.SameFile(nowProfile.identity, profile.identity) {
		return errors.New("the inbox manager profile changed during staging")
	}
	payload, err := sessionInboxTreeDigest(ctx, target)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(sessionInboxReceipt{1, sessionInboxBinding(config), before, payload})
	if err != nil {
		return err
	}
	if err := syncWrite(target, sessionInboxReceiptName, raw); err != nil {
		return err
	}
	if _, err := workspace.Lstat("pending"); errors.Is(err, fs.ErrNotExist) {
		return workspace.Rename(leaf, "pending")
	}
	return sessionInboxSwap(workspace, leaf, workspace, "pending")
}

func sessionInboxStage(ctx context.Context, stage sessionStage, base, target *os.Root) error {
	root, err := openVortexAbsoluteDirectory(stage.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	for _, folder := range []string{"BepInEx/config", "BepInEx/core", "BepInEx/plugins", "_state"} {
		if err := target.MkdirAll(folder, 0700); err != nil {
			return err
		}
	}
	for _, name := range []string{"doorstop_config.ini", "winhttp.dll", "_state/installation_state.yml"} {
		data, err := sessionSourceFile(ctx, base, nil, name, 2<<20)
		if err != nil {
			return err
		}
		if err := syncWrite(target, name, data); err != nil {
			return err
		}
	}
	files := slices.Clone(stage.files)
	for _, file := range files {
		name := file.Path
		var data []byte
		if sessionConfigForPath(name) != nil {
			schema := sessionConfigForOwner(name, stage.configOwners)
			_, err := readStagedSessionConfig(ctx, root, name, true, readStagedSessionConfigLeaf, func(config []byte) error {
				projected, err := canonicalSessionConfig(schema, config)
				if err != nil {
					return errSessionSettingsMalformed
				}
				if !file.matchesConfig(schema, projected) {
					return errors.New("the admitted gameplay settings changed during inbox capture")
				}
				data = projected
				return nil
			})
			if err != nil {
				return err
			}
			if stage.personalConfigDigests[name] != "" {
				local, err := sessionSourceFile(ctx, base, nil, path.Join("BepInEx", name), sessionConfigLimit)
				if err != nil {
					return err
				}
				merged, count, _ := mergeSessionPersonal(schema, data, local)
				if count > 0 {
					data = merged
				}
			}
		} else {
			var err error
			data, err = sessionSourceFile(ctx, root, nil, name, file.Size)
			if err != nil || !file.matches(data) {
				return errors.New("an admitted plugin, loader or asset changed during inbox capture")
			}
		}
		destination := path.Join("BepInEx", name)
		if err := target.MkdirAll(path.Dir(destination), 0700); err != nil {
			return err
		}
		if err := syncWrite(target, destination, data); err != nil {
			return err
		}
	}
	if err := sessionInboxCopyLocal(ctx, base, target, "BepInEx/config", true); err != nil {
		return err
	}
	if err := sessionInboxCopyLocal(ctx, base, target, "BepInEx/PlayerSync", false); err != nil {
		return err
	}
	if log, err := sessionSourceFile(ctx, root, nil, "LogOutput.log", 2<<20); err == nil {
		var loading bytes.Buffer
		for _, line := range bytes.Split(log, []byte("\n")) {
			if len(line) <= 240 && bytes.HasPrefix(line, []byte("[Info   :   BepInEx] Loading [")) {
				loading.Write(line)
				loading.WriteByte('\n')
			}
		}
		if err := syncWrite(target, "BepInEx/LogOutput.log", loading.Bytes()); err != nil {
			return err
		}
	}
	return writeSessionRecoveryReceipt(target, ".", "profile", files)
}

// The inbox remains the same local profile. Preserve its private configuration
// and its own Player Sync records. The verified host settings already occupy
// their original paths, so they take precedence over an older local config.
func sessionInboxCopyLocal(ctx context.Context, base, target *os.Root, folder string, configOnly bool) error {
	if _, err := base.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	count := 0
	total := int64(0)
	return fs.WalkDir(base.FS(), folder, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		count++
		if count > 4096 || entry.Type()&fs.ModeSymlink != 0 {
			return errors.New("the local inbox settings or records are redirected or exceed the file count limit")
		}
		if entry.IsDir() {
			return ctx.Err()
		}
		if configOnly && !strings.EqualFold(path.Ext(name), ".cfg") {
			return nil
		}
		if _, err := target.Lstat(name); err == nil && configOnly {
			return nil
		}
		data, err := sessionSourceFile(ctx, base, nil, name, min(8<<20, sessionMaxBytes-total))
		if err != nil {
			return err
		}
		total += int64(len(data))
		if err := target.MkdirAll(path.Dir(name), 0700); err != nil {
			return err
		}
		return syncWrite(target, name, data)
	})
}

func sessionInboxTreeDigest(ctx context.Context, dir *os.Root) (string, error) {
	hash := sha256.New()
	total := int64(0)
	count := 0
	err := fs.WalkDir(dir.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		switch name {
		case "BepInEx/cache":
			if entry.IsDir() {
				return fs.SkipDir
			}
		case "BepInEx/LogOutput.log", sessionInboxReceiptName:
			if entry.Type().IsRegular() {
				return nil
			}
		}
		count++
		info, err := entry.Info()
		if err != nil || bridgeReparse(info) || count > 4096 {
			return errors.New("the session inbox inventory is redirected or exceeds its size limit")
		}
		if info.IsDir() {
			return nil
		}
		data, err := sessionSourceFile(ctx, dir, nil, name, sessionMaxBytes-total)
		if err != nil {
			return err
		}
		total += int64(len(data))
		fmt.Fprintf(hash, "%q %s\n", name, syncDigest(data))
		return nil
	})
	return hex.EncodeToString(hash.Sum(nil)), err
}

func sessionInboxVerifyPayload(ctx context.Context, dir *os.Root, stage sessionStage) error {
	hashes := make(map[string]int, len(stage.files))
	for _, file := range stage.files {
		if schema := sessionConfigForOwner(file.Path, stage.configOwners); schema != nil {
			data, err := sessionSourceFile(ctx, dir, nil, path.Join("BepInEx", file.Path), sessionConfigLimit)
			if err != nil || !matchStagedSessionConfig(schema, file, "", true, data) {
				return errors.New("the inbox materializer changed verified gameplay settings")
			}
		} else {
			hashes[file.SHA256]++
		}
	}
	total := int64(0)
	count := 0
	for _, folder := range []string{"core", "plugins", "patchers"} {
		err := fs.WalkDir(dir.FS(), path.Join("BepInEx", folder), func(name string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			count++
			if count > 4096 || entry.Type()&fs.ModeSymlink != 0 {
				return errors.New("the inbox materializer returned a redirected or oversized inventory")
			}
			if entry.IsDir() {
				return nil
			}
			data, err := sessionSourceFile(ctx, dir, nil, name, sessionMaxBytes-total)
			if err != nil {
				return err
			}
			total += int64(len(data))
			digest := syncDigest(data)
			if hashes[digest] == 0 {
				return errors.New("the inbox materializer included an unverified plugin or asset")
			}
			hashes[digest]--
			return nil
		})
		if err != nil && !(folder == "patchers" && errors.Is(err, fs.ErrNotExist)) {
			return err
		}
	}
	for _, remaining := range hashes {
		if remaining != 0 {
			return errors.New("the inbox materializer omitted a verified plugin or asset")
		}
	}
	return nil
}

func (a *App) publishSessionInbox(ctx context.Context, config sessionInboxConfig) (bool, error) {
	a.mu.Lock()
	selected := a.config.Root == config.Root && selectedManager(a.config, config.Root) == "r2modman"
	busy := a.gameOpen || a.sessionOwnsLaunchLocked() || a.gameLaunch != nil
	a.mu.Unlock()
	if !selected || busy {
		return false, nil
	}
	workspace, profileName, err := sessionInboxWorkspace(config)
	if err != nil {
		return false, err
	}
	defer workspace.Close()
	info, err := workspace.Lstat("pending")
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.IsDir() || !sessionInboxPrivate(info) {
		return false, errors.New("The staged inbox directory could not be verified.")
	}
	pending, err := workspace.OpenRoot("pending")
	if err != nil {
		return false, errors.New("The staged inbox could not be opened.")
	}
	defer pending.Close()
	var receipt sessionInboxReceipt
	raw, err := sessionSourceFile(ctx, pending, nil, sessionInboxReceiptName, sessionInboxMetadataLimit)
	if err != nil || !decodeSessionJSON(raw, sessionInboxMetadataLimit, &receipt) || receipt.Version != 1 ||
		receipt.Binding != sessionInboxBinding(config) ||
		!modpackSHA256Pattern.MatchString(receipt.Before) || !modpackSHA256Pattern.MatchString(receipt.Payload) {
		return false, errors.New("The staged inbox receipt could not be verified.")
	}
	if ready, err := a.sessionInboxProcessesIdle(ctx); !ready || err != nil {
		return false, err
	}
	profile, err := hostR2ReadProfile(ctx, config.Root, "r2modman")
	if err != nil {
		return false, errors.New("r2modman could not confirm the inbox profile is idle.")
	}
	game, err := openVortexAbsoluteDirectory(profile.location)
	if err != nil {
		return false, err
	}
	defer game.Close()
	base, err := game.OpenRoot(profileName)
	if err != nil {
		return false, err
	}
	defer base.Close()
	before, err := sessionInboxTreeDigest(ctx, base)
	if err != nil {
		return false, errors.New("The existing inbox profile could not be verified.")
	}
	if before == receipt.Payload {
		return false, workspace.RemoveAll("pending")
	}
	if before != receipt.Before {
		return false, errors.New("The inbox profile changed after the session was saved. The pending update was kept.")
	}
	if err := sessionInboxCompare(ctx, pending, receipt.Payload); err != nil {
		return false, err
	}
	library, libraryRevision, updateLibrary, err := a.prepareSessionInboxLibrary(config.Root, filepath.Join(pending.Name(), "BepInEx"))
	if err != nil {
		return false, err
	}
	if err := a.archiveSessionInbox(ctx, config, base.Name()); err != nil {
		return false, err
	}

	a.launchMu.Lock()
	defer a.launchMu.Unlock()
	a.operations.Lock()
	defer a.operations.Unlock()
	if err := a.verifySavedManager(config.Root, "r2modman"); err != nil {
		return false, errors.New("The inbox selection changed before publication.")
	}
	if err := sessionInboxCompare(ctx, base, receipt.Before); err != nil {
		return false, err
	}
	if err := sessionInboxCompare(ctx, pending, receipt.Payload); err != nil {
		return false, err
	}
	current, err := hostR2ReadProfile(ctx, config.Root, "r2modman")
	if err != nil || current.metadata != profile.metadata || !os.SameFile(current.identity, profile.identity) {
		return false, errors.New("The inbox profile changed before publication.")
	}
	if ready, err := a.sessionInboxProcessesIdle(ctx); err != nil || !ready {
		return false, err
	}
	a.mu.Lock()
	busy = a.gameOpen || a.sessionOwnsLaunchLocked() || a.gameLaunchBlockedLocked(steamLaunchBaseline{}, time.Now()) != nil
	a.mu.Unlock()
	if busy {
		return false, nil
	}
	if _, revision, err := loadPackLibrary(a.dir); err != nil || revision != libraryRevision {
		return false, errors.New("The saved ModPack library changed before inbox publication. The pending update was kept.")
	}
	if err := sessionInboxSwap(workspace, "pending", game, profileName); err != nil {
		return false, errors.New("The verified inbox could not be exchanged atomically. The existing profile was kept.")
	}
	deployed, err := game.OpenRoot(profileName)
	if err == nil {
		err = sessionInboxCompare(ctx, deployed, receipt.Payload)
		_ = deployed.Close()
	}
	if err == nil {
		_, err = hostR2ReadProfile(ctx, config.Root, "r2modman")
	}
	if err == nil && updateLibrary {
		_, err = savePackLibrary(a.dir, libraryRevision, library)
	}
	if err != nil {
		if rollback := sessionInboxSwap(workspace, "pending", game, profileName); rollback != nil {
			return false, errors.New("The inbox could not be verified after installation. The archived revision and both trees were retained.")
		}
		return false, errors.New("The inbox files or ModPack snapshot could not be committed. The previous profile was restored.")
	}
	if err := workspace.RemoveAll("pending"); err != nil {
		a.flag("Session inbox retired files retained", "warn", "The inbox was updated, but its retired folder could not be cleaned up.")
	}
	a.mu.Lock()
	if job := a.profileInventory.job; job != nil {
		job.cancel()
	}
	a.profileInventory = profileInventoryState{scope: a.profileInventoryScopeLocked(), view: profileInventoryEmpty()}
	a.counters["Session inbox profile inventory invalidated"]++
	if updateLibrary {
		a.counters["Session inbox ModPack snapshots refreshed"]++
	}
	a.mu.Unlock()
	a.signalRefresh()
	return true, nil
}

// An inbox can be a manager-only profile. When a saved ModPack is bound, its
// active snapshot and library entry must agree and belong to this one root.
func (a *App) prepareSessionInboxLibrary(root, staged string) (packLibrary, string, bool, error) {
	library, revision, err := loadPackLibrary(a.dir)
	if err != nil {
		return library, revision, false, errors.New("The saved ModPack library could not be verified for inbox publication.")
	}
	active := library.Activations[root].Active
	if active == nil {
		return library, revision, false, nil
	}
	index := findPackProfile(library.Profiles, active.ID)
	if index == -1 || active.Name != filepath.Base(filepath.Dir(root)) ||
		!samePackTarget(*active, library.Profiles[index]) {
		return library, revision, false, errors.New("The inbox activation and saved ModPack do not match. The pending update was kept.")
	}
	for otherRoot, activation := range library.Activations {
		if otherRoot != root && activation.Active != nil && activation.Active.ID == active.ID {
			return library, revision, false, errors.New("The inbox ModPack is active on another installation. The pending update was kept.")
		}
	}
	items, warnings, err := inventoryPackItems(staged)
	if err != nil || len(warnings) != 0 || len(items) == 0 {
		return library, revision, false, errors.New("The staged inbox could not be captured as a complete ModPack inventory.")
	}
	prior := packItemsByID(active.Items)
	for i := range items {
		item := &items[i]
		if item.SHA256 == "" {
			return library, revision, false, errors.New("The staged inbox ModPack contains a plugin without a verified checksum.")
		}
		if old, ok := prior[item.ID]; ok && old.SHA256 == item.SHA256 {
			*item = old
		}
		item.Role = capturedPackRole(*item)
	}
	items, err = normalizePackItems(items)
	if err != nil {
		return library, revision, false, errors.New("The staged inbox ModPack inventory could not be normalized.")
	}
	if slices.Equal(active.Items, items) {
		return library, revision, false, nil
	}
	update := *active
	update.Items = items
	library.Profiles[index] = update
	library.Activations[root] = packActivation{Active: &update, Previous: active}
	return library, revision, true, nil
}

func sessionInboxCompare(ctx context.Context, root *os.Root, digest string) error {
	if actual, err := sessionInboxTreeDigest(ctx, root); err != nil || actual != digest {
		return errors.New("The inbox files changed before publication.")
	}
	return nil
}

func (a *App) sessionInboxProcessesIdle(ctx context.Context) (bool, error) {
	game, err := a.launchGameRunning(ctx)
	if err != nil {
		return false, errors.New("Planet Crafter’s process state could not be verified.")
	}
	checkManager := a.checkHostManager
	if checkManager == nil {
		checkManager = hostR2ManagerRunning
	}
	manager, err := checkManager(ctx, "r2modman")
	if err != nil {
		return false, errors.New("r2modman’s process state could not be verified.")
	}
	return !game && !manager, nil
}

func (a *App) archiveSessionInbox(ctx context.Context, config sessionInboxConfig, profile string) error {
	if !sessionInboxLocalFile(config.Archive, true) {
		return errors.New("The local inbox archive helper is unavailable.")
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	out, err := exec.CommandContext(ctx, config.Archive, profile).Output()
	var receipt struct {
		IDs    []string `json:"ids"`
		SHA256 string   `json:"sha256"`
	}
	if err != nil || !decodeSessionJSON(out, sessionInboxMetadataLimit, &receipt) ||
		!modpackSHA256Pattern.MatchString(receipt.SHA256) || len(receipt.IDs) == 0 || len(receipt.IDs) > 64 {
		return errors.New("The previous inbox profile could not be archived. The pending update was kept.")
	}
	for _, id := range receipt.IDs {
		if !strings.HasPrefix(id, "lb-") || strings.IndexFunc(id, func(r rune) bool {
			return r != '-' && !(r >= '0' && r <= '9' || r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z')
		}) >= 0 {
			return errors.New("The local inbox archive receipt was malformed.")
		}
	}
	a.flag("Session inbox previous profile archived", "info", "Archived the prior inbox profile. Recovery IDs "+strings.Join(receipt.IDs, ", "))
	return nil
}

func sessionInboxSwap(left *os.Root, child string, right *os.Root, target string) error {
	// Root FDs keep the verified parents anchored for the single exchange.
	l, err := left.Open(".")
	if err != nil {
		return err
	}
	defer l.Close()
	r, err := right.Open(".")
	if err != nil {
		return err
	}
	defer r.Close()
	return unix.Renameat2(int(l.Fd()), child, int(r.Fd()), target, unix.RENAME_EXCHANGE)
}
