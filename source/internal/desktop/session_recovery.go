package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

const (
	sessionRecoveryReceiptName = "PlayerSync-stage.json"
	sessionRecoveryDispatch    = "PlayerSync-launch.json"
	sessionRecoveredDir        = "session-recovered"
	sessionRecoveryReceiptCap  = 128 << 10
	sessionRecoveryScanCap     = 128
	// A launch accepted by Steam can outlive the desktop that dispatched it.
	sessionRecoveryGrace = 2 * guestSessionLaunchWait
)

type sessionRecoveryReceipt struct {
	Version int           `json:"version"`
	Run     string        `json:"run"`
	PID     int           `json:"pid"`
	Files   []sessionFile `json:"files"`
}

func writeSessionRecoveryReceipt(runs *os.Root, temporary, run string, files []sessionFile) error {
	data, err := json.Marshal(sessionRecoveryReceipt{Version: 1, Run: run, PID: os.Getpid(), Files: files})
	if err != nil {
		return err
	}
	if len(data) > sessionRecoveryReceiptCap {
		return errors.New("the temporary session recovery receipt exceeds the file limit")
	}
	return syncWrite(runs, path.Join(temporary, sessionRecoveryReceiptName), data)
}

func readSessionRecoveryReceipt(ctx context.Context, dir *os.Root, run string) (sessionRecoveryReceipt, error) {
	raw, err := sessionSourceFile(ctx, dir, nil, sessionRecoveryReceiptName, sessionRecoveryReceiptCap)
	var receipt sessionRecoveryReceipt
	if err != nil || !decodeSessionJSON(raw, sessionRecoveryReceiptCap, &receipt) ||
		receipt.Version != 1 || receipt.Run != run || receipt.PID <= 0 ||
		len(receipt.Files) == 0 || len(receipt.Files) > sessionMaxFiles+64 {
		return sessionRecoveryReceipt{}, errors.New("the temporary session recovery receipt could not be verified")
	}
	return receipt, nil
}

func (a *App) markSessionRecoveryLaunch(ctx context.Context, stage sessionStage) error {
	run, err := a.sessionRunBasename(stage)
	if err != nil {
		return err
	}
	runs, err := a.privateSessionDir(sessionRunsDir, false)
	if err != nil {
		return err
	}
	defer runs.Close()
	stageDir, err := runs.OpenRoot(run)
	if err != nil {
		return err
	}
	defer stageDir.Close()
	receipt, err := readSessionRecoveryReceipt(ctx, stageDir, run)
	if err != nil || receipt.PID != os.Getpid() || sessionFilesDigest(receipt.Files) != stage.Digest {
		return errors.New("the prepared session recovery receipt changed before launch")
	}
	dispatchedAt, err := json.Marshal(time.Now().UTC())
	if err != nil {
		return err
	}
	return putSessionBlob(stageDir, sessionRecoveryDispatch, dispatchedAt)
}

func (a *App) recoverSessionRuns(ctx context.Context) {
	for {
		if !a.recoverSessionRunsOnce(ctx, time.Now(), sessionRecoveryOwnerGone) {
			return
		}
		timer := time.NewTimer(30 * time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

// The caller can retry a run after the game closes or a pending Steam launch
// has had time to complete. Ambiguous folders remain in place for review.
func (a *App) recoverSessionRunsOnce(ctx context.Context, now time.Time, ownerGone func(int) (bool, error)) bool {
	runs, err := a.privateSessionDir(sessionRunsDir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return false
	}
	if err != nil {
		a.sessionAudit("recovery unavailable", "warn", "Player Sync could not open its private session storage for recovery.")
		return false
	}
	defer runs.Close()
	dir, err := runs.Open(".")
	if err != nil {
		a.sessionAudit("recovery unreadable", "warn", "Player Sync could not read its private session storage.")
		return false
	}
	entries, err := dir.ReadDir(sessionRecoveryScanCap + 1)
	dir.Close()
	if err != nil && !errors.Is(err, io.EOF) || len(entries) > sessionRecoveryScanCap {
		a.sessionAudit("recovery scan incomplete", "warn", "Player Sync left its private session storage intact because the recovery scan was incomplete.")
		return false
	}
	if len(entries) == 0 || ctx.Err() != nil {
		return false
	}
	a.mu.Lock()
	a.counters["Temporary session recovery checks"]++
	a.mu.Unlock()
	if !a.launchMu.TryLock() {
		return true
	}
	defer a.launchMu.Unlock()
	if !a.operations.TryLock() {
		return true
	}
	defer a.operations.Unlock()

	a.mu.Lock()
	active := a.runtimeRoot != "" || a.guestSession != nil &&
		(!a.guestSession.workerDone || a.sessionOwnsLaunchLocked())
	a.mu.Unlock()
	if active {
		return true
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil || running {
		a.noteOnce("Temporary session recovery deferred", "info", "Player Sync will check interrupted sessions again after it can confirm Planet Crafter is closed.", true)
		return true
	}
	a.noteOnce("Temporary session recovery deferred", "info", "", false)

	pending, unrecognized := false, false
	for _, entry := range entries {
		if ctx.Err() != nil {
			return false
		}
		name := entry.Name()
		run := strings.TrimPrefix(name, ".")
		if !entry.IsDir() || !sessionRunName.MatchString(run) {
			unrecognized = true
			continue
		}
		rec, info, err := verifySessionRecoveryOwner(ctx, runs, name, run, now, ownerGone)
		switch {
		case err != nil:
			unrecognized = true
		case !rec:
			pending = true
		default:
			running, err := a.launchGameRunning(ctx)
			if err != nil || running {
				a.noteOnce("Temporary session recovery deferred", "info", "Player Sync will check interrupted sessions again after it can confirm Planet Crafter is closed.", true)
				return true
			}
			if err := a.archiveSessionRun(name, run, info); err != nil {
				a.sessionAudit("recovery archive failed", "warn", "Player Sync kept an interrupted session in place because it could not move it into private recovery storage.")
				continue
			}
			a.sessionAudit("recovered", "info", "Moved an interrupted session into private recovery storage. Use a fresh invitation to continue.")
		}
	}
	a.noteOnce("Temporary session recovery needs review", "warn", "Player Sync preserved session folders whose ownership could not be verified.", unrecognized)
	return pending
}

func verifySessionRecoveryOwner(ctx context.Context, runs *os.Root, name, run string, now time.Time, ownerGone func(int) (bool, error)) (bool, os.FileInfo, error) {
	info, err := runs.Lstat(name)
	if err != nil || !info.IsDir() || bridgeReparse(info) ||
		(runtime.GOOS != "windows" && info.Mode().Perm()&0077 != 0) {
		return false, nil, errors.New("the interrupted session is not private")
	}
	dir, err := runs.OpenRoot(name)
	if err != nil {
		return false, nil, err
	}
	defer dir.Close()
	receipt, err := readSessionRecoveryReceipt(ctx, dir, run)
	if err != nil {
		return false, nil, err
	}
	gone, err := ownerGone(receipt.PID)
	if err != nil || !gone {
		return false, nil, err
	}
	raw, err := sessionSourceFile(ctx, dir, nil, sessionRecoveryDispatch, 128)
	if err == nil {
		var dispatch time.Time
		if !decodeSessionJSON(raw, 128, &dispatch) || dispatch.IsZero() {
			return false, nil, errors.New("invalid temporary session launch marker")
		}
		if now.Before(dispatch.Add(sessionRecoveryGrace)) {
			return false, nil, nil
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, nil, err
	}

	// Verify the loader and Player Sync bridge against the local receipt.
	// Mods can add logs and settings during play. Archiving the whole run
	// preserves those files for review without trusting or launching them.
	verify := map[string]bool{"core/BepInEx.Preloader.dll": false, sessionHostDir + bridgeDLL: false}
	for _, file := range receipt.Files {
		matched := ""
		for key := range verify {
			if strings.EqualFold(file.Path, key) {
				matched = key
				break
			}
		}
		if matched == "" {
			continue
		}
		if verify[matched] || file.Size <= 0 || file.Size > addonDLLLimit || !modpackSHA256Pattern.MatchString(file.SHA256) {
			return false, nil, errors.New("invalid temporary session recovery inventory")
		}
		data, err := sessionSourceFile(ctx, dir, nil, "BepInEx/"+file.Path, file.Size)
		if err != nil || !file.matches(data) {
			return false, nil, errors.New("the temporary session recovery inventory changed")
		}
		verify[matched] = true
	}
	for _, ok := range verify {
		if !ok {
			return false, nil, errors.New("the temporary session recovery inventory is incomplete")
		}
	}
	return true, info, nil
}

func (a *App) archiveSessionRun(name, run string, expected os.FileInfo) error {
	recovered, err := a.privateSessionDir(sessionRecoveredDir, true)
	if err != nil {
		return err
	}
	defer recovered.Close()
	if _, err := recovered.Lstat(run); !errors.Is(err, fs.ErrNotExist) {
		return errors.New("the temporary session recovery destination is occupied")
	}
	recoveryInfo, err := recovered.Stat(".")
	if err != nil {
		return err
	}
	// Use a common rooted descriptor for the atomic move. Both parent
	// directories have already passed the private storage check.
	base, err := os.OpenRoot(a.dir)
	if err != nil {
		return err
	}
	defer base.Close()
	src := filepath.Join(sessionRunsDir, name)
	dst := filepath.Join(sessionRecoveredDir, run)
	sourceInfo, err := base.Lstat(src)
	if err != nil || !os.SameFile(sourceInfo, expected) || bridgeReparse(sourceInfo) {
		return errors.New("the temporary session changed during recovery")
	}
	destinationInfo, err := base.Lstat(sessionRecoveredDir)
	if err != nil || !os.SameFile(destinationInfo, recoveryInfo) || bridgeReparse(destinationInfo) {
		return errors.New("the temporary session recovery directory changed")
	}
	return base.Rename(src, dst)
}
