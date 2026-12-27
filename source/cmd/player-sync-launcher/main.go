package main

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/desktop"
)

type manifest struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	FullAuto bool   `json:"fullAuto"`
	Edition  string `json:"edition"`
	Protocol int    `json:"protocol"`
}

const workspaceName = ".player-sync-public"

func main() {
	if err := run(); err != nil {
		log.Print("Player Sync could not launch. ", err)
		os.Exit(1)
	}
}

func run() error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	exe, err = filepath.EvalSymlinks(exe)
	if err != nil {
		return err
	}
	base := filepath.Dir(exe)
	meta, err := readManifest(base)
	if err != nil {
		return err
	}
	root := filepath.Join(base, workspaceName)
	if err := os.MkdirAll(root, 0700); err != nil {
		log.Print("Desktop launcher workspace unavailable in this installation.")
		return launchFallback(base)
	}
	info, err := os.Lstat(root)
	if err != nil || !info.IsDir() || reparsePoint(info) {
		log.Print("Desktop launcher workspace is inaccessible.")
		return launchFallback(base)
	}
	lock, busy, err := acquire(root)
	if busy {
		return requestFocus(root)
	}
	if err != nil {
		log.Print("Desktop launcher lock unavailable.")
		return launchFallback(base)
	}
	defer lock.Close()

	return runUpdates(base, root, meta.Version)
}

func readManifest(base string) (manifest, error) {
	var meta manifest
	f, err := os.Open(filepath.Join(base, "resources", "app", "package.json"))
	if err != nil {
		return meta, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil || len(raw) > 4096 || json.Unmarshal(raw, &meta) != nil ||
		meta.Name != "planetcrafter-player-sync" {
		return meta, errors.New("invalid desktop package")
	}
	if meta.Edition != desktop.DesktopEdition || meta.Version != desktop.DesktopVersion ||
		meta.Protocol != desktop.DesktopProtocol || !meta.FullAuto {
		return meta, errors.New("the desktop package and launcher versions or protocols differ")
	}
	return meta, nil
}

func launchFallback(base string) error {
	cmd := exec.Command(executable(base, "player-sync-ui"))
	cmd.Dir = base
	cmd.Env = append(os.Environ(), "PS_DESKTOP_SUPERVISED=", "PS_DESKTOP_UPDATE_MONITOR_PID=", "PS_DESKTOP_UPDATE_TRIAL=",
		"PS_DESKTOP_CONTROL_PORT=", "PS_DESKTOP_CONTROL_TOKEN=")
	cmd.Stderr = os.Stderr
	return cmd.Run()
}

func serveFocus(root string, in io.Writer, finished <-chan error) error {
	poll := time.NewTicker(250 * time.Millisecond)
	defer poll.Stop()
	var last string
	for {
		select {
		case err := <-finished:
			return err
		case <-poll.C:
			f, err := os.Open(filepath.Join(root, "focus"))
			if err != nil {
				continue
			}
			raw, _ := io.ReadAll(io.LimitReader(f, 64))
			_ = f.Close()
			next := strings.TrimSpace(string(raw))
			if next != "" && next != last {
				last = next
				if _, err := io.WriteString(in, "focus\n"); err != nil {
					log.Print("Desktop launcher could not deliver a focus request.")
				}
			}
		}
	}
}

func requestFocus(root string) error {
	f, err := os.CreateTemp(root, ".focus-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := io.WriteString(f, rand.Text())
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	if err := os.Rename(f.Name(), filepath.Join(root, "focus")); err != nil {
		return fmt.Errorf("could not request desktop focus: %w", err)
	}
	return nil
}
