package desktop

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

func TestFriendRelayCannotReopenAfterConsentWindow(t *testing.T) {
	app := &App{counters: make(map[string]uint64)}
	app.config.Server = defaultService
	app.config.Root = "selected"
	app.friends.root = app.config.Root
	app.friends.started = time.Now().Add(-friendRelayTTL)
	app.friends.prompt = &friendPrompt{Active: true, Relay: true, RelayReady: true, Expires: time.Now().Add(time.Minute).Unix()}
	app.pollFriendRelay(context.Background())
	if app.friends.prompt.Relay || app.friends.prompt.RelayReady || app.friends.relayState.current != nil {
		t.Fatal("relay permission outlived its grant window")
	}
}

func TestFriendRelayEncryptedTransfer(t *testing.T) {
	s, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(s.PublicHandler())
	t.Cleanup(server.Close)
	h := friendRelayHTTP{base: server.URL, client: server.Client()}
	ctx := context.Background()

	sender, err := h.reserve(ctx)
	if err != nil {
		t.Fatal(err)
	}
	receiver, err := h.connect(sender.grant, time.Now())
	if err != nil || receiver.write != "" {
		t.Fatal("peer got an unusable grant or a write capability")
	}
	wrong := sender.grant
	wrong.Key = sender.grant.Read
	incorrect, err := h.connect(wrong, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	probe := []byte(`{"errors":[{"summary":"Example diagnostic"}]}`)
	if err := sender.publish(ctx, probe); err != nil {
		t.Fatal(err)
	}
	resp, err := h.request(ctx, http.MethodGet, sender.grant.Read, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var sealed bytes.Buffer
	if _, err := sealed.ReadFrom(resp.Body); err != nil || sealed.Len() != len(probe)+friendRelayOverhead || bytes.Contains(sealed.Bytes(), probe) {
		t.Fatal("relay service has plaintext or invalid envelope size")
	}
	if _, err := incorrect.receive(ctx); err == nil {
		t.Fatal("wrong encryption key was accepted")
	}
	raw, err := receiver.receive(ctx)
	if err != nil || !bytes.Equal(raw, probe) {
		t.Fatal("could not open approved diagnostic")
	}
	if raw, err := receiver.receive(ctx); raw != nil || err != nil {
		t.Fatal("same sequence was downloaded twice")
	}
	if err := receiver.revoke(ctx); err != nil {
		t.Fatal(err)
	}
	if err := sender.publish(ctx, probe); !errors.Is(err, errFriendRelayExpired) {
		t.Fatalf("send after revoke returned %v", err)
	}
}

func TestFriendRelayRejectsExpiredAndExtendedGrants(t *testing.T) {
	now := time.Now()
	h := officialFriendRelay()
	if h.base != defaultService {
		t.Fatal("unexpected relay origin")
	}
	if err := h.client.CheckRedirect(nil, nil); err != http.ErrUseLastResponse {
		t.Fatal("relay credentials might be redirected")
	}
	key := "AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	for _, when := range []time.Time{now.Add(-time.Second), now.Add(20 * time.Minute)} {
		if _, err := h.connect(friendRelayGrant{Read: key, Key: key, Expires: when.Unix()}, now); !errors.Is(err, errFriendRelayExpired) {
			t.Fatalf("invalid mailbox expiration returned %v", err)
		}
	}
}
