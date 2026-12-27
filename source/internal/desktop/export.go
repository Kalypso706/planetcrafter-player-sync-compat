package desktop

import (
	"archive/zip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"planetcrafter-player-sync/internal/registry"
)

const (
	exportFolder = "Downloads/PlanetCrafterPlayerSync"
	archiveLimit = 64 << 20
)

type exportForm struct {
	ID      string `json:"id"`
	Version string `json:"version"`
	Format  string `json:"format"`
}

func (a *App) exportAddon(w http.ResponseWriter, r *http.Request) {
	var form exportForm
	if !readJSON(w, r, &form) {
		return
	}
	f7Export := form.Format == "modconfmenu"
	if !safeAddonID.MatchString(form.ID) ||
		(form.Format != "vortex" && form.Format != "thunderstore" && !f7Export) ||
		(f7Export && form.ID != bridgeID) {
		writeError(w, 400, errors.New("select an add-on and a manager package"))
		return
	}
	a.mu.Lock()
	c := a.config.settings
	a.mu.Unlock()
	if f7Export {
		if err := a.checkF7Export(c); err != nil {
			a.flag("ModConfMenu exports blocked", "warn", err.Error())
			writeError(w, 409, err)
			return
		}
	}
	key, err := publicKey(c.PublicKey)
	if err != nil {
		writeError(w, 400, errors.New("configure the registry’s verification key before exporting add-ons"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 25*time.Second)
	defer cancel()
	listings, err := a.fetchAddons(ctx, c.Server)
	if err != nil {
		writeError(w, 502, err)
		return
	}
	var addon registry.Addon
	for _, item := range listings {
		if item.Addon.ID == form.ID && item.Addon.Version == form.Version && item.Status == "active" {
			addon = item.Addon
			break
		}
	}
	if addon.ID == "" {
		writeError(w, 404, errors.New("the selected registry release is no longer active"))
		return
	}
	if err := registry.Verify(addon, key); err != nil {
		a.flag("Add-on exports failed", "warn", "Registry signature verification failed during export")
		writeError(w, 409, err)
		return
	}
	href, digest := addon.VortexURL, addon.VortexSHA256
	if form.Format == "thunderstore" {
		href, digest = addon.ThunderstoreURL, addon.ThunderstoreSHA256
	}
	content, err := openArchive(ctx, href)
	if err != nil {
		a.flag("Add-on exports failed", "warn", "Could not retrieve the signed add-on archive")
		writeError(w, 502, err)
		return
	}
	defer content.Close()
	dir, err := downloadsDir()
	if err != nil {
		writeError(w, 500, err)
		return
	}
	defer dir.Close()
	prefix := strings.Join([]string{addon.ID, addon.Version, form.Format}, "-")
	var check func(*zip.Reader) error
	if f7Export {
		check = func(archive *zip.Reader) error {
			if addon.Plugin != bridgeDLL || addon.PluginGUID != bridgeGUID {
				return errors.New("registry release does not identify the Player Sync mod")
			}
			if err := checkF7Archive(archive, addon.PluginSHA256); err != nil {
				return err
			}
			return a.checkF7Export(c)
		}
	}
	saved, err := writeCheckedArchive(dir, prefix, digest, content, check)
	if err != nil {
		a.flag("Add-on exports failed", "warn", err.Error())
		writeError(w, 409, err)
		return
	}
	a.flag("Verified add-on archives exported", "info", "Exported "+prefix+" for import in a mod manager.")
	if f7Export {
		a.flag("Verified ModConfMenu archives exported", "info", "Exported the verified single-DLL Player Sync ZIP for ModConfMenu.")
	}
	writeJSON(w, 200, result{OK: true, Path: saved})
}

func (a *App) checkF7Export(expected settings) error {
	a.operations.Lock()
	defer a.operations.Unlock()
	a.mu.Lock()
	c := a.config
	a.mu.Unlock()
	if c.settings != expected || c.Root == "" {
		return errors.New("select the Player Sync installation to review its ModConfMenu ownership first")
	}
	_, revision, err := readSettingsFile(filepath.Join(a.dir, "settings.json"))
	if err != nil || revision != a.diskRevision {
		return errors.New("saved settings changed. Reopen Player Sync to verify ModConfMenu ownership.")
	}
	root, err := os.OpenRoot(c.Root)
	if err != nil {
		return err
	}
	defer root.Close()
	v := inspectF7(root, c.F7Owners[c.Root][bridgeID], false)
	if v.F7Export {
		return nil
	}
	if v.F7Problem != "" {
		return errors.New(v.F7Problem)
	}
	return errors.New("confirm ModConfMenu ownership of the existing Player Sync DLL before exporting an update")
}

func checkF7Archive(archive *zip.Reader, pluginHash string) error {
	if len(archive.File) != 1 {
		return errors.New("ModConfMenu needs an archive with one root-level PlayerSyncPlugin.dll")
	}
	entry := archive.File[0]
	if entry.Name != bridgeDLL || !entry.Mode().IsRegular() || entry.UncompressedSize64 > addonDLLLimit {
		return errors.New("ModConfMenu needs an ordinary root-level PlayerSyncPlugin.dll")
	}
	body, err := entry.Open()
	if err != nil {
		return err
	}
	defer body.Close()
	hash := sha256.New()
	size, err := io.Copy(hash, io.LimitReader(body, addonDLLLimit+1))
	if err != nil || size <= 0 || size > addonDLLLimit || uint64(size) != entry.UncompressedSize64 ||
		hex.EncodeToString(hash.Sum(nil)) != pluginHash {
		return errors.New("the DLL inside the ModConfMenu ZIP does not match its signed registry SHA-256")
	}
	return nil
}

func openArchive(ctx context.Context, href string) (io.ReadCloser, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, href, nil)
	if err != nil {
		return nil, err
	}
	if req.URL.Scheme != "https" || req.URL.Host != "github.com" || req.URL.User != nil {
		return nil, errors.New("unsupported add-on asset origin")
	}
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			host := req.URL.Host
			if len(via) > 3 || req.URL.Scheme != "https" || req.URL.User != nil ||
				(host != "github.com" && host != "release-assets.githubusercontent.com" && host != "objects.githubusercontent.com") {
				return errors.New("unsupported release asset redirect")
			}
			// Redirect URLs may contain expiring asset access parameters.
			req.Header.Del("Referer")
			return nil
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		// Keep release CDN query parameters out of local logs.
		return nil, errors.New("could not download the GitHub release asset")
	}
	if resp.StatusCode != http.StatusOK || resp.ContentLength > archiveLimit {
		resp.Body.Close()
		return nil, fmt.Errorf("unsupported export response (HTTP %d)", resp.StatusCode)
	}
	return resp.Body, nil
}

func downloadsDir() (*os.Root, error) {
	path, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	home, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	defer home.Close()
	if err := verifyDirectory(home, "Downloads", true); err != nil {
		return nil, err
	}
	if err := verifyDirectory(home, exportFolder, true); err != nil {
		return nil, err
	}
	return home.OpenRoot(exportFolder)
}

func createUnique(dir *os.Root, prefix, suffix string) (*os.File, error) {
	nonce := make([]byte, 12)
	if _, err := rand.Read(nonce); err != nil {
		return nil, err
	}
	name := prefix + hex.EncodeToString(nonce) + suffix
	return dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
}

func writeArchive(dir *os.Root, prefix, digest string, body io.Reader) (string, error) {
	return writeCheckedArchive(dir, prefix, digest, body, nil)
}

func writeCheckedArchive(dir *os.Root, prefix, digest string, body io.Reader, check func(*zip.Reader) error) (string, error) {
	if !filepath.IsLocal(prefix) || filepath.Base(prefix) != prefix {
		return "", errors.New("invalid add-on package name")
	}
	file, err := createUnique(dir, ".download-", ".part")
	if err != nil {
		return "", err
	}
	tmp := filepath.Base(file.Name())
	defer dir.Remove(tmp)
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(io.MultiWriter(file, hash), io.LimitReader(body, archiveLimit+1))
	if err != nil || n == 0 || n > archiveLimit {
		return "", errors.New("could not finish downloading within the package size limit")
	}
	if hex.EncodeToString(hash.Sum(nil)) != digest {
		return "", errors.New("downloaded archive does not match the signed SHA-256")
	}
	archive, err := zip.NewReader(file, n)
	if err != nil || len(archive.File) == 0 {
		return "", errors.New("the verified release asset is not a readable ZIP")
	}
	if check != nil {
		if err := check(archive); err != nil {
			return "", err
		}
	}
	suffix := strings.TrimSuffix(strings.TrimPrefix(tmp, ".download-"), ".part")
	final := prefix + "-" + suffix + ".zip"
	if err := file.Sync(); err != nil {
		return "", err
	}
	if err := file.Close(); err != nil {
		return "", err
	}
	if err := dir.Rename(tmp, final); err != nil {
		return "", err
	}
	return filepath.Join(dir.Name(), final), nil
}
