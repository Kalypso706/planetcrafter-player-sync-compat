package desktop

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path"
	"sort"
	"strings"
)

const localReceiptDirectory = "local-mod-installs"
const localReceiptLimit = 256 << 10

var errLocalArchiveChanged = errors.New("the installed files differ from the Player Sync receipt. Review the files in the mod folder before removal")

type localArchiveReceipt struct {
	Root      string            `json:"root"`
	ID        string            `json:"id"`
	SourceRef string            `json:"source_ref"`
	SHA256    string            `json:"sha256"`
	Files     map[string]string `json:"files"`
}

func localArchiveDestination(id string) string {
	return "plugins/PlayerSync-Local-" + id
}

func localReceiptName(root, id string) string {
	return setupDigest([]byte(root+"\x00"+id)) + ".json"
}

func validLocalInstallID(id string) bool {
	if id == "" || modpackID(id+".dll") != id {
		return false
	}
	switch id {
	case modpackID(bridgeDLL), "bepinex", "bepinex.preloader", "doorstop", "winhttp", "modconfmenu", "modconfmenu.addon":
		return false
	}
	return true
}

func localInstallDirectory(root *os.Root, name string, create bool) error {
	if err := verifyDirectory(root, name, create); err != nil {
		return err
	}
	info, err := root.Lstat(name)
	if err != nil {
		return err
	}
	if bridgeReparse(info) || !info.IsDir() {
		return errors.New("the local mod folder must be an ordinary directory")
	}
	return nil
}

func openLocalInstallRoot(dir string) (*os.Root, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() || bridgeReparse(info) {
		return nil, errors.New("the local mod folder must be an ordinary directory")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	opened, err := root.Stat(".")
	if err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, errors.New("the local mod folder changed during review")
	}
	return root, nil
}

func openLocalReceiptDirectory(appDir string, create bool) (*os.Root, error) {
	app, err := openLocalInstallRoot(appDir)
	if err != nil {
		return nil, err
	}
	defer app.Close()
	if err := localInstallDirectory(app, localReceiptDirectory, create); err != nil {
		return nil, err
	}
	return app.OpenRoot(localReceiptDirectory)
}

func localArchiveReceiptMatches(appDir, root, sourceURL, id, digest string) bool {
	dir, err := openLocalReceiptDirectory(appDir, false)
	if err != nil {
		return false
	}
	defer dir.Close()
	_, err = readLocalReceipt(dir, root, sourceURL, id, digest)
	return err == nil
}

func readLocalReceipt(dir *os.Root, root, sourceURL, id, digest string) (localArchiveReceipt, error) {
	receipt := localArchiveReceipt{}
	data, found, err := readF7File(dir, localReceiptName(root, id), localReceiptLimit)
	if err != nil || !found || json.Unmarshal(data, &receipt) != nil || !validLocalInstallID(id) ||
		receipt.Root != root || receipt.ID != id || receipt.SourceRef != sourceURL ||
		receipt.SHA256 != digest || !modpackSHA256Pattern.MatchString(digest) || !validLocalReceiptFiles(receipt) {
		return localArchiveReceipt{}, errors.New("this mod has no matching Player Sync installation receipt. Use the manager that installed it")
	}
	return receipt, nil
}

func validLocalReceiptFiles(receipt localArchiveReceipt) bool {
	if len(receipt.Files) > maxLocalZIPEntries {
		return false
	}
	dllCount := 0
	for name, digest := range receipt.Files {
		if !validLocalArchivePath(name) || !modpackSHA256Pattern.MatchString(digest) {
			return false
		}
		if strings.HasSuffix(strings.ToLower(name), ".dll") {
			if modpackID(path.Base(name)) != receipt.ID || digest != receipt.SHA256 {
				return false
			}
			dllCount++
		}
	}
	return dllCount == 1
}

func installLocalArchive(appDir, root, sourceURL string, archive *localArchive) (result error) {
	_, source, err := canonicalPackSource(sourceURL)
	if err != nil || source != sourceURL || archive == nil || !validLocalInstallID(archive.ID) {
		return errors.New("the source or plugin is unavailable for a local installation")
	}
	hashes := make(map[string]string, len(archive.Files))
	for name, data := range archive.Files {
		hashes[name] = setupDigest(data)
	}
	receipt := localArchiveReceipt{Root: root, ID: archive.ID, SourceRef: source, SHA256: archive.SHA256, Files: hashes}
	if !validLocalReceiptFiles(receipt) {
		return errors.New("the archive files do not match the reviewed plugin DLL")
	}

	deploy, err := openLocalInstallRoot(root)
	if err != nil {
		return errors.New("the selected BepInEx installation could not be opened")
	}
	defer deploy.Close()
	if err := localInstallDirectory(deploy, "plugins", false); err != nil {
		return errors.New("the selected plugins directory is unavailable")
	}
	receipts, err := openLocalReceiptDirectory(appDir, true)
	if err != nil {
		return errors.New("the private local mod receipt directory is unavailable")
	}
	defer receipts.Close()
	if err := writeLocalReceipt(receipts, receipt); err != nil {
		return err
	}
	defer func() {
		if result != nil {
			if err := receipts.Remove(localReceiptName(root, archive.ID)); err != nil {
				result = errors.Join(result, errors.New("the unfinished installation receipt could not be cleared"))
			}
		}
	}()

	staged := ".playersync-stage-" + rand.Text()
	if err := deploy.Mkdir(staged, 0700); err != nil {
		return errors.New("the local mod could not be staged")
	}
	defer func() {
		if err := deploy.RemoveAll(staged); err != nil {
			result = errors.Join(result, errors.New("the unfinished local mod could not be cleared"))
		}
	}()
	for name, bytes := range archive.Files {
		file := path.Join(staged, name)
		if err := deploy.MkdirAll(path.Dir(file), 0700); err != nil {
			return errors.New("a staged mod folder could not be created")
		}
		if err := writeLocalArchiveFile(deploy, file, bytes); err != nil {
			return errors.New("the local mod could not be staged")
		}
	}

	inventory, err := scanModpackWithLinks(root, map[string]bool{archive.ID: true}, false)
	if err != nil || inventory.incomplete {
		return errors.New("the deployed mods must be readable before adding a local copy")
	}
	if inventory.files[archive.ID].copies != 0 {
		return errors.New("a copy of this plugin already exists. Use its owner to update or remove it")
	}
	if err := localInstallDirectory(deploy, "plugins", false); err != nil {
		return errors.New("the selected plugins directory changed during review")
	}
	packageDir := localArchiveDestination(archive.ID)
	if err := deploy.Mkdir(packageDir, 0700); err != nil {
		return errors.New("a folder already exists at the local mod location or the directory is not writable")
	}
	// Reserve the parent exclusively, then make the staged files visible to BepInEx together.
	if err := deploy.Rename(staged, path.Join(packageDir, "files")); err != nil {
		if err := deploy.Remove(packageDir); err != nil {
			return errors.New("installation failed and the reserved local mod folder could not be cleared")
		}
		return errors.New("the staged mod could not be activated")
	}
	return nil
}

func writeLocalReceipt(dir *os.Root, receipt localArchiveReceipt) error {
	data, err := json.Marshal(receipt)
	if err != nil || len(data) > localReceiptLimit {
		return errors.New("the installation receipt exceeds its storage limit")
	}
	name := localReceiptName(receipt.Root, receipt.ID)
	if err := writeLocalArchiveFile(dir, name, data); err != nil {
		if errors.Is(err, os.ErrExist) {
			return errors.New("this installation already has a local receipt. Remove the installed copy first")
		}
		return errors.New("the installation receipt could not be written")
	}
	return nil
}

func writeLocalArchiveFile(dir *os.Root, name string, data []byte) error {
	file, err := dir.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if _, err = file.Write(data); err == nil {
		err = file.Sync()
	}
	if err := errors.Join(err, file.Close()); err != nil {
		return errors.Join(err, dir.Remove(name))
	}
	return nil
}

func removeLocalArchive(appDir, root, sourceURL, id, digest string) error {
	receipts, err := openLocalReceiptDirectory(appDir, false)
	if err != nil {
		return errors.New("use the manager that installed this mod. Player Sync has no matching local install receipt")
	}
	defer receipts.Close()
	receipt, err := readLocalReceipt(receipts, root, sourceURL, id, digest)
	if err != nil {
		return err
	}
	deploy, err := openLocalInstallRoot(root)
	if err != nil {
		return errors.New("the selected BepInEx installation could not be opened")
	}
	defer deploy.Close()
	if err := localInstallDirectory(deploy, "plugins", false); err != nil {
		return errors.New("the selected plugins directory is unavailable")
	}
	dir := localArchiveDestination(id)
	if _, err := deploy.Lstat(dir); errors.Is(err, os.ErrNotExist) {
		return clearLocalReceipt(receipts, receipt)
	}
	if _, err := inspectLocalArchiveFiles(deploy, dir, receipt); err != nil {
		return err
	}
	// Move the owned directory outside plugins before cleanup. If it changes
	// during the move, leave it intact and restore the deployed directory.
	staged := ".playersync-remove-" + rand.Text()
	if err := deploy.Mkdir(staged, 0700); err != nil {
		return errors.New("the mod could not be prepared for removal")
	}
	defer deploy.Remove(staged)
	detached := path.Join(staged, "package")
	if err := deploy.Rename(dir, detached); err != nil {
		return errors.New("the local mod could not be detached")
	}
	files, err := inspectLocalArchiveFiles(deploy, detached, receipt)
	if err != nil {
		if _, exists := deploy.Lstat(dir); errors.Is(exists, os.ErrNotExist) {
			if deploy.Rename(detached, dir) == nil {
				return err
			}
		}
		return errors.New("the mod changed during removal and its files remain in the Player Sync removal folder in BepInEx")
	}
	// Delete the verified paths only, leaving any concurrently added data intact.
	for i := len(files) - 1; i >= 0; i-- {
		if err := deploy.Remove(files[i]); err != nil {
			return errors.New("the mod is detached but its remaining files could not be cleared from the Player Sync removal folder")
		}
	}
	return clearLocalReceipt(receipts, receipt)
}

func clearLocalReceipt(receipts *os.Root, receipt localArchiveReceipt) error {
	if err := receipts.Remove(localReceiptName(receipt.Root, receipt.ID)); err != nil {
		return errors.New("the local mod is absent but its installation receipt could not be cleared")
	}
	return nil
}

func inspectLocalArchiveFiles(root *os.Root, base string, receipt localArchiveReceipt) ([]string, error) {
	return inspectLocalArchiveFilesWith(root, base, receipt, nil)
}

// A read-only session inspection can disregard a specific generated file.
// Mutations always use inspectLocalArchiveFiles and require the exact tree.
func inspectLocalArchiveFilesWith(root *os.Root, base string, receipt localArchiveReceipt, ignore func(string, fs.FileInfo) bool) ([]string, error) {
	payload := path.Join(base, "files")
	allowedDirs := map[string]bool{base: true, payload: true}
	for name := range receipt.Files {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			allowedDirs[path.Join(payload, parent)] = true
		}
	}
	var paths []string
	var checked int
	var bytes int64
	err := fs.WalkDir(root.FS(), base, func(name string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return errLocalArchiveChanged
		}
		info, err := root.Lstat(name)
		if err != nil || bridgeReparse(info) {
			return errLocalArchiveChanged
		}
		if info.IsDir() && allowedDirs[name] {
			paths = append(paths, name)
			return nil
		}
		expected, found := receipt.Files[strings.TrimPrefix(name, payload+"/")]
		if !found || !strings.HasPrefix(name, payload+"/") || !info.Mode().IsRegular() {
			if !found && info.Mode().IsRegular() && ignore != nil && ignore(name, info) {
				return nil
			}
			return errLocalArchiveChanged
		}
		bytes += info.Size()
		if bytes > maxLocalZIPExpanded {
			return errLocalArchiveChanged
		}
		digest, err := verifiedLocalArchiveFile(root, name, info)
		if err != nil || digest != expected {
			return errLocalArchiveChanged
		}
		checked++
		paths = append(paths, name)
		return nil
	})
	if err != nil || checked != len(receipt.Files) {
		return nil, errLocalArchiveChanged
	}
	sort.Strings(paths)
	return paths, nil
}

func verifiedLocalArchiveFile(root *os.Root, name string, info fs.FileInfo) (string, error) {
	file, err := setupOpenDLL(root, name, info)
	if err != nil {
		return "", err
	}
	defer file.Close()
	if linked, err := bridgeHardLink(file, info); err != nil || linked {
		return "", errLocalArchiveChanged
	}
	hash := sha256.New()
	count, err := io.Copy(hash, io.LimitReader(file, info.Size()+1))
	if err != nil || count != info.Size() {
		return "", errLocalArchiveChanged
	}
	current, err := root.Lstat(name)
	if err != nil || bridgeReparse(current) || !os.SameFile(current, info) ||
		current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
		return "", errLocalArchiveChanged
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}
