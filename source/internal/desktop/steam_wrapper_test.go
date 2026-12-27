package desktop

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSteamWrapperOwnedLaunchOptions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Player Sync")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if steamOptionsFor(dir, "windows") != "" || steamOptionsFor(dir, "linux") != "" {
		t.Fatal("offered a missing launcher")
	}
	base := filepath.Join(dir, "player-sync-steam")
	if err := os.WriteFile(base+".exe", []byte("win"), 0700); err != nil {
		t.Fatal(err)
	}
	if steamOptionsFor(dir, "windows") != "\""+base+".exe\" %command%" || steamOptionsFor(dir, "linux") != "" {
		t.Fatal("Windows only needs its own helper, Linux needs both")
	}
	if err := os.WriteFile(base, []byte("linux"), 0700); err != nil {
		t.Fatal(err)
	}
	option := steamOptionsFor(dir, "linux")
	if option != "\""+base+"\" %command%" {
		t.Fatal("helper path must preserve spaces")
	}
	vdf := func(v string) string {
		return fmt.Sprintf(`"UserLocalConfigStore" {"Software" {"Valve" {"Steam" {"apps" {"1284190" {"LaunchOptions" %q}}}}}}`, v)
	}
	for _, v := range []string{option, option + " -extra", "different %command%"} {
		custom, valid := steamHasOtherOptions(vdf(v), option)
		if !valid || custom != (v != option) {
			t.Fatal("only the exact Player Sync launch setting is a pass-through")
		}
	}
}

func TestSteamWrapperLocalHandoff(t *testing.T) {
	a, err := New(Options{Address: "127.0.0.1:48120", Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	h := a.Handler()
	post := func(action, id, target, origin string, want int) string {
		raw, _ := json.Marshal(steamWrapperForm{Action: action, ID: id, Connect: target})
		r := httptest.NewRequest("POST", "http://"+a.address+"/api/steam-guest", strings.NewReader(string(raw)))
		r.Header.Set("Origin", origin)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-CSRF-Token", a.csrf)
		out := httptest.NewRecorder()
		h.ServeHTTP(out, r)
		if out.Code != want || strings.Contains(out.Body.String(), target) {
			t.Fatalf("%s returned %d, want %d, or disclosed the connection", action, out.Code, want)
		}
		var result result
		if err := json.Unmarshal(out.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result.ID
	}
	origin := "http://" + a.address
	post("begin", "", "Test1111", "https://other.invalid", 403)
	post("begin", "", "-bad", origin, 400)
	post("begin", "", "Test1111", origin, 409)
	a.gameOpen = false // The monitor has completed its initial process scan.
	id := post("begin", "", "Test1111", origin, 200)
	if len(id) != 32 {
		t.Fatal("no helper ticket")
	}
	post("begin", "", "Test1111", origin, 409)
	post("failed", "unknown", "Test1111", origin, 409)
	post("failed", id, "Test1111", origin, 200)
	post("stage", id, "Test1111", origin, 409)
	id = post("begin", "", "Test1111", origin, 200)
	post("stage", id, "Test2222", origin, 409)
	id = post("begin", "", "Test1111", origin, 200)
	a.mu.Lock()
	a.steamWrapper.expires = time.Now().Add(-time.Second)
	a.mu.Unlock()
	post("stage", id, "Test1111", origin, 409)
	id = post("begin", "", "Test1111", origin, 200)
	post("stage", id, "Test1111", origin, 400)
}
