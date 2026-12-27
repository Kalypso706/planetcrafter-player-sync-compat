package desktop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4"
)

// The exchange carries two small encrypted signaling records. Plugin bytes
// travel only over a reliable ordered DTLS/SCTP channel between the peers.
type directSignal struct {
	Profile, Reply string
	SDP            webrtc.SessionDescription
}
type directState struct {
	mu        sync.Mutex
	session   *directSession
	localOnly bool // test fixture: no external STUN
}
type directSession struct {
	cancel               context.CancelFunc
	invite, root, bundle string
	status               directStatus
	files                map[string][]byte
}
type directStatus struct {
	Message, Code string
	Done, Failed  bool
}

var errDirectLink = errors.New("Direct connection failed. Keep both apps open and use a fresh code. These networks may block peer connections")
var errDirectData = errors.New("The transfer did not match the reviewed profile. No files were installed")

func (d *directState) start(root, invite string) (*directSession, context.Context) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.session != nil {
		d.session.cancel()
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	s := &directSession{root: root, invite: invite, cancel: cancel, status: directStatus{Message: "Preparing direct connection…"}}
	d.session = s
	time.AfterFunc(30*time.Minute, func() {
		d.mu.Lock()
		defer d.mu.Unlock()
		if d.session == s {
			d.session = nil
			cancel()
		}
	})
	return s, ctx
}
func (d *directState) set(s *directSession, message string, err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.session != s || s.status.Done {
		return
	}
	s.status.Message = message
	if err != nil {
		s.status = directStatus{Done: true, Failed: true, Message: err.Error()}
	}
}
func (d *directState) cached(root string, p syncPreview) map[string][]byte {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.session
	if s == nil || s.files == nil || s.root != root || s.bundle != p.Bundle {
		return nil
	}
	for _, c := range p.Changes {
		if s.files[c.ID] == nil {
			return nil
		}
	}
	return s.files
}

func directPeer(local bool) (*webrtc.PeerConnection, *webrtc.DataChannel, error) {
	var settings webrtc.SettingEngine
	settings.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	config := webrtc.Configuration{}
	if local {
		settings.SetIncludeLoopbackCandidate(true)
		settings.SetIPFilter(func(ip net.IP) bool { return ip.IsLoopback() })
	} else {
		config.ICEServers = []webrtc.ICEServer{{URLs: []string{"stun:stun.l.google.com:19302"}}}
	}
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(settings)).NewPeerConnection(config)
	if err != nil {
		return nil, nil, err
	}
	id := uint16(0)
	neg := true
	dc, err := pc.CreateDataChannel("playersync-required-v1", &webrtc.DataChannelInit{Negotiated: &neg, ID: &id})
	if err != nil {
		pc.Close()
		return nil, nil, err
	}
	return pc, dc, nil
}
func directSDP(ctx context.Context, pc *webrtc.PeerConnection, remote *webrtc.SessionDescription) (webrtc.SessionDescription, error) {
	var desc webrtc.SessionDescription
	var err error
	if remote == nil {
		desc, err = pc.CreateOffer(nil)
	} else {
		if remote.Type != webrtc.SDPTypeOffer || pc.SetRemoteDescription(*remote) != nil {
			return desc, errDirectData
		}
		desc, err = pc.CreateAnswer(nil)
	}
	if err != nil {
		return desc, err
	}
	ready := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(desc); err != nil {
		return desc, err
	}
	select {
	case <-ready:
		return *pc.LocalDescription(), nil
	case <-ctx.Done():
	case <-time.After(9 * time.Second):
	}
	return desc, errDirectLink
}
func sendSignal(ctx context.Context, h packExchangeHTTP, invite string, msg directSignal) (int64, error) {
	k, e := packInviteKeys(invite)
	if e != nil {
		return 0, e
	}
	raw, e := json.Marshal(msg)
	if e != nil || len(raw) > modpackMaxCode {
		return 0, errors.New("Profile too large for direct pairing")
	}
	return h.publish(ctx, k, string(raw))
}
func readSignal(ctx context.Context, h packExchangeHTTP, invite string) (directSignal, error) {
	var sig directSignal
	k, e := packInviteKeys(invite)
	if e != nil {
		return sig, e
	}
	raw, e := h.claimPayload(ctx, k, modpackMaxCode)
	if e != nil {
		return sig, e
	}
	if json.Unmarshal(raw, &sig) != nil || len(sig.SDP.SDP) > 24576 {
		return sig, errDirectData
	}
	return sig, nil
}

func snapshotDirect(root string, items []packItem) (map[string][]byte, error) {
	p, e := syncPlan(root, items)
	if e != nil {
		return nil, e
	}
	if len(p.Changes) > 0 {
		return nil, errors.New("Host files differ from the active profile. Compare installed mods first")
	}
	inv, e := scanModpack(root, nil)
	if e != nil {
		return nil, e
	}
	src, e := os.OpenRoot(root)
	if e != nil {
		return nil, e
	}
	defer src.Close()
	links := currentVortexLinks(src)
	defer links.close()
	files := map[string][]byte{}
	for _, i := range items {
		if !packItemRequiresTransfer(i) {
			continue
		}
		b, e := syncReadDeployment(src, links, inv.files[i.ID], i.SHA256)
		if e != nil {
			return nil, fmt.Errorf("%s: %w", i.ID, e)
		}
		files[i.ID] = b
	}
	return files, nil
}

type directWire struct {
	dc             *webrtc.DataChannel
	frames         chan []byte
	opened, closed chan struct{}
}

func bindDirect(dc *webrtc.DataChannel) *directWire {
	w := &directWire{dc: dc, frames: make(chan []byte, 128), opened: make(chan struct{}), closed: make(chan struct{})}
	var once sync.Once
	end := func() { once.Do(func() { close(w.closed) }) }
	dc.OnOpen(func() { close(w.opened) })
	dc.OnClose(end)
	dc.OnError(func(error) { end() })
	dc.OnMessage(func(m webrtc.DataChannelMessage) {
		if m.IsString || len(m.Data) > 32768 {
			end()
			return
		}
		select {
		case w.frames <- m.Data:
		case <-w.closed:
		case <-time.After(5 * time.Second):
			end()
		}
	})
	return w
}
func (w *directWire) receive(ctx context.Context) ([]byte, error) {
	select {
	case b := <-w.frames:
		return b, nil
	case <-ctx.Done():
	case <-w.closed:
	case <-time.After(40 * time.Second):
	}
	return nil, errDirectLink
}
func (w *directWire) send(ctx context.Context, b []byte) error {
	for w.dc.BufferedAmount() > 512<<10 {
		select {
		case <-ctx.Done():
			return errDirectLink
		case <-w.closed:
			return errDirectLink
		case <-time.After(5 * time.Millisecond):
		}
	}
	if ctx.Err() != nil || w.dc.Send(b) != nil {
		return errDirectLink
	}
	return nil
}
func (w *directWire) wait(ctx context.Context) error {
	select {
	case <-w.opened:
		return nil
	case <-ctx.Done():
	case <-w.closed:
	case <-time.After(35 * time.Second):
	}
	return errDirectLink
}

// One request per peer. A guest can only select IDs in the immutable
// approved snapshot. No incoming message supplies a filesystem path.
func (w *directWire) serve(ctx context.Context, files map[string][]byte) error {
	if e := w.wait(ctx); e != nil {
		return e
	}
	b, e := w.receive(ctx)
	if e != nil {
		return e
	}
	var ids []string
	if json.Unmarshal(b, &ids) != nil || len(ids) > len(files) {
		return errDirectData
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] || files[id] == nil {
			return errDirectData
		}
		seen[id] = true
	}
	for _, id := range ids {
		data := files[id]
		for len(data) > 0 {
			n := min(len(data), 16000)
			if e = w.send(ctx, append([]byte{0}, data[:n]...)); e != nil {
				return e
			}
			data = data[n:]
		}
		if e = w.send(ctx, []byte{1}); e != nil {
			return e
		}
	}
	if e = w.send(ctx, []byte{2}); e != nil {
		return e
	}
	ack, e := w.receive(ctx)
	if e != nil || !bytes.Equal(ack, []byte{3}) {
		return errDirectLink
	}
	return nil
}

func (w *directWire) fetch(ctx context.Context, p syncPreview, progress func(string)) (map[string][]byte, error) {
	if e := w.wait(ctx); e != nil {
		return nil, e
	}
	ids := []string{}
	for _, c := range p.Changes {
		ids = append(ids, c.ID)
	}
	req, _ := json.Marshal(ids)
	if e := w.send(ctx, req); e != nil {
		return nil, e
	}
	out := map[string][]byte{}
	total := 0
	for i, c := range p.Changes {
		progress(fmt.Sprintf("Downloading %d of %d · %s", i+1, len(ids), c.ID))
		var file []byte
		for {
			frame, e := w.receive(ctx)
			if e != nil {
				return nil, e
			}
			if bytes.Equal(frame, []byte{1}) {
				break
			}
			if len(frame) < 2 || frame[0] != 0 {
				return nil, errDirectData
			}
			total += len(frame) - 1
			if total > 256<<20 || len(file)+len(frame)-1 > addonDLLLimit {
				return nil, errDirectData
			}
			file = append(file, frame[1:]...)
		}
		if syncDigest(file) != c.Hash || !managedLocalDLL(file) {
			return nil, errDirectData
		}
		out[c.ID] = file
	}
	done, e := w.receive(ctx)
	if e != nil || !bytes.Equal(done, []byte{2}) {
		return nil, errDirectData
	}
	if e = w.send(ctx, []byte{3}); e != nil {
		return nil, e
	}
	select {
	case <-w.closed:
	case <-time.After(700 * time.Millisecond):
	case <-ctx.Done():
		return nil, errDirectLink
	}
	return out, nil
}

// The reverse signaling record has its own one-use invite, delivered only
// inside the first encrypted record. The existing service needs no changes.
func (d *directState) offer(ctx context.Context, h packExchangeHTTP, s *directSession, profile string, files map[string][]byte) (int64, error) {
	pc, dc, e := directPeer(d.localOnly)
	if e != nil {
		return 0, e
	}
	wire := bindDirect(dc)
	desc, e := directSDP(ctx, pc, nil)
	if e != nil {
		pc.Close()
		return 0, e
	}
	answerKey := newPackInvite()
	expiry, e := sendSignal(ctx, h, s.invite, directSignal{Profile: profile, Reply: answerKey, SDP: desc})
	if e != nil {
		pc.Close()
		return 0, e
	}
	d.set(s, "Waiting for guest…", nil)
	go func() {
		defer s.cancel()
		defer pc.Close()
		delay := 3 * time.Second
		if d.localOnly {
			delay = 50 * time.Millisecond
		}
		for time.Now().Unix() < expiry {
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			ans, err := readSignal(ctx, h, answerKey)
			if errors.Is(err, errPackExchangeGone) {
				continue
			}
			if err != nil {
				d.set(s, "", err)
				return
			}
			if ans.SDP.Type != webrtc.SDPTypeAnswer || pc.SetRemoteDescription(ans.SDP) != nil {
				d.set(s, "", errDirectData)
				return
			}
			d.set(s, "Connecting to guest and sending requested builds…", nil)
			if err = wire.serve(ctx, files); err != nil {
				d.set(s, "", err)
				return
			}
			d.mu.Lock()
			s.status = directStatus{Done: true, Message: "Guest verified the transfer. Direct connection closed."}
			d.mu.Unlock()
			return
		}
		d.set(s, "", errPackExchangeGone)
	}()
	return expiry, nil
}

func (d *directState) redeem(ctx context.Context, h packExchangeHTTP, s *directSession) error {
	sig, e := readSignal(ctx, h, s.invite)
	if e != nil {
		return e
	}
	if _, e = canonicalPackInvite(sig.Reply); e != nil {
		return errDirectData
	}
	items, e := decodePackCode(sig.Profile)
	if e != nil {
		return errDirectData
	}
	p, e := syncPlan(s.root, items)
	if e != nil {
		return e
	}
	pc, dc, e := directPeer(d.localOnly)
	if e != nil {
		return e
	}
	defer pc.Close()
	wire := bindDirect(dc)
	desc, e := directSDP(ctx, pc, &sig.SDP)
	if e != nil {
		return e
	}
	if _, e = sendSignal(ctx, h, sig.Reply, directSignal{SDP: desc}); e != nil {
		return e
	}
	d.set(s, "Connecting directly to host…", nil)
	files, e := wire.fetch(ctx, p, func(m string) { d.set(s, m, nil) })
	if e != nil {
		return e
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if ctx.Err() != nil || d.session != s {
		return errDirectLink
	}
	s.files = files
	s.bundle = p.Bundle
	s.status = directStatus{Done: true, Code: sig.Profile, Message: fmt.Sprintf("%d verified downloads. Save and activate this profile, then select Guest and Sync to Host.", len(files))}
	return nil
}

func (a *App) directHandler(h packExchangeHTTP) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var f packExchangeForm
		if !readJSON(w, r, &f) {
			return
		}
		d := &a.direct
		fail := func(e error) { writeError(w, 409, e) }
		switch f.Action {
		case "create":
			profile, e := a.reviewedPackForExchange(f)
			if e != nil {
				fail(e)
				return
			}
			items, e := decodePackCode(profile)
			if e != nil {
				fail(e)
				return
			}
			files, e := snapshotDirect(f.Root, items)
			if e != nil {
				fail(e)
				return
			}
			s, ctx := d.start(f.Root, newPackInvite())
			expiry, e := d.offer(ctx, h, s, profile, files)
			if e != nil {
				s.cancel()
				d.set(s, "", e)
				fail(e)
				return
			}
			writeJSON(w, 200, packExchangeReply{OK: true, Invite: "D-" + s.invite, Expires: expiry})
		case "claim":
			inv, e := canonicalPackInvite(f.Invite)
			if e != nil {
				fail(e)
				return
			}
			a.operations.Lock()
			_, e = a.packEnvironment(f.Root, true)
			a.operations.Unlock()
			if e != nil {
				fail(e)
				return
			}
			s, ctx := d.start(f.Root, inv)
			go func() {
				defer s.cancel()
				if err := d.redeem(ctx, h, s); err != nil {
					d.set(s, "", err)
				}
			}()
			writeJSON(w, 200, packExchangeReply{OK: true})
		case "status", "cancel":
			inv, e := canonicalPackInvite(strings.TrimPrefix(f.Invite, "D-"))
			if e != nil {
				fail(e)
				return
			}
			d.mu.Lock()
			s := d.session
			if s == nil || strings.ReplaceAll(s.invite, "-", "") != inv {
				d.mu.Unlock()
				fail(errPackExchangeGone)
				return
			}
			status := s.status
			if f.Action == "cancel" {
				s.cancel()
				d.session = nil
			}
			d.mu.Unlock()
			if f.Action == "cancel" {
				keys, _ := packInviteKeys(inv)
				if e = h.cancel(r.Context(), keys); e != nil && !errors.Is(e, errPackExchangeGone) {
					fail(e)
					return
				}
			}
			writeJSON(w, 200, status)
		default:
			fail(errPackInviteInvalid)
		}
	}
}
