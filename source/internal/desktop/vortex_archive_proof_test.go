package desktop

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"testing"
)

func TestVortexArchiveProofMatchesExactDLLSet(t *testing.T) {
	const archiveID = "Example Package 1.0 Test"
	plugin, support := []byte("plugin bytes"), []byte("supporting library bytes")
	raw := makeLocalArchiveTestZIP(t,
		localArchiveTestMember{"BepInEx/plugins/", nil, fs.ModeDir},
		localArchiveTestMember{"BepInEx/plugins/Example.dll", plugin, 0600},
		localArchiveTestMember{"BepInEx/plugins/Example.Support.dll", support, 0600},
		localArchiveTestMember{"readme.txt", []byte("package documentation"), 0600},
	)
	root := vortexArchiveTestCache(t, archiveID, raw)
	pins := map[string]string{"example.dll": syncDigest(plugin), "Example.Support.dll": syncDigest(support)}
	matched, err := verifyVortexArchiveDLLs(t.Context(), root, archiveID, pins)
	if err != nil || !matched {
		t.Fatalf("exact package comparison = %t, %v", matched, err)
	}
	matched, err = verifyVortexArchiveDLLs(t.Context(), root, "Example Package 1.1 Test", pins)
	if err != nil || matched {
		t.Fatalf("absent exact ZIP = %t, %v", matched, err)
	}
	after, err := root.ReadFile(archiveID + ".zip")
	if err != nil || !bytes.Equal(after, raw) {
		t.Fatal("archive verification changed the cached ZIP")
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil || len(entries) != 1 {
		t.Fatal("archive verification created unexpected cache files")
	}
}

func TestVortexArchiveProofRejectsMissingMismatchedAndAmbiguousDLLs(t *testing.T) {
	main := localArchiveTestMember{"plugins/Example.dll", []byte("plugin"), 0600}
	pins := func() map[string]string { return map[string]string{"example.dll": syncDigest(main.data)} }
	for _, test := range []struct {
		name    string
		members []localArchiveTestMember
		staged  map[string]string
		want    error
	}{
		{"different bytes", []localArchiveTestMember{main}, map[string]string{"example.dll": syncDigest([]byte("changed"))}, errVortexArchiveMismatch},
		{"different basename", []localArchiveTestMember{main}, map[string]string{"other.dll": syncDigest(main.data)}, errVortexArchiveMismatch},
		{"staged DLL missing", []localArchiveTestMember{main}, nil, errVortexArchiveMismatch},
		{"archive DLL missing", []localArchiveTestMember{{"readme.txt", []byte("readme"), 0600}}, pins(), errVortexArchiveMismatch},
		{"ambiguous archive DLL", []localArchiveTestMember{main, {"Other/EXAMPLE.DLL", main.data, 0600}}, pins(), errVortexArchiveUnsafe},
		{"ambiguous staged DLL", []localArchiveTestMember{main}, map[string]string{"example.dll": syncDigest(main.data), "Example.DLL": syncDigest(main.data)}, errVortexArchiveUnsafe},
		{"linked DLL", []localArchiveTestMember{{main.name, []byte("other.dll"), fs.ModeSymlink | 0600}}, pins(), errVortexArchiveUnsafe},
		{"unsafe member", []localArchiveTestMember{main, {"../readme.txt", []byte("readme"), 0600}}, pins(), errVortexArchiveUnsafe},
		{"directory alias", []localArchiveTestMember{main, {"Plugins/readme.txt", []byte("readme"), 0600}}, pins(), errVortexArchiveUnsafe},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := vortexArchiveTestCache(t, "package", makeLocalArchiveTestZIP(t, test.members...))
			matched, err := verifyVortexArchiveDLLs(t.Context(), root, "package", test.staged)
			if matched || !errors.Is(err, test.want) {
				t.Fatalf("expected %v, got match %t and error %v", test.want, matched, err)
			}
		})
	}
}

func TestVortexArchiveProofNeedsUsableLocalEvidence(t *testing.T) {
	installer := makeLocalArchiveTestZIP(t, localArchiveTestMember{"Optional installer.exe", []byte("installer"), 0600})
	root := vortexArchiveTestCache(t, "installer", installer)
	for _, input := range []struct {
		root *os.Root
		id   string
	}{{root, "installer"}, {root, ""}, {nil, "installer"}} {
		matched, err := verifyVortexArchiveDLLs(t.Context(), input.root, input.id, nil)
		if matched || err != nil {
			t.Fatalf("unexpected DLL proof = %t, %v", matched, err)
		}
	}
	for _, id := range []string{"../installer", "folder/installer", "D:installer", "nul"} {
		matched, err := verifyVortexArchiveDLLs(t.Context(), root, id, nil)
		if matched || !errors.Is(err, errVortexArchiveUnsafe) {
			t.Fatalf("unsafe cache selector accepted: %q", id)
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if matched, err := verifyVortexArchiveDLLs(ctx, root, "installer", nil); matched || !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled cache reader = %t, %v", matched, err)
	}
}

func TestVortexArchiveProofRejectsCorruptedZIP(t *testing.T) {
	raw := makeLocalArchiveTestZIP(t, localArchiveTestMember{"example.dll", []byte("ORIGINAL_PLUGIN_BYTES"), 0600})
	changed := bytes.Replace(raw, []byte("ORIGINAL_PLUGIN_BYTES"), []byte("CORRUPTED_PLUGIN_BITS"), 1)
	if len(changed) != len(raw) || bytes.Equal(changed, raw) {
		t.Fatal("fixture failed to produce a CRC mismatch")
	}
	root := vortexArchiveTestCache(t, "package", changed)
	pins := map[string]string{"example.dll": syncDigest([]byte("CORRUPTED_PLUGIN_BITS"))}
	if matched, err := verifyVortexArchiveDLLs(t.Context(), root, "package", pins); matched || !errors.Is(err, errVortexArchiveUnsafe) {
		t.Fatalf("corrupt cached ZIP = %t, %v", matched, err)
	}
}

func vortexArchiveTestCache(t *testing.T, id string, raw []byte) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	if err := root.WriteFile(id+".zip", raw, 0600); err != nil {
		t.Fatal(err)
	}
	return root
}
