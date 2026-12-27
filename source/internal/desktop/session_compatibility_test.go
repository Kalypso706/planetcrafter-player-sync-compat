package desktop

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sessionCheckFixture(now time.Time) sessionCheckDocument {
	return sessionCheckDocument{
		Version: 1, Session: bindingTestSession, Updated: now.Unix(), Truncated: true,
		Issues: []sessionIssue{
			{ID: "local.planetcrafter.playersync", Kind: "missing", Expected: "0.4.0"},
			{ID: "local.planetcrafter.rovergears", Kind: "settings", Expected: "R1:1,1,25,50,100,125", Actual: strings.Repeat("a", 64)},
			{ID: "com.frozenshtoldts.inventorystacking", Kind: "settings", Expected: "I1:100,1,0,1,50.5"},
		},
	}
}

func sessionCheckJSON(t *testing.T, doc sessionCheckDocument) []byte {
	t.Helper()
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSessionCheckRejectsUnsafeContent(t *testing.T) {
	now := time.Now()
	valid := sessionCheckJSON(t, sessionCheckFixture(now))
	for label, raw := range map[string][]byte{
		"remote link":     bytes.Replace(valid, []byte("0.4.0"), []byte("https://example.com/mod.zip"), 1),
		"remote path":     bytes.Replace(valid, []byte("local.planetcrafter.playersync"), []byte("../mod.dll"), 1),
		"remote action":   bytes.Replace(valid, []byte("missing"), []byte("install"), 1),
		"extra field":     append(bytes.Clone(valid[:len(valid)-1]), []byte(`,"launcher":"command"}`)...),
		"bad settings":    bytes.Replace(valid, []byte("R1:1,1,25,50,100,125"), []byte("R1:1,1,link"), 1),
		"trailing object": append(bytes.Clone(valid), []byte("{}")...),
	} {
		t.Run(label, func(t *testing.T) {
			if _, err := parseSessionCheck(raw, now); err == nil {
				t.Fatal("accepted invalid receipt")
			}
		})
	}
	doc := sessionCheckFixture(now)
	doc.Updated = now.Add(6 * time.Second).Unix()
	if _, err := parseSessionCheck(sessionCheckJSON(t, doc), now); err == nil {
		t.Fatal("accepted a future timestamp")
	}
	doc = sessionCheckFixture(now)
	doc.Issues = append(doc.Issues, doc.Issues[0])
	if _, err := parseSessionCheck(sessionCheckJSON(t, doc), now); err == nil {
		t.Fatal("accepted duplicate issues")
	}
}

func TestSessionCheckReviewedSettings(t *testing.T) {
	now := time.Now()
	doc := sessionCheckFixture(now)
	digest := strings.Repeat("b", 64)
	doc.Issues = []sessionIssue{
		{ID: "local.planetcrafter.rovergears", Kind: "settings", Expected: "R1:1,1,25,50,100,125", Actual: digest},
		{ID: "com.frozenshtoldts.inventorystacking", Kind: "settings", Expected: "I2:200,999,1,1,500", Actual: digest},
		{ID: "aedenthorn.CraftFromContainers", Kind: "settings", Expected: "F1:0", Actual: digest},
		{ID: "deadinternet.planetcrafter.equipmentextend", Kind: "settings", Expected: "E1:1,4,1,1,1,0,0", Actual: digest},
		{ID: "rodikh.planetcrafter.autocrafterlimits", Kind: "settings", Expected: "A1:30,0,60", Actual: digest},
		{ID: "aedenthorn.StorageCustomization", Kind: "settings", Expected: "S1:1,0.75,15,35,35,4,30,4,8,12,16,23,33,42", Actual: digest},
		{ID: "Tjatja.theplanetcraftermods.CorridorsExtended", Kind: "settings", Expected: "C1:1", Actual: digest},
		{ID: "aedenthorn.AutoMine", Kind: "settings", Expected: "M1:1,1,0.1,0,500", Actual: digest},
	}
	if parsed, err := parseSessionCheck(sessionCheckJSON(t, doc), now); err != nil || len(parsed.Issues) != len(doc.Issues) {
		t.Fatalf("reviewed settings receipt rejected: %v", err)
	}
	doc.Issues[1].Expected = "I1:200,100000,1,1,500"
	if _, err := parseSessionCheck(sessionCheckJSON(t, doc), now); err != nil {
		t.Fatalf("legacy Inventory Stacking settings receipt rejected: %v", err)
	}
	for _, tc := range []struct {
		id, vector string
	}{
		{"aedenthorn.StorageCustomization", "S1:1,0.2,15,35,35,4,30,4,8,12,16,23,33,42"},
		{"aedenthorn.StorageCustomization", "S1:1,0.75,0,35,35,4,30,4,8,12,16,23,33,42"},
		{"aedenthorn.StorageCustomization", "S1:1,0.75,15,35,35,4,30,4,8,12,16,23,33,1001"},
		{"aedenthorn.StorageCustomization", "S1:1,0.75,15,35,35,4,30,4,8,12,16,23,33"},
		{"aedenthorn.StorageCustomization", "S1:" + strings.Repeat("0", 120)},
		{"deadinternet.planetcrafter.equipmentextend", "E1:1,17,1,1,1,0,0"},
		{"deadinternet.planetcrafter.equipmentextend", "E1:1,4,2,1,1,0,0"},
		{"rodikh.planetcrafter.autocrafterlimits", "A1:030,0,60"},
		{"Tjatja.theplanetcraftermods.CorridorsExtended", "C1:true"},
		{"aedenthorn.AutoMine", "M1:1,1,NaN,0,500"},
		{"aedenthorn.AutoMine", "M1:1,1,3601,0,500"},
		{"aedenthorn.AutoMine", "M1:1,1,1,0,10001"},
		{"aedenthorn.AutoMine", "M1:1,1,1,0,500.0"},
		{"aedenthorn.AutoMine", "M1:1,1,1,0,500,hotkey"},
		{"aedenthorn.AutoMine", "C1:1"},
		{"com.frozenshtoldts.inventorystacking", "I2:200,1000,1,1,500"},
		{"com.frozenshtoldts.inventorystacking", "I2:200,1,1,1,501"},
		{"com.frozenshtoldts.inventorystacking", "I2:200,1,1,1"},
		{"com.frozenshtoldts.inventorystacking", "F1:0"},
		{"aedenthorn.CraftFromContainers", "C1:0"},
		{"aedenthorn.CraftFromContainers", "F1:false"},
		{"aedenthorn.CraftFromContainers", "F1:0,500"},
		{"some.other.mod", "C1:1"},
	} {
		doc.Issues = []sessionIssue{{ID: tc.id, Kind: "settings", Expected: tc.vector, Actual: digest}}
		if _, err := parseSessionCheck(sessionCheckJSON(t, doc), now); err == nil {
			t.Errorf("accepted invalid settings vector %s for %s", tc.vector, tc.id)
		}
	}
}

func TestSessionCheckFileBounds(t *testing.T) {
	now := time.Now()
	root := temporaryRoot(t)
	dir := filepath.Join(root.Name(), "PlayerSync")
	if _, err := readSessionCheck(root, now); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing receipt error = %v", err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name string, raw []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
			t.Fatal(err)
		}
	}
	valid := sessionCheckJSON(t, sessionCheckFixture(now))
	write(sessionCheckFile, valid)
	doc, err := readSessionCheck(root, now)
	if err != nil || doc.Session != bindingTestSession || len(doc.Issues) != 3 || !doc.Truncated {
		t.Fatalf("unexpected receipt: %+v, %v", doc, err)
	}
	write(sessionCheckFile, bytes.Repeat([]byte{' '}, sessionCheckLimit+1))
	if _, err := readSessionCheck(root, now); err == nil {
		t.Fatal("accepted an oversized receipt")
	}
	if err := os.Remove(filepath.Join(dir, sessionCheckFile)); err != nil {
		t.Fatal(err)
	}
	write("redirected.json", valid)
	if err := os.Symlink("redirected.json", filepath.Join(dir, sessionCheckFile)); err != nil {
		t.Skipf("symbolic links unavailable: %v", err)
	}
	if _, err := readSessionCheck(root, now); err == nil {
		t.Fatal("accepted a symlink for the receipt")
	}
}

func TestSessionCompatibilityRequiresCurrentGame(t *testing.T) {
	now := time.Now()
	doc := sessionCheckFixture(now)
	bindings := bindingView{Session: bindingTestSession, Status: "ready", Generated: now.Unix()}
	if got := nextSessionCompatibility(doc, nil, bindings, now); got.Status != "mismatch" || len(got.Issues) != 3 {
		t.Fatalf("fresh rejection missing: %+v", got)
	}
	doc.Live = true
	live, err := parseSessionCheck(sessionCheckJSON(t, doc), now)
	if got := nextSessionCompatibility(live, err, bindings, now); got.Status != "mismatch" || !got.Live {
		t.Fatalf("live mismatch missing: %+v", got)
	}
	for label, view := range map[string]bindingView{
		"other session": {Session: strings.Repeat("e", 32), Status: "ready", Generated: now.Unix()},
		"closed game":   {Session: bindingTestSession, Status: "stale", Generated: now.Unix(), Stale: true},
		"old heartbeat": {Session: bindingTestSession, Status: "ready", Generated: now.Add(-bindingMaxAge - time.Second).Unix()},
	} {
		if got := nextSessionCompatibility(doc, nil, view, now); got.Status != "stale" || len(got.Issues) != 0 {
			t.Errorf("%s exposed rejection: %+v", label, got)
		}
	}
	expired := doc
	expired.Updated = now.Add(-sessionResultMaxAge - time.Second).Unix()
	if got := nextSessionCompatibility(expired, nil, bindings, now); got.Status != "stale" || len(got.Issues) != 0 {
		t.Fatalf("expired rejection survived: %+v", got)
	}
	doc.Issues = []sessionIssue{}
	doc.Truncated = false
	doc.Live = false
	if got := nextSessionCompatibility(doc, nil, bindings, now); got.Status != "missing" || len(got.Issues) != 0 {
		t.Fatalf("clear marker exposed a rejection: %+v", got)
	}
}

func TestSessionCompatibilityClearedOnProfileChange(t *testing.T) {
	now := time.Now()
	oldRoot, newRoot := temporaryRoot(t).Name(), temporaryRoot(t).Name()
	const address = "127.0.0.1:48120"
	a, err := New(Options{Dir: t.TempDir(), Root: oldRoot, Address: address})
	if err != nil {
		t.Fatal(err)
	}
	a.bindings = bindingView{Session: bindingTestSession, Status: "ready", Generated: now.Unix()}
	a.updateSessionCompatibility(sessionCheckFixture(now), nil, now)
	if got := a.snapshot().SessionCompatibility; got.Status != "mismatch" || len(got.Issues) != 3 {
		t.Fatalf("missing rejection before switching: %+v", got)
	}
	update, err := json.Marshal(settings{Root: newRoot, Server: a.config.Server})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "http://"+address+"/api/settings", bytes.NewReader(update))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Origin", "http://"+address)
	request.Header.Set("X-CSRF-Token", a.csrf)
	w := httptest.NewRecorder()
	a.Handler().ServeHTTP(w, request)
	if w.Code != http.StatusOK {
		t.Fatalf("profile change returned HTTP %d: %s", w.Code, w.Body)
	}
	if got := a.snapshot().SessionCompatibility; got.Status != "missing" || len(got.Issues) != 0 {
		t.Fatalf("previous rejection survived profile change: %+v", got)
	}
}
