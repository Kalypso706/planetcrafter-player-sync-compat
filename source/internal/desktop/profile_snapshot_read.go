package desktop

import (
	"bytes"
	"errors"
	"io"
	"os"
	"time"
	"unicode/utf8"

	"planetcrafter-player-sync/internal/liverepair"
)

type snapshotReadIssue string

const (
	snapshotMissing     snapshotReadIssue = "missing"
	snapshotIO          snapshotReadIssue = "I/O"
	snapshotRedirect    snapshotReadIssue = "redirection"
	snapshotDirectory   snapshotReadIssue = "directory changed"
	snapshotMode        snapshotReadIssue = "invalid mode"
	snapshotSize        snapshotReadIssue = "size limit"
	snapshotEncoding    snapshotReadIssue = "invalid UTF-8"
	snapshotReplacement snapshotReadIssue = "leaf replaced"
	snapshotSharing     snapshotReadIssue = "Windows sharing lock"
	snapshotInvalid     snapshotReadIssue = "invalid data"
	snapshotSchema      snapshotReadIssue = "unsupported schema"
	snapshotCatalog     snapshotReadIssue = "catalog mismatch"
)

type snapshotReadObservation struct {
	attempts uint64
	retry    snapshotReadIssue
	terminal snapshotReadIssue
}

// Only the background bindings and live repair observations use this reader.
// The ordinary readProfileDocument path keeps its single-read behavior.
func readObservedBindings(root *os.Root) (bindingDocument, error, snapshotReadObservation) {
	return readObservedSnapshot(root, "bindings.json", bindingFileLimit, func(data []byte) (bindingDocument, error) {
		return parseBindings(data, time.Now())
	})
}

func readObservedLiveRepairs(root *os.Root, catalog *liverepair.Catalog) (liverepair.Receipt, error, snapshotReadObservation) {
	if catalog == nil {
		return liverepair.Receipt{}, liverepair.ErrCatalog, snapshotReadObservation{terminal: snapshotCatalog}
	}
	return readObservedSnapshot(root, liveRepairSnapshot, liverepair.ReceiptLimit, catalog.DecodeReceipt)
}

type snapshotLeafIO struct {
	open  func(*os.Root, string) (*os.File, error)
	lstat func(*os.Root, string) (os.FileInfo, error)
}

func readObservedSnapshot[T any](root *os.Root, name string, limit int64,
	decode func([]byte) (T, error)) (T, error, snapshotReadObservation) {
	return readObservedSnapshotWith(root, name, limit, decode, snapshotLeafIO{openObservedSnapshotLeaf, (*os.Root).Lstat})
}

func readObservedSnapshotWith[T any](root *os.Root, name string, limit int64, decode func([]byte) (T, error),
	leaf snapshotLeafIO) (T, error, snapshotReadObservation) {
	var zero T
	var observation snapshotReadObservation
	fail := func(issue snapshotReadIssue, err error) (T, error, snapshotReadObservation) {
		observation.terminal = issue
		return zero, err, observation
	}
	expected, err := root.Lstat("PlayerSync")
	if err != nil {
		return fail(snapshotFileIssue(err), err)
	}
	if bridgeReparse(expected) {
		return fail(snapshotRedirect, errors.New("Player Sync folder is redirected"))
	}
	if !expected.IsDir() {
		return fail(snapshotMode, errors.New("Player Sync folder is not a directory"))
	}
	dir, err := root.OpenRoot("PlayerSync")
	if err != nil {
		return fail(snapshotFileIssue(err), err)
	}
	defer dir.Close()
	actual, err := dir.Stat(".")
	if err != nil || !actual.IsDir() || bridgeReparse(actual) || !os.SameFile(expected, actual) {
		return fail(snapshotDirectory, errors.New("Player Sync folder changed during inspection"))
	}

	read := func() ([]byte, snapshotReadIssue, error) {
		observation.attempts++
		raw, problem, err := readObservedSnapshotLeaf(dir, name, limit, leaf)
		// Check the directory link before accepting bytes or attempting a
		// second leaf read. Never reopen a replaced PlayerSync directory.
		linked, linkErr := root.Lstat("PlayerSync")
		if linkErr != nil || !linked.IsDir() || bridgeReparse(linked) || !os.SameFile(expected, linked) {
			return nil, snapshotDirectory, errors.New("Player Sync folder changed during inspection")
		}
		return raw, problem, err
	}
	raw, problem, err := read()
	if problem == snapshotReplacement || problem == snapshotSharing {
		observation.retry = problem
		raw, problem, err = read()
	}
	if err != nil {
		return fail(problem, err)
	}
	value, err := decode(bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}))
	switch {
	case errors.Is(err, liverepair.ErrSchema):
		return fail(snapshotSchema, err)
	case errors.Is(err, liverepair.ErrCatalog):
		return fail(snapshotCatalog, err)
	case err != nil:
		return fail(snapshotInvalid, err)
	default:
		return value, nil, observation
	}
}

func readObservedSnapshotLeaf(dir *os.Root, name string, limit int64,
	leaf snapshotLeafIO) ([]byte, snapshotReadIssue, error) {
	before, problem, err := statObservedSnapshotLeaf(dir, name, limit, leaf)
	if err != nil {
		return nil, problem, err
	}
	f, err := leaf.open(dir, name)
	if err != nil {
		return nil, snapshotFileIssue(err), err
	}
	defer func() {
		if f != nil {
			_ = f.Close()
		}
	}()
	opened, err := f.Stat()
	if err != nil {
		return nil, snapshotFileIssue(err), err
	}
	if issue, err := checkObservedSnapshotLeaf(opened, limit); err != nil {
		return nil, issue, err
	}
	if !os.SameFile(before, opened) {
		// The opened descriptor can appear ordinary when its pathname changed
		// to a link. Retry only after observing an ordinary replacement name.
		if _, problem, err := statObservedSnapshotLeaf(dir, name, limit, leaf); err != nil {
			return nil, problem, err
		}
		return nil, snapshotReplacement, errors.New("snapshot changed before it could be read")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	closeErr := f.Close()
	f = nil
	if err != nil {
		return nil, snapshotFileIssue(err), err
	}
	if closeErr != nil {
		return nil, snapshotFileIssue(closeErr), closeErr
	}
	if int64(len(raw)) > limit {
		return nil, snapshotSize, errors.New("snapshot exceeded its read limit")
	}
	if !utf8.Valid(raw) {
		return nil, snapshotEncoding, errors.New("snapshot is not valid UTF-8")
	}
	// Release the file handle before checking the name again. On Windows
	// an open destination can block the writer's atomic replacement.
	linked, problem, err := statObservedSnapshotLeaf(dir, name, limit, leaf)
	if err != nil {
		return nil, problem, err
	}
	if !os.SameFile(opened, linked) {
		return nil, snapshotReplacement, errors.New("snapshot changed while reading")
	}
	return raw, "", nil
}

func statObservedSnapshotLeaf(dir *os.Root, name string, limit int64,
	leaf snapshotLeafIO) (os.FileInfo, snapshotReadIssue, error) {
	linked, err := leaf.lstat(dir, name)
	if err != nil {
		return nil, snapshotFileIssue(err), err
	}
	if issue, err := checkObservedSnapshotLeaf(linked, limit); err != nil {
		return nil, issue, err
	}
	return linked, "", nil
}

func checkObservedSnapshotLeaf(info os.FileInfo, limit int64) (snapshotReadIssue, error) {
	if bridgeReparse(info) {
		return snapshotRedirect, errors.New("snapshot is redirected")
	}
	if !info.Mode().IsRegular() {
		return snapshotMode, errors.New("snapshot is not an ordinary file")
	}
	if info.Size() > limit {
		return snapshotSize, errors.New("snapshot exceeds its size limit")
	}
	return "", nil
}

func snapshotFileIssue(err error) snapshotReadIssue {
	if errors.Is(err, os.ErrNotExist) {
		return snapshotMissing
	}
	if snapshotSharingViolation(err) {
		return snapshotSharing
	}
	return snapshotIO
}

// The caller holds App.mu and has revalidated the scan's runtime scope.
func (a *App) recordSnapshotReadLocked(kind string, observation snapshotReadObservation) {
	prefix := kind + " snapshot read "
	if observation.attempts != 0 {
		a.counters[prefix+"attempts"] += observation.attempts
	}
	if observation.retry != "" {
		a.counters[prefix+"retries attempted"]++
		a.counters[prefix+"retries after "+string(observation.retry)]++
		if observation.terminal == "" {
			a.counters[prefix+"retries recovered"]++
		} else {
			a.counters[prefix+"retries exhausted"]++
		}
	}
	if observation.terminal != "" {
		a.counters[prefix+"rejected "+string(observation.terminal)]++
	}
}
