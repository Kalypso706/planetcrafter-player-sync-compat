package desktop

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSessionWireTransferAndEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	hostCtx, stopHost := context.WithCancel(ctx)
	defer stopHost()
	hostPC, hostChannel, err := directPeer(true)
	if err != nil {
		t.Fatal(err)
	}
	defer hostPC.Close()
	guestPC, guestChannel, err := directPeer(true)
	if err != nil {
		t.Fatal(err)
	}
	defer guestPC.Close()
	host, guest := bindDirect(hostChannel), bindDirect(guestChannel)
	offer, err := directSDP(ctx, hostPC, nil)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := directSDP(ctx, guestPC, &offer)
	if err != nil {
		t.Fatal(err)
	}
	if err := hostPC.SetRemoteDescription(answer); err != nil {
		t.Fatal(err)
	}

	// This fixture exercises the already approved transport without requiring
	// a release F7 DLL to validate against the production setup catalogue.
	payload := append(localArchiveTestDLL(), bytes.Repeat([]byte{'x'}, 65000)...)
	first := sessionFileRecord("plugins/HostSession/One.dll", payload)
	cached := sessionFileRecord("plugins/ModConfMenu/theme.json", []byte("{}"))
	manifest := sessionManifest{Files: []sessionFile{first, cached}}
	binding, err := makeSessionBinding(sessionFilesDigest(manifest.Files))
	if err != nil {
		t.Fatal(err)
	}
	if validSessionRequests(manifest, []string{first.SHA256, first.SHA256}) ||
		validSessionRequests(manifest, []string{strings.Repeat("0", 64)}) {
		t.Fatal("accepted a duplicate or foreign request")
	}
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serving := make(chan error, 1)
	receiving := make(chan error, 1)
	hostReady := make(chan sessionReceipt, 1)
	guestReady := make(chan sessionReceipt, 1)
	prepareStarted, finishPrepare := make(chan struct{}), make(chan struct{})
	go func() {
		defer hostPC.Close()
		serving <- serveTemporarySession(hostCtx, host, manifest, map[string][]byte{first.SHA256: payload}, binding, public, sessionHostHooks{
			Ready: func(receipt sessionReceipt) { hostReady <- receipt },
		})
	}()
	go func() {
		defer guestPC.Close()
		receiving <- receiveTemporarySession(ctx, guest, manifest, []string{first.SHA256}, binding, private, sessionGuestHooks{
			Prepare: func(ctx context.Context, m sessionManifest, files map[string][]byte) (sessionPrepared, error) {
				if len(files) != 1 || !bytes.Equal(files[first.SHA256], payload) || m.Files[1] != cached {
					return sessionPrepared{}, errors.New("wrong requested files")
				}
				close(prepareStarted)
				select {
				case <-ctx.Done():
					return sessionPrepared{}, ctx.Err()
				case <-finishPrepare:
					return sessionPrepared{RuntimeDigest: strings.Repeat("b", 64)}, nil
				}
			},
			Ready: func(receipt sessionReceipt) { guestReady <- receipt },
		})
	}()
	select {
	case <-prepareStarted:
	case err := <-receiving:
		t.Fatalf("guest stopped during transfer: %v", err)
	case err := <-serving:
		t.Fatalf("host stopped during transfer: %v", err)
	case <-ctx.Done():
		t.Fatal("transfer did not reach preparation")
	}
	select {
	case <-hostReady:
		t.Fatal("host accepted readiness before guest preparation")
	case <-guestReady:
		t.Fatal("guest became playable before preparation")
	default:
	}
	close(finishPrepare)
	for _, ready := range []chan sessionReceipt{hostReady, guestReady} {
		select {
		case receipt := <-ready:
			if receipt.sessionBinding != binding || len(receipt.Signature) != ed25519.SignatureSize {
				t.Fatal("readiness used the wrong receipt")
			}
		case err := <-receiving:
			t.Fatalf("guest stopped before readiness: %v", err)
		case err := <-serving:
			t.Fatalf("host stopped before readiness: %v", err)
		case <-ctx.Done():
			t.Fatal("waiting for receipt timed out")
		}
	}

	stopHost()
	select {
	case err := <-serving:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("unexpected host end: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("host did not cancel")
	}
	select {
	case err := <-receiving:
		if !errors.Is(err, errSessionLink) {
			t.Fatalf("unexpected guest end: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("guest stayed ready after host disconnected")
	}
}
