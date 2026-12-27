package desktop

import (
	"archive/zip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

type syncRequest struct {
	Root, Revision, ID, Action, Folder, Review string
}
type syncChange struct {
	ID, Path, Old, Hash string
}
type syncPreview struct {
	Direct                         bool
	Changes                        []syncChange
	Bundle, Review, Folder, Backup string
}

func syncDigest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func syncPlan(root string, items []packItem) (syncPreview, error) {
	p := syncPreview{Changes: []syncChange{}}
	inv, err := scanModpack(root, nil)
	if err != nil {
		return p, err
	}
	if len(inv.warnings) > 0 {
		return p, errors.New(strings.Join(inv.warnings, " "))
	}
	var keys []string
	for _, it := range items {
		if !packItemRequiresTransfer(it) {
			continue
		}
		if it.SHA256 == "" || modpackID(it.ID+".dll") != it.ID || !modpackSHA256Pattern.MatchString(it.SHA256) {
			return p, fmt.Errorf("Select an exact build for %s first", it.ID)
		}
		keys = append(keys, it.ID+":"+it.SHA256)
		old := inv.files[it.ID]
		if old.digest == it.SHA256 {
			continue
		}
		path := old.path
		if path == "" {
			path = "plugins/PlayerSync-Guest/" + it.ID + ".dll"
		}
		p.Changes = append(p.Changes, syncChange{it.ID, path, old.digest, it.SHA256})
	}
	if len(keys) == 0 {
		return p, errors.New("This profile has no required builds")
	}
	p.Bundle = "PlayerSync-" + syncDigest([]byte(strings.Join(keys, "\n")))[:24] + ".zip"
	raw, _ := json.Marshal(p.Changes)
	p.Review = syncDigest(raw)
	return p, nil
}

func syncReadDeployment(src *os.Root, links *vortexLinkInventory, old modpackLocal, hash string) ([]byte, error) {
	if old.digest != hash || !old.verifiedRead() {
		return nil, errors.New("deployment changed during review")
	}
	info, err := src.Lstat(old.path)
	if err != nil {
		return nil, err
	}
	if vortexFileSymlink(info) {
		var data []byte
		_, err = links.read(old.path, addonDLLLimit, func(r io.Reader, size int64) error {
			var e error
			data, e = syncRead(r, hash)
			if e != nil {
				return e
			}
			if int64(len(data)) != size {
				return errVortexLink
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		return data, nil
	}
	in, err := setupOpenDLL(src, old.path, info)
	if err != nil {
		return nil, err
	}
	defer in.Close()
	return syncRead(in, hash)
}

func syncRead(r io.Reader, hash string) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, addonDLLLimit+1))
	if err != nil || len(b) > addonDLLLimit || syncDigest(b) != hash || !managedLocalDLL(b) {
		return nil, errors.New("expected an exact, managed plugin DLL matching the profile")
	}
	return b, nil
}

func syncWrite(dir *os.Root, name string, b []byte) error {
	f, err := dir.OpenFile(name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	return errors.Join(err, f.Close())
}

// Only active, required DLLs are exported. Never copy configs, save data or neighboring files.
func syncExport(root string, items []packItem, dir *os.Root, name string) error {
	inv, err := scanModpack(root, nil)
	if err != nil {
		return err
	}
	src, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer src.Close()
	if _, err = dir.Lstat(name); err == nil {
		return errors.New("This bundle already exists. Reuse it or move it before exporting again")
	}
	f, err := createUnique(dir, ".playersync-", ".partial")
	if err != nil {
		return err
	}
	tmp := filepath.Base(f.Name())
	defer dir.Remove(tmp)
	defer f.Close()
	z := zip.NewWriter(f)
	links := currentVortexLinks(src)
	defer links.close()
	for _, it := range items {
		if !packItemRequiresTransfer(it) {
			continue
		}
		old := inv.files[it.ID]
		if old.digest != it.SHA256 {
			return fmt.Errorf("Host inventory changed for %s", it.ID)
		}
		b, err := syncReadDeployment(src, links, old, it.SHA256)
		if err != nil {
			return fmt.Errorf("%s: %w", it.ID, err)
		}
		w, err := z.CreateHeader(&zip.FileHeader{Name: it.ID + ".dll", Method: zip.Store})
		if err != nil {
			return err
		}
		if _, err = w.Write(b); err != nil {
			return err
		}
	}
	if err = z.Close(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	return dir.Rename(tmp, name)
}

func syncLoad(dir *os.Root, p syncPreview) (map[string][]byte, error) {
	info, err := dir.Lstat(p.Bundle)
	if err != nil || !info.Mode().IsRegular() || bridgeReparse(info) || info.Size() > 260<<20 {
		return nil, fmt.Errorf("Place %s in %s and try again", p.Bundle, dir.Name())
	}
	f, err := dir.Open(p.Bundle)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	z, err := zip.NewReader(f, info.Size())
	if err != nil || len(z.File) > 256 {
		return nil, errors.New("Invalid host bundle")
	}
	files := map[string]*zip.File{}
	for _, x := range z.File {
		if files[x.Name] != nil || !x.Mode().IsRegular() || modpackID(x.Name) == "" || x.Name != modpackID(x.Name)+".dll" {
			return nil, errors.New("Unexpected or duplicate bundle entry")
		}
		files[x.Name] = x
	}
	// ZIP entry names are lookup keys only. No archive path ever becomes a destination.
	data := map[string][]byte{}
	var total uint64
	for _, c := range p.Changes {
		x := files[c.ID+".dll"]
		if x == nil || x.UncompressedSize64 > addonDLLLimit {
			return nil, fmt.Errorf("Missing or oversized %s", c.ID)
		}
		total += x.UncompressedSize64
		if total > 256<<20 {
			return nil, errors.New("Bundle expands beyond the install limit")
		}
		in, err := x.Open()
		if err != nil {
			return nil, err
		}
		b, err := syncRead(in, c.Hash)
		in.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", c.ID, err)
		}
		data[c.ID] = b
	}
	return data, nil
}

func syncCheckPath(root *os.Root, c syncChange) error {
	for d := filepath.Dir(c.Path); d != "."; d = filepath.Dir(d) {
		st, err := root.Lstat(d)
		if err != nil || !st.IsDir() || bridgeReparse(st) {
			return fmt.Errorf("Check the plugin directory for %s", c.ID)
		}
	}
	info, err := root.Lstat(c.Path)
	if c.Old == "" && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil || c.Old == "" || !info.Mode().IsRegular() || bridgeReparse(info) {
		return fmt.Errorf("Deployment changed or linked file for %s. Use the mod manager", c.ID)
	}
	hash, err := modpackFileDigest(root, c.Path, info)
	if err != nil || hash != c.Old {
		return fmt.Errorf("File changed for %s. Review again", c.ID)
	}
	return nil
}

func syncInstall(base string, p *syncPreview, data map[string][]byte, verify func() error) (err error) {
	root, err := os.OpenRoot(base)
	if err != nil {
		return err
	}
	defer root.Close()
	var nonce [12]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return err
	}
	journal := fmt.Sprintf("PlayerSync-backup-%x", nonce)
	if err = root.Mkdir(journal, 0700); err != nil {
		return err
	}
	p.Backup = filepath.Join(base, journal)
	log, _ := json.MarshalIndent(p.Changes, "", "  ")
	if err = syncWrite(root, journal+"/changes.json", log); err != nil {
		return err
	}
	for _, c := range p.Changes {
		if c.Old == "" {
			if err = verifyDirectory(root, "plugins/PlayerSync-Guest", true); err != nil {
				return err
			}
		}
		if err = syncCheckPath(root, c); err != nil {
			return err
		}
		b := data[c.ID]
		if syncDigest(b) != c.Hash || !managedLocalDLL(b) {
			return fmt.Errorf("Unverified build for %s", c.ID)
		}
		if err = syncWrite(root, journal+"/"+c.ID+".new", b); err != nil {
			return err
		}
	}
	var undo []func() error
	defer func() {
		if err == nil {
			return
		}
		var failure error
		for i := len(undo) - 1; i >= 0; i-- {
			failure = errors.Join(failure, undo[i]())
		}
		if failure != nil {
			err = fmt.Errorf("%w. Rollback incomplete. Inspect %s: %v", err, p.Backup, failure)
		}
	}()
	for _, c := range p.Changes {
		if err = syncCheckPath(root, c); err != nil {
			return err
		}
		backup := journal + "/" + c.ID + ".bak"
		if c.Old != "" {
			// Move the directory entry instead of writing through a manager hardlink.
			if err = root.Rename(c.Path, backup); err != nil {
				return err
			}
			undo = append(undo, func() error { return root.Rename(backup, c.Path) })
		}
		if err = root.Rename(journal+"/"+c.ID+".new", c.Path); err != nil {
			return err
		}
		undo = append(undo, func() error { return root.Rename(c.Path, journal+"/"+c.ID+".rolled-back") })
	}
	return verify()
}

func (a *App) hostSync(w http.ResponseWriter, r *http.Request) {
	var form syncRequest
	if !readJSON(w, r, &form) {
		return
	}
	var active *packProfile
	check := func() error {
		if _, err := a.packEnvironment(form.Root, true); err != nil {
			return err
		}
		lib, rev, err := loadPackLibrary(a.dir)
		if err != nil {
			return err
		}
		active = lib.Activations[form.Root].Active
		if active == nil || active.ID != form.ID || rev != form.Revision {
			return errPackLibraryChanged
		}
		return nil
	}
	a.operations.Lock()
	err := check()
	a.operations.Unlock()
	fail := func(e error) { writeError(w, 409, e) }
	if err != nil {
		fail(err)
		return
	}
	p, err := syncPlan(form.Root, active.Items)
	if err != nil {
		fail(err)
		return
	}
	cache := a.direct.cached(form.Root, p)
	p.Direct = cache != nil
	var dir *os.Root
	if form.Action == "export" || (form.Action == "preview" && !p.Direct) || form.Action == "install" {
		folder := strings.TrimSpace(form.Folder)
		if folder == "" {
			home, e := os.UserHomeDir()
			if e != nil {
				fail(e)
				return
			}
			folder = filepath.Join(home, "Downloads")
		}
		if !filepath.IsAbs(folder) || strings.HasPrefix(folder, `\\`) {
			fail(errors.New("Use a local folder or a mounted drive"))
			return
		}
		dir, err = os.OpenRoot(folder)
		if err != nil {
			fail(err)
			return
		}
		defer dir.Close()
		p.Folder = folder
	}
	switch form.Action {
	case "check-direct":
		// A read-only check after activation must not depend on Downloads.
	case "preview":
	case "export":
		if len(p.Changes) != 0 {
			fail(errors.New("Host files differ from this profile. Compare the installed mods first"))
			return
		}
		err = syncExport(form.Root, active.Items, dir, p.Bundle)
	case "install", "direct":
		if form.Review != p.Review {
			fail(errors.New("Inventory changed. Review the new plan"))
			return
		}
		if len(p.Changes) > 0 {
			data := cache
			var e error
			if form.Action == "install" {
				data, e = syncLoad(dir, p)
			} else if !p.Direct {
				e = errors.New("Direct downloads expired or changed. Pair again")
			}
			if e != nil {
				fail(e)
				return
			}
			err = a.changeLocalMod(r, check, func() error {
				fresh, e := syncPlan(form.Root, active.Items)
				if e != nil {
					return e
				}
				if fresh.Review != p.Review {
					return errors.New("Deployment changed. Review again")
				}
				return syncInstall(form.Root, &p, data, func() error {
					if e := check(); e != nil {
						return e
					}
					after, e := syncPlan(form.Root, active.Items)
					if e != nil {
						return e
					}
					if len(after.Changes) != 0 {
						return errors.New("Final comparison failed")
					}
					return nil
				})
			})
		}
	default:
		fail(errors.New("Invalid sync action"))
		return
	}
	if err != nil {
		fail(err)
		return
	}
	writeJSON(w, 200, p)
}
