package desktop

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"strings"
	"time"
)

const (
	guestCacheReadLimit = 10 * sessionMaxFiles
	guestCacheJobLimit  = 30 * time.Second
)

type guestCacheRef struct {
	Digest string `json:"sha256"`
	Size   int64  `json:"size"`
}

func (r guestCacheRef) valid() bool {
	return modpackSHA256Pattern.MatchString(r.Digest) && r.Size > 0 && r.Size <= addonDLLLimit
}

func guestCacheFiles(m sessionManifest) []sessionFile {
	if validateSessionManifest(m) != nil {
		return nil
	}
	var files []sessionFile
	seen := make(map[string]bool)
	blocked := make(map[string]bool)
	for _, f := range m.Files {
		if !guestPortableDLL(f) {
			blocked[f.SHA256] = true
			continue
		}
		if !seen[f.SHA256] {
			seen[f.SHA256] = true
			files = append(files, f)
		}
	}
	files = slices.DeleteFunc(files, func(f sessionFile) bool { return blocked[f.SHA256] })
	slices.SortFunc(files, func(a, b sessionFile) int { return strings.Compare(a.SHA256, b.SHA256) })
	return files
}

func guestPortableDLL(f sessionFile) bool {
	leaf, inHostFolder := strings.CutPrefix(f.Path, sessionHostDir)
	id := modpackID(leaf)
	if !inHostFolder || id == "" || id == modpackID(bridgeDLL) || approvedPersonalUI(id, f.SHA256) ||
		localSessionPackageName(id) != "" || reviewedSessionPackage(id, f.SHA256).dll != "" {
		return false
	}
	release, reviewed := approvedGuestPackageRelease(id)
	return !reviewed || release.looseDLLSHA != f.SHA256
}

// History references only the eligible signed records. The current cache
// contents are checked separately, since storage limits can evict any blob.
func guestCacheReferences(m sessionManifest) []guestCacheRef {
	var refs []guestCacheRef
	for _, f := range guestCacheFiles(m) {
		refs = append(refs, guestCacheRef{Digest: f.SHA256, Size: f.Size})
	}
	return refs
}

func (a *App) guestCacheVerify(ctx context.Context, refs []guestCacheRef) (map[guestCacheRef]bool, error) {
	if len(refs) > guestCacheReadLimit {
		return nil, errors.New("too many guest cache references")
	}
	for _, ref := range refs {
		if !ref.valid() {
			return nil, errors.New("invalid guest cache reference")
		}
	}
	verified := make(map[guestCacheRef]bool)
	if len(refs) == 0 {
		return verified, nil
	}
	cache, err := a.privateSessionDir(sessionCacheDir, false)
	if errors.Is(err, fs.ErrNotExist) {
		return verified, nil
	}
	if err != nil {
		return nil, err
	}
	defer cache.Close()
	seen := make(map[guestCacheRef]bool)
	bytesRead, filesRead := int64(0), 0
	for _, ref := range refs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if seen[ref] {
			continue
		}
		seen[ref] = true
		name := ref.Digest + ".blob"
		info, err := cache.Lstat(name)
		if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() != ref.Size {
			continue
		}
		if filesRead >= sessionCacheFileCap || ref.Size > sessionCacheCap-bytesRead {
			break
		}
		filesRead++
		bytesRead += ref.Size
		// Files can be evicted or replaced while the history is open. A read
		// without stable identity and exact contents is a miss.
		raw, err := sessionSourceFileWithIdentity(ctx, cache, nil, name, ref.Size, info)
		if err == nil && int64(len(raw)) == ref.Size && syncDigest(raw) == ref.Digest && managedLocalDLL(raw) {
			verified[ref] = true
		}
	}
	return verified, ctx.Err()
}

func (a *App) queueGuestCacheRetention(files []sessionFile, retain func(context.Context, []sessionFile) error) {
	if len(files) == 0 {
		return
	}
	a.mu.Lock()
	parent := a.sessionParent
	if parent == nil || parent.Err() != nil {
		a.mu.Unlock()
		return
	}
	if a.guestCacheWriting {
		a.mu.Unlock()
		a.sessionAudit("guest cache deferred", "info", "A guest cache write is already underway.")
		return
	}
	a.guestCacheWriting = true
	a.mu.Unlock()
	go func() {
		defer func() {
			a.mu.Lock()
			a.guestCacheWriting = false
			a.mu.Unlock()
		}()
		ctx, cancel := context.WithTimeout(parent, guestCacheJobLimit)
		defer cancel()
		if err := retain(ctx, files); err != nil {
			a.sessionAudit("guest cache retention incomplete", "warn", "Player Sync could not keep every matching guest mod for future invitations.")
		}
	}()
}

func (a *App) retainGuestCacheFiles(ctx context.Context, files []sessionFile, read func(context.Context, sessionFile) ([]byte, error)) (err error) {
	cache, err := a.privateSessionDir(sessionCacheDir, true)
	if err != nil {
		return err
	}
	defer cache.Close()
	kept, stored, missing := 0, 0, 0
	defer func() {
		if stored != 0 {
			sessionCacheMu.Lock()
			pruneErr := pruneSessionCache(cache)
			sessionCacheMu.Unlock()
			err = errors.Join(err, pruneErr)
		}
		if kept+stored != 0 {
			a.sessionAudit("guest cache retained", "info", fmt.Sprintf("Verified %d guest mod files in the reuse cache.", kept+stored))
		}
	}()
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := file.SHA256 + ".blob"
		old, err := sessionSourceFile(ctx, cache, nil, name, file.Size)
		if err == nil && file.matches(old) {
			kept++
			continue
		}
		raw, err := read(ctx, file)
		if err != nil || !file.matches(raw) {
			missing++
			continue
		}
		// Serialize the atomic replacement with existing cache writers.
		// Release the cache between files so a new join can check for hits.
		sessionCacheMu.Lock()
		old, err = sessionSourceFile(ctx, cache, nil, name, file.Size)
		if err == nil && file.matches(old) {
			kept++
			sessionCacheMu.Unlock()
			continue
		}
		if err = ctx.Err(); err == nil {
			err = putSessionBlob(cache, name, raw)
			if err == nil {
				stored++
			}
		}
		sessionCacheMu.Unlock()
		if err != nil {
			return err
		}
	}
	if missing != 0 {
		return errors.New("some verified guest files became unavailable for retention")
	}
	return ctx.Err()
}

func (a *App) queueStagedGuestCache(stage sessionStage, files []sessionFile) {
	a.queueGuestCacheRetention(files, func(ctx context.Context, eligible []sessionFile) error {
		run, err := a.sessionRunBasename(stage)
		if err != nil {
			return err
		}
		runs, err := a.privateSessionDir(sessionRunsDir, false)
		if err != nil {
			return err
		}
		defer runs.Close()
		loc := run + "/BepInEx"
		if err := verifySessionFolders(runs, loc); err != nil {
			return err
		}
		root, err := runs.OpenRoot(loc)
		if err != nil {
			return err
		}
		defer root.Close()
		return a.retainGuestCacheFiles(ctx, eligible, func(ctx context.Context, file sessionFile) ([]byte, error) {
			return sessionSourceFile(ctx, root, nil, file.Path, file.Size)
		})
	})
}
