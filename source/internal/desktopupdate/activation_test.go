package desktopupdate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestActivationTrialRecovery(t *testing.T) {
	root := t.TempDir()
	before := Activation{Current: "0.5.3"}
	if err := before.Save(root); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "stage", "bundle"), 0700); err != nil {
		t.Fatal(err)
	}
	bundle, err := PrepareTrial(root, before, "0.5.4")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(bundle); err != nil {
		t.Fatal(err)
	}
	state, err := LoadActivation(root)
	if err != nil || state.Current != "0.5.3" || state.Trial != "0.5.4" {
		t.Fatalf("interrupted trial did not preserve prior version: %+v, %v", state, err)
	}
}

func TestActivationIgnoresInvalidPath(t *testing.T) {
	root := t.TempDir()
	if err := (Activation{Current: "../elsewhere"}).Save(root); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadActivation(root); err == nil {
		t.Fatal("activation unexpectedly accepted an invalid version")
	}
}
