package desktop

import (
	"bytes"
	"context"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	steamConnectionLogPath = "logs/connection_log.txt"
	steamConnectionLogTail = 512 << 10
	steamConnectionLogAge  = 90 * time.Minute
	steamID64Individual    = 76561197960265728
)

var (
	errSteamAccountUnavailable = errors.New("No connected local Steam account could be confirmed.")
	steamConnectionState       = regexp.MustCompile(`^\[([A-Za-z ]+), [0-9]+, [0-9]+\] \[[A-Za-z]:[0-9]+:[0-9]+(?::[0-9]+)?\] `)
	steamConnectedIdentity     = regexp.MustCompile(`^\[Logged On, [0-9]+, [0-9]+\] \[U:1:([0-9]{1,10})\] RecvMsgClientLogOnResponse\(\) : processing complete$`)
)

type steamPresenceProcess struct {
	root    string
	pid     int
	started time.Time
	account uint32 // Windows corroborates the log with Steam's ActiveUser value.
}

// This is only a local account hint. Steam verifies the sender separately
// when a game invitation arrives. This reader never opens chat or login files.
func detectSteamAccount(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	process, ok := steamPresenceClient()
	if !ok {
		return "", errSteamAccountUnavailable
	}
	id := readSteamConnectedAccount(process, time.Now())
	if err := ctx.Err(); err != nil {
		return "", err
	}
	after, ok := steamPresenceClient()
	if !ok || process != after || id == "" {
		return "", errSteamAccountUnavailable
	}
	return id, nil
}

func steamID64ForAccount(account uint32) string {
	if account == 0 {
		return ""
	}
	return strconv.FormatUint(steamID64Individual+uint64(account), 10)
}

func readSteamConnectedAccount(process steamPresenceProcess, now time.Time) string {
	root, err := os.OpenRoot(process.root)
	if err != nil {
		return ""
	}
	defer root.Close()
	before, err := root.Lstat(steamConnectionLogPath)
	if err != nil || !before.Mode().IsRegular() || bridgeReparse(before) ||
		before.Size() <= 0 || before.ModTime().Before(process.started.Truncate(time.Second)) ||
		before.ModTime().Before(now.Add(-steamConnectionLogAge)) {
		return ""
	}
	file, err := root.OpenFile(steamConnectionLogPath, steamPresenceReadFlags, 0)
	if err != nil {
		return ""
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil || !os.SameFile(before, opened) || before.Size() != opened.Size() ||
		!before.ModTime().Equal(opened.ModTime()) {
		return ""
	}
	start := max(int64(0), before.Size()-steamConnectionLogTail)
	data := make([]byte, before.Size()-start)
	if n, err := file.ReadAt(data, start); err != nil || n != len(data) || data[len(data)-1] != '\n' {
		return ""
	}
	after, err := root.Lstat(steamConnectionLogPath)
	if err != nil || !os.SameFile(before, after) || before.Size() != after.Size() ||
		!before.ModTime().Equal(after.ModTime()) {
		return ""
	}
	if start > 0 {
		data = data[bytes.IndexByte(data, '\n')+1:]
	}
	id := parseSteamConnectedAccount(data, process.started, now)
	if process.account != 0 && id != steamID64ForAccount(process.account) {
		return ""
	}
	return id
}

// Read only the canonical connection-state prefix and an allowlist of
// transitions. Never emit connection log contents or account IDs in errors.
func parseSteamConnectedAccount(data []byte, started, now time.Time) string {
	var id string
	var last time.Time
	for line := range bytes.SplitSeq(data, []byte{'\n'}) {
		if len(line) < 23 || line[0] != '[' || line[20] != ']' || line[21] != ' ' {
			continue
		}
		when, err := time.ParseInLocation("2006-01-02 15:04:05", string(line[1:20]), now.Location())
		if err != nil || when.Before(started.Truncate(time.Second)) {
			continue
		}
		if when.After(now.Add(2*time.Second)) || when.Before(last) {
			return ""
		}
		last = when
		event := strings.TrimSuffix(string(line[22:]), "\r")
		if match := steamConnectedIdentity.FindStringSubmatch(event); match != nil {
			account, err := strconv.ParseUint(match[1], 10, 32)
			if err != nil {
				return ""
			}
			next := steamID64ForAccount(uint32(account))
			if id != "" && next != id {
				return ""
			}
			id = next
			continue
		}
		if match := steamConnectionState.FindStringSubmatch(event); match != nil {
			switch match[1] {
			case "Connecting", "Connected", "Logging On", "Logging Off", "Logged Off", "Disconnected":
				id = ""
			case "Logged On":
				for _, transition := range []string{"LogOff()", "AsyncDisconnect", "RecvMsgClientLoggedOff", "ConnectionDisconnected", "ScheduledAttemptReconnect"} {
					if strings.HasPrefix(event[len(match[0]):], transition) {
						id = ""
					}
				}
			default:
				id = ""
			}
		}
	}
	if last.Before(now.Add(-steamConnectionLogAge)) {
		return ""
	}
	return id
}
