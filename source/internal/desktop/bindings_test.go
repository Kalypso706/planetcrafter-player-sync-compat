package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const bindingTestSession = "00ca7294c03c48e7a1bb9ec75cc17c1b"

func bindingFixture(t *testing.T, generated time.Time, rows int) []byte {
	t.Helper()
	editable := true
	doc := bindingDocument{Schema: 1, Session: bindingTestSession, Generated: generated.Unix(), Rows: make([]bindingRow, rows)}
	for i := range doc.Rows {
		doc.Rows[i] = bindingRow{
			ID: fmt.Sprintf("rover.gear.%d", i), Mod: "Rover Gears", Action: "Shift up",
			Chord: "RightBracket", Device: "Keyboard", Section: "Driving", Context: "Rover",
			Status: "protected", Editable: &editable,
		}
	}
	data, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestReadBindingsAndRejectInvalidFile(t *testing.T) {
	now := time.Now()
	root := temporaryRoot(t)
	dir := filepath.Join(root.Name(), "PlayerSync")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := readBindings(root, now); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing snapshot error = %v", err)
	}
	path := filepath.Join(dir, "bindings.json")
	write := func(contents []byte) {
		t.Helper()
		if err := os.WriteFile(path, contents, 0600); err != nil {
			t.Fatal(err)
		}
	}
	valid := bindingFixture(t, now, 1)
	write(valid)
	doc, err := readBindings(root, now)
	if err != nil || doc.Session != bindingTestSession || len(doc.Rows) != 1 || doc.Rows[0].Status != "protected" {
		t.Fatalf("unexpected snapshot: %+v, %v", doc, err)
	}
	for label, data := range map[string][]byte{
		"oversized file":        make([]byte, bindingFileLimit+1),
		"oversized rows":        bindingFixture(t, now, bindingRowLimit+1),
		"future timestamp":      bindingFixture(t, now.Add(30*time.Second), 1),
		"wrong schema":          bytes.Replace(valid, []byte(`"schema":1`), []byte(`"schema":2`), 1),
		"trailing JSON":         append(bytes.Clone(valid), []byte("{}")...),
		"invalid status":        bytes.Replace(valid, []byte(`"protected"`), []byte(`"unsafe"`), 1),
		"invalid session":       bytes.Replace(valid, []byte(bindingTestSession), []byte("not-a-session"), 1),
		"unknown row attribute": bytes.Replace(valid, []byte(`"editable":true`), []byte(`"editable":true,"local_path":"/secret"`), 1),
	} {
		t.Run(label, func(t *testing.T) {
			write(data)
			if _, err := readBindings(root, now); err == nil {
				t.Fatal("accepted invalid snapshot")
			}
		})
	}
}

func TestBindingsRejectSymlink(t *testing.T) {
	now := time.Now()
	root := temporaryRoot(t)
	dir := filepath.Join(root.Name(), "PlayerSync")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "actual.json"), bindingFixture(t, now, 1), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("actual.json", filepath.Join(dir, "bindings.json")); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if _, err := readBindings(root, now); err == nil {
		t.Fatal("accepted symbolic link as snapshot")
	}
}

func TestBindingsFreshnessAndProfileSwitch(t *testing.T) {
	now := time.Now()
	doc, err := parseBindings(bindingFixture(t, now, 1), now)
	if err != nil {
		t.Fatal(err)
	}
	current := nextBindingView(bindingView{}, doc, nil, now, true, nil)
	if current.Status != "ready" || current.Stale || len(current.Rows) != 1 {
		t.Fatalf("fresh bindings are not shown: %+v", current)
	}
	for label, v := range map[string]bindingView{
		"elapsed":       bindingAge(current, now.Add(46*time.Second)),
		"game closed":   nextBindingView(current, doc, nil, now, false, nil),
		"process check": nextBindingView(current, doc, nil, now, false, errors.New("no process list")),
		"invalid file":  nextBindingView(current, bindingDocument{}, errors.New("bad file"), now, true, nil),
	} {
		if !v.Stale || len(v.Rows) != 1 || v.Problem == "" {
			t.Errorf("%s: previous rows must be clearly stale: %+v", label, v)
		}
	}
	const addr = "127.0.0.1:48120"
	oldRoot, newRoot := temporaryRoot(t).Name(), temporaryRoot(t).Name()
	a, err := New(Options{Dir: t.TempDir(), Root: oldRoot, Address: addr})
	if err != nil {
		t.Fatal(err)
	}
	a.bindings = current
	changed, err := json.Marshal(settings{Root: newRoot, Server: a.config.Server})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "http://"+addr+"/api/settings", bytes.NewReader(changed))
	r.Header.Set("Content-Type", "application/json")
	r.Header.Set("Origin", "http://"+addr)
	r.Header.Set("X-CSRF-Token", a.csrf)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("changing profile: HTTP %d %s", w.Code, w.Body)
	}
	after := a.snapshot().Bindings
	if after.Status != "missing" || after.Generated != 0 || len(after.Rows) != 0 || strings.Contains(after.Problem, oldRoot) {
		t.Fatalf("prior bindings survived the profile switch: %+v", after)
	}
}
