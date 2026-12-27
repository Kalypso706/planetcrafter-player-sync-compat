package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/desktop"
	"planetcrafter-player-sync/internal/desktopupdate"
)

const monitorAddress = "127.0.0.1:48120"

func executable(dir, name string) string {
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(dir, name)
}

func updateStatus(root, state, version, reason string) {
	log.Printf("desktop_update state=%s version=%s reason=%s", state, version, reason)
	if err := desktopupdate.SaveLaunchStatus(root, state, version, reason); err != nil {
		log.Print("Desktop update outcome could not be saved.")
	}
}

func runUpdates(base, root, baseVersion string) error {
	state, err := desktopupdate.LoadActivation(root)
	if err != nil {
		updateStatus(root, "rejected", "", "state-error")
		return runBundledDesktop(base, baseVersion, root)
	}
	if state.Trial != "" {
		state.Failed, state.Trial = state.Trial, ""
		if err := state.Save(root); err != nil {
			updateStatus(root, "rejected", state.Failed, "state-error")
			return runBundledDesktop(base, baseVersion, root)
		}
		updateStatus(root, "rolled-back", state.Failed, "interrupted-trial")
	}
	current, currentVersion := base, baseVersion
	// A damaged confirmed bundle cannot lower the minimum version accepted.
	floor := currentVersion
	if desktopupdate.Newer(state.Current, floor) {
		floor = state.Current
		ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		release := filepath.Join(root, "releases", state.Current)
		err := verifySessionRelease(ctx, release, "", state.Current)
		cancel()
		if err == nil {
			current, currentVersion = filepath.Join(release, "bundle"), state.Current
		} else {
			updateStatus(root, "rejected", state.Current, "verification-failed")
		}
	}
	inbox := filepath.Join(root, "inbox")
	allowUpdates := createInbox(inbox) == nil
	if !allowUpdates {
		updateStatus(root, "rejected", "", "inbox-unavailable")
	}
	requested := ""
	for {
		if requested == "" {
			requested, err = runDesktop(current, currentVersion, root, nil, allowUpdates)
			if err != nil || requested == "" {
				return err
			}
		}
		version, trial := selectUpdateTrial(root, state, floor, requested)
		requested = ""
		if trial == "" {
			continue
		}
		var confirmed bool
		requested, err = runDesktop(trial, version, root, func() error {
			next := desktopupdate.Activation{Current: version}
			if err := next.Save(root); err != nil {
				return err
			}
			confirmed = true
			state = next
			updateStatus(root, "active", version, "")
			return nil
		}, allowUpdates)
		if confirmed {
			current, currentVersion, floor = trial, version, version
			if requested == "" {
				return err
			}
			continue
		}
		state.Trial, state.Failed = "", version
		if saveErr := state.Save(root); saveErr != nil {
			updateStatus(root, "rejected", version, "state-error")
			allowUpdates = false
		} else {
			updateStatus(root, "rolled-back", version, "launch-failed")
		}
	}
}

func runBundledDesktop(bundle, version, root string) error {
	_, err := runDesktop(bundle, version, root, nil, false)
	return err
}

func createInbox(inbox string) error {
	if err := os.Mkdir(inbox, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	info, err := os.Lstat(inbox)
	if err != nil || !info.IsDir() || reparsePoint(info) {
		return errors.New("desktop update inbox is not a regular directory")
	}
	return nil
}

func selectUpdateTrial(root string, state desktopupdate.Activation, current, requested string) (string, string) {
	if _, err := os.Lstat(filepath.Join(root, "disabled")); !errors.Is(err, os.ErrNotExist) {
		updateStatus(root, "deferred", requested, "paused")
		return "", ""
	}
	if !desktopupdate.Newer(requested, current) || requested == state.Failed {
		updateStatus(root, "rejected", requested, "version-rejected")
		return "", ""
	}
	if reason := deferReason(); reason != "" {
		updateStatus(root, "deferred", requested, reason)
		return "", ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	if err := verifySessionRelease(ctx, filepath.Join(root, "stage"), current, requested); err != nil {
		updateStatus(root, "rejected", requested, "verification-failed")
		if err := desktopupdate.QuarantineStage(root); err != nil {
			updateStatus(root, "rejected", requested, "state-error")
		}
		return "", ""
	}
	if reason := deferReason(); reason != "" {
		updateStatus(root, "deferred", requested, reason)
		return "", ""
	}
	bundle, err := desktopupdate.PrepareTrial(root, state, requested)
	if err != nil {
		updateStatus(root, "rejected", requested, "state-error")
		return "", ""
	}
	return requested, bundle
}

func verifySessionRelease(ctx context.Context, dir, current, expected string) error {
	feed, err := desktopupdate.VerifyStage(ctx, dir, runtime.GOOS, runtime.GOARCH, desktopupdate.EditionSession, current)
	if err != nil {
		return err
	}
	if !sessionReleaseMatches(feed, expected) {
		return errors.New("desktop update channel or version differs from the requested release")
	}
	return nil
}

func sessionReleaseMatches(feed desktopupdate.Feed, expected string) bool {
	return feed.Channel == desktopupdate.SessionChannel && feed.Version == expected
}

func deferReason() string {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	running, err := desktop.GameRunning(ctx)
	if err != nil {
		return "game-check-unavailable"
	}
	if running {
		return "game-running"
	}
	if !monitorPortFree(ctx) {
		return "monitor-running"
	}
	return ""
}

func monitorPortFree(ctx context.Context) bool {
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp4", monitorAddress)
	if err == nil {
		_ = conn.Close()
	}
	return monitorConnectionRefused(err)
}

type monitorProcess struct {
	cmd     *exec.Cmd
	in      io.WriteCloser
	stopped chan struct{}
}

const vaultDesktopEnv = "PS_PROFILE_VAULT_DESKTOP_TOKEN"

// Scope the handoff to one owned monitor and its shell. An attached shell
// never receives credentials inherited from the launcher's parent.
func desktopChildEnvironment(parent []string, token string) []string {
	env := make([]string, 0, len(parent)+1)
	for _, pair := range parent {
		key, _, _ := strings.Cut(pair, "=")
		if !strings.EqualFold(key, vaultDesktopEnv) {
			env = append(env, pair)
		}
	}
	if token != "" {
		env = append(env, vaultDesktopEnv+"="+token)
	}
	return env
}

func startMonitor(bundle, root string, allowUpdates bool, vaultToken string) (*monitorProcess, error) {
	args := []string{"-no-browser", "-desktop-update-supervised"}
	if allowUpdates {
		args = append(args, "-desktop-update-root", root)
	}
	cmd := exec.Command(executable(bundle, filepath.Join("resources", "player-sync-monitor")), args...)
	cmd.Env = desktopChildEnvironment(os.Environ(), vaultToken)
	cmd.Dir = bundle
	cmd.Stderr = os.Stderr
	hideMonitorConsole(cmd)
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		return nil, err
	}
	monitor := &monitorProcess{cmd: cmd, in: in, stopped: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		close(monitor.stopped)
	}()
	return monitor, nil
}

func (m *monitorProcess) close() {
	_ = m.in.Close()
	select {
	case <-m.stopped:
	case <-time.After(6 * time.Second):
		_ = m.cmd.Process.Kill()
		<-m.stopped
	}
}

func runDesktop(bundle, version, root string, confirm func() error, allowUpdates bool) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	free := monitorPortFree(ctx)
	cancel()
	var monitor *monitorProcess
	var vaultToken string
	if free {
		var secret [32]byte
		if _, err := rand.Read(secret[:]); err != nil {
			return "", errors.New("could not initialize private desktop communication")
		}
		vaultToken = hex.EncodeToString(secret[:])
		clear(secret[:])
		var err error
		monitor, err = startMonitor(bundle, root, allowUpdates, vaultToken)
		if err != nil {
			return "", err
		}
		defer monitor.close()
	} else if confirm != nil {
		return "", errors.New("the desktop trial requires its own monitor")
	}

	for {
		pid := 0
		if monitor != nil {
			pid = monitor.cmd.Process.Pid
		}
		restart, err := runShell(bundle, root, pid, confirm, vaultToken)
		if err != nil || restart == "" || monitor == nil || !allowUpdates {
			return "", err
		}
		// Every trial is confirmed at most once even if a later restart claim
		// fails and the shell must reopen on the same running monitor.
		confirm = nil
		if requestMonitorRestart(pid, version, restart) {
			select {
			case <-monitor.stopped:
				return restart, nil
			case <-time.After(7 * time.Second):
				updateStatus(root, "deferred", restart, "monitor-still-running")
			}
		} else {
			select {
			case <-monitor.stopped:
				// A lost response cannot attest that the monitor went idle.
				updateStatus(root, "deferred", restart, "monitor-acknowledgement-lost")
				return "", runBundledDesktop(bundle, version, root)
			default:
			}
			updateStatus(root, "deferred", restart, "monitor-declined-restart")
		}
	}
}

func runShell(bundle, root string, pid int, confirm func() error, vaultToken string) (string, error) {
	cmd := exec.Command(executable(bundle, "player-sync-ui"))
	cmd.Dir = bundle
	trial := ""
	if confirm != nil {
		trial = "1"
	}
	cmd.Env = append(desktopChildEnvironment(os.Environ(), vaultToken), "PS_DESKTOP_SUPERVISED=1", "PS_DESKTOP_UPDATE_TRIAL="+trial,
		"PS_DESKTOP_UPDATE_MONITOR_PID="+strconv.Itoa(pid), "PS_DESKTOP_CONTROL_PORT=", "PS_DESKTOP_CONTROL_TOKEN=")
	cmd.Stderr = os.Stderr
	signals := &shellOutput{ready: make(chan struct{})}
	startShell := startStdioShell
	if runtime.GOOS == "windows" {
		startShell = startWindowsShell
	}
	in, finished, err := startShell(cmd, signals)
	if err != nil {
		updateStatus(root, "rejected", "", "shell-start-failed")
		return "", err
	}
	defer in.Close()
	if confirm != nil {
		err := waitForTrial(signals.ready, finished, 20*time.Second, func() error {
			if err := confirm(); err != nil {
				return err
			}
			_, err := io.WriteString(in, "trial-confirmed\n")
			return err
		})
		if err != nil {
			if !errors.Is(err, errTrialExit) {
				_, _ = io.WriteString(in, "quit\n")
				select {
				case <-finished:
				case <-time.After(3 * time.Second):
					_ = cmd.Process.Kill()
					<-finished
				}
			}
			return "", err
		}
	}
	if err := serveFocus(root, in, finished); err != nil {
		updateStatus(root, "rejected", "", "shell-exit-failed")
		return "", err
	}
	return signals.restart, nil
}

func startStdioShell(cmd *exec.Cmd, signals *shellOutput) (io.WriteCloser, <-chan error, error) {
	in, err := cmd.StdinPipe()
	if err != nil {
		return nil, nil, err
	}
	cmd.Stdout = signals
	if err := cmd.Start(); err != nil {
		_ = in.Close()
		return nil, nil, err
	}
	finished := make(chan error, 1)
	go func() { finished <- cmd.Wait() }()
	return in, finished, nil
}

var errTrialExit = errors.New("desktop trial exited before readiness")

func waitForTrial(ready <-chan struct{}, finished <-chan error, deadline time.Duration, confirm func() error) error {
	timer := time.NewTimer(deadline)
	defer timer.Stop()
	select {
	case <-finished:
		return errTrialExit
	case <-ready:
		select {
		case <-finished:
			return errTrialExit
		default:
		}
		return confirm()
	case <-timer.C:
		return errors.New("desktop trial readiness timed out")
	}
}

// Only bounded, complete lines from the supervised shell are signals.
// The shell's finish channel joins the output writer before callers read restart.
type shellOutput struct {
	ready    chan struct{}
	line     [128]byte
	used     int
	overlong bool
	restart  string
}

func (o *shellOutput) Write(chunk []byte) (int, error) {
	size := len(chunk)
	for len(chunk) != 0 {
		line, next, terminated := bytes.Cut(chunk, []byte{'\n'})
		if !o.overlong {
			if len(line) > len(o.line)-o.used {
				o.overlong = true
			} else {
				o.used += copy(o.line[o.used:], line)
			}
		}
		if terminated {
			if !o.overlong {
				o.signal(strings.TrimSuffix(string(o.line[:o.used]), "\r"))
			}
			o.used, o.overlong = 0, false
		}
		chunk = next
	}
	return size, nil
}

func (o *shellOutput) signal(line string) {
	if line == "PLAYER_SYNC_WINDOW_READY" {
		select {
		case <-o.ready:
		default:
			close(o.ready)
		}
	}
	if version, ok := strings.CutPrefix(line, "PLAYER_SYNC_UPDATE_RESTART "); ok && desktopupdate.IsVersion(version) {
		if o.restart == "" || o.restart == version {
			o.restart = version
		} else {
			// A malformed handoff cannot choose an update.
			o.restart = "invalid"
		}
	}
}

func requestMonitorRestart(pid int, current, target string) bool {
	if pid <= 0 || !desktopupdate.Newer(target, current) {
		return false
	}
	client := &http.Client{
		Timeout:       3 * time.Second,
		Transport:     &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	defer client.CloseIdleConnections()
	return commitMonitorRestart(client, "http://"+monitorAddress, pid, current, target)
}

func commitMonitorRestart(client *http.Client, origin string, pid int, current, target string) bool {
	var info struct {
		Product  string `json:"product"`
		Version  string `json:"version"`
		Edition  string `json:"edition"`
		Protocol int    `json:"protocol"`
		FullAuto bool   `json:"fullAuto"`
		PID      int    `json:"pid"`
		CSRF     string `json:"csrf"`
	}
	req, err := http.NewRequest(http.MethodGet, origin+"/api/desktop-info", nil)
	if err != nil || !desktopJSON(client, req, &info) ||
		info.Product != desktopupdate.Product || info.Version != current ||
		info.Edition != desktop.DesktopEdition || info.Protocol != desktop.DesktopProtocol ||
		!info.FullAuto || info.PID != pid || len(info.CSRF) < 32 || len(info.CSRF) > 128 {
		return false
	}
	body := fmt.Sprintf(`{"action":"commit-restart","version":%q}`, target)
	req, err = http.NewRequest(http.MethodPost, origin+"/api/desktop-update", strings.NewReader(body))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", origin)
	req.Header.Set("X-CSRF-Token", info.CSRF)
	var commit struct {
		OK      bool   `json:"ok"`
		Restart bool   `json:"restart"`
		Version string `json:"version"`
	}
	return desktopJSON(client, req, &commit) && commit.OK && commit.Restart && commit.Version == target
}

func desktopJSON(client *http.Client, req *http.Request, dst any) bool {
	response, err := client.Do(req)
	if err != nil {
		return false
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, 4097))
	return err == nil && len(data) <= 4096 && json.Unmarshal(data, dst) == nil
}
