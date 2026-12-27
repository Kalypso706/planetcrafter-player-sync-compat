package desktop

import (
	"context"
	"errors"
	"os"
	"path"
	"testing"
	"time"
)

func TestSessionRunRecoveryProtectsLiveAndUnknownData(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	runs, err := a.privateSessionDir(sessionRunsDir, true)
	if err != nil {
		t.Fatal(err)
	}
	defer runs.Close()
	const run = "run-0123456789abcdef01234567"
	const unknown = "run-0123456789abcdef01234568"
	data := localArchiveTestDLL()
	manifest := []sessionFile{
		sessionFileRecord("core/BepInEx.Preloader.dll", data),
		sessionFileRecord(sessionHostDir+bridgeDLL, data),
	}
	for _, file := range manifest {
		fileInF7Fixture(t, runs, path.Join(run, "BepInEx", file.Path), string(data))
	}
	for _, p := range []string{path.Join(run, "BepInEx/config/preferences.cfg"), path.Join(unknown, "personal.txt")} {
		fileInF7Fixture(t, runs, p, "preserve")
	}
	if err := writeSessionRecoveryReceipt(runs, run, run, manifest); err != nil {
		t.Fatal(err)
	}
	open := true
	a.checkGame = func(context.Context) (bool, error) { return open, nil }
	activeOwner := func(int) (bool, error) { return false, nil }
	goneOwner := func(int) (bool, error) { return true, nil }
	uncertainOwner := func(int) (bool, error) { return false, errors.New("unavailable") }
	checkKept := func() {
		t.Helper()
		if _, err := runs.Lstat(run); err != nil {
			t.Fatalf("recovery moved a stage it had to preserve: %v", err)
		}
	}
	if !a.recoverSessionRunsOnce(t.Context(), time.Now(), goneOwner) {
		t.Fatal("recovery did not defer with an open game")
	}
	checkKept()
	open = false
	if !a.recoverSessionRunsOnce(t.Context(), time.Now(), activeOwner) {
		t.Fatal("recovery did not defer with a live owner")
	}
	checkKept()
	a.recoverSessionRunsOnce(t.Context(), time.Now(), uncertainOwner)
	checkKept()
	stage := sessionStage{Root: path.Join(runs.Name(), run, "BepInEx"), Digest: sessionFilesDigest(manifest)}
	if err := a.markSessionRecoveryLaunch(t.Context(), stage); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if !a.recoverSessionRunsOnce(t.Context(), now, goneOwner) {
		t.Fatal("recovery did not defer during the Steam launch grace")
	}
	checkKept()
	if a.recoverSessionRunsOnce(t.Context(), now.Add(sessionRecoveryGrace*2), goneOwner) {
		t.Fatal("recovery still pending after moving the interrupted run")
	}
	if _, err := runs.Lstat(run); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("interrupted run still occupies active storage: %v", err)
	}
	if _, err := runs.Stat(path.Join(unknown, "personal.txt")); err != nil {
		t.Fatal("unrecognized folder was modified", err)
	}
	recovered, err := a.privateSessionDir(sessionRecoveredDir, false)
	if err != nil {
		t.Fatal(err)
	}
	defer recovered.Close()
	preferences, err := recovered.ReadFile(path.Join(run, "BepInEx/config/preferences.cfg"))
	if err != nil || string(preferences) != "preserve" {
		t.Fatal("recovery discarded local runtime settings", err)
	}
}
