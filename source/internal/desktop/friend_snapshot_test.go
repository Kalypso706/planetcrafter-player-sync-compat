package desktop

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestFriendSnapshotLimitsAndScope(t *testing.T) {
	root := temporaryRoot(t)
	app, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"plugins/Example.dll", "plugins/Duplicate.dll", "plugins/sub/Duplicate.dll"} {
		if strings.Contains(path, "/sub/") {
			if err := root.Mkdir("plugins/sub", 0700); err != nil {
				t.Fatal(err)
			}
		}
		if err := root.WriteFile(path, []byte("fixture content"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	scope := app.config.Root
	session := strings.Repeat("a", 32)
	app.bindings.Session = session
	if app.beginFriendLogPoll(scope, session, true, true, false) {
		t.Fatal("initial tail was considered fresh")
	}
	if !app.beginFriendLogPoll(scope, session, true, true, true) {
		t.Fatal("continued tail was omitted")
	}
	app.captureFriendLogLine(now.Add(-time.Minute), "error", "example", "AnotherPlayerException: chat line")
	app.captureFriendLogLine(now, "warning", "example", "System.NullReferenceException: something happened")
	app.captureFriendLogLine(now, "error", "", "System.NullReferenceException: password=example")
	app.captureFriendLogLine(now, "error", "example", "System.NullReferenceException: /home/demo/game chat")
	if !app.beginFriendLogPoll(scope, session, false, true, true) {
		t.Fatal("first close transition did not permit final diagnostics")
	}
	app.captureFriendLogLine(now, "fatal", "example", "Unexpected crash: invite_code=PRIVATE")
	if app.beginFriendLogPoll(scope, session, false, true, true) {
		t.Fatal("logs were included again after the close transition")
	}
	snapshot, err := app.captureFriendSnapshot(scope, session, now.Add(-time.Second))
	if err != nil || !snapshot.Incomplete || len(snapshot.Mods) != 1 ||
		snapshot.Mods[0].ID != "example" || len(snapshot.Errors) != 2 ||
		snapshot.Errors[0].Summary != "NullReferenceException" || snapshot.Errors[1].Summary != "Fatal error logged" {
		t.Fatalf("wrong snapshot: %+v, %v", snapshot, err)
	}
	raw, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte("PRIVATE")) || bytes.Contains(raw, []byte("/home/")) ||
		bytes.Contains(raw, []byte("AnotherPlayer")) {
		t.Fatalf("diagnostic snapshot retained private text: %s", raw)
	}
	if got, err := validateFriendDiagnostics(raw); err != nil || !bytes.Equal(raw, got) {
		t.Fatalf("valid diagnostics did not round trip: %v", err)
	}
	if app.counters["Unmapped friend diagnostic errors omitted"] != 1 {
		t.Fatal("omitted error was not counted")
	}
	app.bindings.Session = strings.Repeat("b", 32)
	if _, err := app.captureFriendSnapshot(scope, session, now); err == nil {
		t.Fatal("stale game session provided a fresh snapshot")
	}
	if errors := app.captureFriendErrors(scope, session, now); len(errors) != 0 {
		t.Fatalf("stale session retained %d errors", len(errors))
	}
}

func TestFriendSnapshotRejectsInvalidRemoteFields(t *testing.T) {
	digest := strings.Repeat("b", 64)
	valid, err := json.Marshal(friendSnapshot{
		Mods:   []modpackRecord{{ID: "example", SHA256: digest}},
		Errors: []friendError{{At: time.Now().Unix(), Mod: "example", Summary: "TimeoutException"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	for label, raw := range map[string]json.RawMessage{
		"trailing JSON":   append(bytes.Clone(valid), []byte(" null")...),
		"raw error":       bytes.ReplaceAll(valid, []byte("TimeoutException"), []byte("token=test")),
		"custom type":     bytes.ReplaceAll(valid, []byte("TimeoutException"), []byte("PrivateMessageException")),
		"private ID":      bytes.ReplaceAll(valid, []byte("example"), []byte("76561198000000001")),
		"path":            bytes.ReplaceAll(valid, []byte("example"), []byte("profiles/private")),
		"unknown field":   bytes.Replace(valid, []byte("{"), []byte(`{"log":"full log",`), 1),
		"missing records": []byte(`{"incomplete":false,"errors":[]}`),
		"too large":       bytes.Repeat([]byte(" "), friendSnapshotBytes+1),
	} {
		t.Run(label, func(t *testing.T) {
			if _, err := validateFriendDiagnostics(raw); err == nil {
				t.Fatal("accepted invalid remote diagnostics")
			}
		})
	}
}

func TestFriendSnapshotComparisonAndPairing(t *testing.T) {
	now := time.Now().Unix()
	event := func(at int64, source, summary string) friendError {
		return friendError{At: at, Mod: source, Summary: summary}
	}
	local := friendSnapshot{
		Mods: []modpackRecord{
			{ID: "alpha", SHA256: "x"}, {ID: "beta", SHA256: "y"}, {ID: "local-only", SHA256: "z"},
		},
		Errors: []friendError{
			event(now-1, "alpha", "TimeoutException"),
			event(now-2, "alpha", "TimeoutException"),
			event(now-75, "beta", "TimeoutException"),
			event(now-3, "local-only", "Error logged"),
		},
	}
	remote := friendSnapshot{
		Mods: []modpackRecord{
			{ID: "alpha", SHA256: "x"}, {ID: "beta", SHA256: "z"}, {ID: "remote-only", SHA256: "y"},
		},
		Errors: []friendError{
			event(now, "alpha", "TimeoutException"),
			event(now-2, "alpha", "NullReferenceException"),
			event(now-3, "beta", "TimeoutException"),
			event(now-3, "local-only", "Error logged"),
		},
		Incomplete: true,
	}
	result := compareFriendSnapshots(local, remote)
	if result.Matching != 1 || !result.Incomplete ||
		!slices.Equal(result.Different, []string{"beta"}) ||
		!slices.Equal(result.Missing, []string{"remote-only"}) ||
		!slices.Equal(result.Extra, []string{"local-only"}) ||
		len(result.Correlated) != 1 || result.Correlated[0].Local.At != now-1 {
		t.Fatalf("comparison did not identify exact hashes or closest error: %+v", result)
	}
}

func TestFriendPackScopesReviewAndStripsProfileMetadata(t *testing.T) {
	root := temporaryRoot(t)
	app, err := New(Options{Dir: t.TempDir(), Root: root.Name(), Address: "127.0.0.1:48120"})
	if err != nil {
		t.Fatal(err)
	}
	app.config.Managers[app.config.Root] = "manual"
	if err := app.save(app.config); err != nil {
		t.Fatal(err)
	}
	fixture := packProfileFixture{app: app, root: app.config.Root}
	initial := fixture.request(t, http.MethodGet, packProfileForm{}, "", http.StatusOK)
	item := packItem{ID: "example", Version: "1.2.3", SHA256: strings.Repeat("a", 64), Role: "optional"}
	saved := fixture.post(t, packProfileForm{
		Action: "save", Revision: initial.Revision, Name: "Private name", Description: "Private details",
		Items: []packItem{item},
	}, http.StatusOK)
	id := saved.Profiles[0].ID
	if _, err := app.friendPack(app.config.Root, id, initial.Revision); err == nil {
		t.Fatal("stale review returned a code")
	}
	code, err := app.friendPack(app.config.Root, id, saved.Revision)
	if err != nil {
		t.Fatal(err)
	}
	items, err := decodePackCode(code)
	if err != nil || len(items) != 1 || items[0] != item {
		t.Fatalf("share code did not contain exactly the approved entry: %+v, %v", items, err)
	}
}
