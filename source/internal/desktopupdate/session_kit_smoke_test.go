package desktopupdate

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// Exercise the shipping key and actual archives without opening a live desktop.
func TestSessionKitSmoke(t *testing.T) {
	dir := os.Getenv("PLAYER_SYNC_SESSION_KIT_DIR")
	if dir == "" {
		t.Skip("requires a signed two-platform session release")
	}
	feed, err := ReadSessionFeed(dir)
	if err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	transport := &releaseTransport{file: filepath.Join(dir, SessionFeedFilename), url: sessionFeedURL}
	http.DefaultTransport = transport
	ctx := context.Background()
	online, err := FetchSession(ctx)
	if err != nil || online.Signature != feed.Signature {
		t.Fatalf("online verification differs from the inbox feed: %v", err)
	}
	for _, platform := range []string{"windows", "linux"} {
		t.Run(platform, func(t *testing.T) {
			asset, err := feed.Select(platform, "amd64", EditionSession)
			if err != nil {
				t.Fatal(err)
			}
			for _, source := range []string{"inbox", "release"} {
				t.Run(source, func(t *testing.T) {
					stage := t.TempDir()
					if source == "inbox" {
						err = StageLocal(ctx, stage, dir, feed, asset)
					} else {
						name := asset.Filename(feed.Version)
						transport.file = filepath.Join(dir, name)
						transport.url = assetBaseURL + "v" + feed.Version + "/" + name
						err = Stage(ctx, stage, feed, asset)
					}
					if err != nil {
						t.Fatal(err)
					}
					got, err := VerifyStage(ctx, stage, platform, "amd64", EditionSession, "1.1.1")
					if err != nil || got.Version != feed.Version || got.Channel != SessionChannel {
						t.Fatalf("invalid staged release: %v", err)
					}
					if _, err = VerifyStage(ctx, stage, platform, "amd64", EditionSession, feed.Version); err == nil {
						t.Fatal("accepted a duplicate update")
					}
				})
			}
		})
	}
}
