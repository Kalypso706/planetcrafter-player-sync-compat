package desktop

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"
)

type dependencyMetadataRetry struct {
	at          time.Time
	status      int
	rateLimited bool
}

func (e *dependencyMetadataRetry) Error() string {
	if e.status == 0 {
		return errDependencyMetadataUnavailable.Error()
	}
	return fmt.Sprintf("%s (HTTP %d)", errDependencyMetadataUnavailable, e.status)
}

func (e *dependencyMetadataRetry) Unwrap() error { return errDependencyMetadataUnavailable }

type dependencyBackoff struct {
	mu    sync.Mutex
	retry *dependencyMetadataRetry
}

func (s dependencySources) note(name, level, description string) {
	if s.observe != nil {
		s.observe(name, level, description)
	}
}

func (b *dependencyBackoff) pending(now time.Time) error {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.retry != nil && b.retry.at.After(now) {
		return b.retry
	}
	return nil
}

func (b *dependencyBackoff) pause(retry *dependencyMetadataRetry) {
	if b == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.retry == nil || retry.at.After(b.retry.at) {
		b.retry = retry
	}
}

func githubDependencyRetry(resp *http.Response, now time.Time) *dependencyMetadataRetry {
	status := resp.StatusCode
	if status != http.StatusForbidden && status != http.StatusTooManyRequests && (status < 500 || status > 599) {
		return nil
	}
	limited := status == http.StatusForbidden || status == http.StatusTooManyRequests
	retryAt := now.Add(2 * time.Minute)
	if after := resp.Header.Get("Retry-After"); after != "" {
		if seconds, err := strconv.ParseInt(after, 10, 32); err == nil && seconds > 0 {
			retryAt = now.Add(time.Duration(seconds) * time.Second)
		} else if at, err := http.ParseTime(after); err == nil && at.After(now) {
			retryAt = at
		}
	}
	if limited && resp.Header.Get("X-RateLimit-Remaining") == "0" {
		if reset, err := strconv.ParseInt(resp.Header.Get("X-RateLimit-Reset"), 10, 64); err == nil {
			if at := time.Unix(reset, 0); at.After(retryAt) {
				retryAt = at
			}
		}
	}
	if maxRetry := now.Add(24 * time.Hour); retryAt.After(maxRetry) {
		retryAt = maxRetry
	}
	return &dependencyMetadataRetry{at: retryAt, status: status, rateLimited: limited}
}

// Cache only archives whose identity is pinned in the desktop build. Offline
// startup never relies on a mutable metadata sidecar to authenticate a DLL.
func dependencyCacheName(release dependencyRelease) string {
	var approved dependencyRelease
	switch release.ID {
	case dependencyBepInEx:
		approved = approvedBepInExBootstrap()
	case dependencyModConfMenu:
		approved, _ = approvedNexusMenuRelease(release.Version)
	default:
		return ""
	}
	if approved.ID != release.ID || approved.Version != release.Version ||
		approved.Size != release.Size || approved.SHA256 != release.SHA256 || approved.URL != release.URL {
		return ""
	}
	return release.ID + "-" + release.Version + ".zip"
}

func openDependencyCache(dir string) (*os.Root, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || bridgeReparse(info) {
		return nil, fmt.Errorf("dependency archive directory is linked")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, fmt.Errorf("dependency archive directory changed")
	}
	return root, nil
}

func readVerifiedDependency(ctx context.Context, dir, name string, release dependencyRelease) []byte {
	if ctx.Err() != nil || !filepath.IsAbs(dir) || name == "" {
		return nil
	}
	root, err := openDependencyCache(dir)
	if err != nil {
		return nil
	}
	defer root.Close()
	info, err := root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() != release.Size {
		return nil
	}
	file, err := setupOpenDLL(root, name, info)
	if err != nil {
		return nil
	}
	defer file.Close()
	data, err := verifiedDependencyArchive(file, release.Size, release.SHA256)
	if err != nil || ctx.Err() != nil {
		return nil
	}
	return data
}

func (s dependencySources) readCachedDependency(ctx context.Context, release dependencyRelease) []byte {
	name := dependencyCacheName(release)
	data := readVerifiedDependency(ctx, s.cache, name, release)
	if data != nil {
		s.note("Dependency cache archive verified", "info", release.ID+" cache archive matched its approved digest.")
	} else if ctx.Err() == nil && s.cache != "" && name != "" {
		if _, err := os.Lstat(filepath.Join(s.cache, name)); err == nil {
			s.note("Dependency cache archive rejected", "warn", release.ID+" cache archive could not be verified.")
		}
	}
	return data
}

func (s dependencySources) cacheDependency(ctx context.Context, release dependencyRelease, data []byte) {
	name := dependencyCacheName(release)
	if ctx.Err() != nil || !filepath.IsAbs(s.cache) || name == "" ||
		int64(len(data)) != release.Size || setupDigest(data) != release.SHA256 {
		return
	}
	if err := os.MkdirAll(s.cache, 0700); err != nil {
		s.note("Dependency cache write failed", "warn", "The dependency archive cache could not be created.")
		return
	}
	cache, err := openDependencyCache(s.cache)
	if err != nil {
		s.note("Dependency cache write failed", "warn", "The dependency archive cache could not be opened.")
		return
	}
	defer cache.Close()
	// Installation already has verified bytes. An unavailable cache only
	// affects future startups.
	if err := putSessionBlob(cache, name, data); err != nil {
		s.note("Dependency cache write failed", "warn", "The verified dependency archive could not be retained.")
	}
}
