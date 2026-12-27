package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const (
	isolatedPlayStartupWait  = 90 * time.Second
	isolatedPlayProcessGrace = 5 * time.Second
)

type isolatedPlayView struct {
	ID        string   `json:"id"`
	Revision  string   `json:"revision"`
	Name      string   `json:"name"`
	Phase     string   `json:"phase"`
	Message   string   `json:"message"`
	CanPlay   bool     `json:"can_play"`
	Verified  bool     `json:"verified"`
	Loaded    int      `json:"loaded,omitempty"`
	Expected  int      `json:"expected,omitempty"`
	Recovered []string `json:"recovered,omitempty"`
}

// The candidate is scoped to one verified Vortex selection. Its local path and
// package keys never cross HTTP. App.mu guards all view and ownership changes.
type isolatedPlayCandidate struct {
	id, revision, instance, sourceID string
	profile                          nativeProfile
	phase, message                   string
	verified                         bool
	loaded, expected                 int
}

type isolatedPlayRuntime struct {
	candidate             *isolatedPlayCandidate
	priorBinding, binding string
	dispatched, deadline  time.Time
	firstProcessObserved  time.Time
	expected              map[string]bool
	sawGame               bool
	closedObservations    int
}

func (a *App) isolatedPlayViewLocked() *isolatedPlayView {
	candidate := a.profileInventory.prepared
	if candidate == nil {
		return nil
	}
	return &isolatedPlayView{
		ID: candidate.id, Revision: candidate.revision, Name: candidate.profile.Name,
		Phase: candidate.phase, Message: candidate.message,
		CanPlay: a.profileInventory.job == nil && !a.gameOpen && a.gameState == "closed" &&
			a.isolatedPlay == nil && (candidate.phase == "ready" || candidate.phase == "closed"),
		Verified: candidate.verified, Loaded: candidate.loaded, Expected: candidate.expected,
		Recovered: slices.Clone(candidate.profile.Recovered),
	}
}

func (a *App) isolatedPlayEventLocked(key, level, message string) {
	a.counters["Isolated profile "+key]++
	a.record(event{time.Now().UTC(), level, "Player Sync", message})
}

func (a *App) prepareInventoryIsolatedPlay(job *profileInventoryJob, form profileInventoryForm, result *profileInventoryView) {
	if len(result.Profiles) != 1 || result.Plan == nil || job.scope.manager != "vortex" {
		return
	}
	target := result.Profiles[0]
	if target.Source != "vortex" || !target.Active {
		return
	}
	a.mu.Lock()
	entry, selectionErr := knownInventoryProfile(a.profileInventory.entries, form.ID, form.Revision)
	current := a.profileInventory.job == job && a.profileInventoryScopeLocked() == job.scope
	blocked := a.sessionOwnsLaunchLocked() || a.hostLaunchActiveLocked() || a.initializationActiveLocked()
	a.mu.Unlock()
	if !current || selectionErr != nil || steamPathKey(entry.root) != steamPathKey(job.scope.root) {
		return
	}
	instance, sourceID, ok := strings.Cut(entry.nativeID, "/")
	if !ok || instance == "" || sourceID == "" {
		return
	}
	running, processErr := a.launchGameRunning(job.ctx)
	if blocked || processErr != nil || running {
		result.Result = "Close Planet Crafter and finish any current Player Sync session before preparing an isolated copy."
		return
	}
	a.flag("Isolated profile preparations started", "info", "Checking active Vortex files for recovery into an isolated profile.")
	profile, err := a.prepareVortexVerifiedProfile(job.ctx, entry.root, instance, sourceID, true)
	switch {
	case errors.Is(err, errVortexNoMisplacedDLLs):
		a.flag("Isolated profile preparations unnecessary", "info", "No verified misplaced Vortex DLLs were available for isolated recovery.")
		return
	case err != nil:
		result.Result = "Could not prepare an isolated copy from the current Vortex evidence. " + redact(err.Error())
		a.flag("Isolated profile preparations unresolved", "warn", "Verified Vortex recovery did not produce an isolated profile.")
		return
	}
	expected, _, err := a.verifyIsolatedProfileFiles(job.ctx, profile)
	if err != nil {
		result.Result = "The isolated copy did not pass file and dependency verification."
		a.flag("Isolated profile preparations unresolved", "warn", "The prepared copy could not be verified.")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.profileInventory.job != job || a.profileInventoryScopeLocked() != job.scope || job.ctx.Err() != nil {
		a.isolatedPlayEventLocked("preparations superseded", "warn", "An isolated copy was prepared after its local selection changed. It was left inactive.")
		return
	}
	if old := a.profileInventory.prepared; old != nil && old.profile.Root == profile.Root {
		a.counters["Isolated profile prepared copies reused"]++
	}
	message := "Verified isolated copy ready. Play it without changing the Vortex deployment."
	a.profileInventory.prepared = &isolatedPlayCandidate{
		id: form.ID, revision: form.Revision, instance: instance, sourceID: sourceID,
		profile: profile, phase: "ready", message: message, expected: len(expected),
	}
	result.Result = message
	a.isolatedPlayEventLocked("preparations completed", "info", "Prepared a verified isolated profile without changing the active Vortex deployment.")
}

// Reuse Managed's verifier for file hashes, dependency closure and snapshot
// confinement. Read actual assemblies for runtime proof because a package
// with verified bytes can lack cached plugin metadata.
func (a *App) verifyIsolatedProfileFiles(ctx context.Context, profile nativeProfile) (map[string]bool, string, error) {
	home := filepath.Join(a.dir, "Managed")
	rel, err := filepath.Rel(home, profile.Root)
	parts := strings.Split(filepath.ToSlash(rel), "/")
	invalid := errors.New("The isolated snapshot is unavailable, redirected or has changed.")
	if err != nil || len(parts) != 3 || parts[0] != "profiles" || !packProfileIDPattern.MatchString(parts[1]) || parts[2] != "BepInEx" {
		return nil, "", invalid
	}
	managed, err := openLocalInstallRoot(home)
	if err != nil {
		return nil, "", invalid
	}
	defer managed.Close()
	folder := path.Join(parts[0], parts[1])
	record, err := sessionSourceFile(ctx, managed, nil, folder+"/profile.json", managedInventoryRecordLimit)
	var stored nativeProfile
	if err != nil || json.Unmarshal(record, &stored) != nil || stored.SourceID != profile.SourceID ||
		stored.Instance != profile.Instance || !slices.Equal(stored.Keys, profile.Keys) ||
		len(stored.Keys) == 0 || len(stored.Keys) > modpackMaxEntries {
		return nil, "", invalid
	}
	var catalog nativeCatalog
	for _, key := range stored.Keys {
		if !modpackSHA256Pattern.MatchString(key) {
			return nil, "", invalid
		}
		pkg := readManagedInventoryPackage(ctx, managed, key)
		if pkg.Key == "" {
			return nil, "", invalid
		}
		catalog.Packages = append(catalog.Packages, pkg)
	}
	plan, err := resolveNative(catalog, stored.Keys)
	if err != nil || verifySessionFolders(managed, filepath.ToSlash(rel)) != nil {
		return nil, "", invalid
	}
	root, err := managed.OpenRoot(filepath.ToSlash(rel))
	if err != nil {
		return nil, "", invalid
	}
	defer root.Close()
	items, valid := verifyManagedInventory(ctx, root, profile.Root, plan)
	if !valid {
		return nil, "", invalid
	}
	dlls := packItemsByID(items)
	approved := make(map[string]sessionFile, len(items))
	for _, pkg := range plan {
		for member, digest := range pkg.Files {
			if !runtimePluginPath(member) {
				continue
			}
			id := modpackID(path.Base(member))
			if approved[id].Path != "" || dlls[id].SHA256 != digest {
				continue
			}
			info, err := root.Lstat(member)
			if err == nil && info.Mode().IsRegular() && !bridgeReparse(info) {
				approved[id] = sessionFile{Path: member, SHA256: digest, Size: info.Size()}
			}
		}
	}
	if len(approved) != len(items) {
		return nil, "", invalid
	}
	files := make([]sessionFile, 0, len(approved))
	for _, record := range approved {
		files = append(files, record)
	}
	slices.SortFunc(files, func(a, b sessionFile) int { return strings.Compare(a.Path, b.Path) })
	proof, err := runtimeInventoryProof(ctx, files, func(ctx context.Context, f sessionFile, limit int64) ([]byte, error) {
		return sessionSourceFile(ctx, root, nil, f.Path, limit)
	})
	if err != nil {
		return nil, "", invalid
	}
	bridge := dlls[modpackID(bridgeDLL)]
	if !proof.expected[bridge.SHA256] {
		return nil, "", errors.New("The isolated snapshot has no verifiable Player Sync runtime inventory.")
	}
	a.auditRuntimeInventory("Isolated Vortex profile", proof)
	binding, _ := readBindings(root, time.Now())
	return proof.expected, binding.Session, ctx.Err()
}

func (a *App) launchInventoryIsolatedPlay(ctx context.Context, form profileInventoryForm, scope profileInventoryScope) (string, error) {
	a.mu.Lock()
	candidate := a.profileInventory.prepared
	a.mu.Unlock()
	if candidate == nil || candidate.id != form.ID || candidate.revision != form.Revision {
		return "", errors.New("Validate the active Vortex profile again before launching its isolated copy.")
	}
	if !a.launchMu.TryLock() {
		return "", errors.New("A Steam launch is already in progress.")
	}
	defer a.launchMu.Unlock()
	running, err := a.launchGameRunning(ctx)
	if err != nil || running {
		return "", errors.New("Close Planet Crafter before starting the isolated copy.")
	}
	entries, err := a.freshInventorySelection(ctx, form, scope)
	if err != nil || len(entries) != 1 || !entries[0].Active || entries[0].Source != "vortex" ||
		steamPathKey(entries[0].root) != steamPathKey(scope.root) {
		return "", errors.New("The Vortex selection changed. Validate the active profile again.")
	}
	if err := a.verifyVortexVerifiedProfile(ctx, scope.root, candidate.instance, candidate.sourceID, candidate.profile); err != nil {
		return "", errors.New("Vortex no longer matches this isolated copy. Validate the active profile again.")
	}
	expected, prior, err := a.verifyIsolatedProfileFiles(ctx, candidate.profile)
	if err != nil {
		return "", err
	}
	prepared, err := a.prepareSessionLaunch(scope.root, scope.manager, candidate.profile.Root, "")
	if err != nil {
		return "", err
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	if err = a.verifySavedManager(scope.root, scope.manager); err != nil {
		return "", err
	}
	return a.startIsolatedPlay(ctx, prepared, candidate, expected, prior, func() error {
		if a.profileInventory.prepared != candidate || a.profileInventoryScopeLocked() != scope ||
			a.sessionOwnsLaunchLocked() || a.hostLaunchActiveLocked() || a.initializationActiveLocked() {
			return errors.New("The selected installation or launch state changed. Finish the current session and retry.")
		}
		return nil
	})
}

// Both local callers hold launchMu and operations. The shared dispatcher
// verifies Steam and the process list before publishing the runtime owner.
func (a *App) startIsolatedPlay(ctx context.Context, prepared sessionLaunch, candidate *isolatedPlayCandidate, expected map[string]bool, prior string, requireCurrent func() error) (string, error) {
	var run *isolatedPlayRuntime
	err := a.dispatchGameLaunch(ctx, prepared.command, steamLaunchBaseline{}, func(now time.Time) error {
		if err := requireCurrent(); err != nil {
			return err
		}
		if s := a.guestSession; s != nil && (!s.workerDone || s.stage.Root != "" ||
			s.retainedStage.Root != "" || s.cleaning || s.revalidating) {
			return errors.New("Wait for the previous temporary session to finish cleaning up.")
		}
		run = &isolatedPlayRuntime{
			candidate: candidate, priorBinding: prior, expected: expected,
			dispatched: now, deadline: now.Add(isolatedPlayStartupWait),
		}
		a.isolatedPlay = run
		candidate.phase, candidate.message = "launching", "Steam is opening the isolated copy. Waiting for the game and its loaded mods."
		candidate.expected, candidate.loaded, candidate.verified = len(expected), 0, false
		a.setSessionRuntimeRootLocked(prepared.runtimeRoot)
		return nil
	}, func(exitErr error) {
		if exitErr != nil {
			a.mu.Lock()
			if a.isolatedPlay == run {
				a.isolatedPlayEventLocked("launcher errors", "warn", "Steam reported a problem while opening the isolated profile.")
			}
			a.mu.Unlock()
		}
	})
	if err != nil {
		if run != nil {
			a.mu.Lock()
			a.finishIsolatedPlayLocked(run, "failed", "Steam could not start the isolated copy.")
			a.mu.Unlock()
		}
		return "", err
	}
	a.flag("Isolated profile launches dispatched", "info", "Dispatched the verified temporary profile through Steam.")
	return "Steam received the isolated launch. Waiting for the game and Player Sync bridge.", nil
}

// Positive closed observations retire the isolated runtime. Keep the
// launch reservation through Steam startup and brief process-list gaps.
func (a *App) observeIsolatedPlayProcessLocked(root string, running bool, processErr error, now time.Time) bool {
	run := a.isolatedPlay
	if run == nil || root != run.candidate.profile.Root || a.runtimeRoot != root {
		return false
	}
	if processErr != nil {
		a.counters["Isolated profile process checks unresolved"]++
		return true
	}
	if running {
		if !run.sawGame {
			run.sawGame = true
			run.firstProcessObserved = now
			run.candidate.phase = "running"
			run.candidate.message = "Planet Crafter opened. Waiting for verified loaded mods from the isolated copy."
			a.isolatedPlayEventLocked("game processes observed", "info", "Observed the Planet Crafter process after dispatching an isolated profile.")
		}
		if !run.candidate.verified && !now.Before(run.deadline) && run.candidate.phase == "running" {
			run.candidate.phase = "failed"
			run.candidate.message = "The game is open, but Player Sync could not verify the isolated loaded inventory. Close the game to release it."
			a.isolatedPlayEventLocked("runtime proofs unresolved", "warn", "An isolated launch did not report a matching loaded inventory before its deadline.")
		}
		run.closedObservations = 0
		return true
	}
	if now.Before(run.deadline) && (!run.sawGame ||
		(run.binding == "" && now.Sub(run.firstProcessObserved) < isolatedPlayProcessGrace)) {
		return true
	}
	run.closedObservations++
	if run.closedObservations < 2 {
		return true
	}
	if run.sawGame {
		a.finishIsolatedPlayLocked(run, "closed", "The isolated game closed. You can replay this verified copy.")
	} else {
		a.finishIsolatedPlayLocked(run, "failed", "Steam did not open the isolated copy. Validate again before retrying.")
	}
	return false
}

func (a *App) observeIsolatedPlayBridgeLocked(root string, f steamInviteBridgeForm, now time.Time) {
	run := a.isolatedPlay
	if run == nil || root != run.candidate.profile.Root || f.Session == run.priorBinding ||
		a.bindings.Generated < run.dispatched.Unix() || len(f.Loaded) == 0 ||
		(!now.Before(run.deadline) && !run.candidate.verified) {
		return
	}
	got := run.candidate
	got.loaded = len(f.Loaded)
	matched := (run.binding == "" || run.binding == f.Session) && steamInviteMatches(f.Loaded, run.expected)
	if matched && !got.verified {
		run.binding = f.Session
		got.verified = true
		got.phase = "running"
		got.message = fmt.Sprintf("Planet Crafter verified %d loaded plugin assemblies in the isolated profile.", len(run.expected))
		a.isolatedPlayEventLocked("runtime proofs verified", "info", "The game confirmed the isolated profile's expected plugin hashes.")
	} else if !matched && got.verified {
		got.verified = false
		got.phase, got.message = "failed", "The loaded inventory changed. Close the game before retrying the isolated copy."
		a.isolatedPlayEventLocked("runtime proof mismatches", "warn", "The isolated profile did not retain a matching loaded plugin inventory.")
	}
}

func (a *App) finishIsolatedPlayLocked(run *isolatedPlayRuntime, phase, message string) {
	if a.isolatedPlay != run {
		return
	}
	a.isolatedPlay = nil
	if a.runtimeRoot == run.candidate.profile.Root {
		a.setSessionRuntimeRootLocked("")
	}
	run.candidate.phase, run.candidate.message = phase, message
	if phase == "failed" {
		a.isolatedPlayEventLocked("launches failed", "warn", message)
	} else {
		a.isolatedPlayEventLocked("runtime released", "info", "Released the isolated runtime and restored observation of the selected installation.")
	}
}
