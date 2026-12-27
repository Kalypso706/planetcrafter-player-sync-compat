package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"sync"
	"time"

	"planetcrafter-player-sync/internal/preflight"
)

const preflightOfferVersion = 1

type preflightOffer struct {
	Version       int                  `json:"version"`
	Manifest      sessionManifest      `json:"manifest"`
	Packages      []preparationPackage `json:"packages"`
	Private       []string             `json:"private"`
	RequiresShare bool                 `json:"requiresShare"`
	Connect       string               `json:"connect,omitempty"`
}

func preflightPublishedDigests(packages []preparationPackage) map[string]bool {
	result := make(map[string]bool)
	for _, pkg := range packages {
		if pkg.Status == "published" && (pkg.Source != "" || pkg.ID == modpackID(bridgeDLL) && pkg.Version == DesktopVersion) {
			for _, digest := range pkg.Digests {
				result[digest] = true
			}
		}
	}
	return result
}

func preflightLocalOnly(file sessionFile) bool {
	_, _, local := sessionPackagePath(file.Path)
	return local || sessionMenuLocalFile(file)
}

func preflightPrivateFiles(manifest sessionManifest, files map[string][]byte, published map[string]bool) map[string][]byte {
	private := make(map[string][]byte)
	for _, file := range manifest.Files {
		if !published[file.SHA256] && !preflightLocalOnly(file) {
			private[file.SHA256] = files[file.SHA256]
		}
	}
	return private
}

func preflightFilePlan(offer preflightOffer) ([]preflightFile, string, error) {
	if offer.Version != preflightOfferVersion || len(offer.Packages) > sessionMaxFiles || len(offer.Private) > sessionMaxFiles {
		return nil, "", errors.New("The preparation manifest version or size is unsupported.")
	}
	if offer.Connect != "" && !validSteamInviteConnect(offer.Connect) {
		return nil, "", errors.New("The host’s invitation has an invalid game connection.")
	}
	digest, err := sessionManifestDigest(offer.Manifest)
	if err != nil {
		return nil, "", err
	}
	if err := validateSessionConfigCoverage(offer.Manifest); err != nil {
		return nil, "", err
	}
	if err := validatePreparationPackages(offer.Packages, preparationFileIndex(offer.Manifest), len(offer.Manifest.Files)); err != nil {
		return nil, "", err
	}
	required := make(map[string]bool, len(offer.Manifest.Files))
	local := make(map[string]bool)
	for _, file := range offer.Manifest.Files {
		required[file.SHA256] = true
		if preflightLocalOnly(file) {
			local[file.SHA256] = true
		}
	}
	private := make(map[string]bool)
	for _, hash := range offer.Private {
		if !required[hash] || private[hash] || local[hash] {
			return nil, "", errors.New("The preparation contains an invalid private file list.")
		}
		private[hash] = true
	}
	for _, pkg := range offer.Packages {
		for _, hash := range pkg.Digests {
			if local[hash] {
				return nil, "", errors.New("The preparation requires an independently installed file from a remote source.")
			}
		}
	}
	published := preflightPublishedDigests(offer.Packages)
	files := make([]preflightFile, 0, len(offer.Manifest.Files))
	for _, file := range offer.Manifest.Files {
		localOnly := preflightLocalOnly(file)
		if localOnly != local[file.SHA256] {
			return nil, "", errors.New("The preparation uses the same file as both a shareable and an independently installed dependency.")
		}
		if private[file.SHA256] && published[file.SHA256] {
			return nil, "", errors.New("The preparation lists conflicting sources for a required file.")
		}
		if !localOnly && !private[file.SHA256] && !published[file.SHA256] {
			return nil, "", errors.New("The preparation lacks a source for a required file.")
		}
		files = append(files, preflightFile{Path: file.Path, SHA256: file.SHA256, Size: file.Size, Private: private[file.SHA256], Local: localOnly})
	}
	return files, digest, nil
}

func (a *App) scanPreflightHost(job *preflightJob) {
	ctx, cancel := context.WithTimeout(job.ctx, 4*time.Minute)
	defer cancel()
	profile, manager, target, err := a.reviewPreflightHost(ctx, job)
	if err != nil {
		a.failPreflight(job, err.Error())
		return
	}
	manifest, files, err := a.snapshotHostSession(ctx, job.root, manager, profile.Items)
	if err != nil {
		a.failPreflight(job, err.Error())
		return
	}
	if target != nil && sessionFilesDigest(manifest.Files) != sessionFilesDigest(target.manifest.Files) {
		a.failPreflight(job, "The host’s mod files changed during review. Start a new preparation.")
		return
	}
	if target == nil {
		proof, _, err := snapshotSteamHostInventory(ctx, job.root, manager, profile.Items)
		if err != nil {
			a.failPreflight(job, err.Error())
			return
		}
		a.auditRuntimeInventory("The reviewed preparation host", proof)
	}
	sharing, err := preflightHostSharing(ctx, job.root)
	if err != nil {
		a.failPreflight(job, "The host’s multiplayer sharing requirements could not be verified.")
		return
	}
	packages, err := a.inspectPreparationPackages(ctx, job.root, manager, manifest)
	if err != nil {
		a.failPreflight(job, "Could not inspect the host’s package sources. Refresh the profile and try again.")
		return
	}
	private := preflightPrivateFiles(manifest, files, preflightPublishedDigests(packages))
	offer := preflightOffer{Version: preflightOfferVersion, Manifest: manifest, Packages: packages,
		Private: slices.Sorted(maps.Keys(private)), RequiresShare: sharing}
	review, digest, err := preflightFilePlan(offer)
	if err != nil {
		a.failPreflight(job, err.Error())
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.preflightCurrentLocked(job) || job.view.Phase != "scanning" {
		a.counters["Session preparation host scans superseded"]++
		return
	}
	job.offer, job.private, job.digest, job.effective = offer, private, digest, manager
	job.review = target
	job.view.Required, job.view.Packages, job.view.RequiresShare = review, packages, sharing
	a.preflightPhaseLocked(job, "hostReview", "Review the locked package versions and approve the files that can be shared privately.")
}

func (a *App) reviewPreflightHost(ctx context.Context, job *preflightJob) (*packProfile, string, *managerHostTarget, error) {
	if job.target.Source == "manager" {
		target, err := a.reviewManagerHostTargetForSelection(ctx, job.root, job.manager, job.target.Selection)
		if err != nil {
			return nil, "", nil, err
		}
		return &target.profile, target.manager, target, nil
	}
	env, activation, _, err := a.readLaunchTarget(modpackLaunchForm{Root: job.root, Revision: job.target.Revision})
	if err != nil || activation.Active == nil || activation.Active.ID != job.target.Profile || env.manager != job.manager {
		return nil, "", nil, errors.New("The selected ModPack changed. Refresh the active host profile and try again.")
	}
	manager, err := hostReconcileManager(job.root, job.manager)
	return activation.Active, manager, nil, err
}

// The published offer is pinned to the host's current approval requirement.
// Only a boolean is reported. The rest of the host's configuration stays local.
func preflightHostSharing(ctx context.Context, directory string) (bool, error) {
	policy, err := readSessionSharingPolicy(ctx, directory)
	return policy.enforce, err
}

func (a *App) verifyPreflightHost(ctx context.Context, root, manager string, profile *packProfile, offer preflightOffer) error {
	if profile == nil {
		return errors.New("The reviewed host profile changed. Start a new preparation.")
	}
	if err := a.verifyHostSession(ctx, root, manager, profile.Items, offer.Manifest); err != nil {
		return errors.New("The host’s mod files changed after review. Start a new preparation.")
	}
	sharing, err := preflightHostSharing(ctx, root)
	if err != nil || sharing != offer.RequiresShare {
		return errors.New("The host’s multiplayer sharing requirement changed after review. Start a new preparation.")
	}
	return nil
}

func (a *App) publishPreflight(job *preflightJob, offer preflightOffer, private map[string][]byte, digest string) {
	ctx, cancel := context.WithTimeout(job.ctx, 5*time.Minute)
	defer cancel()
	var profile *packProfile
	if job.review != nil {
		if err := a.verifyManagerHostTarget(ctx, job.review); err != nil {
			a.failPreflight(job, err.Error())
			return
		}
		profile = &job.review.profile
	} else {
		_, activation, _, err := a.readLaunchTarget(modpackLaunchForm{Root: job.root, Revision: job.target.Revision})
		if err != nil || activation.Active == nil || activation.Active.ID != job.target.Profile {
			a.failPreflight(job, "The active host profile changed after review. Start a new preparation.")
			return
		}
		profile = activation.Active
	}
	if err := a.verifyPreflightHost(ctx, job.root, job.effective, profile, offer); err != nil {
		a.failPreflight(job, err.Error())
		return
	}
	if job.epoch != "" {
		a.mu.Lock()
		code, current := a.preflightHostTargetLocked(job, time.Now())
		current = current && a.preflightCurrentLocked(job) && job.view.Phase == "publishing"
		a.mu.Unlock()
		if !current {
			a.failPreflight(job, "The online world changed. Send a new Steam invitation from the current world.")
			return
		}
		offer.Connect = code
	}
	raw, err := json.Marshal(offer)
	if err != nil {
		a.failPreflight(job, "Could not encode the reviewed session.")
		return
	}
	link, expires, err := job.client.Publish(ctx, raw, private)
	if err != nil {
		a.failPreflight(job, "The session server could not publish the approved preparation.")
		return
	}
	a.mu.Lock()
	current := a.preflightCurrentLocked(job) && job.view.Phase == "publishing" && time.Now().Before(expires)
	if current && job.epoch != "" {
		_, current = a.preflightHostTargetLocked(job, time.Now())
	}
	if !current {
		a.counters["Session preparation publications superseded"]++
		a.mu.Unlock()
		a.revokePreflight(job.client, link)
		return
	}
	job.private = nil
	job.link, job.expires, job.view.Expires = link, expires, expires.Unix()
	message := "Session files are ready. Waiting for your guest."
	if job.view.AutoJoin {
		message = "Session files are ready. Keep this world open while your guest joins."
	}
	a.preflightPhaseLocked(job, "hostReady", message)
	a.mu.Unlock()
	a.trackPreflightGuests(job, link, digest)
}

func (a *App) trackPreflightGuests(job *preflightJob, link, digest string) {
	tick := time.NewTicker(3 * time.Second)
	defer tick.Stop()
	unavailable := false
	for {
		select {
		case <-job.ctx.Done():
			return
		case <-tick.C:
			count, err := job.client.Count(job.ctx, link, digest)
			a.mu.Lock()
			if !a.preflightCurrentLocked(job) {
				a.mu.Unlock()
				return
			}
			if err != nil {
				job.view.ReadyCount = 0
				a.counters["Session preparation readiness polls failed"]++
				if !unavailable {
					a.record(event{time.Now().UTC(), "warn", "Player Sync", "Could not check guest readiness. Retrying."})
				}
				unavailable = true
			} else {
				if count != job.view.ReadyCount {
					a.counters["Session preparation guest readiness changed"]++
				}
				job.view.ReadyCount = count
				unavailable = false
			}
			a.mu.Unlock()
		}
	}
}

func (a *App) reviewPreflightGuest(job *preflightJob, link string) {
	ctx, cancel := context.WithTimeout(job.ctx, 30*time.Second)
	defer cancel()
	raw, expires, err := job.client.Review(ctx, link)
	if err != nil || !time.Now().Before(expires) {
		a.failPreflight(job, "Could not receive the host’s session files. Ask the host for a fresh Steam invitation.")
		return
	}
	var offer preflightOffer
	if !decodeSessionJSON(raw, preflight.MaxManifestBytes, &offer) {
		a.failPreflight(job, "The preparation invitation has an unsupported manifest.")
		return
	}
	review, digest, err := preflightFilePlan(offer)
	if err != nil {
		var missing *missingSessionConfigError
		if errors.As(err, &missing) {
			a.sessionAudit("preparation settings missing", "warn", missing.Error())
			a.failPreflight(job, missing.Error())
			return
		}
		a.failPreflight(job, "The host’s preparation manifest failed validation.")
		return
	}
	var sharingDefault bool
	if job.nativeRelease == nil {
		sharingDefault = a.guestSharingDefault(ctx, job.root)
	} else {
		if offer.Connect == "" || syncDigest([]byte(offer.Connect)) != job.targetKey {
			a.failPreflight(job, "The host’s files belong to a different Steam invitation.")
			return
		}
		policy, err := readSessionSharingPolicy(ctx, job.root)
		if err != nil {
			a.failPreflight(job, "Could not read your saved inventory sharing setting.")
			return
		}
		sharingDefault = policy.share
		if offer.RequiresShare && !sharingDefault {
			a.failPreflight(job, "Your host requires inventory sharing. Change your multiplayer settings before joining.")
			return
		}
	}
	a.mu.Lock()
	if !a.preflightCurrentLocked(job) || job.view.Phase != "reviewing" {
		a.counters["Session preparation guest reviews superseded"]++
		a.mu.Unlock()
		return
	}
	job.offer, job.digest, job.expires = offer, digest, expires
	job.view.Required, job.view.Packages = review, offer.Packages
	job.view.Expires, job.view.RequiresShare = expires.Unix(), offer.RequiresShare
	job.view.SharingDefault = sharingDefault
	job.view.AutoJoin = offer.Connect != ""
	if job.nativeRelease == nil {
		a.preflightPhaseLocked(job, "guestReview", "Review the required files before preparing and launching Planet Crafter.")
		a.mu.Unlock()
		return
	}
	a.preflightPhaseLocked(job, "preparing", "Getting the host’s mods before Steam starts Planet Crafter.")
	a.mu.Unlock()
	a.preparePreflightGuest(job, offer, link, digest, sharingDefault, expires)
}

func (a *App) preparePreflightGuest(job *preflightJob, offer preflightOffer, link, digest string, share bool, expires time.Time) {
	ctx, cancel := context.WithDeadline(job.ctx, expires)
	defer cancel()
	cached, _, err := a.sessionCachePlan(ctx, offer.Manifest)
	if err != nil {
		a.failPreflight(job, "Could not verify the local session cache.")
		return
	}
	for _, file := range offer.Manifest.Files {
		if preflightLocalOnly(file) {
			delete(cached, file.SHA256)
		}
	}
	obtained, err := a.acquireLocalPreparationFiles(ctx, job.root, job.manager, offer.Manifest, offer.Packages, cached)
	if err != nil {
		a.failPreflight(job, "Could not verify local packages through the selected mod manager.")
		return
	}
	if sessionMenuHasLocalBuild(offer.Manifest.Files) {
		if err := verifyInstalledSessionMenu(offer.Manifest.Files, preparationFileIndex(offer.Manifest), obtained); err != nil {
			a.failPreflight(job, "Install the same ModConfMenu build as your host, then accept a fresh Steam invitation.")
			return
		}
	}
	for _, file := range offer.Manifest.Files {
		if _, _, local := sessionPackagePath(file.Path); local {
			// The stage reads complete independent packages from their
			// verified local installation, never from a session blob.
			delete(obtained, file.SHA256)
		}
	}
	files := maps.Clone(cached)
	if files == nil {
		files = make(map[string][]byte)
	}
	for hash, data := range obtained {
		if _, exists := files[hash]; !exists {
			files[hash] = data
		}
	}
	remaining := make(map[string]bool)
	var cachedBytes int64
	counted := make(map[string]bool)
	for _, file := range offer.Manifest.Files {
		if _, _, local := sessionPackagePath(file.Path); local {
			continue
		}
		if file.matches(files[file.SHA256]) {
			if !counted[file.SHA256] {
				cachedBytes += int64(len(cached[file.SHA256]))
				counted[file.SHA256] = true
			}
		} else if slices.Contains(offer.Private, file.SHA256) {
			remaining[file.SHA256] = true
		}
	}
	// Fetch private files and published packages independently after all
	// matching local bytes are identified. Neither worker changes files.
	var transfers sync.WaitGroup
	var published, downloaded map[string][]byte
	var publishedErr, downloadErr error
	transfers.Go(func() {
		published, publishedErr = a.acquirePublishedPreparationFiles(ctx, offer.Manifest, offer.Packages, files)
	})
	if len(remaining) != 0 {
		transfers.Go(func() {
			downloaded, downloadErr = job.client.Fetch(ctx, link, slices.Sorted(maps.Keys(remaining)))
		})
	}
	transfers.Wait()
	if publishedErr != nil {
		a.failPreflight(job, "Could not acquire published packages through the selected mod manager.")
		return
	}
	if downloadErr != nil || len(downloaded) != len(remaining) {
		a.failPreflight(job, "Could not download the remaining approved private files.")
		return
	}
	maps.Copy(files, published)
	var downloadBytes int64
	for hash, data := range downloaded {
		if !remaining[hash] {
			a.failPreflight(job, "The session server returned an unrequested file.")
			return
		}
		files[hash] = data
		downloadBytes += int64(len(data))
	}
	for _, file := range offer.Manifest.Files {
		if _, _, local := sessionPackagePath(file.Path); local {
			continue
		}
		if !file.matches(files[file.SHA256]) {
			if remaining[file.SHA256] || len(files[file.SHA256]) != 0 {
				a.failPreflight(job, "A required file does not match the reviewed manifest.")
			} else {
				a.failPreflight(job, "A required published package is unavailable at its locked version. Check the selected mod manager and repository access.")
			}
			return
		}
	}
	a.mu.Lock()
	if !a.preflightCurrentLocked(job) || job.view.Phase != "preparing" {
		a.counters["Session preparation guest downloads superseded"]++
		a.mu.Unlock()
		return
	}
	job.view.CacheBytes, job.view.DownloadBytes = cachedBytes, downloadBytes
	a.preflightPhaseLocked(job, "launching", "The approved files are verified. Launching the prepared game.")
	a.mu.Unlock()
	if job.nativeRelease != nil {
		err = a.prepareGuestForPlay(job.ctx, job.root, job.manager, offer.Manifest, files, share, offer.Connect, job)
	} else if a.preflightLaunchGuest != nil && offer.Connect == "" {
		err = a.preflightLaunchGuest(job.ctx, job.root, job.manager, offer.Manifest, files, share)
	} else {
		err = a.launchPreparationGuest(job.ctx, job.root, job.manager, offer.Manifest, files, share, offer.Connect)
	}
	if err != nil {
		var missing *guestPackageRequirementsError
		if errors.As(err, &missing) {
			a.failPreflight(job, missing.Error())
			return
		}
		if job.nativeRelease != nil {
			a.failPreflight(job, err.Error())
			return
		}
		a.failPreflight(job, "Planet Crafter did not confirm the prepared runtime. Review the game and Player Sync status before retrying.")
		return
	}
	if offer.Connect != "" {
		a.mu.Lock()
		if a.preflightCurrentLocked(job) && job.view.Phase == "launching" {
			a.preflightPhaseLocked(job, "guestReady", "Connected to your host’s world.")
		}
		a.mu.Unlock()
		if err := job.client.Ready(ctx, link, digest); err != nil {
			a.flag("Session preparation readiness notices failed", "warn", "Could not send guest readiness to the session server.")
		}
		return
	}
	if !a.reportPreflightReady(ctx, job, link, digest) {
		a.failPreflight(job, "The prepared game opened, but the session server could not report readiness to the host.")
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.preflightCurrentLocked(job) && job.view.Phase == "launching" {
		a.preflightPhaseLocked(job, "guestReady", "The host has been notified. Accept their fresh Steam invitation at the game menu.")
	}
}

func (a *App) reportPreflightReady(ctx context.Context, job *preflightJob, link, digest string) bool {
	for attempt := 0; attempt < 3 && ctx.Err() == nil; attempt++ {
		if err := job.client.Ready(ctx, link, digest); err == nil {
			return true
		}
		a.flag("Session preparation readiness notices failed", "warn", "Could not send guest readiness to the session server.")
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return false
			case <-time.After(time.Duration(attempt+1) * time.Second):
			}
		}
	}
	return false
}
