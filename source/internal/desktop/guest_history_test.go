package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGuestHistoryAdmittedOnlyByVerifiedGamePoll(t *testing.T) {
	a, bridge, now := steamInviteFixture(t)
	a.steamInviteBridge(packExchangeHTTP{}, bridge, now)
	s := a.guestSession
	steamTestMarkReady(s, bridge, "joining", now)
	a.guestHistoryObserveLocked(s, now)
	if got := a.guestHistory.entries[0].Result; got != guestHistoryReady {
		t.Fatalf("receipt recorded %q, want Ready", got)
	}
	steamTestGrantProof(t, a, &bridge, now)
	bridge.Applied, bridge.Pending = []string{s.steam.native.ID}, nil
	bridge.Context = &steamInviteContext{World: "other", Phase: "connected", Epoch: steamTestID("d"), Admitted: steamTestID("e")}
	a.steamInviteBridge(packExchangeHTTP{}, bridge, now)
	if got := a.guestHistory.entries[0].Result; got == guestHistoryJoined {
		t.Fatal("a report for a different invitation completed this history entry")
	}
	bridge.Applied = nil
	bridge.Context.Admitted = s.steam.native.ID
	a.steamInviteBridge(packExchangeHTTP{}, bridge, now)
	if got := a.guestHistory.entries[0].Result; got != guestHistoryJoined {
		t.Fatalf("admitted world recorded %q, want Joined", got)
	}
	a.steamInviteBridge(packExchangeHTTP{}, bridge, now)
	a.replaceGuestSessionLocked(nil)
	if got := a.guestHistory.entries[0].Result; got != guestHistoryJoined ||
		a.counters["Temporary session history outcome Joined"] != 1 {
		t.Fatalf("joined outcome was lost or recorded twice: %q", got)
	}
}

func TestGuestHistoryNoHostOrStaleGeneration(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	host := &guestSession{view: guestSessionView{Role: "host", Generation: "host", Phase: "running"}}
	a.replaceGuestSessionLocked(host)
	if len(a.guestHistory.entries) != 0 {
		t.Fatal("host activity appeared in guest history")
	}
	preflight := &guestSession{preparation: &guestPreparationRuntime{},
		view: guestSessionView{Role: "guest", Generation: "prep", Phase: "preparing"}}
	a.replaceGuestSessionLocked(preflight)
	if len(a.guestHistory.entries) != 0 {
		t.Fatal("preflight without an invitation appeared in guest history")
	}
	first := &guestSession{view: guestSessionView{Role: "guest", Generation: "first", Phase: "ready"}}
	a.replaceGuestSessionLocked(first)
	a.guestHistoryObserveLocked(first, time.Now())
	second := &guestSession{view: guestSessionView{Role: "guest", Generation: "second", Phase: "preparing"}}
	a.replaceGuestSessionLocked(second)
	a.guestHistoryResultLocked(first, guestHistoryJoined, time.Now())
	if got := a.guestHistory.entries; len(got) != 2 || got[0].Result != guestHistoryPreparing ||
		got[1].Result != guestHistoryEnded || got[0].Source != guestHistoryCode {
		t.Fatalf("wrong history lifecycle: %+v", got)
	}
	for i := range guestHistoryLimit + 2 {
		a.replaceGuestSessionLocked(&guestSession{
			view: guestSessionView{Role: "guest", Generation: "guest-" + strconv.Itoa(i), Phase: "preparing"},
		})
	}
	if len(a.guestHistory.entries) != guestHistoryLimit ||
		a.counters["Temporary session history entries rotated"] != 4 {
		t.Fatal("history did not retain only the last ten attempts")
	}
}

func TestGuestHistoryPrivateIndexAndReadback(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	a := newPackExchangeTestApp(t, "")
	dll := localArchiveTestDLL()
	ref := guestCacheRef{Digest: syncDigest(dll), Size: int64(len(dll))}
	entries := []guestHistoryEntry{
		{StartedAt: now, UpdatedAt: now, Source: guestHistorySteam, Result: guestHistoryJoined, Mods: 2, Files: []guestCacheRef{ref}},
		{StartedAt: now.Add(-time.Minute), UpdatedAt: now, Source: guestHistoryCode, Result: guestHistoryReady, Mods: 1, Files: []guestCacheRef{ref}},
	}
	if err := a.saveGuestHistory(entries); err != nil {
		t.Fatal(err)
	}
	loaded, err := a.readGuestHistory(t.Context())
	if err != nil || len(loaded) != len(entries) || !slices.Equal(loaded[0].Files, entries[0].Files) {
		t.Fatalf("index round trip did not preserve file proofs: %+v %v", loaded, err)
	}
	a.restoreGuestHistoryLocked(loaded, now)
	if a.guestHistory.entries[1].Result != guestHistoryEnded || a.guestHistory.entries[0].Result != guestHistoryJoined {
		t.Fatal("restart did not retire an old readiness receipt")
	}
	if err := a.saveSessionCache(t.Context(), map[string][]byte{ref.Digest: dll}); err != nil {
		t.Fatal(err)
	}
	const urlSuffix = "/api/guest-session/history"
	request := func(host, origin string, status int) []byte {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "http://"+host+urlSuffix, nil)
		request.Header.Set("Origin", origin)
		recorder := httptest.NewRecorder()
		a.Handler().ServeHTTP(recorder, request)
		if recorder.Code != status {
			t.Fatalf("history status %d, want %d: %s", recorder.Code, status, recorder.Body.String())
		}
		if recorder.Header().Get("Cache-Control") != "no-store" {
			t.Fatal("guest history may be cached in the browser")
		}
		return recorder.Body.Bytes()
	}
	request("example.invalid", "", http.StatusForbidden)
	request(a.address, "https://example.invalid", http.StatusForbidden)
	response := request(a.address, "", http.StatusOK)
	if bytes.Contains(response, []byte(ref.Digest)) || bytes.Contains(response, []byte(a.dir)) ||
		bytes.Contains(response, []byte("\"files\"")) {
		t.Fatal("route exposed filesystem details or cache keys")
	}
	var view guestHistoryResponse
	if err := json.Unmarshal(response, &view); err != nil || len(view.Sessions) != 2 ||
		view.Sessions[0].CachedFiles != 1 || view.Sessions[1].CachedFiles != 1 {
		t.Fatalf("verified cache file was not counted across both sessions: %+v %v", view, err)
	}
	cache, err := a.privateSessionDir(sessionCacheDir, false)
	if err != nil {
		t.Fatal(err)
	}
	path := ref.Digest + ".blob"
	corrupt := slices.Clone(dll)
	corrupt[len(corrupt)-1] ^= 1
	err = putSessionBlob(cache, path, corrupt)
	cache.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(request(a.address, "", http.StatusOK), &view); err != nil ||
		view.Sessions[0].CachedFiles != 0 || view.Sessions[0].TotalFiles != 1 {
		t.Fatalf("corrupt cache file reported available: %+v %v", view, err)
	}
}

func TestGuestHistoryRejectsMalformedOrLinkedIndex(t *testing.T) {
	now := time.Now().UTC()
	entry := guestHistoryEntry{StartedAt: now, UpdatedAt: now, Source: guestHistorySteam, Result: guestHistoryJoined}
	document, err := json.Marshal(guestHistoryDocument{Version: guestHistoryVersion, Entries: []guestHistoryEntry{entry}})
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		string(document) + " {}",
		strings.Replace(string(document), `"version":1`, `"version":2`, 1),
		strings.Replace(string(document), `"mods":0`, `"mods":0,"peer":"000000000000"`, 1),
		strings.Replace(string(document), guestHistorySteam, "An unreviewed display name", 1),
		strings.Replace(string(document), guestHistorySteam, guestHistoryCode, 1),
	} {
		if _, err := decodeGuestHistory([]byte(raw)); err == nil {
			t.Fatal("unexpected malformed index accepted")
		}
	}
	a := newPackExchangeTestApp(t, "")
	dir, err := a.privateSessionDir(guestHistoryDir, true)
	if err != nil {
		t.Fatal(err)
	}
	dir.Close()
	external := filepath.Join(t.TempDir(), "recent.json")
	if err := os.WriteFile(external, document, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, filepath.Join(a.dir, guestHistoryDir, guestHistoryFile)); err != nil {
		t.Skip("symlinks unavailable in this fixture")
	}
	if _, err := a.readGuestHistory(context.Background()); err == nil {
		t.Fatal("history read followed a symlink")
	}
	if err := a.saveGuestHistory([]guestHistoryEntry{entry}); err == nil {
		t.Fatal("history write replaced a symlink")
	}
}
