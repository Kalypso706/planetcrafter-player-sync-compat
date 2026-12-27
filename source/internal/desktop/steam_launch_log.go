package desktop

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	steamLaunchLogPath   = "logs/console_log.txt"
	steamLaunchLogWindow = 32 << 10
	steamLaunchLogLine   = 768
	steamLaunchLogFresh  = 45 * time.Second
)

var (
	steamLaunchPrompt   = regexp.MustCompile(`^GameAction \[AppID 1284190, ActionID ([0-9]{1,12})\] : LaunchApp waiting for user response to ShowGameArgs "([^"]+)"$`)
	steamLaunchResponse = regexp.MustCompile(`^GameAction \[AppID 1284190, ActionID ([0-9]{1,12})\] : LaunchApp continues with user response "[^"]*"$`)
	steamLibraryAction  = regexp.MustCompile(`^GameAction \[AppID 1284190, ActionID ([0-9]{1,12})\] : LaunchApp changed task to (UpdatingAppTicket|Completed)(?: with .*)?$`)
)

func parseSteamLaunchLogLine(line string, now time.Time) (steamLaunchObservation, bool) {
	line = strings.TrimSuffix(line, "\r")
	if len(line) < 24 || len(line) > steamLaunchLogLine || line[0] != '[' || line[20:22] != "] " {
		return steamLaunchObservation{}, false
	}
	action := line[22:]
	target, actionDigest := "", ""
	var confirmation, response, library, settled bool
	if match := steamLaunchPrompt.FindStringSubmatch(action); match != nil {
		target, actionDigest, confirmation = match[2], syncDigest([]byte(match[1])), true
	} else if match := steamLaunchResponse.FindStringSubmatch(action); match != nil {
		actionDigest, response = syncDigest([]byte(match[1])), true
	} else if match := steamLibraryAction.FindStringSubmatch(action); match != nil {
		actionDigest, library, settled = syncDigest([]byte(match[1])), true, match[2] == "Completed"
	} else if uri, ok := strings.CutPrefix(action, "ExecuteSteamURL: "); ok {
		if len(uri) >= 2 && uri[0] == '"' && uri[len(uri)-1] == '"' {
			uri = uri[1 : len(uri)-1]
		}
		if strings.HasPrefix(uri, "steam://open/") {
			if start := strings.Index(uri, "steam://rungame/"); start >= 0 {
				uri = uri[start:]
			}
		}
		if uri == "steam://rungameid/"+planetCrafterAppID || uri == "steam://run/"+planetCrafterAppID {
			library = true
		} else {
			const gamePrefix = "steam://rungame/" + planetCrafterAppID + "/"
			value, ok := strings.CutPrefix(uri, gamePrefix)
			if !ok {
				return steamLaunchObservation{}, false
			}
			peer, code, ok := strings.Cut(value, "/")
			if !ok || !friendSteamID(peer) {
				return steamLaunchObservation{}, true
			}
			target = code
		}
	} else {
		return steamLaunchObservation{}, false
	}
	at, err := time.ParseInLocation("2006-01-02 15:04:05", line[1:20], now.Location())
	if err != nil || at.After(now.Add(3*time.Second)) || now.Sub(at) > steamLaunchLogFresh ||
		(!response && !library && !validSteamInviteConnect(target)) {
		return steamLaunchObservation{}, true
	}
	observation := steamLaunchObservation{at: at, action: actionDigest, confirmation: confirmation, response: response, library: library, settled: settled}
	if target != "" {
		observation.target = syncDigest([]byte(target))
	}
	return observation, false
}

type steamLaunchTail struct {
	info    fs.FileInfo
	offset  int64
	digest  [sha256.Size]byte
	partial bool
}

type steamLaunchLogScan struct {
	rotations, dropped, rejected, runtimeDiagnostics uint64
}

// Proton prints its argv as one long diagnostic. Its fixed record type cannot
// be a Steam launch action. Count it without retaining any argument text.
func (s *steamLaunchLogScan) oversized(line []byte) {
	if len(line) > 22 && line[0] == '[' && line[20] == ']' && line[21] == ' ' &&
		bytes.HasPrefix(line[22:], []byte(`steam-runtime-launch-client\0`)) {
		s.runtimeDiagnostics++
		return
	}
	s.dropped++
}

// The cursor keeps an offset and a digest of the bytes immediately before
// it. Re-reading an incomplete final line on the next tick avoids retaining
// Steam log bodies. Rotation and replacement start a new EOF baseline.
func (c *steamLaunchTail) read(client string, now time.Time) ([]steamLaunchObservation, steamLaunchLogScan, error) {
	var scan steamLaunchLogScan
	root, err := os.OpenRoot(client)
	if err != nil {
		return nil, scan, err
	}
	defer root.Close()
	logs, err := root.Lstat("logs")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, scan, nil
	}
	if err != nil || bridgeReparse(logs) || !logs.IsDir() {
		return nil, scan, errors.New("invalid Steam log directory")
	}
	info, err := root.Lstat(steamLaunchLogPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, scan, nil
	}
	if err != nil || bridgeReparse(info) || !info.Mode().IsRegular() {
		return nil, scan, errors.New("invalid Steam log")
	}
	log, err := openSteamLaunchLog(root)
	if err != nil {
		return nil, scan, err
	}
	defer log.Close()
	current, err := log.Stat()
	if err != nil || !current.Mode().IsRegular() || !os.SameFile(info, current) {
		return nil, scan, errors.New("Steam log changed during inspection")
	}
	size := current.Size()
	rotate := c.info != nil && (!os.SameFile(c.info, current) || size < c.offset)
	if c.info != nil && !rotate {
		digest, _, err := steamLaunchLogMark(log, c.offset)
		rotate = err != nil || digest != c.digest
	}
	if c.info == nil || rotate {
		digest, partial, err := steamLaunchLogMark(log, size)
		if err != nil {
			return nil, scan, err
		}
		*c = steamLaunchTail{info: current, offset: size, digest: digest, partial: partial}
		if rotate {
			scan.rotations++
		}
		return nil, scan, nil
	}
	if size == c.offset {
		return nil, scan, nil
	}
	offset, skip := c.offset, c.partial
	if size-offset > steamLaunchLogWindow {
		offset, skip = size-steamLaunchLogWindow, true
		scan.dropped++
	}
	data := make([]byte, int(size-offset))
	if _, err := log.ReadAt(data, offset); err != nil {
		return nil, scan, err
	}
	if skip {
		if newline := bytes.IndexByte(data, '\n'); newline >= 0 {
			offset, data = offset+int64(newline+1), data[newline+1:]
		} else {
			offset, data = size, nil
		}
	}
	var observations []steamLaunchObservation
	last := bytes.LastIndexByte(data, '\n') + 1
	lineEnd := offset
	for line := range bytes.SplitSeq(data[:last], []byte{'\n'}) {
		lineEnd += int64(len(line) + 1)
		if len(line) > steamLaunchLogLine {
			scan.oversized(line)
			continue
		}
		observation, rejected := parseSteamLaunchLogLine(string(line), now)
		if rejected {
			scan.rejected++
		}
		if observation.target != "" || observation.response || observation.library {
			observation.logEnd = lineEnd
			observations = append(observations, scopeSteamLaunchObservation(client, observation))
		}
	}
	offset += int64(last)
	if len(data)-last > steamLaunchLogLine {
		scan.oversized(data[last:])
		offset = size
	}
	digest, partial, err := steamLaunchLogMark(log, offset)
	if err != nil {
		return nil, scan, err
	}
	*c = steamLaunchTail{info: current, offset: offset, digest: digest, partial: partial}
	return observations, scan, nil
}

func scopeSteamLaunchObservation(client string, observation steamLaunchObservation) steamLaunchObservation {
	observation.source = syncDigest([]byte(steamPathKey(client)))
	if observation.action != "" {
		observation.action = syncDigest([]byte(observation.source + "\x00" + observation.action))
	}
	return observation
}

// A bounded final sample uses the same parser as the watcher. In particular,
// the watcher's first poll or rotation may have started at EOF.
func recentSteamLaunchObservations(client string, now time.Time) ([]steamLaunchObservation, error) {
	if !filepath.IsAbs(client) {
		return nil, nil
	}
	if resolved, err := filepath.EvalSymlinks(client); err == nil {
		client = resolved
	}
	root, err := os.OpenRoot(client)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer root.Close()
	logs, err := root.Lstat("logs")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !logs.IsDir() || bridgeReparse(logs) {
		return nil, errors.New("invalid Steam log directory")
	}
	previous, err := root.Lstat(steamLaunchLogPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil || !previous.Mode().IsRegular() || bridgeReparse(previous) {
		return nil, errors.New("invalid Steam log")
	}
	file, err := openSteamLaunchLog(root)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || !os.SameFile(previous, info) {
		return nil, errors.New("Steam log changed during inspection")
	}
	tail := make([]byte, min(info.Size(), int64(steamLaunchLogWindow)))
	if len(tail) == 0 {
		return nil, nil
	}
	start := info.Size() - int64(len(tail))
	if _, err := file.ReadAt(tail, start); err != nil {
		return nil, err
	}
	lineEnd := start
	if start != 0 {
		prefix, after, _ := bytes.Cut(tail, []byte{'\n'})
		tail = after
		lineEnd += int64(len(prefix) + 1)
	}
	var observations []steamLaunchObservation
	for line := range bytes.SplitSeq(tail, []byte{'\n'}) {
		lineEnd += int64(len(line) + 1)
		observation, _ := parseSteamLaunchLogLine(string(line), now)
		if observation.target != "" || observation.library {
			observation.logEnd = lineEnd
			observations = append(observations, scopeSteamLaunchObservation(client, observation))
		}
	}
	return observations, nil
}

func steamLaunchLogMark(file *os.File, offset int64) ([sha256.Size]byte, bool, error) {
	var sample [64]byte
	n := min(int64(len(sample)), offset)
	if n == 0 {
		return sha256.Sum256(nil), false, nil
	}
	if _, err := file.ReadAt(sample[:n], offset-n); err != nil {
		return [sha256.Size]byte{}, false, err
	}
	return sha256.Sum256(sample[:n]), sample[n-1] != '\n', nil
}
