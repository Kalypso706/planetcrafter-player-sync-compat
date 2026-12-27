package desktop

import (
	"encoding/base64"
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/preflight"
	"planetcrafter-player-sync/internal/service"
)

func TestSteamNativeHostPreparesAndReusesPrivatePayload(t *testing.T) {
	a, root := newGuestSessionFixture(t, "host")
	lib, _, err := loadPackLibrary(a.dir)
	if err != nil {
		t.Fatal(err)
	}
	proof, _, err := snapshotSteamHostInventory(t.Context(), root.Name(), "manual", lib.Activations[root.Name()].Active.Items)
	if err != nil {
		t.Fatal(err)
	}
	var loaded []string
	for digest := range proof.expected {
		loaded = append(loaded, digest)
	}
	slices.Sort(loaded)
	handler, err := service.NewPreflightHandler(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	defer server.Close()
	client := preflight.NewClient(server.URL)
	a.preparationClient = client
	now := time.Now()
	form := steamInviteBridgeForm{
		Protocol: steamInviteBridgeProtocol, Self: steamTestHost, Session: steamTestID("1"), Loaded: loaded,
		Context: &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("a"), Enforce: true,
			Target: syncDigest([]byte(steamTestConnect)), Connect: steamTestConnect},
	}
	a.gameOpen, a.gameState = true, "running"
	a.bindings = bindingView{Status: "ready", Session: form.Session, Generated: now.Unix()}
	packet := func(peer, code string) friendPacket {
		return friendPacket{Peer: peer, Data: base64.StdEncoding.EncodeToString([]byte(steamPrepareRequestPrefix + code))}
	}
	poll := func(peer, code string) steamInviteBridgeView {
		form.RX = []friendPacket{packet(peer, code)}
		bridge, _ := a.steamInviteBridge(packExchangeHTTP{}, form, time.Now())
		return bridge
	}
	for _, candidate := range []friendPacket{packet(steamTestGuest, steamTestConnect+"A"), packet(steamTestHost, steamTestConnect)} {
		form.RX = []friendPacket{candidate}
		if view, _ := a.steamInviteBridge(packExchangeHTTP{}, form, now); len(view.TX) != 0 {
			t.Fatal("host disclosed a preparation to an invalid request")
		}
	}
	a.mu.Lock()
	started := a.guestSession.steam.host.preparation
	a.mu.Unlock()
	if started != nil {
		t.Fatal("host started a preparation for an invalid request")
	}
	if view := poll(steamTestGuest, steamTestConnect); len(view.TX) != 0 {
		t.Fatal("host replied before the payload was published")
	}
	var link string
	for deadline := time.Now().Add(8 * time.Second); time.Now().Before(deadline); {
		view := poll(steamTestGuest, steamTestConnect)
		if len(view.TX) == 1 {
			raw, err := base64.StdEncoding.DecodeString(view.TX[0].Data)
			if view.TX[0].Peer != steamTestGuest || err != nil {
				t.Fatal("preparation reply was not addressed to its Steam requester")
			}
			link, _ = strings.CutPrefix(string(raw), steamPrepareReplyPrefix)
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	if link == "" {
		t.Fatal("host did not publish the native preparation")
	}
	raw, _, err := client.Review(t.Context(), link)
	var offer preflightOffer
	if err != nil || json.Unmarshal(raw, &offer) != nil || offer.Connect != steamTestConnect || !offer.RequiresShare || len(offer.Private) == 0 {
		t.Fatal("encrypted payload did not bind the native connection, sharing policy and private files")
	}
	if _, _, err := preflightFilePlan(offer); err != nil {
		t.Fatal(err)
	}
	view := poll(steamTestOther, steamTestConnect)
	if len(view.TX) != 1 || view.TX[0].Peer != steamTestOther || view.TX[0].Data != base64.StdEncoding.EncodeToString([]byte(steamPrepareReplyPrefix+link)) {
		t.Fatal("same-world Steam guest did not reuse the published payload")
	}
	a.mu.Lock()
	public := a.preflightViewLocked()
	count := a.counters["Steam native preparation jobs started"]
	a.stopSteamHostLocked(a.guestSession, "Host paused.", time.Now(), true)
	a.mu.Unlock()
	if public.Link != "" || public.Phase != "idle" || count != 1 || len(poll(steamTestGuest, steamTestConnect).TX) != 0 {
		t.Fatal("native preparation appeared in the UI, restarted unnecessarily, or survived a paused host")
	}
	for deadline := time.Now().Add(time.Second); time.Now().Before(deadline); {
		if _, _, err := client.Review(t.Context(), link); err != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the paused host did not revoke its preparation link")
}
