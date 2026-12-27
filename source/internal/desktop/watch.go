package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image/png"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const (
	outbox   = "PlayerSync/outbox"
	logLimit = 24 << 10
	pngLimit = 2 << 20
)

var (
	profilePath  = regexp.MustCompile(`(?i)(\bprofiles[\\/]+)[^/\\\r\n]+`)
	draftID      = regexp.MustCompile(`^[a-f0-9]{32}$`)
	logLine      = regexp.MustCompile(`^\[\s*([^:\]]+)\s*:\s*([^\]]*)\]\s*(.*)$`)
	privatePath  = regexp.MustCompile(`(?i)([A-Z]:[\\/]+Users[\\/]+|/home/|/Users/)[^/\\\r\n]+`)
	privateValue = regexp.MustCompile(`(?i)\b(password|secret|token|api[_ -]?key|authorization|invite[_ -]?code)\s*[:=]\s*[^\s,;]+`)
	authHeader   = regexp.MustCompile(`(?i)\bauthorization[ \t]*[:=][^\r\n]+`)
	credential   = regexp.MustCompile(`(?i)\b(Bearer|Basic)[ \t]+[A-Za-z0-9._+\-/=]{8,}`)
	email        = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
)

func redact(s string) string {
	s = profilePath.ReplaceAllString(s, "${1}<profile>")
	s = privatePath.ReplaceAllString(s, "<user folder>")
	s = authHeader.ReplaceAllString(s, "authorization=<redacted>")
	s = credential.ReplaceAllString(s, "$1 <redacted>")
	s = privateValue.ReplaceAllString(s, "$1=<redacted>")
	return email.ReplaceAllString(s, "<email>")
}

// Both report routes call this while holding operations. Only the local
// settings screen needs the actual manager profile directory.
func (a *App) reportFields(kind, mod, summary, log, screenshot string) map[string]string {
	a.mu.Lock()
	root := a.config.Root
	a.mu.Unlock()
	dir := filepath.Dir(root)
	var label *regexp.Regexp
	if strings.EqualFold(filepath.Base(filepath.Dir(dir)), "profiles") {
		name := filepath.Base(dir)
		pattern := regexp.QuoteMeta(name)
		if regexp.MustCompile(`^\w`).MatchString(name) {
			pattern = `\b` + pattern
		}
		if regexp.MustCompile(`\w$`).MatchString(name) {
			pattern += `\b`
		}
		label = regexp.MustCompile("(?i)" + pattern)
	}
	fields := map[string]string{"kind": kind, "mod": mod, "summary": summary, "log": log, "screenshot": screenshot}
	changed := false
	for _, key := range []string{"mod", "summary", "log"} {
		value := redact(fields[key])
		if label != nil {
			value = label.ReplaceAllString(value, "<profile>")
		}
		changed = changed || value != fields[key]
		fields[key] = value
	}
	if changed {
		a.flag("Reports redacted", "info", "Private text was removed before delivery.")
	}
	return fields
}

func resolveRoot(raw string) (string, error) {
	p, err := filepath.Abs(strings.TrimSpace(raw))
	if err != nil {
		return "", err
	}
	if strings.EqualFold(filepath.Base(p), "plugins") {
		p = filepath.Dir(p)
	}
	if !strings.EqualFold(filepath.Base(p), "BepInEx") {
		p = filepath.Join(p, "BepInEx")
	}
	p, err = filepath.EvalSymlinks(p)
	if err != nil {
		return "", errors.New("select a game or profile folder containing BepInEx/plugins")
	}
	info, err := os.Stat(filepath.Join(p, "plugins"))
	if err != nil || !info.IsDir() || !strings.EqualFold(filepath.Base(p), "BepInEx") {
		return "", errors.New("select a game or profile folder containing BepInEx/plugins")
	}
	return p, nil
}

func discoverRoots() []string {
	var roots []string
	candidates, _ := discoverSetupCandidates()
	for _, candidate := range candidates {
		if root, err := resolveRoot(candidate.Path); err == nil {
			roots = append(roots, root)
		}
	}
	return roots
}

func inventory(root *os.Root, mappings map[string]mapping) ([]mod, error) {
	var mods []mod
	count := 0
	err := fs.WalkDir(root.FS(), "plugins", func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		count++
		if count > 12000 {
			return errors.New("plugins inventory exceeds the local scan limit")
		}
		if entry.IsDir() || !strings.EqualFold(filepath.Ext(path), ".dll") {
			return nil
		}
		if entry.Type() != fs.ModeSymlink && !entry.Type().IsRegular() {
			return fmt.Errorf("unsupported plugin inventory entry %s", path)
		}
		m := mappings[path]
		m.Path = path
		name := strings.TrimSuffix(entry.Name(), filepath.Ext(path))
		mods = append(mods, mod{mapping: m, Name: name})
		return nil
	})
	return mods, err
}

func decodeFile(f *os.File, limit int64, dest any) error {
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return errors.New("file is not a supported regular file")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return err
	}
	if int64(len(raw)) > limit {
		return errors.New("file exceeds size limit")
	}
	return json.Unmarshal(raw, dest)
}

func draftsIn(root *os.Root) ([]draft, int, error) {
	dir, err := root.Open(outbox)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer dir.Close()
	names, err := dir.Readdirnames(400)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, 0, err
	}
	var drafts []draft
	invalid := 0
	if len(names) == 400 {
		invalid++
	}
	for _, name := range names {
		id := strings.TrimSuffix(name, ".json")
		if name == id || !draftID.MatchString(id) {
			continue
		}
		d, err := readDraft(root, id)
		if err != nil {
			invalid++
			continue
		}
		drafts = append(drafts, d)
	}
	return drafts, invalid, nil
}

func readDraft(root *os.Root, id string) (draft, error) {
	var d draft
	if !draftID.MatchString(id) {
		return d, errors.New("invalid report draft ID")
	}
	f, err := root.Open(outbox + "/" + id + ".json")
	if err != nil {
		return d, err
	}
	defer f.Close()
	err = decodeFile(f, 96<<10, &d)
	if err != nil || d.ID != id || (d.Kind != "bug" && d.Kind != "repair") || len(d.Log) > logLimit || len(d.Summary) > 4000 ||
		(d.Screenshot != "" && d.Screenshot != id+".png") {
		return d, errors.New("unsupported report draft")
	}
	d.Summary, d.Log, d.Mod = redact(d.Summary), redact(d.Log), redact(d.Mod)
	return d, nil
}

func screenshot(root *os.Root, id string) ([]byte, error) {
	d, err := readDraft(root, id)
	if err != nil || d.Screenshot == "" {
		return nil, errors.New("draft has no screenshot")
	}
	f, err := root.Open(outbox + "/" + d.Screenshot)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > pngLimit {
		return nil, errors.New("screenshot is not a supported PNG file")
	}
	b, err := io.ReadAll(io.LimitReader(f, pngLimit+1))
	if err != nil || len(b) > pngLimit {
		return nil, errors.New("screenshot exceeds read limit")
	}
	cfg, err := png.DecodeConfig(bytes.NewReader(b))
	if err != nil || cfg.Height < 1 || cfg.Width < 1 || cfg.Width > 4096 || cfg.Height > 4096 || cfg.Width*cfg.Height > 1000000 {
		return nil, errors.New("invalid or oversized screenshot")
	}
	return b, nil
}

type tail struct {
	root     string
	info     fs.FileInfo
	offset   int64
	sample   []byte
	reopened bool
}

func (t *tail) lines(root *os.Root) ([]string, bool, error) {
	t.reopened = false
	f, err := root.Open("LogOutput.log")
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, false, errors.New("invalid BepInEx log")
	}
	var dropped bool
	sample := make([]byte, len(t.sample))
	if t.info != nil && t.offset >= int64(len(sample)) && len(sample) > 0 {
		_, err = f.ReadAt(sample, t.offset-int64(len(sample)))
	}
	if t.info == nil || !os.SameFile(t.info, info) || info.Size() < t.offset || err != nil || !bytes.Equal(sample, t.sample) {
		t.reopened = true
		t.offset = 0
		t.sample = nil
	}
	t.info = info
	const window = 128 << 10
	if info.Size()-t.offset > window {
		t.offset = info.Size() - window
		dropped = true
	}
	b, err := io.ReadAll(io.LimitReader(io.NewSectionReader(f, t.offset, window), window))
	if err != nil {
		return nil, dropped, err
	}
	end := bytes.LastIndexByte(b, '\n')
	if end < 0 {
		return nil, dropped, nil
	}
	t.offset += int64(end + 1)
	last := b[:end+1]
	if len(last) > 64 {
		last = last[len(last)-64:]
	}
	t.sample = append(t.sample[:0], last...)
	lines := strings.Split(string(b[:end]), "\n")
	if dropped && len(lines) > 0 {
		lines = lines[1:]
	}
	return lines, dropped, nil
}

func normalized(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}

func (a *App) watch(ctx context.Context) {
	ticker := time.NewTicker(1500 * time.Millisecond)
	defer ticker.Stop()
	var t tail
	for {
		a.scan(ctx, &t)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (a *App) scan(ctx context.Context, t *tail) {
	a.mu.Lock()
	rootPath := a.runtimeRootLocked()
	mappings := a.config.Mappings[rootPath]
	f7Owner := a.config.F7Owners[rootPath][bridgeID]
	a.mu.Unlock()
	if rootPath == "" {
		return
	}
	if t.root != rootPath {
		*t = tail{root: rootPath}
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		a.mu.Lock()
		if a.runtimeRootLocked() == rootPath {
			observed := time.Now()
			a.updateBindings(bindingDocument{}, err, observed, false, err)
			a.updateSessionCompatibility(sessionCheckDocument{}, err, observed)
		}
		a.mu.Unlock()
		a.noteOnce("Installation scan", "warn", "Cannot open the selected BepInEx folder", true)
		return
	}
	defer root.Close()
	mods, invErr := inventory(root, mappings)
	f7 := inspectF7(root, f7Owner, true)
	drafts, invalid, draftErr := draftsIn(root)
	lines, dropped, logErr := t.lines(root)
	processCheckStarted := time.Now()
	running, processErr := gameRunning(ctx)
	observed := time.Now()
	bindings, bindingsErr := readBindings(root, observed)
	sessionCheck, sessionCheckErr := readSessionCheck(root, observed)
	a.mu.Lock()
	a.observeGameLaunchLocked(running, processErr, processCheckStarted)
	if a.runtimeRootLocked() != rootPath {
		a.counters["Installation scans superseded"]++
		a.mu.Unlock()
		return
	}
	if !running && processErr == nil && a.gameLaunchAwaitingStartupLocked(rootPath, observed) {
		a.counters["Game launch absent observations deferred"]++
		a.mu.Unlock()
		return
	}
	if a.runtimeRoot != "" {
		a.counters["Temporary session runtime scans"]++
	}
	a.mods, a.drafts, a.gameOpen = mods, drafts, running || processErr != nil
	a.updateBindings(bindings, bindingsErr, observed, running, processErr)
	a.updateSessionCompatibility(sessionCheck, sessionCheckErr, observed)
	if f7Owner == a.config.F7Owners[rootPath][bridgeID] {
		a.f7 = f7
		a.counters["ModConfMenu profile inspections"]++
	}
	a.counters["Log lines read"] += uint64(len(lines))
	currentFriendDoc := bindingsErr == nil && processErr == nil && observed.Sub(time.Unix(bindings.Generated, 0)) <= bindingMaxAge
	friendPoll := a.beginFriendLogPoll(rootPath, bindings.Session, running, currentFriendDoc, logErr == nil && !t.reopened)
	var friendSources map[string]string
	if friendPoll && len(lines) > 0 {
		friendSources = friendLogSources(rootPath, mods)
	}
	known := make(map[string]string)
	for _, m := range mods {
		s := m.Source
		if s == "" {
			s = m.Name
		}
		k := normalized(s)
		if _, present := known[k]; present {
			known[k] = ""
		} else {
			known[k] = m.Name
		}
	}
	for _, line := range lines {
		match := logLine.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			continue
		}
		level := strings.ToLower(strings.TrimSpace(match[1]))
		switch level {
		case "warning", "error", "fatal", "message", "info", "debug":
		default:
			continue
		}
		source := strings.TrimSpace(match[2])
		if len(source) > 120 {
			source = source[:120]
		}
		if source == "" {
			source = "Unknown"
		}
		if level == "error" || level == "fatal" || level == "warning" {
			if known[normalized(source)] == "" {
				a.counters["Unmapped log sources"]++
			}
			a.counters["Log warnings and errors"]++
		}
		msg := match[3]
		if friendPoll {
			a.captureFriendLogLine(observed, level, friendSources[normalized(source)], msg)
		}
		if len(msg) > 2048 {
			msg = msg[:2048] + "…"
		}
		a.record(event{time.Now().UTC(), level, redact(source), redact(msg)})
	}
	a.mu.Unlock()
	a.noteOnce("Installation scan", "warn", "Some plugins could not be inventoried", invErr != nil)
	a.noteOnce("Draft scan", "warn", "Some report drafts are unavailable or invalid", draftErr != nil || invalid > 0)
	a.noteOnce("Log scan", "warn", "Waiting for a readable BepInEx LogOutput.log", logErr != nil)
	a.noteOnce("Game process check", "warn", "Unable to check game processes. DLL changes are paused.", processErr != nil)
	a.noteOnce("ModConfMenu ownership or import blocked", "warn", f7.F7Problem, f7.F7Problem != "")
	a.noteOnce("ModConfMenu bridge load error", "warn", f7.F7Evidence, f7.F7LogError)
	if dropped {
		a.flag("Log windows skipped", "warn", "Only the latest portion of the BepInEx log could be read")
	}
	if !a.sessionOwnsLaunch() {
		a.updateRepairs(ctx)
	}
}

func (a *App) noteOnce(name, level, message string, active bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if active {
		if !a.suppressed[name] {
			a.counters[name]++
			a.record(event{time.Now().UTC(), level, "Player Sync", message})
			a.suppressed[name] = true
		}
	} else {
		delete(a.suppressed, name)
	}
}
