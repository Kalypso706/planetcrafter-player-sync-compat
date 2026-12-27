package desktop

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFieldRadioFullStage(t *testing.T) {
	src := os.Getenv("PLAYER_SYNC_TEST_RADIO")
	if src == "" {
		t.Skip("requires the local Field Terminal default station file and adjacent DLL")
	}
	app := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	run, err := newSessionRunName()
	if err != nil {
		t.Fatal(err)
	}
	stage := sessionStage{Root: filepath.Join(app.dir, sessionRunsDir, run, "BepInEx")}
	if err := os.MkdirAll(filepath.Join(stage.Root, "core"), 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(stage.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	dll, err := os.ReadFile(filepath.Join(filepath.Dir(src), "FieldTerminal.dll"))
	if err != nil || syncDigest(dll) != fieldRadioDLL {
		t.Fatal("expected Field Terminal 1.1.0")
	}
	radio, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	rec := sessionFileRecord(fieldRadioDir+"FieldTerminal.dll", dll)
	stage.files = []sessionFile{rec}
	stage.Digest = sessionFilesDigest(stage.files)
	fileInF7Fixture(t, root, rec.Path, string(dll))
	verify := func(want bool) {
		t.Helper()
		if err := app.verifySessionStage(t.Context(), stage); (err == nil) != want {
			t.Fatalf("expected valid=%t, got %v", want, err)
		}
	}
	verify(true)
	fileInF7Fixture(t, root, fieldRadioFile, string(radio))
	verify(false)
	stage.launched = true
	verify(true)
	fileInF7Fixture(t, root, fieldRadioFile, "{}")
	verify(false)
	fileInF7Fixture(t, root, fieldRadioFile, string(radio))
	fileInF7Fixture(t, root, fieldRadioDir+"unlisted.dll", string(dll))
	verify(false)
}

func TestFieldRadioRuntime(t *testing.T) {
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	stage := sessionStage{launched: true, files: []sessionFile{{Path: fieldRadioDir + "FieldTerminal.dll", SHA256: fieldRadioDLL}}}
	check := func(want bool) {
		t.Helper()
		if verifiedFieldRadio(t.Context(), root, stage, fieldRadioFile) != want {
			t.Fatalf("station verification expected %v", want)
		}
	}
	fileInF7Fixture(t, root, fieldRadioFile, `{"stations":[]}`)
	check(false)
	if src := os.Getenv("PLAYER_SYNC_TEST_RADIO"); src != "" {
		data, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		fileInF7Fixture(t, root, fieldRadioFile, string(data))
		check(true)
		stage.launched = false
		check(false)
		stage.launched = true
		stage.files[0].SHA256 = syncDigest([]byte("other"))
		check(false)
		stage.files = nil
		check(false)
	}
}
