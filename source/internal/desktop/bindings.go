package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	bindingFileLimit = 256 << 10
	bindingRowLimit  = 256
	bindingMaxAge    = 45 * time.Second
)

var bindingSessionID = regexp.MustCompile(`^[0-9A-Fa-f]{32}$`)

type bindingRow struct {
	ID       string `json:"id"`
	Mod      string `json:"mod"`
	Section  string `json:"section"`
	Action   string `json:"action"`
	Device   string `json:"device"`
	Chord    string `json:"chord"`
	Context  string `json:"context"`
	Status   string `json:"status"`
	Reason   string `json:"reason"`
	Editable *bool  `json:"editable"`
}

type bindingDocument struct {
	Schema    int          `json:"schema"`
	Generated int64        `json:"generated"`
	Session   string       `json:"session"`
	Rows      []bindingRow `json:"rows"`
}

type bindingView struct {
	Generated int64        `json:"generated"`
	Session   string       `json:"session"`
	Rows      []bindingRow `json:"rows"`
	Stale     bool         `json:"stale"`
	Status    string       `json:"status"`
	Problem   string       `json:"problem"`
}

func readBindings(root *os.Root, now time.Time) (bindingDocument, error) {
	raw, err := readProfileDocument(root, "bindings.json", bindingFileLimit)
	if err != nil {
		return bindingDocument{}, err
	}
	return parseBindings(raw, now)
}

// readProfileDocument reads one of the local bridge's bounded snapshots.
// Callers supply a fixed filename.
func readProfileDocument(root *os.Root, name string, limit int64) ([]byte, error) {
	info, err := root.Lstat("PlayerSync")
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || bridgeReparse(info) {
		return nil, errors.New("Player Sync folder is redirected or is not a directory")
	}
	dir, err := root.OpenRoot("PlayerSync")
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	current, err := dir.Stat(".")
	if err != nil || !os.SameFile(info, current) {
		return nil, errors.New("Player Sync folder changed during inspection")
	}
	info, err = dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > limit {
		return nil, errors.New("snapshot must be an ordinary file within its size limit")
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	current, err = f.Stat()
	if err != nil || !os.SameFile(info, current) {
		return nil, errors.New("snapshot changed during inspection")
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(raw)) > limit || !utf8.Valid(raw) {
		return nil, errors.New("snapshot could not be read as bounded UTF-8")
	}
	return bytes.TrimPrefix(raw, []byte{0xef, 0xbb, 0xbf}), nil
}

func parseBindings(raw []byte, now time.Time) (bindingDocument, error) {
	var doc bindingDocument
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(&doc); err != nil {
		return doc, errors.New("binding snapshot has malformed JSON or unknown fields")
	}
	if _, err := d.Token(); !errors.Is(err, io.EOF) {
		return doc, errors.New("binding snapshot contains trailing data")
	}
	if doc.Schema != 1 || doc.Generated <= 0 || doc.Generated > now.Add(5*time.Second).Unix() ||
		!bindingSessionID.MatchString(doc.Session) || doc.Rows == nil || len(doc.Rows) > bindingRowLimit {
		return doc, errors.New("binding snapshot has an unsupported schema, timestamp, session or row count")
	}
	ids := make(map[string]bool, len(doc.Rows))
	for _, row := range doc.Rows {
		if strings.TrimSpace(row.ID) == "" || strings.TrimSpace(row.Mod) == "" || strings.TrimSpace(row.Action) == "" ||
			len(row.ID) > 256 || row.Editable == nil || ids[row.ID] || !knownBindingStatus(row.Status) {
			return doc, errors.New("binding snapshot contains a duplicate or unsupported binding row")
		}
		for _, value := range []string{row.ID, row.Mod, row.Section, row.Action, row.Device, row.Chord, row.Context, row.Reason} {
			if len(value) > 2048 || strings.IndexFunc(value, unicode.IsControl) >= 0 {
				return doc, errors.New("binding snapshot contains oversized or invalid text")
			}
		}
		ids[row.ID] = true
	}
	return doc, nil
}

func knownBindingStatus(s string) bool {
	switch s {
	case "unique", "shared", "protected", "conflict", "advisory", "disabled", "unbound":
		return true
	}
	return false
}

func nextBindingView(previous bindingView, doc bindingDocument, err error, now time.Time, running bool, processErr error) bindingView {
	v := previous
	if err != nil {
		v.Stale = true
		v.Status = "invalid"
		v.Problem = "The local bindings snapshot could not be validated."
		if errors.Is(err, os.ErrNotExist) {
			v.Status = "missing"
			v.Problem = "No binding snapshot in this profile yet. Launch modded with the updated Player Sync bridge."
		}
		return v
	}
	v = bindingView{
		Generated: doc.Generated, Session: doc.Session, Rows: doc.Rows,
		Status: "ready",
	}
	switch {
	case processErr != nil:
		v.Problem = "The game process could not be checked. Showing the last known bindings."
	case !running:
		v.Problem = "The game is closed. Showing the last known bindings."
	case now.Sub(time.Unix(v.Generated, 0)) > bindingMaxAge:
		v.Problem = "The bridge has not reported bindings in the last 45 seconds."
	}
	if v.Problem != "" {
		v.Stale, v.Status = true, "stale"
	}
	return v
}

// updateBindings is called with a.mu held and receives only local data.
func (a *App) updateBindings(doc bindingDocument, err error, now time.Time, running bool, processErr error) {
	before := a.bindings
	after := nextBindingView(before, doc, err, now, running, processErr)
	if a.bindingRetiredLocked(after.Session) {
		after.Stale, after.Status = true, "stale"
		after.Problem = "Waiting for a new game binding after Planet Crafter restarted."
		a.counters["Retired game bindings suppressed"]++
	}
	if after.Status == "ready" {
		a.lastLiveBinding = after.Session
	}
	a.bindings = after
	if !running || processErr != nil || after.Session != before.Session {
		a.clearSteamInvitePresenceLocked()
	}
	a.counters["Binding snapshot inspections"]++
	if err == nil && (before.Generated != doc.Generated || before.Session != doc.Session) {
		a.counters["Binding snapshots observed"]++
	}
	if after.Status == "invalid" {
		a.counters["Binding snapshots rejected"]++
	}
	if after.Status != before.Status {
		switch after.Status {
		case "invalid", "missing", "stale":
			a.record(event{now.UTC(), "warn", "Player Sync", after.Problem})
		case "ready":
			a.record(event{now.UTC(), "info", "Player Sync", "Read the profile’s current game bindings."})
		}
	}
}

// The game assigns a fresh binding ID on launch. Keep recent retired IDs
// in memory across profile and private runtime changes.
func (a *App) bindingRetiredLocked(session string) bool {
	if session != "" {
		for _, retired := range a.retiredBindings {
			if session == retired {
				return true
			}
		}
	}
	return false
}

func (a *App) retireBindingLocked(session string) {
	if session == "" || a.bindingRetiredLocked(session) {
		return
	}
	a.retiredBindings[a.nextRetiredBinding] = session
	a.nextRetiredBinding = (a.nextRetiredBinding + 1) % len(a.retiredBindings)
	a.counters["Game binding sessions retired"]++
}

func bindingAge(v bindingView, now time.Time) bindingView {
	if v.Status == "ready" && now.Sub(time.Unix(v.Generated, 0)) > bindingMaxAge {
		v.Stale, v.Status = true, "stale"
		v.Problem = "The bridge has not reported bindings in the last 45 seconds."
	}
	return v
}
