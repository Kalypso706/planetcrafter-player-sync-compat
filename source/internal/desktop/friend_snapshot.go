package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	friendSnapshotBytes  = 56 << 10
	friendSnapshotMods   = 192
	friendSnapshotErrors = 24
	friendErrorAge       = 45 * time.Minute
	friendErrorPairSpan  = 45 * time.Second
)

var (
	errFriendSnapshot = errors.New("the diagnostic snapshot is invalid")
	friendException   = regexp.MustCompile(`^(?:[A-Za-z][A-Za-z0-9_]*\.)*([A-Za-z][A-Za-z0-9_]{0,62}(?:Exception|Error))\b`)
	friendAccountID   = regexp.MustCompile(`\b[0-9]{15,20}\b`)
)

func knownFriendErrorType(name string) bool {
	switch name {
	case "ArgumentException", "ArgumentNullException", "ArgumentOutOfRangeException",
		"BadImageFormatException", "DllNotFoundException", "EndOfStreamException",
		"FileLoadException", "FileNotFoundException", "FormatException",
		"IndexOutOfRangeException", "InvalidCastException", "InvalidOperationException",
		"IOException", "KeyNotFoundException", "MissingFieldException", "MissingMethodException",
		"MissingReferenceException", "NotImplementedException", "NotSupportedException",
		"NullReferenceException", "ObjectDisposedException", "OperationCanceledException",
		"OutOfMemoryException", "OverflowException", "ReflectionTypeLoadException",
		"StackOverflowException", "TargetInvocationException", "TimeoutException",
		"TypeInitializationException", "TypeLoadException", "UnauthorizedAccessException", "UnityException":
		return true
	default:
		return false
	}
}

type friendError struct {
	At      int64  `json:"at"`
	Mod     string `json:"mod"`
	Summary string `json:"summary"`
}

type friendSnapshot struct {
	Mods       []modpackRecord `json:"mods"`
	Errors     []friendError   `json:"errors"`
	Incomplete bool            `json:"incomplete"`
}

type friendDiagnostics struct {
	root    string
	session string
	running bool
	errors  []capturedFriendError
}

type capturedFriendError struct {
	observed time.Time
	event    friendError
}

func friendLogSources(root string, mods []mod) map[string]string {
	sources := map[string]string{"bepinex": "bepinex", "unity": "unity"}
	for _, item := range mods {
		id := modpackID(filepath.Base(item.Path))
		if !shareableFriendID(id) || containsFriendProfileName(root, id) {
			continue
		}
		for _, alias := range []string{item.Name, item.Source} {
			key := normalized(alias)
			if key == "" {
				continue
			}
			if previous, exists := sources[key]; exists && previous != id {
				sources[key] = ""
			} else {
				sources[key] = id
			}
		}
	}
	return sources
}

// Called under a.mu from the existing log watcher. At most the first close
// transition can capture a terminal error on the unchanged log.
func (a *App) beginFriendLogPoll(root, session string, running, currentDoc, logContinued bool) bool {
	b := &a.friendDiagnostics
	if b.root != root || (currentDoc && b.session != session) {
		*b = friendDiagnostics{root: root}
		if currentDoc {
			b.session, b.running = session, running
		}
		return false
	}
	wasRunning := b.running
	b.running = running
	return currentDoc && logContinued && (running || wasRunning)
}

func (a *App) captureFriendLogLine(observed time.Time, level, modID, text string) {
	if level != "error" && level != "fatal" {
		return
	}
	if modID == "" {
		a.counters["Unmapped friend diagnostic errors omitted"]++
		return
	}
	var summary string
	switch match := friendException.FindStringSubmatch(strings.TrimSpace(text)); {
	case match != nil && knownFriendErrorType(match[1]):
		summary = match[1]
	case match != nil:
		summary = "Other exception logged"
	case level == "fatal":
		summary = "Fatal error logged"
	default:
		summary = "Error logged"
	}
	b := &a.friendDiagnostics
	if len(b.errors) == friendSnapshotErrors {
		copy(b.errors, b.errors[1:])
		b.errors = b.errors[:len(b.errors)-1]
		a.counters["Older friend diagnostic errors omitted"]++
	}
	b.errors = append(b.errors, capturedFriendError{
		observed: observed,
		event:    friendError{At: observed.Unix(), Mod: modID, Summary: summary},
	})
	a.counters["Friend diagnostic errors summarized"]++
}

// The diagnostic buffer has an independent scope from the desktop event feed.
// A peer never receives event bodies, log continuations, or raw log sources.
func (a *App) captureFriendErrors(root, session string, since time.Time) []friendError {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.captureFriendErrorsLocked(root, session, since)
}

func (a *App) captureFriendErrorsLocked(root, session string, since time.Time) []friendError {
	result := []friendError{}
	b := &a.friendDiagnostics
	if !a.friendSnapshotScopeLocked(root, session) || b.root != root || b.session != session {
		return result
	}
	cutoff := time.Now().Add(-friendErrorAge)
	if since.After(cutoff) {
		cutoff = since
	}
	for _, captured := range b.errors {
		if !captured.observed.Before(cutoff) {
			result = append(result, captured.event)
		}
	}
	return result
}

func (a *App) friendSnapshotScopeLocked(root, session string) bool {
	return root != "" && a.runtimeRootLocked() == root && bindingSessionID.MatchString(session) &&
		a.bindings.Session == session
}

func (a *App) captureFriendSnapshot(root, session string, since time.Time) (friendSnapshot, error) {
	var result friendSnapshot
	a.mu.Lock()
	same := a.friendSnapshotScopeLocked(root, session)
	a.mu.Unlock()
	if !same {
		return result, errors.New("the selected game session changed")
	}
	local, err := scanModpack(root, nil)
	if err != nil {
		return result, errors.New("the deployed DLL inventory could not be read")
	}
	result.Mods = []modpackRecord{}
	result.Incomplete = local.incomplete || len(local.warnings) > 0
	for _, id := range sortedModpackIDs(local.files) {
		dll := local.files[id]
		if dll.copies != 1 || dll.digest == "" || !shareableFriendID(id) || containsFriendProfileName(root, id) ||
			len(result.Mods) == friendSnapshotMods {
			result.Incomplete = true
			continue
		}
		version := ""
		if published, ok := findModpackRelease(id, dll.digest); ok {
			version = published.version
		}
		result.Mods = append(result.Mods, modpackRecord{ID: id, Version: version, SHA256: dll.digest})
	}

	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.friendSnapshotScopeLocked(root, session) {
		return friendSnapshot{}, errors.New("the selected game session changed during the DLL scan")
	}
	result.Errors = a.captureFriendErrorsLocked(root, session, since)
	a.counters["Friend diagnostic snapshots prepared"]++
	if result.Incomplete {
		a.counters["Friend diagnostic inventories incomplete"]++
	}
	return result, nil
}

func shareableFriendID(id string) bool {
	return id != "" && id == modpackID(id+".dll") && !friendAccountID.MatchString(id) && redact(id) == id
}

func containsFriendProfileName(root, value string) bool {
	profile := filepath.Dir(root)
	if !strings.EqualFold(filepath.Base(filepath.Dir(profile)), "profiles") {
		return false
	}
	name := normalized(filepath.Base(profile))
	return name != "" && strings.Contains(normalized(value), name)
}

func decodeFriendSnapshot(raw json.RawMessage) (friendSnapshot, error) {
	var remote friendSnapshot
	if len(raw) == 0 || len(raw) > friendSnapshotBytes {
		return remote, errFriendSnapshot
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&remote); err != nil || decoder.Decode(new(any)) != io.EOF ||
		remote.Mods == nil || remote.Errors == nil ||
		len(remote.Mods) > friendSnapshotMods || len(remote.Errors) > friendSnapshotErrors {
		return friendSnapshot{}, errFriendSnapshot
	}
	if len(remote.Mods) != 0 && validateModpackRecords(remote.Mods) != nil {
		return friendSnapshot{}, errFriendSnapshot
	}
	for _, mod := range remote.Mods {
		if !shareableFriendID(mod.ID) || friendAccountID.MatchString(mod.Version) {
			return friendSnapshot{}, errFriendSnapshot
		}
	}
	now := time.Now()
	for _, o := range remote.Errors {
		if !shareableFriendID(o.Mod) || o.At < now.Add(-2*friendErrorAge).Unix() || o.At > now.Add(5*time.Minute).Unix() ||
			(!knownFriendErrorType(o.Summary) && o.Summary != "Error logged" && o.Summary != "Fatal error logged" &&
				o.Summary != "Other exception logged") {
			return friendSnapshot{}, errFriendSnapshot
		}
	}
	return remote, nil
}

func validateFriendDiagnostics(raw json.RawMessage) (json.RawMessage, error) {
	remote, err := decodeFriendSnapshot(raw)
	if err != nil {
		return nil, err
	}
	return json.Marshal(remote)
}

type friendErrorPair struct {
	Local  friendError `json:"local"`
	Remote friendError `json:"remote"`
}

type friendComparison struct {
	Matching   int               `json:"matching"`
	Missing    []string          `json:"missing"`
	Extra      []string          `json:"extra"`
	Different  []string          `json:"different"`
	Correlated []friendErrorPair `json:"correlated"`
	Incomplete bool              `json:"incomplete"`
}

func compareFriendSnapshots(local, remote friendSnapshot) friendComparison {
	out := friendComparison{
		Missing: []string{}, Extra: []string{}, Different: []string{}, Correlated: []friendErrorPair{},
		Incomplete: local.Incomplete || remote.Incomplete,
	}
	byID := make(map[string]modpackRecord, len(local.Mods))
	for _, dll := range local.Mods {
		byID[dll.ID] = dll
	}
	for _, dll := range remote.Mods {
		own := byID[dll.ID]
		switch {
		case own.ID == "":
			out.Missing = append(out.Missing, dll.ID)
		case own.SHA256 == dll.SHA256:
			out.Matching++
		default:
			out.Different = append(out.Different, dll.ID)
		}
		delete(byID, dll.ID)
	}
	for id := range byID {
		out.Extra = append(out.Extra, id)
	}
	slices.Sort(out.Extra)
	used := make([]bool, len(local.Errors))
	for _, event := range remote.Errors {
		if !knownFriendErrorType(event.Summary) {
			continue
		}
		nearest, distance := -1, int64(friendErrorPairSpan/time.Second)+1
		for i, own := range local.Errors {
			delta := own.At - event.At
			if delta < 0 {
				delta = -delta
			}
			if !used[i] && own.Mod == event.Mod && strings.EqualFold(own.Summary, event.Summary) && delta < distance {
				nearest, distance = i, delta
			}
		}
		if nearest >= 0 {
			used[nearest] = true
			out.Correlated = append(out.Correlated, friendErrorPair{Local: local.Errors[nearest], Remote: event})
		}
	}
	return out
}

func (a *App) friendPack(root, id, revision string) (string, error) {
	if root == "" || revision == "" || !packProfileIDPattern.MatchString(id) {
		return "", errors.New("review a saved ModPack profile before sharing")
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	if _, err := a.packEnvironment(root, false); err != nil {
		return "", err
	}
	library, current, err := loadPackLibrary(a.dir)
	if err != nil {
		return "", errors.New("could not read the saved ModPack profiles")
	}
	if current != revision {
		return "", errPackLibraryChanged
	}
	i := findPackProfile(library.Profiles, id)
	if i < 0 {
		return "", errors.New("the reviewed ModPack profile no longer exists")
	}
	items := library.Profiles[i].Items
	for _, item := range items {
		for _, value := range []string{item.ID, item.Label, item.Version, item.SourceRef} {
			if redact(value) != value || friendAccountID.MatchString(value) || containsFriendProfileName(root, value) {
				return "", errors.New("a ModPack entry may contain private text. Review its ID or label before sharing")
			}
		}
	}
	return encodePackCode(items)
}
