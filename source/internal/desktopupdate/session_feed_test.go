package desktopupdate

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestSessionFeedLocalStage(t *testing.T) {
	ctx := context.Background()
	inbox := t.TempDir()
	seed := make([]byte, ed25519.SeedSize)
	key := ed25519.NewKeyFromSeed(seed)
	public := key.Public().(ed25519.PublicKey)
	auth := func(feed Feed) error { return feed.verify(public) }
	if _, err := ReadSessionFeed(inbox); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty inbox should report no update: %v", err)
	}
	writeSessionFixtures(t, inbox, EditionSession, SessionProtocol, true)
	feed, err := BuildSessionFeed("1.1.2", inbox)
	if err != nil {
		t.Fatal(err)
	}
	signed, err := Sign(feed, key)
	if err != nil {
		t.Fatal(err)
	}
	if signed.Verify() == nil {
		t.Fatal("session verification accepted a fixture key")
	}
	data, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inbox, SessionFeedFilename), data, 0600); err != nil {
		t.Fatal(err)
	}
	loaded, err := readSessionFeed(inbox, auth)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Channel != SessionChannel || len(loaded.Assets) != 2 {
		t.Fatal("session feed omitted its channel or platform assets")
	}
	asset, err := loaded.Select("linux", "amd64", EditionSession)
	if err != nil {
		t.Fatal(err)
	}
	stage := t.TempDir()
	if err := stageLocal(ctx, stage, inbox, loaded, asset, auth); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyStage(ctx, stage, "linux", "amd64", EditionSession, "1.1.1", auth); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyStage(ctx, stage, "linux", "amd64", EditionSession, "1.1.2", auth); err == nil {
		t.Fatal("accepted an already applied version")
	}
	if _, err := verifyStage(ctx, stage, "linux", "amd64", EditionFullAuto, "1.1.1", auth); err == nil {
		t.Fatal("accepted a session feed in the legacy edition")
	}
	if _, err := verifyStage(ctx, stage, "windows", "amd64", EditionSession, "1.1.1", auth); err == nil {
		t.Fatal("accepted a Linux stage on the Windows platform")
	}
	resources := filepath.Join(stage, BundleDir, "resources")
	for name, want := range map[string]string{
		"player-sync-steam":     "linux helper",
		"player-sync-steam.exe": "windows helper",
	} {
		if data, err := os.ReadFile(filepath.Join(resources, name)); err != nil || string(data) != want {
			t.Fatalf("staged Linux bundle lacks %s: %v", name, err)
		}
	}
	windows, err := loaded.Select("windows", "amd64", EditionSession)
	if err != nil {
		t.Fatal(err)
	}
	winStage := t.TempDir()
	if err := stageLocal(ctx, winStage, inbox, loaded, windows, auth); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyStage(ctx, winStage, "windows", "amd64", EditionSession, "1.1.1", auth); err != nil {
		t.Fatal(err)
	}
	winHelper := filepath.Join(winStage, BundleDir, "resources", "player-sync-steam.exe")
	if data, err := os.ReadFile(winHelper); err != nil || string(data) != "windows helper" {
		t.Fatalf("staged Windows bundle lacks its Steam helper: %v", err)
	}
	if err := os.WriteFile(winHelper, []byte("altered"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyStage(ctx, winStage, "windows", "amd64", EditionSession, "1.1.1", auth); err == nil {
		t.Fatal("accepted a changed staged Steam helper")
	}
	if err := os.WriteFile(filepath.Join(stage, BundleDir, "resources", "player-sync-monitor"), []byte("altered"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := verifyStage(ctx, stage, "linux", "amd64", EditionSession, "1.1.1", auth); err == nil {
		t.Fatal("accepted a changed staged monitor")
	}
	badAsset := asset
	badAsset.Size++
	if err := stageLocal(ctx, t.TempDir(), inbox, loaded, badAsset, auth); err == nil {
		t.Fatal("accepted unsigned asset size")
	}
	zipPath := filepath.Join(inbox, asset.Filename(loaded.Version))
	if err := os.WriteFile(zipPath, []byte("corrupt"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := stageLocal(ctx, t.TempDir(), inbox, loaded, asset, auth); err == nil {
		t.Fatal("accepted a changed session ZIP")
	}
	changed := loaded
	changed.Version = "1.1.3"
	if err := stageLocal(ctx, t.TempDir(), inbox, changed, asset, auth); err == nil {
		t.Fatal("accepted a tampered session feed version")
	}
	if runtime.GOOS == "linux" {
		target := filepath.Join(t.TempDir(), "archive.zip")
		if err := os.Rename(zipPath, target); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, zipPath); err != nil {
			t.Fatal(err)
		}
		if err := stageLocal(ctx, t.TempDir(), inbox, loaded, asset, auth); err == nil {
			t.Fatal("accepted an archive symlink")
		}
	}
}

func TestSessionFeedRejectsWrongEditionProtocolAndDuplicatePlatform(t *testing.T) {
	for _, row := range []struct {
		name     string
		edition  string
		protocol int
	}{
		{"legacy edition", "", SessionProtocol},
		{"wrong protocol", EditionSession, SessionProtocol + 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			inbox := t.TempDir()
			writeSessionFixtures(t, inbox, row.edition, row.protocol, false)
			if _, err := BuildSessionFeed("1.1.2", inbox); err == nil {
				t.Fatal("accepted an incompatible session manifest")
			}
		})
	}
	inbox := t.TempDir()
	writeSessionFixtures(t, inbox, EditionSession, SessionProtocol, false)
	feed, err := BuildSessionFeed("1.1.2", inbox)
	if err != nil {
		t.Fatal(err)
	}
	feed.Assets[1] = feed.Assets[0]
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	if _, err := Sign(feed, key); err == nil {
		t.Fatal("accepted duplicate platform in the session feed")
	}
	feed.Channel = "private-session"
	if err := feed.Verify(); err == nil {
		t.Fatal("accepted the retired test channel")
	}
}

func TestSessionFeedRedirect(t *testing.T) {
	origin, err := http.NewRequest(http.MethodGet, sessionFeedURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	tagged := assetBaseURL + "v1.1.3/" + SessionFeedFilename
	for _, tc := range []struct {
		url     string
		allowed bool
	}{
		{tagged, true},
		{"https://release-assets.githubusercontent.com/release/file?temporary=1", true},
		{tagged + "?query=1", false},
		{assetBaseURL + "v1.1.3-rc.1/" + SessionFeedFilename, false},
		{assetBaseURL + "v1.1.3/desktop.json", false},
		{"https://github.com/another/repo/releases/download/v1.1.3/" + SessionFeedFilename, false},
		{"https://release-assets.githubusercontent.com.example/release/file", false},
	} {
		req, err := http.NewRequest(http.MethodGet, tc.url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if accepted := sessionFeedRedirect(req, []*http.Request{origin}) == nil; accepted != tc.allowed {
			t.Errorf("redirect to %s allowed=%v, want %v", tc.url, accepted, tc.allowed)
		}
	}
}

func writeSessionFixtures(t *testing.T, directory, edition string, protocol int, steamHelpers bool) {
	t.Helper()
	for _, platform := range []string{"linux", "windows"} {
		asset := Asset{Platform: platform, Arch: "amd64", Edition: EditionSession}
		meta := map[string]any{
			"name": Product, "version": "1.1.2", "main": "main.cjs",
			"fullAuto": true, "edition": edition, "protocol": protocol,
		}
		zip := fixtureArchiveWithManifest(t, asset, "", 0, meta, steamHelpers)
		err := os.WriteFile(filepath.Join(directory, asset.Filename("1.1.2")), zip, 0600)
		if err != nil {
			t.Fatal(err)
		}
	}
}
