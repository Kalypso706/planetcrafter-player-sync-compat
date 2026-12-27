package desktop

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestDesktopShellMarkerAndEvent(t *testing.T) {
	const address = "127.0.0.1:48120"
	app, err := New(Options{Dir: t.TempDir(), Address: address})
	if err != nil {
		t.Fatal(err)
	}
	handler := app.Handler()
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, httptest.NewRequest("GET", "http://"+address+"/api/desktop-info", nil))
	var marker struct {
		Product  string `json:"product"`
		Protocol int    `json:"protocol"`
		Version  string `json:"version"`
		FullAuto bool   `json:"fullAuto"`
		Edition  string `json:"edition"`
		CSRF     string `json:"csrf"`

		InviteSessionSettings bool `json:"inviteSessionSettings"`
		InvitePreparedJoin    bool `json:"invitePreparedJoin"`
	}
	err = json.Unmarshal(recorder.Body.Bytes(), &marker)
	if err != nil || recorder.Code != 200 || marker.Product != "planetcrafter-player-sync" ||
		marker.Protocol != DesktopProtocol || marker.Version != DesktopVersion ||
		marker.FullAuto != bundledSetupAvailable() || marker.Edition != DesktopEdition ||
		!marker.InviteSessionSettings || !marker.InvitePreparedJoin ||
		marker.CSRF == "" || marker.CSRF != app.csrf {
		t.Fatalf("unexpected marker response, HTTP %d", recorder.Code)
	}
	for _, test := range []struct {
		name, host, origin, csrf, body string
		status                         int
	}{
		{"blocked event", address, "http://" + address, marker.CSRF, `{"event":"blocked","count":2}`, 200},
		{"attention shown", address, "http://" + address, marker.CSRF, `{"event":"attention-shown","count":1}`, 200},
		{"attention opened", address, "http://" + address, marker.CSRF, `{"event":"attention-opened","count":1}`, 200},
		{"zoom preset", address, "http://" + address, marker.CSRF, `{"event":"zoom-applied","count":1}`, 200},
		{"foreign host", "example.invalid", "http://" + address, marker.CSRF, `{"event":"blocked","count":2}`, 403},
		{"foreign origin", address, "https://example.invalid", marker.CSRF, `{"event":"blocked","count":2}`, 403},
		{"missing CSRF", address, "http://" + address, "", `{"event":"blocked","count":2}`, 403},
		{"unknown event", address, "http://" + address, marker.CSRF, `{"event":"untrusted","count":2}`, 400},
		{"oversized count", address, "http://" + address, marker.CSRF, `{"event":"blocked","count":1025}`, 400},
		{"extra text", address, "http://" + address, marker.CSRF, `{"event":"blocked","count":2,"detail":"private"}`, 400},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest("POST", "http://"+test.host+"/api/desktop-event", strings.NewReader(test.body))
			req.Header.Set("Origin", test.origin)
			req.Header.Set("X-CSRF-Token", test.csrf)
			req.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, req)
			if response.Code != test.status {
				t.Errorf("desktop event returned %d, want %d", response.Code, test.status)
			}
		})
	}
	if app.counters["Desktop blocked"] != 2 || app.counters["Desktop attention-shown"] != 1 ||
		app.counters["Desktop attention-opened"] != 1 || app.counters["Desktop zoom-applied"] != 1 || len(app.events) != 4 {
		t.Fatal("unexpected desktop counters or ledger")
	}
}

func TestDesktopAttentionReportsOnlyCurrentSteamActions(t *testing.T) {
	const address = "127.0.0.1:48120"
	app, err := New(Options{Dir: t.TempDir(), Address: address})
	if err != nil {
		t.Fatal(err)
	}
	root := "/private/active-profile"
	app.config.Root = root
	app.config.Managers = map[string]string{root: "manual"}
	app.gameOpen = true
	handler := app.Handler()
	session := func(role, phase, generation string) *guestSession {
		return &guestSession{
			root: root, manager: "manual", ctx: t.Context(),
			steam: &steamInviteState{deadline: time.Now().Add(time.Minute)},
			view: guestSessionView{SteamInvite: true, Role: role, Phase: phase, Generation: generation,
				Code: "private-code", Message: "private-message", Required: []guestSessionFileView{{Name: "private-file"}}},
		}
	}
	read := func(query string) []desktopAttention {
		t.Helper()
		reply := httptest.NewRecorder()
		handler.ServeHTTP(reply, httptest.NewRequest("GET", "http://"+address+"/api/desktop-info"+query, nil))
		raw := reply.Body.String()
		var marker struct {
			Attention []desktopAttention `json:"attention"`
		}
		if err := json.Unmarshal(reply.Body.Bytes(), &marker); err != nil || reply.Code != 200 {
			t.Fatal("invalid desktop marker", err)
		}
		for _, data := range []string{"private-code", "private-message", "private-file", "active-profile",
			strings.Repeat("b", 32), strings.Repeat("c", 32)} {
			if strings.Contains(raw, data) {
				t.Fatalf("attention marker leaked %q", data)
			}
		}
		return marker.Attention
	}
	guest := session("guest", "reviewing", strings.Repeat("b", 32))
	app.guestSession = guest
	if got := read(""); len(got) != 0 {
		t.Fatal("the ordinary monitor marker changed")
	}
	first := read("?attention=1")
	if len(first) != 1 || first[0].Phase != "reviewing" || !modpackSHA256Pattern.MatchString(first[0].Token) {
		t.Fatalf("unexpected review activity: %#v", first)
	}
	guest.view.Phase, guest.view.SteamInvite = "reviewing", false
	if got := read("?attention=1"); len(got) != 0 {
		t.Fatal("a code-based review produced Steam notification activity")
	}
	parent := session("host", "steamWaiting", strings.Repeat("a", 32))
	child := session("host", "steamConfirm", strings.Repeat("c", 32))
	child.steam.parent = parent
	parent.steam.host = &steamInviteHost{peers: []*guestSession{child}}
	app.guestSession, app.gameOpen = parent, true
	host := read("?attention=1")
	if len(host) != 1 || host[0].Phase != "steamConfirm" {
		t.Fatalf("Steam host review was not projected: %#v", host)
	}
	child.steam.deadline = time.Now().Add(-time.Second)
	if got := read("?attention=1"); len(got) != 0 {
		t.Fatal("an expired host request produced notification activity")
	}
}
