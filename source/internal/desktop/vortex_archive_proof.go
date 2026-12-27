package desktop

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const (
	vortexArchiveZIPLimit    = 256 << 20
	vortexArchiveHeaderLimit = 8 << 20
	vortexArchiveDLLLimit    = 256 << 20
	vortexArchiveMemberLimit = 4096
)

var (
	errVortexArchiveUnsafe   = errors.New("the cached Vortex ZIP is unreadable, unsafe or exceeds inspection limits")
	errVortexArchiveMismatch = errors.New("the cached Vortex ZIP and staged DLLs differ")
)

func openVortexArchiveDownloads() (*os.Root, error) {
	config, err := os.UserConfigDir()
	if err != nil || !filepath.IsAbs(config) {
		return nil, errVortexArchiveUnsafe
	}
	folder := filepath.Join(config, "Vortex", "downloads", "planetcrafter")
	if _, err := os.Lstat(folder); errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	} else if err != nil {
		return nil, errVortexArchiveUnsafe
	}
	root, err := openVortexAbsoluteDirectory(folder)
	if err != nil {
		return nil, errVortexArchiveUnsafe
	}
	return root, nil
}

// verifyVortexArchiveDLLs compares an exact local ZIP with the complete set of
// staged DLL basenames and digests for one package. A missing ZIP supplies no
// evidence. A match establishes agreement with the local copy in Vortex's
// download cache. The result makes no claim about the publisher's archive.
func verifyVortexArchiveDLLs(ctx context.Context, downloads *os.Root, archiveID string, staged map[string]string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if downloads == nil || archiveID == "" {
		return false, nil
	}
	archiveName := archiveID + ".zip"
	if len(archiveID) > 240 || strings.Contains(archiveID, "/") || !safeVortexArchiveMember(archiveName) {
		return false, errVortexArchiveUnsafe
	}
	info, err := downloads.Lstat(archiveName)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) ||
		info.Size() <= 0 || info.Size() > vortexArchiveZIPLimit {
		return false, errVortexArchiveUnsafe
	}
	file, err := setupOpenDLL(downloads, archiveName, info)
	if err != nil {
		return false, errVortexArchiveUnsafe
	}
	defer file.Close()

	// Bound central-directory reads before archive/zip allocates its file
	// index. The entry count alone is available only after parsing.
	reader := &vortexArchiveReaderAt{ctx: ctx, file: file, remaining: vortexArchiveHeaderLimit}
	archive, err := zip.NewReader(reader, info.Size())
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	if err != nil || len(archive.File) == 0 || len(archive.File) > vortexArchiveMemberLimit {
		return false, errVortexArchiveUnsafe
	}
	reader.remaining = vortexArchiveZIPLimit
	if err := compareVortexArchiveDLLs(ctx, archive.File, staged); err != nil {
		return false, err
	}
	after, err := downloads.Lstat(archiveName)
	if err != nil || bridgeReparse(after) || !sameVortexFile(info, after) {
		return false, errVortexArchiveUnsafe
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	// Installer-only or documentation-only archives offer no DLL evidence.
	return len(staged) > 0, nil
}

func compareVortexArchiveDLLs(ctx context.Context, files []*zip.File, staged map[string]string) error {
	if len(staged) > vortexArchiveMemberLimit {
		return errVortexArchiveUnsafe
	}
	want := make(map[string]string, len(staged))
	for name, digest := range staged {
		key := strings.ToLower(name)
		if strings.Contains(name, "/") || !safeVortexArchiveMember(name) || path.Ext(key) != ".dll" ||
			!modpackSHA256Pattern.MatchString(digest) || want[key] != "" {
			return errVortexArchiveUnsafe
		}
		want[key] = digest
	}
	paths, leaves := make(map[string]localMemberPath), make(map[string]*zip.File)
	var expanded uint64
	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := strings.TrimSuffix(file.Name, "/")
		mode := file.Mode()
		if !safeVortexArchiveMember(name) || !recordLocalMemberPath(paths, name, mode.IsDir()) || file.Flags&1 != 0 {
			return errVortexArchiveUnsafe
		}
		if mode.IsDir() {
			if file.Name == name || file.UncompressedSize64 != 0 {
				return errVortexArchiveUnsafe
			}
			continue
		}
		if !mode.IsRegular() || file.Name != name {
			return errVortexArchiveUnsafe
		}
		leaf := strings.ToLower(path.Base(name))
		if path.Ext(leaf) != ".dll" {
			continue
		}
		if leaves[leaf] != nil || file.UncompressedSize64 == 0 || file.UncompressedSize64 > addonDLLLimit ||
			file.UncompressedSize64 > vortexArchiveDLLLimit-expanded {
			return errVortexArchiveUnsafe
		}
		leaves[leaf] = file
		expanded += file.UncompressedSize64
	}
	if len(leaves) != len(want) {
		return errVortexArchiveMismatch
	}
	for leaf, file := range leaves {
		if err := ctx.Err(); err != nil {
			return err
		}
		if want[leaf] == "" {
			return errVortexArchiveMismatch
		}
		digest, err := vortexArchiveDLLDigest(file)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil {
			return err
		}
		if digest != want[leaf] {
			return errVortexArchiveMismatch
		}
	}
	return nil
}

func vortexArchiveDLLDigest(file *zip.File) (string, error) {
	content, err := file.Open()
	if err != nil {
		return "", errVortexArchiveUnsafe
	}
	defer content.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, io.LimitReader(content, int64(file.UncompressedSize64)+1))
	if err != nil || uint64(n) != file.UncompressedSize64 {
		return "", errVortexArchiveUnsafe
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func safeVortexArchiveMember(name string) bool {
	if len(name) > 1024 || !fs.ValidPath(name) || name == "." || !validPackText(name, false) {
		return false
	}
	parts := strings.Split(name, "/")
	if len(parts) > 16 {
		return false
	}
	for _, part := range parts {
		if len(part) > 255 || part != strings.TrimSpace(part) || strings.HasSuffix(part, ".") ||
			strings.ContainsAny(part, `\:<>"|?*`) {
			return false
		}
		stem, _, _ := strings.Cut(strings.ToLower(part), ".")
		stem = strings.TrimRight(stem, " ")
		switch stem {
		case "con", "prn", "aux", "nul", "conin$", "conout$":
			return false
		}
		for _, prefix := range []string{"com", "lpt"} {
			if digit, ok := strings.CutPrefix(stem, prefix); ok && digit != "" &&
				strings.Contains("0123456789¹²³", digit) && len([]rune(digit)) == 1 {
				return false
			}
		}
	}
	return true
}

type vortexArchiveReaderAt struct {
	ctx       context.Context
	file      io.ReaderAt
	remaining int64
}

func (r *vortexArchiveReaderAt) ReadAt(p []byte, offset int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if int64(len(p)) > r.remaining {
		return 0, errVortexArchiveUnsafe
	}
	read, err := r.file.ReadAt(p, offset)
	r.remaining -= int64(read)
	return read, err
}
