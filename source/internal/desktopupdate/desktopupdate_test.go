package desktopupdate

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNewerStableVersion(t *testing.T) {
	for _, pair := range [][2]string{{"0.5.10", "0.5.9"}, {"1.0.0", "0.100.20"}, {"1.1.0", "1.0.9"}} {
		if !Newer(pair[0], pair[1]) || Newer(pair[1], pair[0]) || Newer(pair[0], pair[0]) {
			t.Fatalf("incorrect version ordering for %q", pair)
		}
	}
	for _, bad := range []string{"0.05.3", "0.5.3-rc.1", "v0.5.3", "0.5", "0.5.3 ", "1.2.9999999999", ""} {
		if IsVersion(bad) || Newer(bad, "0.5.2") {
			t.Fatalf("accepted non-stable %q", bad)
		}
	}
}

func TestDesktopFeedSigning(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	public := key.Public().(ed25519.PublicKey)
	feed := fixtureFeed(t)
	signed, err := Sign(feed, key)
	if err != nil || signed.verify(public) != nil {
		t.Fatalf("fixture signature did not verify: %v", err)
	}
	payload, _ := signed.payload()
	if !bytes.HasPrefix(payload, []byte(Product+"/desktop-update/v1\n")) {
		t.Fatal("desktop signature lacks its own domain")
	}
	if _, err := signed.Select("linux", "arm64", EditionStandard); err == nil {
		t.Fatal("offered incorrect architecture")
	}
	changed := signed
	changed.Version = "0.5.4"
	if changed.verify(public) == nil {
		t.Fatal("accepted tampered version")
	}
	changed = signed
	changed.Assets = append([]Asset(nil), signed.Assets...)
	changed.Assets[0].SHA256 = strings.Repeat("b", 64)
	if changed.verify(public) == nil {
		t.Fatal("accepted tampered digest")
	}
	feed.Assets[1] = feed.Assets[0]
	if _, err := Sign(feed, key); err == nil {
		t.Fatal("accepted duplicate asset")
	}
	if err := signed.Verify(); err == nil {
		t.Fatal("production verification accepted a fixture key")
	}
}

func TestRejectInvalidFeedAndRedirect(t *testing.T) {
	for _, data := range []string{`{"unknown":0}`, `{} {}`, strings.Repeat(" ", maxFeed+1), "null {}"} {
		if _, err := decodeFeed(strings.NewReader(data)); err == nil {
			t.Fatal("accepted invalid JSON feed")
		}
	}
	for _, url := range []string{
		"http://release-assets.githubusercontent.com/f",
		"https://release-assets.githubusercontent.com.example/a",
		"https://release-assets.githubusercontent.com:8443/a",
		"https://u@release-assets.githubusercontent.com/a",
		"https://github.com/example/a",
	} {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if downloadRedirect(req, []*http.Request{req}) == nil {
			t.Fatalf("accepted redirect to %s", url)
		}
	}
	req, _ := http.NewRequest(http.MethodGet, "https://release-assets.githubusercontent.com/a", nil)
	if downloadRedirect(req, []*http.Request{req}) != nil || downloadRedirect(req, make([]*http.Request, 4)) == nil {
		t.Fatal("incorrect asset redirect policy")
	}
}

func TestBundleVerificationAndCancellation(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	asset := Asset{Platform: "linux", Arch: "amd64", Edition: EditionStandard}
	data := fixtureArchive(t, asset, "", 0)
	asset.Size = int64(len(data))
	asset.SHA256 = fmt.Sprintf("%x", sha256.Sum256(data))
	if err := downloadArchive(ctx, root, bytes.NewReader(data), asset); err != nil {
		t.Fatal(err)
	}
	archive, err := openRegular(root, zipFile)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	if err := verifyArchive(ctx, archive, asset); err != nil {
		t.Fatal(err)
	}
	layout, err := inspectBundle(archive, "0.5.3", asset)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(BundleDir, 0700); err != nil {
		t.Fatal(err)
	}
	bundle, err := root.OpenRoot(BundleDir)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if err := layout.extract(ctx, bundle); err != nil {
		t.Fatal(err)
	}
	if err := layout.verify(ctx, bundle); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if layout.verify(cancelled, bundle) == nil {
		t.Fatal("verification did not honor cancellation")
	}
	if err := bundle.WriteFile("player-sync-ui", []byte("changed"), 0700); err != nil {
		t.Fatal(err)
	}
	if layout.verify(ctx, bundle) == nil {
		t.Fatal("accepted changed executable")
	}
}

func TestAuthenticatedStage(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	key := ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))
	public := key.Public().(ed25519.PublicKey)
	signed, err := Sign(fixtureFeed(t), key)
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(signed)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile(feedFile, data, 0600); err != nil {
		t.Fatal(err)
	}
	asset, err := signed.Select("linux", "amd64", EditionStandard)
	if err != nil {
		t.Fatal(err)
	}
	if err := downloadArchive(ctx, root, bytes.NewReader(fixtureArchive(t, asset, "", 0)), asset); err != nil {
		t.Fatal(err)
	}
	archive, err := openRegular(root, zipFile)
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	layout, err := inspectBundle(archive, signed.Version, asset)
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Mkdir(BundleDir, 0700); err != nil {
		t.Fatal(err)
	}
	bundle, err := root.OpenRoot(BundleDir)
	if err != nil {
		t.Fatal(err)
	}
	defer bundle.Close()
	if err := layout.extract(ctx, bundle); err != nil {
		t.Fatal(err)
	}

	auth := func(feed Feed) error { return feed.verify(public) }
	verify := func(edition, current string) error {
		_, err := verifyStage(ctx, dir, "linux", "amd64", edition, current, auth)
		return err
	}
	if err := verify(EditionStandard, "0.5.2"); err != nil {
		t.Fatal(err)
	}
	if verify(EditionFullAuto, "0.5.2") == nil ||
		verify(EditionStandard, "0.6.0") == nil ||
		verify(EditionStandard, signed.Version) == nil {
		t.Fatal("accepted wrong edition or a version that is not newer")
	}
	if err := verify(EditionStandard, ""); err != nil {
		t.Fatal("active stage should reverify:", err)
	}
	if err := bundle.Remove("player-sync-ui"); err != nil {
		t.Fatal(err)
	}
	if verify(EditionStandard, "0.5.2") == nil {
		t.Fatal("accepted staged bundle with missing executable")
	}
}

func TestRejectInvalidArchives(t *testing.T) {
	dir := t.TempDir()
	asset := Asset{Platform: "linux", Arch: "amd64", Edition: EditionStandard}
	for _, e := range []struct {
		name string
		mode fs.FileMode
	}{
		{"../out", 0600},
		{"/absolute", 0600},
		{"nested\\out", 0600},
		{"resources/con.txt", 0600},
		{"rEsOuRcEs/test", 0600},
		{"resources/app", 0600},
		{"player-sync-ui", 0700},
		{"symlink", fs.ModeSymlink | 0700},
		{"odd-mode", fs.ModeSetuid | 0700},
	} {
		t.Run(e.name, func(t *testing.T) {
			data := fixtureArchive(t, asset, e.name, e.mode)
			name := filepath.Join(dir, "fixture.zip")
			if err := os.WriteFile(name, data, 0600); err != nil {
				t.Fatal(err)
			}
			file, err := os.Open(name)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			size := asset
			size.Size = int64(len(data))
			if _, err := inspectBundle(file, "0.5.3", size); err == nil {
				t.Fatal("accepted unsafe ZIP member")
			}
		})
	}
}

func fixtureFeed(t *testing.T) Feed {
	t.Helper()
	dir := t.TempDir()
	for _, platform := range []string{"linux", "windows"} {
		for _, edition := range []string{EditionFullAuto, EditionStandard} {
			asset := Asset{Platform: platform, Arch: "amd64", Edition: edition}
			if err := os.WriteFile(filepath.Join(dir, asset.Filename("0.5.3")), fixtureArchive(t, asset, "", 0), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	feed, err := BuildFeed("0.5.3", dir)
	if err != nil {
		t.Fatal(err)
	}
	return feed
}

func fixtureArchive(t *testing.T, asset Asset, extra string, mode fs.FileMode) []byte {
	t.Helper()
	meta := map[string]any{"name": Product, "version": "0.5.3", "main": "main.cjs", "fullAuto": asset.Edition == EditionFullAuto}
	return fixtureArchiveWithManifest(t, asset, extra, mode, meta, false)
}

func fixtureArchiveWithManifest(t *testing.T, asset Asset, extra string, mode fs.FileMode, meta map[string]any, steamHelpers bool) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	add := func(name, content string, mode fs.FileMode) {
		t.Helper()
		h := zip.FileHeader{Name: name, Method: zip.Deflate}
		h.SetMode(mode)
		f, err := zw.CreateHeader(&h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	suffix := ""
	if asset.Platform == "windows" {
		suffix = ".exe"
	}
	add("player-sync"+suffix, "launcher", 0700)
	add("player-sync-ui"+suffix, "window", 0700)
	add("resources/player-sync-monitor"+suffix, "monitor", 0700)
	if steamHelpers {
		add("resources/player-sync-steam.exe", "windows helper", 0700)
		if asset.Platform == "linux" {
			add("resources/player-sync-steam", "linux helper", 0700)
		}
	}
	add("resources/app/main.cjs", "test", 0600)
	add("resources/app/policy.cjs", "test", 0600)
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	add("resources/app/package.json", string(data), 0600)
	if extra != "" {
		add(extra, "extra", mode)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
