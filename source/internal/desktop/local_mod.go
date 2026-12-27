package desktop

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"time"
)

type localModRequest struct {
	action, root, manager, revision, profileID, sourceRef string
	version, archiveSHA256, confirm, id, sha256, pin      string
	zip                                                   []byte
}

type localModView struct {
	OK            bool          `json:"ok"`
	Item          packItem      `json:"item"`
	ArchiveSHA256 string        `json:"archive_sha256,omitempty"`
	Files         []string      `json:"files,omitempty"`
	Path          string        `json:"path,omitempty"`
	Profiles      []packProfile `json:"profiles,omitempty"`
	Active        *packProfile  `json:"active"`
	Previous      *packProfile  `json:"previous"`
	Revision      string        `json:"revision,omitempty"`
}

func readLocalMod(w http.ResponseWriter, r *http.Request) (localModRequest, error) {
	var form localModRequest
	r.Body = http.MaxBytesReader(w, r.Body, maxLocalZIPBytes+(128<<10))
	parts, err := r.MultipartReader()
	if err != nil {
		return form, errors.New("choose a local mod ZIP or a Player Sync installation to remove")
	}
	fields := map[string]*string{
		"action": &form.action, "root": &form.root, "manager": &form.manager,
		"revision": &form.revision, "profile_id": &form.profileID, "source_ref": &form.sourceRef,
		"version": &form.version, "archive_sha256": &form.archiveSHA256, "confirm": &form.confirm,
		"id": &form.id, "sha256": &form.sha256, "pin": &form.pin,
	}
	seenFile := false
	for {
		part, err := parts.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return form, errors.New("could not read the local mod request")
		}
		name := part.FormName()
		if name == "file" && !seenFile && part.FileName() != "" {
			seenFile = true
			form.zip, err = io.ReadAll(io.LimitReader(part, maxLocalZIPBytes+1))
			if err != nil || len(form.zip) == 0 || len(form.zip) > maxLocalZIPBytes {
				return form, errors.New("choose a readable mod ZIP up to 32 MiB")
			}
			continue
		}
		field := fields[name]
		if field == nil || part.FileName() != "" {
			return form, errors.New("the local mod request has an unexpected field")
		}
		value, err := io.ReadAll(io.LimitReader(part, (8<<10)+1))
		if err != nil || len(value) > 8<<10 {
			return form, errors.New("the local mod request field exceeds its size limit")
		}
		*field = string(value)
		delete(fields, name)
	}
	return form, form.validate(seenFile)
}

func (form localModRequest) validate(seenFile bool) error {
	if form.root == "" || !namedManager(form.manager) || form.revision == "" ||
		!packProfileIDPattern.MatchString(form.profileID) || form.sourceRef == "" {
		return errors.New("select a BepInEx installation, saved profile and mod source first")
	}
	if form.version != "" && !modpackVersionPattern.MatchString(form.version) {
		return errors.New("enter a valid version number or leave it blank")
	}
	if form.pin != "" && (form.action != "install" || form.pin != "true") {
		return errors.New("pinning a profile build requires a confirmed ZIP installation")
	}
	switch form.action {
	case "review", "install", "export":
		if !seenFile {
			return errors.New("choose the mod ZIP you downloaded from its publisher")
		}
		if form.action != "review" && (form.confirm != "true" || !modpackSHA256Pattern.MatchString(form.archiveSHA256)) {
			return errors.New("review the ZIP and confirm before installing or exporting")
		}
	case "remove":
		if seenFile || form.confirm != "true" {
			return errors.New("confirm removal of the Player Sync installation")
		}
	default:
		return errors.New("choose a local mod action")
	}
	return nil
}

// Caller holds operations. Read the saved installation and profile together
// before accepting a request or publishing a change.
func (a *App) localModScope(form localModRequest) (packEnvironment, packItem, error) {
	env, err := a.packEnvironment(form.root, true)
	if err != nil {
		return env, packItem{}, err
	}
	if env.manager != form.manager {
		return env, packItem{}, errors.New("the selected manager changed. Reopen the ModPack profile")
	}
	library, revision, err := loadPackLibrary(a.dir)
	if err != nil {
		return env, packItem{}, err
	}
	if revision != form.revision {
		return env, packItem{}, errPackLibraryChanged
	}
	index := findPackProfile(library.Profiles, form.profileID)
	if index >= 0 {
		for _, item := range library.Profiles[index].Items {
			if item.SourceRef == form.sourceRef {
				return env, item, nil
			}
		}
	}
	return env, packItem{}, errors.New("save this mod source in the selected profile before managing its ZIP")
}

func (a *App) manageLocalMod(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, err error) {
		a.flag("Local mod requests blocked", "warn", "A local mod action needs review. See the ModPack dialog for details.")
		writeError(w, code, err)
	}
	form, err := readLocalMod(w, r)
	if err != nil {
		fail(http.StatusBadRequest, err)
		return
	}
	a.operations.Lock()
	reviewed, item, err := a.localModScope(form)
	a.operations.Unlock()
	if err != nil {
		fail(http.StatusConflict, err)
		return
	}
	confirmScope := func() error {
		current, _, err := a.localModScope(form)
		if err != nil {
			return err
		}
		if !samePackEnvironment(reviewed, current) {
			return errors.New("the installation changed during the ZIP review")
		}
		return r.Context().Err()
	}
	view := localModView{OK: true, Item: item}
	if form.action == "remove" {
		if err := localModRemoveTarget(form, &view.Item); err != nil {
			fail(http.StatusBadRequest, err)
			return
		}
		err = a.changeLocalMod(r, confirmScope, func() error {
			return removeLocalArchive(a.dir, form.root, form.sourceRef, view.Item.ID, view.Item.SHA256)
		})
		if err != nil {
			fail(http.StatusConflict, err)
			return
		}
		a.flag("Local mod installations removed", "info", "Removed a local mod installation owned by Player Sync.")
		writeJSON(w, http.StatusOK, view)
		return
	}
	archive, err := parseLocalArchive(form.zip)
	if err != nil {
		fail(http.StatusUnprocessableEntity, err)
		return
	}
	view.Item.ID, view.Item.SHA256, view.Item.Version = archive.ID, archive.SHA256, archive.Version
	if view.Item.Version == "" {
		view.Item.Version = form.version
	} else if form.version != "" && form.version != archive.Version {
		fail(http.StatusConflict, errors.New("the entered version differs from the version in the ZIP"))
		return
	}
	if err := validatePackItems([]packItem{view.Item}); err != nil {
		fail(http.StatusUnprocessableEntity, err)
		return
	}
	view.ArchiveSHA256 = archive.ArchiveSHA256
	for name := range archive.Files {
		view.Files = append(view.Files, name)
	}
	slices.Sort(view.Files)
	matching := item.SHA256 == "" || (item.SHA256 == archive.SHA256 && item.ID == archive.ID)
	if form.action != "review" && (!matching || form.archiveSHA256 != archive.ArchiveSHA256) {
		fail(http.StatusConflict, errors.New("the ZIP differs from the review or pinned DLL. Review the intended build again"))
		return
	}

	switch form.action {
	case "review":
		a.operations.Lock()
		err = confirmScope()
		a.operations.Unlock()
		if err == nil {
			a.flag("Local mod ZIPs reviewed", "info", "Reviewed a user-selected mod ZIP.")
			if !matching {
				a.flag("Local mod ZIPs differ from target", "warn", "A reviewed ZIP differs from the build pinned in the ModPack.")
			}
		}
	case "install":
		err = a.changeLocalMod(r, confirmScope, func() error {
			if form.pin == "true" {
				profile, err := a.installAndPinLocalMod(form, archive, view.Item)
				if err != nil {
					return err
				}
				view.Profiles, view.Active, view.Previous, view.Revision = profile.Profiles, profile.Active, profile.Previous, profile.Revision
				return nil
			}
			return installLocalArchive(a.dir, form.root, form.sourceRef, archive)
		})
		if err == nil {
			a.flag("Local mod ZIPs installed", "info", "Installed a reviewed mod ZIP under Player Sync ownership.")
		}
	case "export":
		view.Path, err = exportLocalMod(archive, form, view.Item.Version, func() error {
			a.operations.Lock()
			defer a.operations.Unlock()
			return confirmScope()
		})
		if err == nil {
			a.flag("Local mod manager ZIPs exported", "info", "Saved a reviewed mod ZIP for import by its manager.")
		}
	}
	if err != nil {
		fail(http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusOK, view)
}

func localModRemoveTarget(form localModRequest, item *packItem) error {
	if item.SHA256 == "" {
		if form.id == "" || modpackID(form.id+".dll") != form.id || !modpackSHA256Pattern.MatchString(form.sha256) {
			return errors.New("review the installed DLL or its original ZIP before removing this mod")
		}
		item.ID, item.SHA256 = form.id, form.sha256
	} else if (form.id != "" && item.ID != form.id) || (form.sha256 != "" && item.SHA256 != form.sha256) {
		return errors.New("the requested removal differs from the DLL pinned in the ModPack")
	}
	return nil
}

func (a *App) changeLocalMod(r *http.Request, confirmScope, apply func() error) error {
	return a.changeLocalModWithContext(r.Context(), confirmScope, apply)
}

func (a *App) changeLocalModWithContext(ctx context.Context, confirmScope, apply func() error) error {
	if !a.launchMu.TryLock() {
		return errors.New("a game launch or local mod change is in progress")
	}
	defer a.launchMu.Unlock()
	if !a.lastLaunch.IsZero() && time.Since(a.lastLaunch) < modpackLaunchCooldown {
		return errors.New("Steam recently received a launch request. Close the game before managing local mods")
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil || running {
		return errors.New("close Planet Crafter before installing or removing a local mod")
	}
	a.operations.Lock()
	defer a.operations.Unlock()
	if a.sessionOwnsLaunch() {
		return errors.New("end the temporary session before changing the installed mod files")
	}
	if err := confirmScope(); err != nil {
		return err
	}
	running, err = a.launchGameRunning(ctx)
	if err != nil || running {
		return errors.New("Player Sync could not verify that Planet Crafter is closed")
	}
	if err := confirmScope(); err != nil {
		return err
	}
	return apply()
}

func exportLocalMod(archive *localArchive, form localModRequest, version string, confirm func() error) (string, error) {
	data, err := archive.managerZIP(form.manager, form.sourceRef, version)
	if err != nil {
		return "", err
	}
	dir, err := downloadsDir()
	if err != nil {
		return "", err
	}
	defer dir.Close()
	return writeCheckedArchive(dir, "Local-"+archive.ID+"-"+form.manager, setupDigest(data), bytes.NewReader(data), func(_ *zip.Reader) error {
		return confirm()
	})
}
