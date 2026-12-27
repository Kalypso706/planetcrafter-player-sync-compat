package desktop

import (
	"context"
	"errors"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
)

const modManagerOperationTimeout = 2 * time.Minute

type modManagerSnapshot struct {
	scope          profileInventoryScope
	record         modManagerRecord
	profile        nativeProfile
	view           managerView
	pointerDigest  string
	settingsDigest string
	sourceInstance string
	sourceID       string
}

func emptyModManagerView() managerView {
	return managerView{Packages: []managerPackage{}, Settings: []managerSetting{}, Warnings: []string{}}
}

func (a *App) modManagerScope() profileInventoryScope {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.profileInventoryScopeLocked()
}

func (a *App) modManagerBlockedLocked() bool {
	return a.sessionOwnsLaunchLocked() || a.hostLaunchActiveLocked() ||
		a.initializationActiveLocked() || a.pendingSteamLaunchLocked(time.Now())
}

func (a *App) modManagerSnapshot(ctx context.Context, scope profileInventoryScope) (modManagerSnapshot, error) {
	snapshot := modManagerSnapshot{scope: scope, view: emptyModManagerView()}
	view := &snapshot.view
	a.mu.Lock()
	view.LiveRepairs = a.liveRepairViewLocked(time.Now(), true)
	if scope.root != "" && scope.manager != "unknown" {
		view.Busy = a.gameOpen || a.modManagerBlockedLocked()
	}
	a.mu.Unlock()
	if scope.root == "" || scope.manager == "unknown" {
		view.Message = "Select your game installation and its mod manager in Player Sync to get started."
		return snapshot, nil
	}
	var err error
	snapshot.record, snapshot.pointerDigest, err = a.readModManagerPointer(ctx, scope)
	if err != nil {
		return snapshot, err
	}
	var stopRevision, placementRevision string
	if snapshot.pointerDigest == "" {
		view.Name = "Managed copy"
		view.Message = "Prepare a managed copy of the selected installation to edit its mods and settings."
		if scope.manager == "vortex" {
			game, active := currentVortexProfileGame(filepath.Dir(scope.root))
			if active.Fresh && game.Instance != "" && game.ActiveID != "" {
				snapshot.sourceInstance, snapshot.sourceID = game.Instance, game.ActiveID
				for _, profile := range game.Profiles {
					if profile.ID == game.ActiveID {
						view.Name = profile.Name
						break
					}
				}
			} else {
				view.Message = "Open Vortex and refresh its active profile before preparing a copy."
			}
		}
	} else {
		snapshot.profile, err = a.openModManagerProfile(ctx, snapshot.record)
		if err != nil {
			return snapshot, err
		}
		view.Name, view.Prepared = snapshot.profile.Name, true
		a.mu.Lock()
		if run := a.isolatedPlay; run != nil && run.candidate.profile.Root == snapshot.profile.Root {
			view.Message = run.candidate.message
		}
		a.mu.Unlock()
		var plugins map[string]bool
		var plan modManagerRepairPlan
		var placement managerPlacementFiles
		view.Packages, plugins, stopRevision, plan, err = a.modManagerPackageRows(ctx, snapshot.profile, snapshot.record.Packages, &placement)
		if err != nil {
			return snapshot, err
		}
		view.LiveRepairs.Plans = plan.view(a.liveRepairs.catalog)
		view.LiveRepairs.PlansVerified = plan.verified
		if view.Packages == nil {
			view.Packages = []managerPackage{}
		}
		view.Settings, snapshot.settingsDigest, view.Warnings, err = readManagerSettings(ctx, snapshot.profile.Root)
		if err != nil {
			return snapshot, err
		}
		active, disabled, omitted := modManagerSettingsForPackages(view.Settings, plugins)
		states, warnings := analyzeManagerBindings(ctx, snapshot.profile.Root, active)
		states, placementReview := reviewManagerPlacementBindings(ctx, snapshot.profile.Root, states, placement)
		placementRevision = placementReview.revision
		if placementReview.checked {
			a.mu.Lock()
			a.counters["Mod Manager placement binding checks"]++
			a.counters["Mod Manager placement binding overlaps"] += uint64(placementReview.overlaps)
			if placementReview.confirmedPair {
				a.counters["Mod Manager placement compatibility pairs confirmed"]++
			}
			a.mu.Unlock()
			if placementReview.unresolved {
				a.flag("Mod Manager placement binding checks unresolved", "info", "Some placement controls could not be verified. See the Mod Manager binding advisories.")
			}
		}
		view.Settings = append(states, disabled...)
		if view.Settings == nil {
			view.Settings = []managerSetting{}
		}
		view.Warnings = append(view.Warnings, warnings...)
		view.Warnings = append(view.Warnings, placementReview.warnings...)
		if omitted {
			view.Warnings = append(view.Warnings, "Saved settings for packages outside this profile or with unverified metadata are hidden.")
		}
		view.CanPlay = !view.Busy
	}
	if view.Busy && view.Message == "" {
		view.Message = "Close the game and finish any active Player Sync session before editing the profile."
	}
	view.Revision = setupDigest([]byte(strings.Join([]string{
		steamPathKey(scope.root), scope.manager, snapshot.pointerDigest, snapshot.settingsDigest, stopRevision, placementRevision,
		snapshot.sourceInstance, snapshot.sourceID,
	}, "\x00")))
	if a.modManagerScope() != scope {
		return snapshot, errors.New("The selected installation changed. Refresh Mod Manager.")
	}
	return snapshot, ctx.Err()
}

func modManagerSettingsForPackages(rows []managerSetting, plugins map[string]bool) (active, disabled []managerSetting, omitted bool) {
	for _, row := range rows {
		guid := strings.ToLower(row.GUID)
		switch enabled, present := plugins[guid]; {
		case enabled || guid == "bepinex":
			active = append(active, row)
		case present:
			row.Reason = "This package is disabled for the next launch."
			disabled = append(disabled, row)
		default:
			omitted = true
		}
	}
	return active, disabled, omitted
}

func (a *App) modManagerOutcome(w http.ResponseWriter, action string, code int, err error) {
	a.flag("Mod Manager "+action+" refused", "warn", "A Mod Manager request could not finish. Review the displayed error.")
	writeError(w, code, err)
}

func (a *App) getModManager(w http.ResponseWriter, r *http.Request) {
	if !a.modManagerMu.TryLock() {
		a.modManagerOutcome(w, "refresh", http.StatusConflict, errors.New("A Mod Manager operation is in progress. Refresh in a moment."))
		return
	}
	defer a.modManagerMu.Unlock()
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	snapshot, err := a.modManagerSnapshot(ctx, a.modManagerScope())
	if err != nil {
		a.modManagerOutcome(w, "refresh", http.StatusConflict, err)
		return
	}
	a.mu.Lock()
	a.counters["Mod Manager views read"]++
	a.mu.Unlock()
	writeJSON(w, http.StatusOK, snapshot.view)
}

func (a *App) postModManager(w http.ResponseWriter, r *http.Request) {
	if !a.modManagerMu.TryLock() {
		a.modManagerOutcome(w, "change", http.StatusConflict, errors.New("Wait for the current Mod Manager operation."))
		return
	}
	defer a.modManagerMu.Unlock()
	request, ok := readModManagerRequest(w, r)
	if !ok {
		a.flag("Mod Manager malformed requests", "warn", "A Mod Manager request was incomplete or could not be read.")
		return
	}
	// The browser remains responsive while package verification runs in its
	// request goroutine. Let this route finish bounded scans of local archives.
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(modManagerOperationTimeout + 5*time.Second))
	ctx, cancel := context.WithTimeout(r.Context(), modManagerOperationTimeout)
	defer cancel()
	scope := a.modManagerScope()
	snapshot, err := a.modManagerSnapshot(ctx, scope)
	if err != nil {
		a.modManagerOutcome(w, request.Action, http.StatusConflict, err)
		return
	}
	if snapshot.view.Revision == "" || request.Revision != snapshot.view.Revision {
		a.modManagerOutcome(w, request.Action, http.StatusConflict, errors.New("The profile or settings changed. Refresh Mod Manager and retry."))
		return
	}
	if request.Action != "prepare" && !snapshot.view.Prepared {
		a.modManagerOutcome(w, request.Action, http.StatusConflict, errors.New("Prepare the selected installation before editing it."))
		return
	}
	if request.Action == "review" {
		review, err := reviewManagerZIP(ctx, request.Archive)
		if err != nil {
			a.modManagerOutcome(w, request.Action, http.StatusBadRequest, err)
			return
		}
		snapshot.view.Review = &review
		a.flag("Mod Manager ZIP reviews completed", "info", "Reviewed a local mod ZIP for the selected Managed profile.")
		writeJSON(w, http.StatusOK, snapshot.view)
		return
	}
	if err := a.changeModManager(ctx, request, snapshot); err != nil {
		a.modManagerOutcome(w, request.Action, http.StatusConflict, err)
		return
	}
	a.flag("Mod Manager "+request.Action+" completed", "info", modManagerSuccess(request.Action))
	fresh, err := a.modManagerSnapshot(ctx, scope)
	if err != nil {
		// Publication succeeded. Tell the UI to refresh rather than retry the
		// action against a revision that has already changed.
		a.flag("Mod Manager readbacks unresolved", "warn", "A completed Mod Manager action needs a fresh readback.")
		view := emptyModManagerView()
		view.Message = modManagerSuccess(request.Action) + " Refresh Mod Manager to see the current state."
		writeJSON(w, http.StatusOK, view)
		return
	}
	if fresh.view.Message == "" {
		fresh.view.Message = modManagerSuccess(request.Action)
	}
	writeJSON(w, http.StatusOK, fresh.view)
}

func modManagerSuccess(action string) string {
	switch action {
	case "prepare":
		return "Prepared the Managed profile."
	case "install":
		return "Installed the reviewed ZIP in the Managed profile."
	case "remove":
		return "Removed the selected package from this profile."
	case "enable":
		return "Enabled the package for the next launch."
	case "disable":
		return "Disabled the package for the next launch."
	case "set":
		return "Saved the setting for the next launch."
	case "play":
		return "Steam received the Managed profile launch."
	}
	return "Updated the Managed profile."
}

func readModManagerRequest(w http.ResponseWriter, r *http.Request) (managerRequest, bool) {
	var request managerRequest
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType == "multipart/form-data" {
		if err := readModManagerUpload(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return request, false
		}
	} else {
		r.Body = http.MaxBytesReader(w, r.Body, 16<<10)
		if !readJSON(w, r, &request) {
			return request, false
		}
	}
	if !validModManagerRequest(request) {
		writeError(w, http.StatusBadRequest, errors.New("Choose a supported Mod Manager action with its current review."))
		return request, false
	}
	return request, true
}

func readModManagerUpload(w http.ResponseWriter, r *http.Request, request *managerRequest) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxLocalZIPBytes+(32<<10))
	parts, err := r.MultipartReader()
	if err != nil {
		return errors.New("Choose a local mod ZIP.")
	}
	fields := map[string]*string{"action": &request.Action, "revision": &request.Revision, "digest": &request.Digest}
	for {
		part, err := parts.NextPart()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return errors.New("The mod ZIP request could not be read.")
		}
		name := part.FormName()
		if name == "file" && request.Archive == nil && part.FileName() != "" {
			request.Archive, err = io.ReadAll(io.LimitReader(part, maxLocalZIPBytes+1))
			if err != nil || len(request.Archive) == 0 || len(request.Archive) > maxLocalZIPBytes {
				return errors.New("Choose a readable mod ZIP up to 32 MiB.")
			}
			continue
		}
		field := fields[name]
		if field == nil || part.FileName() != "" {
			return errors.New("The mod ZIP request contains an unexpected field.")
		}
		delete(fields, name)
		value, err := io.ReadAll(io.LimitReader(part, 257))
		if err != nil || len(value) > 256 {
			return errors.New("A mod ZIP request field exceeds its size limit.")
		}
		*field = string(value)
	}
}

func validModManagerRequest(request managerRequest) bool {
	if !modpackSHA256Pattern.MatchString(request.Revision) {
		return false
	}
	switch request.Action {
	case "prepare", "play":
		return request.ID == "" && request.Value == "" && len(request.Archive) == 0 && request.Digest == ""
	case "remove", "enable", "disable":
		return modpackSHA256Pattern.MatchString(request.ID) && request.Value == "" && len(request.Archive) == 0 && request.Digest == ""
	case "set":
		return request.ID != "" && len(request.ID) <= 256 && len(request.Value) <= 4096 && len(request.Archive) == 0 && request.Digest == ""
	case "review":
		return len(request.Archive) > 0 && request.Digest == ""
	case "install":
		return len(request.Archive) > 0 && modpackSHA256Pattern.MatchString(request.Digest)
	}
	return false
}

func (a *App) changeModManager(ctx context.Context, request managerRequest, snapshot modManagerSnapshot) error {
	if !a.launchMu.TryLock() {
		return errors.New("A launch or mod library change is already in progress.")
	}
	defer a.launchMu.Unlock()
	if err := a.modManagerLaunchIdle(ctx, snapshot.scope); err != nil {
		return err
	}
	a.operations.Lock()
	scopeErr := a.verifySavedManager(snapshot.scope.root, snapshot.scope.manager)
	a.operations.Unlock()
	if scopeErr != nil {
		return scopeErr
	}

	switch request.Action {
	case "play":
		return a.playModManagerProfile(ctx, snapshot)
	case "set":
		if !slices.ContainsFunc(snapshot.view.Settings, func(row managerSetting) bool {
			return row.ID == request.ID && !row.ReadOnly
		}) {
			return errors.New("Choose an editable setting in the current profile.")
		}
		return a.commitModManager(ctx, snapshot, func() error {
			return setManagerSetting(ctx, snapshot.profile.Root, request.ID, request.Value, snapshot.settingsDigest)
		})
	case "prepare":
		if snapshot.view.Prepared {
			return errors.New("A Managed profile already exists for the selected installation.")
		}
		return a.prepareModManagerProfile(ctx, snapshot)
	case "install":
		return a.installModManagerZIP(ctx, snapshot, request)
	case "remove", "enable", "disable":
		return a.editModManagerPackage(ctx, snapshot, request)
	}
	return errors.New("Unknown Mod Manager action.")
}

// Called while launchMu excludes other local launches and package writes.
func (a *App) modManagerLaunchIdle(ctx context.Context, scope profileInventoryScope) error {
	a.mu.Lock()
	launchErr := a.gameLaunchBlockedLocked(steamLaunchBaseline{}, time.Now())
	blocked := a.profileInventoryScopeLocked() != scope || a.modManagerBlockedLocked()
	a.mu.Unlock()
	if launchErr != nil {
		return launchErr
	}
	if blocked {
		return errors.New("Finish the active Player Sync session or refresh the selected installation.")
	}
	running, err := a.launchGameRunning(ctx)
	if err != nil {
		return errors.New("Player Sync could not verify that Planet Crafter is closed.")
	}
	if running {
		return errors.New("Close Planet Crafter to use these desktop controls. F7 is available while it is running.")
	}
	return ctx.Err()
}

func (a *App) commitModManager(ctx context.Context, reviewed modManagerSnapshot, commit func() error) error {
	a.operations.Lock()
	defer a.operations.Unlock()
	if err := a.verifySavedManager(reviewed.scope.root, reviewed.scope.manager); err != nil {
		return err
	}
	current, err := a.modManagerSnapshot(ctx, reviewed.scope)
	if err != nil {
		return err
	}
	if current.view.Revision != reviewed.view.Revision {
		return errors.New("The profile or settings changed during review. Refresh Mod Manager.")
	}
	if err := a.modManagerLaunchIdle(ctx, reviewed.scope); err != nil {
		return err
	}
	return commit()
}

func (a *App) prepareModManagerProfile(ctx context.Context, snapshot modManagerSnapshot) error {
	scope := snapshot.scope
	if scope.manager == "vortex" && (snapshot.sourceInstance == "" || snapshot.sourceID == "") {
		return errors.New("Open Vortex and refresh its active profile before preparing a copy.")
	}
	profile, err := a.modManagerPrepare(ctx, scope.root, scope.manager, snapshot.sourceInstance, snapshot.sourceID)
	if err != nil {
		return err
	}
	selections := make([]modManagerSelection, 0, len(profile.Keys))
	for _, key := range profile.Keys {
		selections = append(selections, modManagerSelection{Key: key, Enabled: true})
	}
	return a.selectModManagerProfile(ctx, snapshot, profile, selections)
}

func (a *App) installModManagerZIP(ctx context.Context, snapshot modManagerSnapshot, request managerRequest) error {
	if localArchiveDigest(request.Archive) != request.Digest {
		return errors.New("The ZIP differs from the reviewed archive. Review it again.")
	}
	key, err := a.modManagerImportZIP(ctx, snapshot.profile, request.Archive)
	if err != nil {
		return err
	}
	for _, selected := range snapshot.record.Packages {
		if selected.Key == key {
			return errors.New("This ZIP is already installed in the profile. Use Enable to restore it.")
		}
	}
	next := append(slices.Clone(snapshot.record.Packages), modManagerSelection{Key: key, Enabled: true})
	return a.materializeModManagerProfile(ctx, snapshot, next, "")
}

func (a *App) editModManagerPackage(ctx context.Context, snapshot modManagerSnapshot, request managerRequest) error {
	id := request.ID
	rows := snapshot.view.Packages
	rowIndex := slices.IndexFunc(rows, func(row managerPackage) bool { return row.ID == id })
	index := slices.IndexFunc(snapshot.record.Packages, func(p modManagerSelection) bool { return p.Key == id })
	if rowIndex < 0 || index < 0 {
		return errors.New("The selected package is no longer in the profile.")
	}
	if rows[rowIndex].Protected {
		reason := rows[rowIndex].Reason
		if reason == "" {
			reason = "This package is required by the loader, Player Sync or ModConfMenu."
		}
		return errors.New(reason)
	}
	next := slices.Clone(snapshot.record.Packages)
	if request.Action == "remove" {
		next = slices.Delete(next, index, index+1)
		return a.materializeModManagerProfile(ctx, snapshot, next, "")
	}
	enable := request.Action == "enable"
	if next[index].Enabled {
		canStop, err := a.managerPackageCanStop(ctx, snapshot.profile, id)
		if err != nil {
			return err
		}
		if canStop {
			return a.commitModManager(ctx, snapshot, func() error {
				return a.applyModManagerStop(ctx, snapshot.profile, id, enable)
			})
		}
	}
	next[index].Enabled = enable
	enableKey := ""
	if enable {
		enableKey = id
	}
	return a.materializeModManagerProfile(ctx, snapshot, next, enableKey)
}

func (a *App) materializeModManagerProfile(ctx context.Context, snapshot modManagerSnapshot, selections []modManagerSelection, enableKey string) error {
	record := modManagerRecord{Packages: selections}
	profile, err := a.modManagerMaterialize(ctx, snapshot.profile, record.enabledKeys())
	if err != nil {
		return err
	}
	if enableKey != "" {
		canStop, err := a.managerPackageCanStop(ctx, profile, enableKey)
		if err != nil {
			return err
		}
		if canStop {
			if err := a.applyModManagerStop(ctx, profile, enableKey, true); err != nil {
				return err
			}
		}
	}
	return a.selectModManagerProfile(ctx, snapshot, profile, selections)
}

func (a *App) selectModManagerProfile(ctx context.Context, snapshot modManagerSnapshot, profile nativeProfile, selections []modManagerSelection) error {
	record := modManagerRecord{Schema: 1, Profile: filepath.Base(filepath.Dir(profile.Root)), Packages: selections}
	sort.Slice(record.Packages, func(i, j int) bool { return record.Packages[i].Key < record.Packages[j].Key })
	if _, err := a.openModManagerProfile(ctx, record); err != nil {
		return err
	}
	if err := a.commitModManager(ctx, snapshot, func() error {
		return a.publishModManagerPointer(ctx, snapshot.scope, snapshot.pointerDigest, record)
	}); err != nil {
		a.flag("Mod Manager unpublished snapshots", "warn", "A verified snapshot was retained without selecting it.")
		return err
	}
	return nil
}

func (a *App) playModManagerProfile(ctx context.Context, snapshot modManagerSnapshot) error {
	expected, prior, err := a.modManagerRuntimeProof(ctx, snapshot.profile)
	if err != nil {
		return err
	}
	prepared, err := a.prepareSessionLaunch(snapshot.scope.root, snapshot.scope.manager, snapshot.profile.Root, "")
	if err != nil {
		return err
	}
	candidate := &isolatedPlayCandidate{profile: snapshot.profile}
	return a.commitModManager(ctx, snapshot, func() error {
		_, err := a.startIsolatedPlay(ctx, prepared, candidate, expected, prior, func() error {
			if a.modManagerBlockedLocked() || a.profileInventoryScopeLocked() != snapshot.scope {
				return errors.New("The selected installation or session state changed before launch.")
			}
			return nil
		})
		return err
	})
}
