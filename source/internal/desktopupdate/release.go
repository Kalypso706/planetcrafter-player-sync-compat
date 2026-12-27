package desktopupdate

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
)

// BuildFeed reads the four portable ZIPs produced by the desktop packager.
// Signing remains a separate operation so packaging does not need a key.
func BuildFeed(version, directory string) (Feed, error) {
	return buildFeed(version, directory, "stable", []string{EditionStandard, EditionFullAuto})
}

// BuildSessionFeed checks the session ZIPs generated for Windows and Linux.
// The result only becomes installable after signing with the session release key.
func BuildSessionFeed(version, directory string) (Feed, error) {
	return buildFeed(version, directory, SessionChannel, []string{EditionSession})
}

func buildFeed(version, directory, channel string, editions []string) (Feed, error) {
	if !IsVersion(version) {
		return Feed{}, errors.New("desktop feed requires a numeric version")
	}
	root, err := os.OpenRoot(directory)
	if err != nil {
		return Feed{}, err
	}
	defer root.Close()
	feed := Feed{Product: Product, Channel: channel, Version: version}
	for _, platform := range []string{"linux", "windows"} {
		for _, edition := range editions {
			asset := Asset{Platform: platform, Arch: "amd64", Edition: edition}
			asset, err := readReleaseAsset(root, version, asset)
			if err != nil {
				return Feed{}, fmt.Errorf("%s %s desktop asset: %w", platform, edition, err)
			}
			feed.Assets = append(feed.Assets, asset)
		}
	}
	return feed, nil
}

func readReleaseAsset(root *os.Root, version string, asset Asset) (Asset, error) {
	f, err := openRegular(root, asset.Filename(version))
	if err != nil {
		return Asset{}, err
	}
	defer f.Close()
	digest := sha256.New()
	n, err := io.Copy(digest, io.LimitReader(f, maxArchive+1))
	if err != nil {
		return Asset{}, err
	}
	if n == 0 || n > maxArchive {
		return Asset{}, errors.New("desktop release archive exceeds size limits")
	}
	asset.Size = n
	asset.SHA256 = fmt.Sprintf("%x", digest.Sum(nil))
	if _, err := inspectBundle(f, version, asset); err != nil {
		return Asset{}, err
	}
	return asset, nil
}
