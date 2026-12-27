package desktop

import (
	"strings"
	"testing"
	"time"
)

func TestSteamInviteInventoryFailure(t *testing.T) {
	expected, other := strings.Repeat("d", 64), strings.Repeat("a", 64)
	for _, tc := range []struct {
		name   string
		loaded []string
		want   string
	}{
		{"unknown", nil, "not reported"},
		{"changed", []string{other}, "Missing builds 1, unexpected builds 1"},
		{"extra", []string{expected, other}, "Missing builds 0, unexpected builds 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, f, now := steamInviteFixture(t)
			h := packExchangeHTTP{}
			a.steamInviteBridge(h, f, now)
			s := a.guestSession
			steamTestMarkReady(s, f, "joining", now)
			f.Loaded = tc.loaded
			for _, delay := range []time.Duration{0, 11 * time.Second, 12 * time.Second} {
				at := now.Add(delay)
				a.bindings.Generated = at.Unix()
				view, event := a.steamInviteBridge(h, f, at)
				if view.Decision != nil || len(view.TX) != 0 ||
					!strings.Contains(s.view.Message, tc.want) || strings.Contains(s.view.Message, other) {
					t.Fatal("unexpected handoff or inventory diagnosis")
				}
				if delay < 12*time.Second {
					if s.view.Phase != "joining" || s.ctx.Err() != nil {
						t.Fatal("transient startup gap terminated the session")
					}
				} else if s.view.Phase != "failed" || s.ctx.Err() == nil || !strings.Contains(event, "rejected") || s.steam.native.Connect != "" {
					t.Fatal("persistent issue did not retire the pending join")
				}
			}
		})
	}
}
