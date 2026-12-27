package desktop

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

const (
	friendTestRoot    = "example-profile"
	friendTestRoot2   = "another-profile"
	friendTestLocal   = "76561198000000001"
	friendTestRemote  = "76561198000000002"
	friendTestUnknown = "76561198000000003"
	friendTestSession = "00000000000000000000000000000001"
)

func testFriendBridge(id, peer string) friendBridgeForm {
	return friendBridgeForm{Self: id, Enabled: true, Session: friendTestSession,
		Friends: []steamFriend{{ID: peer, Name: "Test friend", Playing: true}}}
}

func transferTestFriend(t *testing.T, now time.Time, from *friendCoordinator, out friendBridgeForm,
	to *friendCoordinator, in friendBridgeForm) friendPacket {
	t.Helper()
	view, _ := from.bridge(now, friendTestRoot, out)
	if len(view.TX) != 1 || view.TX[0].Peer != in.Self {
		t.Fatalf("invalid outgoing batch: %+v", view.TX)
	}
	packet := friendPacket{Peer: out.Self, Data: view.TX[0].Data}
	in.RX = []friendPacket{packet}
	to.bridge(now, friendTestRoot, in)
	out.Ack = []string{view.TX[0].ID}
	from.bridge(now, friendTestRoot, out)
	if len(from.tx) != 0 {
		t.Fatal("Steam acknowledgement failed to retire a sent transfer")
	}
	return packet
}

func TestSteamFriendsTwoPeersHandshake(t *testing.T) {
	now := time.Now()
	var alice, bob friendCoordinator
	a, b := testFriendBridge(friendTestLocal, friendTestRemote), testFriendBridge(friendTestRemote, friendTestLocal)
	alice.bridge(now, friendTestRoot, a)
	bob.bridge(now, friendTestRoot, b)
	if err := alice.act(now, friendAction{Action: "request", Peer: friendTestRemote, Live: true, Relay: true}, nil); err != nil {
		t.Fatal(err)
	}
	invite := alice.prompt.Invite
	if err := alice.act(now, friendAction{Action: "refresh", Invite: invite}, nil); err == nil {
		t.Fatal("pre-consent diagnostics accepted")
	}
	invitePacket := transferTestFriend(t, now, &alice, a, &bob, b)
	if bob.prompt == nil || bob.prompt.Active || bob.prompt.Outgoing || bob.prompt.Invite != invite {
		t.Fatalf("invalid incoming consent prompt: %+v", bob.prompt)
	}
	if outcome, err := bob.receive(now, invitePacket); err != nil || outcome != "replay" {
		t.Fatalf("invitation replay: %q, %v", outcome, err)
	}
	if err := bob.act(now, friendAction{Action: "accept", Invite: invite, Relay: true}, nil); err != nil {
		t.Fatal(err)
	}
	transferTestFriend(t, now, &bob, b, &alice, a)
	if !alice.prompt.Active || alice.prompt.Live || !alice.prompt.Relay || !alice.scanPending || !bob.scanPending {
		t.Fatalf("invalid permission intersection: %+v", alice.prompt)
	}
	if err := alice.act(now, friendAction{Action: "request-diagnostics", Invite: invite}, nil); err != nil {
		t.Fatal(err)
	}
	transferTestFriend(t, now, &alice, a, &bob, b)
	if !bob.requested {
		t.Fatal("diagnostics request unavailable")
	}
	body := json.RawMessage(`{"mods":[],"errors":[],"incomplete":false}`)
	if err := bob.queue(now, "snapshot", body); err != nil {
		t.Fatal(err)
	}
	snapshot := transferTestFriend(t, now, &bob, b, &alice, a)
	if _, err := decodeFriendSnapshot(alice.remote); err != nil {
		t.Fatal(err)
	}
	if _, err := alice.receive(now, friendPacket{Peer: friendTestUnknown, Data: snapshot.Data}); err == nil {
		t.Fatal("unverified identity accepted")
	}
	if err := bob.act(now, friendAction{Action: "end", Invite: invite}, nil); err != nil {
		t.Fatal(err)
	}
	transferTestFriend(t, now, &bob, b, &alice, a)
	if alice.prompt != nil || bob.prompt != nil || alice.remote != nil {
		t.Fatal("session or private data survived revocation")
	}
}

func TestSteamFriendsScopeAndExpiry(t *testing.T) {
	tests := []struct {
		name string
		run  func(*friendCoordinator, time.Time)
	}{
		{"replaced profile", func(c *friendCoordinator, at time.Time) { c.maintain(at, friendTestRoot2) }},
		{"bridge disconnected", func(c *friendCoordinator, at time.Time) {
			c.maintain(at.Add(friendHeartbeat+time.Second), friendTestRoot)
		}},
		{"timeout", func(c *friendCoordinator, at time.Time) {
			c.maintain(at.Add(friendDuration+time.Second), friendTestRoot)
		}},
		{"disabled", func(c *friendCoordinator, at time.Time) {
			f := testFriendBridge(friendTestLocal, friendTestRemote)
			f.Enabled = false
			c.bridge(at, friendTestRoot, f)
		}},
		{"friend removed", func(c *friendCoordinator, at time.Time) {
			f := testFriendBridge(friendTestLocal, friendTestRemote)
			f.Friends = nil
			c.bridge(at, friendTestRoot, f)
		}},
		{"changed account", func(c *friendCoordinator, at time.Time) {
			c.bridge(at, friendTestRoot, testFriendBridge(friendTestUnknown, friendTestRemote))
		}},
		{"changed game session", func(c *friendCoordinator, at time.Time) {
			f := testFriendBridge(friendTestLocal, friendTestRemote)
			f.Session = strings.Repeat("1", 32)
			c.bridge(at, friendTestRoot, f)
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var c friendCoordinator
			now := time.Now()
			c.bridge(now, friendTestRoot, testFriendBridge(friendTestLocal, friendTestRemote))
			if err := c.act(now, friendAction{Action: "request", Peer: friendTestRemote}, nil); err != nil {
				t.Fatal(err)
			}
			c.activate(now)
			c.remote = json.RawMessage(`{"mods":[]}`)
			tc.run(&c, now)
			if c.prompt != nil || c.remote != nil || c.scanPending {
				t.Fatal("scope invalidation retained private data")
			}
		})
	}
}

func TestSteamFriendsRejectMalformedWire(t *testing.T) {
	now := time.Now()
	valid := friendWire{V: 1, ID: strings.Repeat("a", 32), Invite: strings.Repeat("b", 32), Kind: "invite", At: now.Unix()}
	for _, edit := range []func(*friendWire){
		func(w *friendWire) { w.V++ },
		func(w *friendWire) { w.At = now.Add(-3 * time.Minute).Unix() },
		func(w *friendWire) { w.Invite = "wrong" },
		func(w *friendWire) { w.Kind = "shell" },
		func(w *friendWire) { w.Body = json.RawMessage(`{"path":"/tmp"}`) },
	} {
		bad := valid
		edit(&bad)
		raw, _ := json.Marshal(bad)
		if _, err := decodeFriendWire(base64.StdEncoding.EncodeToString(raw), now); err == nil {
			t.Fatalf("accepted invalid frame: %+v", bad)
		}
	}
}
