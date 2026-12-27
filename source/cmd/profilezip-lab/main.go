// profilezip-lab copies disposable, trusted multiplayer test fixtures.
package main

import (
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

const maxFiles, maxFile, maxBytes = 2048, 64 << 20, 256 << 20

func ordinary(name string) (string, error) {
	full, err := filepath.Abs(name)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(full)
	if err != nil || full != resolved {
		return "", fs.ErrInvalid
	}
	return full, nil
}

func included(folder string) bool {
	return folder == "plugins" || folder == "patchers" || folder == "config"
}

func allowed(name string) bool {
	folder, _, child := strings.Cut(name, "/")
	_, err := filepath.Localize(name)
	return child && included(folder) && err == nil && !strings.ContainsAny(name, "\\:\x00")
}

func copyExact(dst io.Writer, src io.Reader, size int64) error {
	n, err := io.Copy(dst, io.LimitReader(src, size+1))
	if err != nil || n != size {
		return fs.ErrInvalid
	}
	return nil
}

func pack(root *os.Root, out string) (int, error) {
	file, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return 0, err
	}
	z := zip.NewWriter(file)
	count, total := 0, int64(0)
	err = fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		folder, _, child := strings.Cut(name, "/")
		if !child {
			switch {
			case included(folder) && !entry.IsDir():
				return fs.ErrInvalid
			case !included(folder) && entry.IsDir():
				return fs.SkipDir
			default:
				return nil
			}
		}
		if !allowed(name) {
			return fs.ErrInvalid
		}
		if entry.IsDir() {
			return nil
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() {
			return fs.ErrInvalid
		}
		count++
		total += info.Size()
		if count > maxFiles || info.Size() > maxFile || total > maxBytes {
			return fs.ErrInvalid
		}
		src, err := root.Open(name)
		if err != nil {
			return err
		}
		defer src.Close()
		w, err := z.Create(name)
		if err != nil {
			return err
		}
		return copyExact(w, src, info.Size())
	})
	err = errors.Join(err, z.Close(), file.Close())
	if count == 0 || err != nil {
		_ = os.Remove(out)
		return 0, fs.ErrInvalid
	}
	return count, nil
}

func unpack(dst *os.Root, archive *zip.ReadCloser) error {
	var total uint64
	for _, entry := range archive.File {
		total += entry.UncompressedSize64
		if !allowed(entry.Name) || !entry.Mode().IsRegular() ||
			entry.UncompressedSize64 > maxFile || total > maxBytes {
			return fs.ErrInvalid
		}
		if err := dst.MkdirAll(filepath.Dir(entry.Name), 0700); err != nil {
			return err
		}
		file, err := dst.OpenFile(entry.Name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		src, err := entry.Open()
		if err != nil {
			return errors.Join(err, file.Close())
		}
		if err := errors.Join(copyExact(file, src, int64(entry.UncompressedSize64)), src.Close(), file.Close()); err != nil {
			return err
		}
	}
	return nil
}

func stage(root *os.Root, source, out string) (int, error) {
	info, err := os.Stat(source)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return 0, fs.ErrInvalid
	}
	archive, err := zip.OpenReader(source)
	if err != nil {
		return 0, err
	}
	defer archive.Close()
	core, err := root.Lstat("core")
	if err != nil || !core.IsDir() || len(archive.File) == 0 || len(archive.File) > maxFiles {
		return 0, fs.ErrInvalid
	}
	temp, err := os.MkdirTemp(filepath.Dir(out), ".profilezip-stage-")
	if err != nil {
		return 0, err
	}
	defer os.RemoveAll(temp)
	files, err := fs.Sub(root.FS(), "core")
	if err != nil {
		return 0, err
	}
	if err := os.CopyFS(filepath.Join(temp, "core"), files); err != nil {
		return 0, err
	}
	dst, err := os.OpenRoot(temp)
	if err != nil {
		return 0, err
	}
	if err := errors.Join(unpack(dst, archive), dst.Close()); err != nil {
		return 0, err
	}
	// The caller reserves this unpublished destination for a single test run.
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		return 0, fs.ErrExist
	}
	return len(archive.File), os.Rename(temp, out)
}

func run(args []string) (int, error) {
	if !(len(args) == 3 && args[0] == "pack" || len(args) == 4 && args[0] == "stage") {
		return 0, fs.ErrInvalid
	}
	source, err := ordinary(args[1])
	if err != nil {
		return 0, err
	}
	root, err := os.OpenRoot(source)
	if err != nil {
		return 0, err
	}
	defer root.Close()
	output := args[len(args)-1]
	parent, err := ordinary(filepath.Dir(output))
	if err != nil {
		return 0, err
	}
	out := filepath.Join(parent, filepath.Base(output))
	relative, err := filepath.Rel(source, out)
	if err == nil && filepath.IsLocal(relative) {
		return 0, fs.ErrInvalid
	}
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		return 0, fs.ErrExist
	}
	if args[0] == "pack" {
		return pack(root, out)
	}
	in, err := ordinary(args[2])
	if err != nil {
		return 0, err
	}
	return stage(root, in, out)
}

func main() {
	count, err := run(os.Args[1:])
	if err != nil {
		fmt.Fprintln(os.Stderr, "Profile ZIP action failed. Use clean, unlinked fixtures, a valid lab archive and a new destination.")
		os.Exit(1)
	}
	fmt.Printf("Profile ZIP %s complete. %d files transferred.\n", os.Args[1], count)
}
