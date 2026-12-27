package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/service"
)

const (
	friendDropTestSender   = "76561198000000011"
	friendDropTestReceiver = "76561198000000022"
)

func testFriendDropTransport(t *testing.T) friendDropTransport {
	t.Helper()
	broker, err := service.New(service.Options{StateDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewTLSServer(broker.PublicHandler())
	t.Cleanup(server.Close)
	return friendDropTransport{exchange: packExchangeHTTP{base: server.URL, client: server.Client()}, localOnly: true}
}

func testFriendDropZIP(t *testing.T) []byte {
	t.Helper()
	var output bytes.Buffer
	archive := zip.NewWriter(&output)
	file, err := archive.CreateHeader(&zip.FileHeader{Name: "plugins/Fixture.dll", Method: zip.Store})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(bytes.Repeat([]byte("fixture payload"), 5000)); err != nil {
		t.Fatal(err)
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func startTestFriendDrop(t *testing.T, ctx context.Context, transport friendDropTransport, code string, accept func([]byte) error) <-chan error {
	t.Helper()
	ready := make(chan struct{})
	outcome := make(chan error, 1)
	go func() {
		outcome <- transport.receive(ctx, code, friendDropTestSender, friendDropTestReceiver, func() { close(ready) }, accept)
	}()
	select {
	case <-ready:
	case err := <-outcome:
		t.Fatalf("receive stopped before publishing the signal: %v", err)
	case <-ctx.Done():
		t.Fatal("waiting for the receiving desktop timed out")
	}
	return outcome
}

func finishTestFriendDrop(t *testing.T, ctx context.Context, outcome <-chan error, want error) {
	t.Helper()
	select {
	case err := <-outcome:
		if !errors.Is(err, want) {
			t.Fatalf("receive returned %v, want %v", err, want)
		}
	case <-ctx.Done():
		t.Fatal("waiting for the receiving desktop timed out")
	}
}

func TestFriendDropWireTransfer(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	transport := testFriendDropTransport(t)
	code := newFriendDropCode()
	data := testFriendDropZIP(t)
	packages := make(chan []byte, 1)
	outcome := startTestFriendDrop(t, ctx, transport, code, func(received []byte) error {
		packages <- received
		return nil
	})
	for _, test := range []struct {
		code, sender, receiver string
	}{
		{newFriendDropCode(), friendDropTestSender, friendDropTestReceiver},
		{code, "76561198000000033", friendDropTestReceiver},
		{code, friendDropTestReceiver, friendDropTestSender},
	} {
		if err := transport.send(ctx, test.code, test.sender, test.receiver, data); !errors.Is(err, errFriendDropExpired) {
			t.Fatalf("wrong code or peer selection returned %v", err)
		}
	}
	if err := transport.send(ctx, strings.ToLower(code), friendDropTestSender, friendDropTestReceiver, data); err != nil {
		t.Fatalf("matching friend delivery failed: %v", err)
	}
	finishTestFriendDrop(t, ctx, outcome, nil)
	if len(packages) != 1 || !bytes.Equal(<-packages, data) {
		t.Fatal("recipient did not stage the exact file once")
	}
	if err := transport.send(ctx, code, friendDropTestSender, friendDropTestReceiver, data); !errors.Is(err, errFriendDropExpired) {
		t.Fatalf("consumed code returned %v", err)
	}
}

func TestFriendDropWireRejectAndCancel(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	transport := testFriendDropTransport(t)
	code := newFriendDropCode()
	data := testFriendDropZIP(t)
	blocked := errors.New("package failed the inbox review")
	outcome := startTestFriendDrop(t, ctx, transport, code, func([]byte) error { return blocked })
	if err := transport.send(ctx, code, friendDropTestSender, friendDropTestReceiver, data); !errors.Is(err, errFriendDropRejected) {
		t.Fatalf("rejected delivery returned %v", err)
	}
	finishTestFriendDrop(t, ctx, outcome, blocked)
	shareCtx, stopSharing := context.WithCancel(ctx)
	defer stopSharing()
	code = newFriendDropCode()
	outcome = startTestFriendDrop(t, shareCtx, transport, code, func([]byte) error {
		t.Error("canceled permission staged a package")
		return nil
	})
	stopSharing()
	finishTestFriendDrop(t, ctx, outcome, context.Canceled)
	if err := transport.send(ctx, code, friendDropTestSender, friendDropTestReceiver, data); !errors.Is(err, errFriendDropExpired) {
		t.Fatalf("canceled code returned %v", err)
	}
}

func TestFriendDropWireBoundsAndIntegrity(t *testing.T) {
	// These calls must return locally without opening the nonexistent transport.
	ctx := t.Context()
	transport := friendDropTransport{}
	code := newFriendDropCode()
	if !validFriendDropCode(code) || validFriendDropCode("bad") {
		t.Fatal("code validation mismatch")
	}
	err := transport.send(ctx, code, friendDropTestSender, friendDropTestReceiver, make([]byte, maxLocalZIPBytes+1))
	if !errors.Is(err, errFriendDropSize) {
		t.Fatalf("oversized send returned %v", err)
	}
	if err := transport.send(ctx, code, friendDropTestSender, friendDropTestSender, []byte{0}); !errors.Is(err, errFriendDropCode) {
		t.Fatalf("self-send returned %v", err)
	}

	// Exercise the parser with already received frames. A malformed or
	// oversized file must be rejected before the staging callback or receipt.
	for _, test := range []struct {
		name string
		size uint32
		data []byte
		want error
	}{
		{"oversized header", maxLocalZIPBytes + 1, nil, errFriendDropSize},
		{"empty header", 0, nil, errFriendDropSize},
		{"length mismatch", 4, []byte("zip"), errFriendDropData},
		{"digest mismatch", 3, []byte("zip"), errFriendDropData},
	} {
		t.Run(test.name, func(t *testing.T) {
			wire := &directWire{frames: make(chan []byte, 3)}
			header := binary.BigEndian.AppendUint32([]byte(friendDropMagic), test.size)
			wire.frames <- append(header, make([]byte, sha256.Size)...)
			if test.data != nil {
				wire.frames <- test.data
				wire.frames <- []byte{0}
			}
			err := receiveFriendDropFile(t.Context(), wire, func([]byte) error {
				t.Fatal("invalid payload reached the inbox")
				return nil
			})
			if !errors.Is(err, test.want) {
				t.Fatalf("receive returned %v, want %v", err, test.want)
			}
		})
	}
}
