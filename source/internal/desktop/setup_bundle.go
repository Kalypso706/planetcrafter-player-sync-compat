package desktop

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
)

const setupBundleStamp = "planetcrafter-player-sync-full-auto:"

type setupBundleArchive struct {
	Data   string
	SHA256 string
}

type setupBundleSource struct {
	Version  string
	DLLSHA   string
	Stamp    string
	Archives map[string]setupBundleArchive
}

type setupBundle struct {
	Version  string
	DLLSHA   string
	DLL      []byte
	Archives map[string][]byte
}

func bundledSetupAvailable() bool {
	return compiledBridge.Version != "" && compiledBridge.Stamp == setupBundleStamp+compiledBridge.Version
}

var checkCompiledBridge = sync.OnceValues(func() (setupBundle, error) {
	return verifyBundledBridge(compiledBridge)
})

func verifiedBundledBridge() (setupBundle, error) {
	bundle, err := checkCompiledBridge()
	if err != nil {
		return setupBundle{}, err
	}
	// Each caller owns its data. A caller cannot change the verified cache.
	bundle.DLL = append([]byte(nil), bundle.DLL...)
	archives := make(map[string][]byte, len(bundle.Archives))
	for manager, data := range bundle.Archives {
		archives[manager] = append([]byte(nil), data...)
	}
	bundle.Archives = archives
	return bundle, nil
}

func verifyBundledBridge(source setupBundleSource) (setupBundle, error) {
	if source.Version == "" || source.Stamp != setupBundleStamp+source.Version {
		return setupBundle{}, errors.New("this desktop edition has no bundled Player Sync bridge")
	}

	bundle := setupBundle{Version: source.Version, DLLSHA: source.DLLSHA, Archives: make(map[string][]byte, 3)}
	for _, manager := range []string{"vortex", "thunderstore", "modconfmenu"} {
		part := source.Archives[manager]
		dll, err := verifySetupArchive(manager, source.Version, source.DLLSHA, part)
		if err != nil {
			return setupBundle{}, fmt.Errorf("bundled %s archive: %w", manager, err)
		}
		if manager == "vortex" {
			bundle.DLL = dll
		}
		bundle.Archives[manager] = []byte(part.Data)
	}
	return bundle, nil
}

func verifySetupArchive(manager, version, dllSHA string, part setupBundleArchive) ([]byte, error) {
	if len(part.Data) == 0 || len(part.Data) > archiveLimit {
		return nil, errors.New("missing or oversized archive")
	}
	digest := sha256.Sum256([]byte(part.Data))
	if hex.EncodeToString(digest[:]) != part.SHA256 {
		return nil, errors.New("archive SHA-256 differs from the compiled digest")
	}
	archive, err := zip.NewReader(strings.NewReader(part.Data), int64(len(part.Data)))
	if err != nil {
		return nil, errors.New("archive could not be opened")
	}

	member := bridgeDLL
	if manager == "thunderstore" {
		member = "plugins/" + bridgeDLL
		if len(archive.File) != 4 {
			return nil, errors.New("archive must contain a manifest, README, icon, and plugin")
		}
		for _, name := range []string{"README.md", "icon.png"} {
			if _, err := readSetupArchiveEntry(archive, name, 1<<20); err != nil {
				return nil, err
			}
		}
		meta, err := readSetupArchiveEntry(archive, "manifest.json", 64<<10)
		if err != nil {
			return nil, err
		}
		var manifest struct {
			Name    string `json:"name"`
			Version string `json:"version_number"`
		}
		if json.Unmarshal(meta, &manifest) != nil || manifest.Name != "PlanetCrafterPlayerSync" || manifest.Version != version {
			return nil, errors.New("package manifest identity differs from the bundled bridge")
		}
	} else if len(archive.File) != 1 {
		return nil, errors.New("archive must contain one root-level PlayerSyncPlugin.dll")
	}
	dll, err := readSetupArchiveEntry(archive, member, addonDLLLimit)
	if err != nil {
		return nil, err
	}
	dllDigest := sha256.Sum256(dll)
	if hex.EncodeToString(dllDigest[:]) != dllSHA {
		return nil, errors.New("plugin SHA-256 differs from the compiled digest")
	}
	return dll, nil
}

func readSetupArchiveEntry(archive *zip.Reader, name string, limit int64) ([]byte, error) {
	var match *zip.File
	for _, entry := range archive.File {
		if entry.Name == name {
			if match != nil {
				return nil, fmt.Errorf("%s appears more than once", name)
			}
			match = entry
		}
	}
	if match == nil || !match.Mode().IsRegular() || match.UncompressedSize64 > uint64(limit) {
		return nil, fmt.Errorf("%s is missing or invalid", name)
	}
	body, err := match.Open()
	if err != nil {
		return nil, err
	}
	defer body.Close()
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(data) == 0 || int64(len(data)) > limit || uint64(len(data)) != match.UncompressedSize64 {
		return nil, fmt.Errorf("%s could not be read within the size limit", name)
	}
	return data, nil
}
