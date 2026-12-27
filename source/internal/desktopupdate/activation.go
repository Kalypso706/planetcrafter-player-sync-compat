package desktopupdate

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// Activation tracks the confirmed bundle and an interrupted startup trial.
// Only the launcher holding the installation lock may write this file.
type Activation struct {
	Current string `json:"current,omitempty"`
	Trial   string `json:"trial,omitempty"`
	Failed  string `json:"failed,omitempty"`
}

type LaunchStatus struct {
	State   string    `json:"state"`
	Version string    `json:"version,omitempty"`
	Reason  string    `json:"reason,omitempty"`
	At      time.Time `json:"at"`
}

func LoadActivation(root string) (Activation, error) {
	file, err := os.Open(filepath.Join(root, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return Activation{}, nil
	}
	if err != nil {
		return Activation{}, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 1025))
	if err != nil {
		return Activation{}, err
	}
	var state Activation
	if len(raw) > 1024 || json.Unmarshal(raw, &state) != nil {
		return Activation{}, errors.New("invalid desktop activation state")
	}
	for _, v := range []string{state.Current, state.Trial, state.Failed} {
		if v != "" && !IsVersion(v) {
			return Activation{}, errors.New("invalid desktop activation version")
		}
	}
	return state, nil
}

func (a Activation) Save(root string) error {
	return writeActivationJSON(root, "state.json", a)
}

func SaveLaunchStatus(root, state, version, reason string) error {
	return writeActivationJSON(root, "launch-status.json", LaunchStatus{
		State: state, Version: version, Reason: reason, At: time.Now().UTC(),
	})
}

func writeActivationJSON(root, name string, data any) error {
	f, err := os.CreateTemp(root, ".activation-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	writeErr := json.NewEncoder(f).Encode(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		return err
	}
	return os.Rename(f.Name(), filepath.Join(root, name))
}

// ConfirmedBundle checks the complete committed archive and the files which
// will execute. The embedded bootstrap stays usable if the version is damaged.
func ConfirmedBundle(ctx context.Context, root, version, edition string) (string, error) {
	if !IsVersion(version) {
		return "", errors.New("invalid desktop bundle version")
	}
	dir := filepath.Join(root, "releases", version)
	feed, err := VerifyStage(ctx, dir, runtime.GOOS, runtime.GOARCH, edition, "")
	if err != nil {
		return "", err
	}
	if feed.Version != version {
		return "", errors.New("confirmed desktop bundle version differs from its feed")
	}
	return filepath.Join(dir, "bundle"), nil
}

// PrepareTrial records the trial before moving the already verified staging
// directory, so even a crash between those operations recovers on next launch.
func PrepareTrial(root string, state Activation, version string) (string, error) {
	if !IsVersion(version) || version == state.Failed {
		return "", errors.New("desktop bundle cannot be tried")
	}
	versions := filepath.Join(root, "releases")
	if err := os.MkdirAll(versions, 0700); err != nil {
		return "", err
	}
	dir := filepath.Join(versions, version)
	if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("desktop bundle destination already exists or is inaccessible")
	}
	state.Trial = version
	if err := state.Save(root); err != nil {
		return "", err
	}
	if err := os.Rename(filepath.Join(root, "stage"), dir); err != nil {
		return "", err
	}
	return filepath.Join(dir, "bundle"), nil
}

func QuarantineStage(root string) error {
	err := os.Rename(filepath.Join(root, "stage"), filepath.Join(root, "rejected-"+rand.Text()))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
