package desktopupdate

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// TestSignedRelease exercises the production verification and disk paths using
// release artifacts. Only HTTP transport is replaced. Never invoke a signer in tests.
func TestSignedRelease(t *testing.T) {
	dir := os.Getenv("PLAYER_SYNC_RELEASE_FIXTURE")
	if dir == "" {
		t.Skip("set PLAYER_SYNC_RELEASE_FIXTURE to a signed release directory")
	}
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	transport := &releaseTransport{file: filepath.Join(dir, "desktop.json"), url: feedURL}
	http.DefaultTransport = transport
	ctx := context.Background()
	feed, err := Fetch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, asset := range feed.Assets {
		name := asset.Filename(feed.Version)
		t.Run(name, func(t *testing.T) {
			transport.file = filepath.Join(dir, name)
			transport.url = assetBaseURL + "v" + feed.Version + "/" + name
			stage := t.TempDir()
			if err := Stage(ctx, stage, feed, asset); err != nil {
				t.Fatal(err)
			}
			got, err := VerifyStage(ctx, stage, asset.Platform, asset.Arch, asset.Edition, "0.0.0")
			if err != nil || got.Version != feed.Version {
				t.Fatalf("staged release verification failed %v", err)
			}
		})
	}
}

type releaseTransport struct {
	file string
	url  string
}

func (tr *releaseTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method != http.MethodGet || req.URL.String() != tr.url {
		return nil, errors.New("unexpected desktop release request")
	}
	file, err := os.Open(tr.file)
	if err != nil {
		return nil, err
	}
	stat, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header), Body: file, ContentLength: stat.Size(), Request: req}, nil
}
