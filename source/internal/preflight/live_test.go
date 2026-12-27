package preflight

import (
	"bytes"
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// Explicit opt-in only. Never print a capability or use real player data.
func TestDeltaPreparationLive(t *testing.T) {
	if os.Getenv("PLAYER_SYNC_TEST_DELTA") != "1" {
		t.Skip("requires the isolated Delta preparation route")
	}
	const origin = "https://playersync.active-iq.com"
	host, guest := NewClient(origin), NewClient(origin)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	manifest := []byte(`{"fixture":"synthetic"}`)
	data := bytes.Repeat([]byte("0123456789abcdef"), 1<<19)
	hash := digest(data)
	link, expiry, err := host.Publish(ctx, manifest, map[string][]byte{hash: data})
	if err != nil {
		t.Fatal("publish", err)
	}
	defer func() {
		if link != "" {
			cleanup, done := context.WithTimeout(context.Background(), 15*time.Second)
			defer done()
			if err := host.Cancel(cleanup, link); err != nil {
				t.Error("cleanup", err)
			}
		}
	}()
	got, until, err := guest.Review(ctx, link)
	if err != nil || !bytes.Equal(got, manifest) || !expiry.Equal(until) {
		t.Fatal("review or expiry mismatch", err)
	}
	files, err := guest.Fetch(ctx, link, []string{hash})
	if err != nil || !bytes.Equal(files[hash], data) {
		t.Fatal("8 MiB round trip", err)
	}
	for _, client := range []*Client{guest, guest, NewClient(origin)} {
		if err := client.Ready(ctx, link, digest(manifest)); err != nil {
			t.Fatal("readiness", err)
		}
	}
	if count, err := host.Count(ctx, link, digest(manifest)); err != nil || count != 2 {
		t.Fatal("distinct guest count", count, err)
	}
	if err := host.Cancel(ctx, link); err != nil {
		t.Fatal("cancel", err)
	}
	_, _, err = guest.Review(ctx, link)
	link = ""
	if !errors.Is(err, ErrExpired) {
		t.Fatal("expected revoked session", err)
	}
}
