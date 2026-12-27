package desktopupdate

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"regexp"
	"runtime"
	"strings"
	"time"
)

const (
	BundleDir = "bundle"
	feedFile  = "feed.json"
	zipFile   = "desktop.zip"
	maxFiles  = 1024
	maxExpand = 1 << 30
)

// SessionFeedFilename identifies the public session metadata in releases and inboxes.
const SessionFeedFilename = "desktop-session.json"

type cancelReader struct {
	ctx context.Context
	src io.Reader
}

func (r cancelReader) Read(buf []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.src.Read(buf)
}

func downloadRedirect(req *http.Request, via []*http.Request) error {
	if len(via) > 3 || req.URL.Scheme != "https" || req.URL.User != nil ||
		(req.URL.Host != "release-assets.githubusercontent.com" && req.URL.Host != "objects.githubusercontent.com") {
		return errors.New("unapproved desktop download redirect")
	}
	return nil
}

// Stage writes a verified feed, archive and extracted BundleDir in an empty,
// private working directory. The caller owns cleanup and publication of that
// directory, and calls Stage off the UI thread.
func Stage(ctx context.Context, privateWorkDir string, feed Feed, asset Asset) error {
	if err := authenticateAsset(feed, asset, Feed.Verify); err != nil {
		return err
	}
	root, err := openEmptyStage(privateWorkDir)
	if err != nil {
		return err
	}
	defer root.Close()
	client := &http.Client{Timeout: 10 * time.Minute, CheckRedirect: downloadRedirect}
	resp, err := get(ctx, client, assetBaseURL+"v"+feed.Version+"/"+asset.Filename(feed.Version))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.ContentLength >= 0 && resp.ContentLength != asset.Size {
		return errors.New("desktop download declared an unexpected size")
	}
	return stageArchive(ctx, root, resp.Body, feed, asset)
}

// StageLocal stages a session update using a signed feed and a sibling ZIP in
// the inbox directory. Feed and asset must agree even when a caller supplies
// a previously read copy of the feed. No network requests are used.
func StageLocal(ctx context.Context, privateWorkDir, inbox string, feed Feed, asset Asset) error {
	return stageLocal(ctx, privateWorkDir, inbox, feed, asset, Feed.Verify)
}

func stageLocal(ctx context.Context, privateWorkDir, inbox string, feed Feed, asset Asset, authenticate func(Feed) error) error {
	if feed.Channel != SessionChannel {
		return errors.New("local desktop staging requires the stable session channel")
	}
	if err := authenticateAsset(feed, asset, authenticate); err != nil {
		return err
	}
	src, err := openStage(inbox)
	if err != nil {
		return err
	}
	defer src.Close()
	archive, err := openRegular(src, asset.Filename(feed.Version))
	if err != nil {
		return err
	}
	defer archive.Close()
	root, err := openEmptyStage(privateWorkDir)
	if err != nil {
		return err
	}
	defer root.Close()
	return stageArchive(ctx, root, archive, feed, asset)
}

func authenticateAsset(feed Feed, asset Asset, authenticate func(Feed) error) error {
	if err := authenticate(feed); err != nil {
		return err
	}
	signed, err := feed.Select(asset.Platform, asset.Arch, asset.Edition)
	if err != nil || signed != asset {
		return errors.New("desktop asset is absent from the signed feed")
	}
	return nil
}

func stageArchive(ctx context.Context, root *os.Root, reader io.Reader, feed Feed, asset Asset) error {
	if err := downloadArchive(ctx, root, reader, asset); err != nil {
		return err
	}
	a, err := root.Open(zipFile)
	if err != nil {
		return err
	}
	defer a.Close()
	layout, err := inspectBundle(a, feed.Version, asset)
	if err != nil {
		return err
	}
	if err := root.Mkdir(BundleDir, 0700); err != nil {
		return err
	}
	bundle, err := root.OpenRoot(BundleDir)
	if err != nil {
		return err
	}
	defer bundle.Close()
	if err := layout.extract(ctx, bundle); err != nil {
		return err
	}
	data, err := json.Marshal(feed)
	if err != nil {
		return err
	}
	return writeFile(root, feedFile, strings.NewReader(string(data)), 0600)
}

func openStage(name string) (*os.Root, error) {
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("desktop stage is not a regular directory")
	}
	return os.OpenRoot(name)
}

func openEmptyStage(name string) (*os.Root, error) {
	root, err := openStage(name)
	if err != nil {
		return nil, err
	}
	dir, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, err
	}
	_, listErr := dir.Readdirnames(1)
	dir.Close()
	if listErr != io.EOF {
		root.Close()
		return nil, errors.New("desktop staging directory must be empty")
	}
	return root, nil
}

func downloadArchive(ctx context.Context, root *os.Root, r io.Reader, asset Asset) error {
	f, err := root.OpenFile(zipFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer f.Close()
	digest := sha256.New()
	n, err := io.Copy(io.MultiWriter(f, digest), io.LimitReader(cancelReader{ctx, r}, asset.Size+1))
	if err != nil {
		return err
	}
	if n != asset.Size || fmt.Sprintf("%x", digest.Sum(nil)) != asset.SHA256 {
		return errors.New("desktop download size or SHA-256 did not match")
	}
	return f.Sync()
}

func readFeed(root *os.Root, name string, authenticate func(Feed) error) (Feed, error) {
	f, err := openRegular(root, name)
	if err != nil {
		return Feed{}, err
	}
	defer f.Close()
	feed, err := decodeFeed(f)
	if err != nil {
		return Feed{}, err
	}
	return feed, authenticate(feed)
}

// ReadSessionFeed reads authenticated session release metadata from an inbox.
func ReadSessionFeed(inbox string) (Feed, error) {
	return readSessionFeed(inbox, Feed.Verify)
}

func readSessionFeed(inbox string, authenticate func(Feed) error) (Feed, error) {
	root, err := openStage(inbox)
	if err != nil {
		return Feed{}, err
	}
	defer root.Close()
	return readFeed(root, SessionFeedFilename, func(feed Feed) error {
		if feed.Channel != SessionChannel {
			return errors.New("desktop inbox requires the stable session channel")
		}
		return authenticate(feed)
	})
}

// ReadStageFeed authenticates only the stage's small metadata file. VerifyStage
// is required before executing a staged bundle.
func ReadStageFeed(privateWorkDir string) (Feed, error) {
	root, err := openStage(privateWorkDir)
	if err != nil {
		return Feed{}, err
	}
	defer root.Close()
	return readFeed(root, feedFile, Feed.Verify)
}

// VerifyStage authenticates the feed and exact bytes of both the archive and
// extracted bundle. An empty current version permits rechecking an active
// bundle. A nonempty current version requires a strictly newer stage.
func VerifyStage(ctx context.Context, privateWorkDir, platform, arch, edition, current string) (Feed, error) {
	return verifyStage(ctx, privateWorkDir, platform, arch, edition, current, Feed.Verify)
}

func verifyStage(ctx context.Context, privateWorkDir, platform, arch, edition, current string, authenticate func(Feed) error) (Feed, error) {
	root, err := openStage(privateWorkDir)
	if err != nil {
		return Feed{}, err
	}
	defer root.Close()
	feed, err := readFeed(root, feedFile, authenticate)
	if err != nil {
		return Feed{}, err
	}
	if current != "" && !Newer(feed.Version, current) {
		return Feed{}, errors.New("desktop stage is not newer than current version")
	}
	asset, err := feed.Select(platform, arch, edition)
	if err != nil {
		return Feed{}, err
	}
	a, err := openRegular(root, zipFile)
	if err != nil {
		return Feed{}, err
	}
	defer a.Close()
	if err := verifyArchive(ctx, a, asset); err != nil {
		return Feed{}, err
	}
	layout, err := inspectBundle(a, feed.Version, asset)
	if err != nil {
		return Feed{}, err
	}
	info, err := root.Lstat(BundleDir)
	if err != nil {
		return Feed{}, err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return Feed{}, errors.New("desktop bundle is not a regular directory")
	}
	bundle, err := root.OpenRoot(BundleDir)
	if err != nil {
		return Feed{}, err
	}
	defer bundle.Close()
	if err := layout.verify(ctx, bundle); err != nil {
		return Feed{}, err
	}
	return feed, nil
}

func verifyArchive(ctx context.Context, a *os.File, asset Asset) error {
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(cancelReader{ctx, a}, asset.Size+1))
	if err != nil {
		return err
	}
	if n != asset.Size || fmt.Sprintf("%x", digest.Sum(nil)) != asset.SHA256 {
		return errors.New("staged archive SHA-256 or size did not match signed feed")
	}
	return nil
}

func openRegular(root *os.Root, name string) (*os.File, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("desktop update file is not regular")
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		f.Close()
		return nil, errors.New("desktop update file changed while opening")
	}
	return f, nil
}

func writeFile(root *os.Root, name string, src io.Reader, mode fs.FileMode) error {
	f, err := root.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(f, src)
	return errors.Join(copyErr, f.Close())
}

type bundleLayout map[string]*zip.File // nil entries denote directories

var (
	archiveComponent = regexp.MustCompile(`^[A-Za-z0-9_. -]{1,128}$`)
	windowsDevice    = regexp.MustCompile(`^(CON|PRN|AUX|NUL|COM[0-9]|LPT[0-9])$`)
)

func safeArchivePath(name string) bool {
	if !fs.ValidPath(name) || name == "." || len(name) > 240 {
		return false
	}
	for _, component := range strings.Split(name, "/") {
		device, _, _ := strings.Cut(component, ".")
		if !archiveComponent.MatchString(component) || strings.TrimSpace(component) != component ||
			strings.HasSuffix(component, ".") || windowsDevice.MatchString(strings.ToUpper(device)) {
			return false
		}
	}
	return true
}

func inspectBundle(file *os.File, version string, asset Asset) (bundleLayout, error) {
	zr, err := zip.NewReader(file, asset.Size)
	if err != nil || len(zr.File) == 0 || len(zr.File) > maxFiles {
		return nil, errors.New("invalid desktop archive")
	}
	layout := make(bundleLayout, len(zr.File))
	folded := make(map[string]string, len(zr.File))
	declared := make(map[string]bool, len(zr.File))
	add := func(name string, item *zip.File) bool {
		fold := strings.ToLower(name)
		if other, ok := folded[fold]; ok && other != name {
			return false
		}
		if prior, present := layout[name]; present && (prior != nil || item != nil) {
			return false
		}
		folded[fold] = name
		layout[name] = item
		return len(layout) <= maxFiles
	}
	var total uint64
	for _, item := range zr.File {
		name := strings.TrimSuffix(item.Name, "/")
		mode := item.Mode()
		if !safeArchivePath(name) || declared[name] ||
			(!mode.IsRegular() && !mode.IsDir()) || mode&(fs.ModeSetuid|fs.ModeSetgid|fs.ModeSticky) != 0 ||
			mode.IsDir() != strings.HasSuffix(item.Name, "/") ||
			(mode.IsDir() && item.UncompressedSize64 != 0) ||
			item.UncompressedSize64 > maxExpand-total {
			return nil, errors.New("desktop archive contains an unsafe file or exceeds size limits")
		}
		declared[name] = true
		total += item.UncompressedSize64
		if mode.IsDir() {
			item = nil
		}
		if !add(name, item) {
			return nil, errors.New("desktop archive contains a conflicting path")
		}
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if !add(parent, nil) {
				return nil, errors.New("desktop archive contains a conflicting directory")
			}
		}
	}
	if err := layout.checkManifest(version, asset); err != nil {
		return nil, err
	}
	return layout, nil
}

func (b bundleLayout) checkManifest(version string, asset Asset) error {
	suffix := ""
	if asset.Platform == "windows" {
		suffix = ".exe"
	}
	for _, name := range []string{"player-sync", "player-sync-ui", "resources/player-sync-monitor"} {
		f := b[name+suffix]
		if f == nil || f.UncompressedSize64 == 0 || (suffix == "" && f.Mode().Perm()&0100 == 0) {
			return errors.New("desktop archive is missing a runnable launcher, window or monitor")
		}
	}
	for _, name := range []string{"main.cjs", "policy.cjs", "package.json"} {
		if f := b["resources/app/"+name]; f == nil || f.UncompressedSize64 == 0 {
			return errors.New("desktop archive is missing its Electron app")
		}
	}
	manifest, err := b["resources/app/package.json"].Open()
	if err != nil {
		return err
	}
	defer manifest.Close()
	type manifestFields struct {
		Name     string `json:"name"`
		Version  string `json:"version"`
		Main     string `json:"main"`
		FullAuto bool   `json:"fullAuto"`
		Edition  string `json:"edition"`
		Protocol int    `json:"protocol"`
	}
	m, err := decodeBounded[manifestFields](manifest, maxFeed, false)
	if err != nil || m.Name != Product || m.Version != version || m.Main != "main.cjs" ||
		m.FullAuto != (asset.Edition == EditionFullAuto || asset.Edition == EditionSession) {
		return errors.New("desktop archive manifest does not match its release")
	}
	if asset.Edition == EditionSession {
		if m.Edition != EditionSession || m.Protocol != SessionProtocol {
			return errors.New("desktop archive uses an unsupported session edition or protocol")
		}
	} else if m.Edition != "" {
		return errors.New("desktop archive edition does not match its release")
	}
	return nil
}

func (b bundleLayout) extract(ctx context.Context, root *os.Root) error {
	for name, item := range b {
		if err := ctx.Err(); err != nil {
			return err
		}
		if item == nil {
			if err := root.MkdirAll(name, 0700); err != nil {
				return err
			}
			continue
		}
		if err := root.MkdirAll(path.Dir(name), 0700); err != nil {
			return err
		}
		if err := extractEntry(ctx, root, name, item); err != nil {
			return err
		}
	}
	return nil
}

func extractEntry(ctx context.Context, root *os.Root, name string, item *zip.File) error {
	src, err := item.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600|item.Mode().Perm()&0100)
	if err != nil {
		return err
	}
	want := int64(item.UncompressedSize64)
	n, copyErr := io.Copy(dst, io.LimitReader(cancelReader{ctx, src}, want+1))
	closeErr := dst.Close()
	if n != want {
		return errors.New("desktop archive member size did not match")
	}
	return errors.Join(copyErr, closeErr)
}

func (b bundleLayout) verify(ctx context.Context, root *os.Root) error {
	count := 0
	err := fs.WalkDir(root.FS(), ".", func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		count++
		signed, known := b[name]
		if !known || entry.IsDir() != (signed == nil) {
			return errors.New("staged bundle layout differs from the verified archive")
		}
		if signed != nil {
			return verifyEntry(ctx, root, name, signed)
		}
		return nil
	})
	if err == nil && count != len(b) {
		return errors.New("staged bundle has missing archive entries")
	}
	return err
}

func verifyEntry(ctx context.Context, root *os.Root, name string, signed *zip.File) error {
	actual, err := openRegular(root, name)
	if err != nil {
		return err
	}
	defer actual.Close()
	actualInfo, err := actual.Stat()
	if err != nil {
		return err
	}
	if runtime.GOOS == "linux" && actualInfo.Mode().Perm()&0111 != signed.Mode().Perm()&0100 {
		return errors.New("staged desktop file permissions differ from the verified archive")
	}
	want, err := signed.Open()
	if err != nil {
		return err
	}
	defer want.Close()
	wantHash, actualHash := sha256.New(), sha256.New()
	if _, err := io.Copy(wantHash, cancelReader{ctx, want}); err != nil {
		return err
	}
	n, err := io.Copy(actualHash, io.LimitReader(cancelReader{ctx, actual}, int64(signed.UncompressedSize64)+1))
	if err != nil {
		return err
	}
	if n != int64(signed.UncompressedSize64) || string(wantHash.Sum(nil)) != string(actualHash.Sum(nil)) {
		return errors.New("staged desktop file differs from the verified archive")
	}
	return nil
}
