package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"planetcrafter-player-sync/internal/desktop"
)

func TestLauncherRejectsIncompatiblePackages(t *testing.T) {
	base := t.TempDir()
	app := filepath.Join(base, "resources", "app")
	if err := os.MkdirAll(app, 0o700); err != nil {
		t.Fatal(err)
	}
	current := manifest{
		Name: "planetcrafter-player-sync", Version: desktop.DesktopVersion,
		FullAuto: true, Edition: desktop.DesktopEdition, Protocol: desktop.DesktopProtocol,
	}
	for _, tc := range []struct {
		name string
		edit func(*manifest)
	}{
		{"current", nil},
		{"old version", func(m *manifest) { m.Version = "0.8.0" }},
		{"old protocol", func(m *manifest) { m.Protocol = 4 }},
		{"old edition", func(m *manifest) { m.Edition = "player-sync-lean-session" }},
		{"missing bridge", func(m *manifest) { m.FullAuto = false }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			meta := current
			if tc.edit != nil {
				tc.edit(&meta)
			}
			data, err := json.Marshal(meta)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(app, "package.json"), data, 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := readManifest(base); (err == nil) != (tc.edit == nil) {
				t.Errorf("unexpected launcher validation result: %v", err)
			}
		})
	}
}

func TestLauncherLockReleasedWhenClosed(t *testing.T) {
	root := t.TempDir()
	lock, busy, err := acquire(root)
	if err != nil || busy {
		t.Fatalf("first launcher could not lock: %v", err)
	}
	defer lock.Close()
	if second, busy, err := acquire(root); !busy || err == nil {
		if second != nil {
			_ = second.Close()
		}
		t.Fatalf("concurrent launcher should be busy: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	next, busy, err := acquire(root)
	if err != nil || busy {
		t.Fatalf("next launcher could not take lock: %v", err)
	}
	defer next.Close()
}
