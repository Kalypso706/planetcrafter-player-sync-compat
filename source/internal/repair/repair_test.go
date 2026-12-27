package repair

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T) (root, relative string, before, after []byte, patch Patch, pub ed25519.PublicKey) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "BepInEx")
	relative = "plugins/Example/Example.dll"
	before, after = []byte("compiler-built DLL A signature"), []byte("compiler-built DLL BC signature")
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	pub = key.Public().(ed25519.PublicKey)
	patch, err := Sign(Patch{ID: "example-fix", Mod: "Example.dll", Version: "1.0"}, before, after, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, relative)
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, before, 0644); err != nil {
		t.Fatal(err)
	}
	return
}

func checkContents(t *testing.T, root, relative string, want []byte) {
	t.Helper()
	got, err := os.ReadFile(filepath.Join(root, relative))
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("DLL = %q, error = %v, want %q", got, err, want)
	}
}

func TestApplyRetryAndUndo(t *testing.T) {
	root, relative, before, after, patch, pub := fixture(t)
	for range 2 {
		if err := Apply(root, relative, patch, pub); err != nil {
			t.Fatal(err)
		}
		checkContents(t, root, relative, after)
	}
	installed, err := List(root)
	if err != nil || len(installed) != 1 || installed[0].State != "applied" || installed[0].Relative != relative {
		t.Fatalf("unexpected installed repairs %v (%v)", installed, err)
	}
	if err := Undo(root, patch.ID); err != nil {
		t.Fatal(err)
	}
	checkContents(t, root, relative, before)
	if installed, err = List(root); err != nil || len(installed) != 0 {
		t.Fatalf("undo left records %v (%v)", installed, err)
	}
}

func TestPreserveUpstreamUpdate(t *testing.T) {
	root, relative, _, _, patch, pub := fixture(t)
	if err := Apply(root, relative, patch, pub); err != nil {
		t.Fatal(err)
	}
	upstream := []byte("Mod author fixed it")
	if err := os.WriteFile(filepath.Join(root, relative), upstream, 0644); err != nil {
		t.Fatal(err)
	}
	if err := Undo(root, patch.ID); !errors.Is(err, ErrConflict) {
		t.Fatalf("undo of an upstream replacement reported %v", err)
	}
	checkContents(t, root, relative, upstream)
	installed, err := List(root)
	if err != nil || len(installed) != 1 || installed[0].State != "conflict" {
		t.Fatalf("unexpected repair journal %v (%v)", installed, err)
	}
}

func TestInterruptedUndoCanFinish(t *testing.T) {
	root, relative, before, _, patch, pub := fixture(t)
	if err := Apply(root, relative, patch, pub); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, relative), before, 0644); err != nil {
		t.Fatal(err)
	}
	installed, err := List(root)
	if err != nil || len(installed) != 1 || installed[0].State != "pending" {
		t.Fatalf("unexpected repair journal %v (%v)", installed, err)
	}
	if err := Undo(root, patch.ID); err != nil {
		t.Fatal(err)
	}
	checkContents(t, root, relative, before)
}

func TestRejectTamperingAndTraversal(t *testing.T) {
	root, relative, before, _, patch, pub := fixture(t)
	altered := patch
	altered.Notes = "Tampered"
	if err := Apply(root, relative, altered, pub); err == nil {
		t.Fatal("accepted modified signed notes")
	}
	for _, relative := range []string{"Example.dll", "plugins/../Example.dll", "plugins/a\\..\\Example.dll", "plugins/C:/Example.dll"} {
		if err := Apply(root, relative, patch, pub); err == nil {
			t.Fatalf("accepted invalid target %q", relative)
		}
	}
	checkContents(t, root, relative, before)
}

func TestHardLinkDeploymentPreservesStaging(t *testing.T) {
	root, relative, before, after, patch, pub := fixture(t)
	target := filepath.Join(root, relative)
	const stage = "Vortex staging.dll"
	staging := filepath.Join(root, stage)
	if err := os.Link(target, staging); err != nil {
		t.Skipf("hard linking is unavailable: %v", err)
	}
	if err := Apply(root, relative, patch, pub); err != nil {
		t.Fatal(err)
	}
	checkContents(t, root, relative, after)
	checkContents(t, root, stage, before)
	if err := Undo(root, patch.ID); err != nil {
		t.Fatal(err)
	}
	checkContents(t, root, relative, before)
	checkContents(t, root, stage, before)
	deployedInfo, deployedErr := os.Stat(target)
	stagingInfo, stagingErr := os.Stat(staging)
	if deployedErr != nil || stagingErr != nil || os.SameFile(deployedInfo, stagingInfo) {
		t.Fatalf("expected independent files after undo. Deployed error %v, staging error %v", deployedErr, stagingErr)
	}
}

func TestRejectSymlink(t *testing.T) {
	root, relative, before, _, patch, pub := fixture(t)
	target := filepath.Join(root, relative)
	staged := filepath.Join(filepath.Dir(target), "staging.dll")
	if err := os.Rename(target, staged); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("staging.dll", target); err != nil {
		t.Skipf("symbolic linking is unavailable: %v", err)
	}
	if err := Apply(root, relative, patch, pub); err == nil {
		t.Fatal("accepted a symbolic link to a DLL")
	}
	checkContents(t, filepath.Dir(staged), filepath.Base(staged), before)
}

func TestSparseDeltaRoundTrip(t *testing.T) {
	before := bytes.Repeat([]byte{1}, 5*1024*1024)
	after := bytes.Clone(before)
	after[0], after[len(after)-1] = 2, 3
	encoded, err := encodeDelta(before, after)
	if err != nil || len(encoded) > 64 {
		t.Fatalf("sparse edit encoded to %v bytes (%v)", len(encoded), err)
	}
	decoded, err := decodeDelta(encoded)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		from, want []byte
		reverse    bool
	}{{before, after, false}, {after, before, true}} {
		out, err := decoded.transform(tc.from, tc.reverse)
		if err != nil || !bytes.Equal(out, tc.want) {
			t.Fatalf("wrong delta result at reverse=%v (%v)", tc.reverse, err)
		}
	}
}
