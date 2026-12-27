package main

import (
	"archive/zip"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, data := range files {
		name = filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(name), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
}

func checkFiles(t *testing.T, root string, expected map[string]string) {
	t.Helper()
	for name, want := range expected {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(data) != want {
			t.Fatalf("unexpected fixture bytes for %q: %v", name, err)
		}
	}
}

func TestLabCopiesModsAssetsAndSettingsWithGuestCore(t *testing.T) {
	dir := t.TempDir()
	host, guest, out := filepath.Join(dir, "host"), filepath.Join(dir, "guest"), filepath.Join(dir, "out")
	payload := map[string]string{
		"plugins/Test.dll": "host mod", "plugins/Test/data.bundle": "host asset",
		"config/test.cfg": "host setting", "patchers/TestPatcher.dll": "host patcher",
	}
	guestFiles := map[string]string{"core/Loader.dll": "guest loader", "plugins/Local.dll": "guest mod"}
	hostCore := map[string]string{"core/Loader.dll": "host loader"}
	fixture(t, host, payload)
	fixture(t, host, hostCore)
	fixture(t, guest, guestFiles)
	archive := filepath.Join(dir, "fixture.zip")
	for _, args := range [][]string{{"pack", host, archive}, {"stage", guest, archive, out}} {
		if count, err := run(args); err != nil || count != len(payload) {
			t.Fatalf("%s: got %d files, %v", args[0], count, err)
		}
	}
	checkFiles(t, out, payload)
	checkFiles(t, out, map[string]string{"core/Loader.dll": "guest loader"})
	checkFiles(t, host, hostCore)
	checkFiles(t, host, payload)
	checkFiles(t, guest, guestFiles)
	if _, err := os.Stat(filepath.Join(out, "plugins/Local.dll")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("guest plugin leaked into the staged host fixture")
	}
}

func makeZIP(t *testing.T, file string, names ...string) {
	t.Helper()
	target, err := os.Create(file)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(target)
	for _, name := range names {
		w, err := z.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte("fixture")); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(z.Close(), target.Close()); err != nil {
		t.Fatal(err)
	}
}

func TestLabRejectsUnsafeArchiveWithoutPublishing(t *testing.T) {
	for _, names := range [][]string{
		{"plugins/../../escape"}, {"/plugins/Test.dll"}, {"plugins\\Test.dll"},
		{"core/Loader.dll"}, {"plugins/Test.dll", "plugins/Test.dll"},
	} {
		t.Run(names[0], func(t *testing.T) {
			dir := t.TempDir()
			guest, output, archive := filepath.Join(dir, "guest"), filepath.Join(dir, "out"), filepath.Join(dir, "bad.zip")
			original := map[string]string{"core/Loader.dll": "guest loader"}
			fixture(t, guest, original)
			makeZIP(t, archive, names...)
			if _, err := run([]string{"stage", guest, archive, output}); err == nil {
				t.Fatal("unsafe ZIP accepted")
			}
			if _, err := os.Stat(output); !errors.Is(err, fs.ErrNotExist) {
				t.Fatal("a failed stage published an output directory")
			}
			checkFiles(t, guest, original)
		})
	}
}

func TestLabDoesNotOverwriteOutputs(t *testing.T) {
	dir := t.TempDir()
	src, dst, archive := filepath.Join(dir, "src"), filepath.Join(dir, "dst"), filepath.Join(dir, "fixture.zip")
	original := map[string]string{"original": "keep me"}
	fixture(t, src, map[string]string{"core/Loader.dll": "loader", "plugins/Test.dll": "mod"})
	fixture(t, dst, original)
	makeZIP(t, archive, "plugins/Keep.dll")
	before, err := os.ReadFile(archive)
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"pack", src, archive}, {"stage", src, archive, dst}} {
		if _, err := run(args); err == nil {
			t.Fatalf("%s accepted an existing destination", args[0])
		}
	}
	checkFiles(t, dst, original)
	checkFiles(t, dir, map[string]string{"fixture.zip": string(before)})
}
