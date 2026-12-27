package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"regexp"
	"strings"
	"time"
)

const (
	startupModLogPath = "LogOutput.log"
	// Verified debug launches can exceed 160 KiB before the listener starts.
	// Cap the fresh prefix and scan it without allocating one slice per line.
	startupModLogWindow   = 4 << 20
	startupModBaselineAge = 8 * time.Second
	startupModCaptureAge  = 75 * time.Second
	startupModReportName  = "Player Sync Startup Diagnostics"
	startupModSummary     = "BepInEx reported one or more errors before the Player Sync error listener was ready."

	startupModHeaderPrefix = "[Message:   BepInEx] BepInEx "
	startupModChainStart   = "[Message:   BepInEx] Chainloader started"
	startupModChainDone    = "[Message:   BepInEx] Chainloader startup complete"
	startupModBridgeReady  = "[Info   :PlanetCrafter Player Sync] Player Sync error listener ready."
)

var (
	startupModLogHeader = regexp.MustCompile(`^\[Message:   BepInEx\] BepInEx 5(?:\.[0-9]{1,4}){2,3} - Planet Crafter(?: \([^()\r\n]{1,100}\))?$`)
	startupModSubject   = regexp.MustCompile(`^(?:Error loading|Could not load) \[([^\]\r\n]{1,80}) [0-9]{1,5}(?:\.[0-9]{1,5}){1,3}\] (?:[:]|because it (?:has missing dependencies:|is incompatible with:))`)
	errStartupModWindow = errors.New("startup log exceeded the bounded capture before listener readiness")
	startupModLoadError = regexp.MustCompile(`^(?:Error loading \[PlanetCrafter Player Sync [0-9]+(?:\.[0-9]+){1,3}\] : |Could not load \[PlanetCrafter Player Sync [0-9]+(?:\.[0-9]+){1,3}\] because it (?:has missing dependencies:|is incompatible with:))`)
	errStartupModLog    = errors.New("could not verify a contiguous startup log")
	errStartupModBusy   = errors.New("the startup log is changing")
)

type startupModScope struct {
	root, profile, server string
}

type startupModBaseline struct {
	scope    startupModScope
	at       time.Time
	known    bool
	consent  bool
	folder   fs.FileInfo
	file     fs.FileInfo
	lastLine []byte
}

type startupModCapture struct {
	baseline startupModBaseline
	expires  time.Time
}

type startupModDelivery struct {
	scope    startupModScope
	cancel   context.CancelFunc
	folder   fs.FileInfo
	closedAt time.Time
	binding  string // Game binding, when available. Guarded by App.mu.
}

// App.mu guards state. The session watcher does bounded local reads. One
// delivery worker at a time may use the official service for this feature.
type startupModDiagnostics struct {
	running  bool
	baseline startupModBaseline
	capture  *startupModCapture
	delivery *startupModDelivery
}

func (a *App) startupModScopeLocked() startupModScope {
	return startupModScope{root: a.runtimeRootLocked(), profile: a.config.Root, server: a.config.Server}
}

func readStartupModConsent(ctx context.Context, scope startupModScope) bool {
	policy, err := readLocalReporting(ctx, scope.root)
	return err == nil && policy.ModDiagnosticsAllowed()
}

func (a *App) recordStartupModLocked(counter, level, message string) {
	a.counters["Startup mod diagnostics "+counter]++
	a.record(event{time.Now().UTC(), level, "Player Sync", message})
}

func takeStartupModBaseline(ctx context.Context, scope startupModScope, at time.Time) startupModBaseline {
	b := startupModBaseline{scope: scope, at: at}
	root, err := openVortexAbsoluteDirectory(scope.root)
	if err != nil {
		return b
	}
	defer root.Close()
	policy, _, err := localReportingAt(ctx, root)
	b.consent = err == nil && policy.ModDiagnosticsAllowed()
	if !b.consent {
		return b
	}
	b.folder, err = root.Stat(".")
	if err != nil {
		return b
	}
	f, info, err := openStartupModLog(root)
	if errors.Is(err, fs.ErrNotExist) {
		b.known = ctx.Err() == nil
		return b
	}
	if err != nil {
		return b
	}
	defer f.Close()
	if info.ModTime().After(at) {
		return b
	}
	witness := make([]byte, min(int64(64), info.Size()))
	if len(witness) > 0 {
		if _, err := f.ReadAt(witness, info.Size()-int64(len(witness))); err != nil {
			return b
		}
	}
	after, err := root.Lstat(startupModLogPath)
	if err == nil && sameVortexFile(info, after) && ctx.Err() == nil {
		b.known, b.file, b.lastLine = true, info, witness
	}
	return b
}

func openStartupModLog(root *os.Root) (*os.File, fs.FileInfo, error) {
	before, err := root.Lstat(startupModLogPath)
	if err != nil {
		return nil, nil, err
	}
	if bridgeReparse(before) || !before.Mode().IsRegular() {
		return nil, nil, errStartupModLog
	}
	f, err := root.Open(startupModLogPath)
	if err != nil {
		return nil, nil, err
	}
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(before, opened) {
		f.Close()
		return nil, nil, errStartupModLog
	}
	if linked, err := bridgeHardLink(f, opened); linked || err != nil {
		f.Close()
		return nil, nil, errStartupModLog
	}
	return f, opened, nil
}

// The reviewed BepInEx logger appends at EOF or truncates in place. A
// same-file reset still requires a fresh startup header at offset zero.
// Alternate log paths and file replacement cannot establish continuity.
func (b startupModBaseline) read(ctx context.Context, now time.Time) ([]byte, bool, error) {
	root, err := openVortexAbsoluteDirectory(b.scope.root)
	if err != nil {
		return nil, false, err
	}
	defer root.Close()
	folder, err := root.Stat(".")
	if err != nil || !os.SameFile(b.folder, folder) {
		return nil, false, errStartupModLog
	}
	f, info, err := openStartupModLog(root)
	if errors.Is(err, fs.ErrNotExist) && b.file == nil {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	if b.file != nil && !os.SameFile(b.file, info) {
		return nil, false, errStartupModLog
	}
	if !info.ModTime().After(b.at) || info.Size() == 0 {
		return nil, false, nil
	}
	if info.ModTime().After(now.Add(2 * time.Second)) {
		return nil, false, errStartupModLog
	}
	var offset int64
	if b.file != nil && len(b.lastLine) > 0 && info.Size() >= b.file.Size() {
		witness := make([]byte, len(b.lastLine))
		if _, err := f.ReadAt(witness, b.file.Size()-int64(len(witness))); err != nil {
			return nil, false, errStartupModBusy
		}
		if bytes.Equal(witness, b.lastLine) {
			offset = b.file.Size()
			if offset < info.Size() && witness[len(witness)-1] != '\n' {
				return nil, false, errStartupModLog
			}
		}
	}
	count := info.Size() - offset
	data := make([]byte, min(count, int64(startupModLogWindow)))
	if _, err := f.ReadAt(data, offset); errors.Is(err, io.EOF) {
		return nil, false, errStartupModBusy
	} else if err != nil || ctx.Err() != nil {
		return nil, false, errStartupModLog
	}
	after, err := root.Lstat(startupModLogPath)
	if err != nil || !os.SameFile(info, after) || bridgeReparse(after) {
		return nil, false, errStartupModLog
	}
	if int64(len(data)) != min(count, int64(startupModLogWindow)) || !sameVortexFile(info, after) {
		return nil, false, errStartupModBusy
	}
	return data, count >= startupModLogWindow, nil
}

// Only complete lines from the fresh file epoch contribute. The error
// listener boundary or an explicitly failed bridge at chainloader completion
// determines which rows are eligible. No source text leaves this function.
func parseStartupModLog(data []byte, full bool) (*modDiagnosticsReport, bool, error) {
	header, rest, complete := bytes.Cut(data, []byte{'\n'})
	if !complete {
		if full {
			return nil, true, errStartupModWindow
		}
		return nil, false, nil
	}
	if !startupModLogHeader.Match(bytes.TrimSuffix(header, []byte{'\r'})) ||
		bytes.Contains(data, []byte("\n"+startupModHeaderPrefix)) {
		return nil, true, errStartupModLog
	}
	var started, failed bool
	// This path runs before the bridge can verify its loaded plugin set.
	result := &modDiagnosticsReport{Version: modDiagnosticsVersion}
	counts := make(map[string]modDiagnosticsSource)
	for len(rest) > 0 {
		raw, remaining, ok := bytes.Cut(rest, []byte{'\n'})
		if !ok {
			break
		}
		rest = remaining
		if len(raw) == 0 || raw[0] != '[' {
			continue
		}
		line := string(bytes.TrimSuffix(raw, []byte{'\r'}))
		switch line {
		case startupModChainStart:
			if started {
				return nil, true, errStartupModLog
			}
			started = true
		case startupModBridgeReady, startupModChainDone:
			if !started {
				return nil, true, errStartupModLog
			}
			if len(counts) == 0 || (line == startupModChainDone && !failed) {
				return nil, true, nil
			}
			for _, source := range counts {
				result.Sources = append(result.Sources, source)
			}
			return result, true, nil
		}
		// Verbose Harmony traces can contain thousands of large debug lines.
		// Only the bounded log header and known loader messages are relevant.
		prefix := strings.TrimLeft(line[1:], " \t")
		if !strings.HasPrefix(prefix, "Error") && !strings.HasPrefix(prefix, "Fatal") {
			continue
		}
		match := logLine.FindStringSubmatch(line[:min(len(line), 512)])
		if len(match) != 4 {
			continue
		}
		level := strings.TrimSpace(match[1])
		name := strings.TrimSpace(match[2])
		if started && name == "BepInEx" && level == "Error" && startupModLoadError.MatchString(match[3]) {
			failed = true
		}
		if level != "Error" && level != "Fatal" {
			continue
		}
		switch name {
		case "BepInEx":
			if subject := startupModSubject.FindStringSubmatch(match[3]); started && len(subject) == 2 && modDiagnosticsSources[subject[1]] {
				name = subject[1]
			}
		case "Unity Log":
			name = "Unity"
		case "ModConfMenu.Patcher.Be5":
			name = "ModConfMenu"
		}
		if !modDiagnosticsSources[name] {
			name = "Other"
			result.Unknown++
		}
		row := counts[name]
		row.Source = name
		if level == "Error" {
			row.Error++
		} else {
			row.Fatal++
		}
		counts[name] = row
	}
	if full {
		return nil, true, errStartupModWindow
	}
	return nil, false, nil
}

// A prepared launch already confirmed the process closed. Capture its
// temporary root before dispatch so the first running poll has a baseline.
func (a *App) armPreparedStartupModDiagnostics(ctx context.Context, root string) {
	a.mu.Lock()
	scope := a.startupModScopeLocked()
	a.mu.Unlock()
	if scope.root != root || a.allowGameSend == nil || !a.allowGameSend(scope.server) {
		return
	}
	b := takeStartupModBaseline(ctx, scope, time.Now())
	a.mu.Lock()
	defer a.mu.Unlock()
	if ctx.Err() != nil || scope != a.startupModScopeLocked() {
		return
	}
	a.cancelStartupModLocked()
	a.startupMod.running = false
	a.startupMod.baseline = b
}

func (a *App) cancelStartupModLocked() {
	if a.startupMod.capture != nil {
		a.recordStartupModLocked("discarded", "info", "A pending startup diagnostic was dropped when the current game or consent changed.")
		a.startupMod.capture = nil
	}
	if delivery := a.startupMod.delivery; delivery != nil {
		delivery.cancel()
	}
}

func (a *App) observeStartupModDiagnostics(ctx context.Context, scope startupModScope, running bool, processErr error, now time.Time) {
	a.mu.Lock()
	if scope != a.startupModScopeLocked() || ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	state := &a.startupMod
	if processErr != nil || scope.root == "" || a.allowGameSend == nil || !a.allowGameSend(scope.server) {
		a.cancelStartupModLocked()
		state.baseline = startupModBaseline{}
		state.running = running || processErr != nil
		a.mu.Unlock()
		return
	}
	if !running {
		a.cancelStartupModLocked()
		state.running = false
		a.mu.Unlock()
		b := takeStartupModBaseline(ctx, scope, now)
		a.mu.Lock()
		if !state.running && !a.gameOpen && scope == a.startupModScopeLocked() && !state.baseline.at.After(now) {
			state.baseline = b
		}
		a.mu.Unlock()
		return
	}
	var missingBaseline bool
	if !state.running {
		state.running = true
		b := state.baseline
		state.baseline = startupModBaseline{}
		if b.scope == scope && b.known && !now.Before(b.at) && now.Sub(b.at) <= startupModBaselineAge {
			state.capture = &startupModCapture{baseline: b, expires: now.Add(startupModCaptureAge)}
		} else {
			missingBaseline = true
		}
	}
	c := state.capture
	d := state.delivery
	a.mu.Unlock()
	if c == nil && d == nil && !missingBaseline {
		return
	}
	consented := readStartupModConsent(ctx, scope)
	a.mu.Lock()
	if !consented || (c != nil && c.baseline.scope != scope) || (d != nil && d.scope != scope) ||
		scope != a.startupModScopeLocked() || !a.gameOpen || ctx.Err() != nil {
		a.cancelStartupModLocked()
		a.mu.Unlock()
		return
	}
	if missingBaseline {
		a.recordStartupModLocked("launches without baseline", "info", "Startup diagnostics skipped because a closed-game baseline could not be verified.")
	}
	if c != nil && !now.Before(c.expires) {
		a.recordStartupModLocked("discarded", "info", "The startup diagnostics window expired without an eligible report.")
		state.capture, c = nil, nil
	}
	a.mu.Unlock()
	if c != nil {
		a.scanStartupModDiagnostics(ctx, scope, c, now)
	}
}

func (a *App) scanStartupModDiagnostics(ctx context.Context, scope startupModScope, capture *startupModCapture, now time.Time) {
	data, full, err := capture.baseline.read(ctx, now)
	if errors.Is(err, errStartupModBusy) {
		return
	}
	var report *modDiagnosticsReport
	if err == nil {
		var done bool
		report, done, err = parseStartupModLog(data, full)
		if !done {
			return
		}
	}

	a.mu.Lock()
	if a.startupMod.capture != capture || scope != a.startupModScopeLocked() || !a.gameOpen || ctx.Err() != nil {
		a.mu.Unlock()
		return
	}
	a.startupMod.capture = nil
	if errors.Is(err, errStartupModWindow) {
		a.recordStartupModLocked("window exhausted", "warn", "The startup log exceeded 4 MiB before the error listener was ready.")
	} else if err != nil || (report != nil && a.startupMod.delivery != nil) {
		a.recordStartupModLocked("discarded", "warn", "Startup diagnostics lacked a usable complete log window or delivery slot.")
	}
	if err != nil || report == nil || a.startupMod.delivery != nil {
		a.mu.Unlock()
		return
	}
	ctx, cancel := context.WithTimeout(ctx, startupReportBudget)
	delivery := &startupModDelivery{scope: scope, cancel: cancel, folder: capture.baseline.folder, closedAt: capture.baseline.at}
	a.startupMod.delivery = delivery
	a.recordStartupModLocked("queued", "info", "Queued a report containing typed startup error counts.")
	a.mu.Unlock()
	go a.deliverStartupModDiagnostics(ctx, delivery, report)
}

func (a *App) deliverStartupModDiagnostics(ctx context.Context, delivery *startupModDelivery, report *modDiagnosticsReport) {
	defer delivery.cancel()
	receipt, err := a.sendStartupModDiagnostics(ctx, delivery, report, time.Now, waitReportRetry)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.startupMod.delivery != delivery {
		return
	}
	a.startupMod.delivery = nil
	switch {
	case receipt != "":
		a.recordStartupModLocked("acknowledged", "info", "The report service acknowledged the startup mod diagnostics.")
	case errors.Is(err, errStartupModScope) || errors.Is(err, context.Canceled):
		a.recordStartupModLocked("discarded", "info", "The startup diagnostics stopped when the current game or consent changed.")
	default:
		if errors.Is(err, errStartupReportRetryBudget) || errors.Is(err, context.DeadlineExceeded) {
			a.counters["Startup mod diagnostics retry budget exhausted"]++
		}
		a.recordStartupModLocked("sends failed", "warn", "The report service did not acknowledge the startup mod diagnostics.")
	}
}

var errStartupModScope = errors.New("startup diagnostics scope or consent changed")

func (a *App) sendStartupModDiagnostics(ctx context.Context, delivery *startupModDelivery, report *modDiagnosticsReport,
	now func() time.Time, wait func(context.Context, time.Duration) error) (string, error) {
	log, err := report.attachment(false)
	if err != nil {
		return "", err
	}
	body, err := json.Marshal(map[string]string{
		"kind": "bug", "mod": startupModReportName, "summary": startupModSummary, "log": log, "screenshot": "",
	})
	if err != nil {
		return "", err
	}
	id, err := newFriendID()
	if err != nil {
		return "", err
	}
	return retryStartupReport(ctx, now, wait, func(request context.Context) (string, error) {
		if err := a.recheckStartupModDelivery(request, delivery); err != nil {
			return "", err
		}
		return a.sendReportAttempt(request, delivery.scope.server, body, id)
	}, func(rateLimited bool) {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.counters["Startup mod diagnostics retries"]++
		if rateLimited {
			a.counters["Startup mod diagnostics rate limit retries"]++
		}
	})
}

func (a *App) recheckStartupModDelivery(ctx context.Context, delivery *startupModDelivery) error {
	scope := delivery.scope
	if a.allowGameSend == nil || !a.allowGameSend(scope.server) {
		return errStartupModScope
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil || !running {
		return errStartupModScope
	}
	root, err := openVortexAbsoluteDirectory(scope.root)
	if err != nil {
		return errStartupModScope
	}
	defer root.Close()
	folder, err := root.Stat(".")
	if err != nil || !os.SameFile(delivery.folder, folder) {
		return errStartupModScope
	}
	policy, _, err := localReportingAt(ctx, root)
	if err != nil || !policy.ModDiagnosticsAllowed() {
		return errStartupModScope
	}
	now := time.Now()
	var binding string
	if live, err := readBindings(root, now); err == nil && live.Generated >= delivery.closedAt.Unix() &&
		now.Sub(time.Unix(live.Generated, 0)) <= bindingMaxAge {
		binding = live.Session
	}
	// A failed bridge cannot publish a binding. The confirmed launch
	// remains the scope in that case. Adopt a fresh binding when one
	// appears and never switch to another binding on a retry.
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.startupMod.delivery != delivery || scope != a.startupModScopeLocked() ||
		!a.gameOpen || !a.startupMod.running || ctx.Err() != nil ||
		(binding != "" && a.bindingRetiredLocked(binding)) {
		return errStartupModScope
	}
	if delivery.binding == "" {
		delivery.binding = binding
	} else if a.bindingRetiredLocked(delivery.binding) || binding != delivery.binding {
		return errStartupModScope
	}
	return nil
}
