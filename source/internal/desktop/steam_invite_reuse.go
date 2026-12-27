package desktop

import (
	"context"
	"errors"
	"maps"
	"path"
	"time"
)

const (
	steamGuestEvidenceWait        = 15 * time.Second
	steamGuestEvidencePoll        = 750 * time.Millisecond
	steamGuestStartupEvidenceWait = 90 * time.Second
)

var errSteamGuestDeploymentUnverified = errors.New("Player Sync could not verify the running Planet Crafter deployment. Check your deployed profile and accept a fresh Steam invitation")

type steamGuestReuseKind uint8

const (
	steamReuseInventoryUnavailable steamGuestReuseKind = iota
	steamReuseDeploymentUnverified
	steamReuseExact
	steamReusePluginDifference
	steamReuseSettingsDifference
	steamReuseAssetDifference
)

func (kind steamGuestReuseKind) differs() bool {
	return kind == steamReusePluginDifference || kind == steamReuseSettingsDifference || kind == steamReuseAssetDifference
}

type steamGuestRunEvidence struct {
	root, game, self string
	polled           time.Time
	share, menu      bool
	loaded           []string
	stage            sessionStage
}

func (e steamGuestRunEvidence) sameRuntime(next steamGuestRunEvidence) bool {
	return e.root == next.root && e.game == next.game && e.self == next.self &&
		e.stage.Root == next.stage.Root && e.stage.Digest == next.stage.Digest &&
		e.stage.hostManifest == next.stage.hostManifest && e.stage.launched == next.stage.launched
}

type steamGuestReuse struct {
	kind       steamGuestReuseKind
	live       steamGuestRunEvidence
	proof      runtimeInventory
	files      map[string]modpackLocal
	projection string
	baseline   sessionManifest
}

func (r steamGuestReuse) confirmsDifference(previous steamGuestReuse) bool {
	return r.kind.differs() && r.kind == previous.kind && r.live.sameRuntime(previous.live) &&
		r.live.polled.After(previous.live.polled) && r.live.share == previous.live.share &&
		maps.Equal(r.proof.expected, previous.proof.expected) &&
		maps.Equal(r.files, previous.files) && r.projection == previous.projection
}

// Caller holds App.mu. Accepted Steam polls provide the identity, sharing
// choice and loaded hashes for the game that actually received the invitation.
func (a *App) steamGuestRunEvidenceLocked(s *guestSession, now time.Time) (steamGuestRunEvidence, error) {
	if s.steam == nil || !a.sessionScopeLocked(s) || !now.Before(s.steam.deadline) {
		return steamGuestRunEvidence{}, errGuestSessionChanged
	}
	live := a.steamInvitePresence
	i := s.steam
	if !a.currentSteamGameEvidenceLocked(now) || live.self != i.self ||
		live.session != i.originalGame || i.game != i.originalGame || !live.polled.Equal(i.heartbeat) {
		return steamGuestRunEvidence{}, errSteamInventory
	}
	if i.requiresShare && !live.context.Share {
		return steamGuestRunEvidence{}, errSteamGuestSharingDisabled
	}
	if !live.hasInventory || len(i.loaded) == 0 {
		return steamGuestRunEvidence{}, errSteamInventory
	}
	var stage sessionStage
	if a.runtimeRoot != "" {
		switch a.runtimeRoot {
		case s.retainedStage.Root:
			stage = s.retainedStage
		case s.stage.Root:
			stage = s.stage
		}
		if s.cleaning || !stage.launched || stage.hostManifest == "" {
			return steamGuestRunEvidence{}, errSteamGuestDeploymentUnverified
		}
	}
	return steamGuestRunEvidence{
		root: live.root, game: live.session, self: live.self, polled: live.polled,
		share: live.context.Share, menu: live.context.Phase == "menu" && live.context.World == "other",
		loaded: i.loaded, stage: stage,
	}, nil
}

func (a *App) steamGuestRunEvidence(s *guestSession) (steamGuestRunEvidence, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.steamGuestRunEvidenceLocked(s, time.Now())
}

// Only the first inventory report may receive the cold startup allowance.
// Caller holds App.mu and checks the absolute offer deadline on every sample.
func (a *App) steamGuestStartupInventoryLocked(s *guestSession, now time.Time) (waiting bool, share bool, err error) {
	i, p := s.steam, a.steamInvitePresence
	if i == nil || s.view.Role != "guest" || s.view.Phase != "preparing" ||
		!a.sessionScopeLocked(s) || !now.Before(i.deadline) {
		return false, false, errGuestSessionChanged
	}
	if !a.currentSteamGameEvidenceLocked(now) || !p.heldTicket || p.self != i.self ||
		p.session != i.originalGame || i.game != i.originalGame || !p.polled.Equal(i.heartbeat) ||
		i.resumed || i.grantGame != "" || i.native.Connect == "" ||
		p.context.World != "other" || p.context.Epoch != "" {
		return false, false, errSteamInventory
	}
	if !p.context.policyKnown {
		return false, false, errSteamGuestSharing
	}
	if i.requiresShare && !p.context.Share {
		return false, false, errSteamGuestSharingDisabled
	}
	if p.context.Phase == "menu" {
		return false, p.context.Share, nil
	}
	if i.observedMenu || p.context.Phase != "loading" {
		return false, false, errSteamInventory
	}
	return !i.startupLoaded && !p.hasInventory && len(i.loaded) == 0, p.context.Share, nil
}

func (a *App) auditSteamGuestStartupWait(s *guestSession, outcome, level, message string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := time.Now()
	counter := "Temporary session Steam guest startup inventory wait " + outcome
	a.counters[counter]++
	a.record(event{now.UTC(), level, "Player Sync", message})
	if a.guestSession == s && s.view.Phase == "preparing" && a.sessionScopeLocked(s) {
		a.workflowCaptureLocked(counter, now)
	}
}

func (a *App) waitSteamGuestStartupInventory(ctx context.Context, s *guestSession) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	now := time.Now()
	a.mu.Lock()
	waiting, originalShare, _ := a.steamGuestStartupInventoryLocked(s, now)
	if !waiting {
		a.mu.Unlock()
		return nil
	}
	deadline := minTime(now.Add(steamGuestStartupEvidenceWait), s.steam.deadline)
	s.view.Message = "Waiting for Planet Crafter to finish starting and verify its loaded mods."
	a.mu.Unlock()
	a.auditSteamGuestStartupWait(s, "started", "info", "Planet Crafter is still starting with this Steam invitation.")

	wait, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	poll := time.NewTicker(steamGuestEvidencePoll)
	defer poll.Stop()
	for {
		select {
		case <-wait.Done():
			if err := ctx.Err(); err != nil {
				a.auditSteamGuestStartupWait(s, "interrupted", "info", "The invitation ended before startup verification finished.")
				return err
			}
			a.auditSteamGuestStartupWait(s, "expired", "warn", "Planet Crafter did not finish startup verification in time.")
			return errSteamInventory
		case <-poll.C:
			if wait.Err() != nil {
				continue
			}
		}
		a.mu.Lock()
		stillWaiting, share, err := a.steamGuestStartupInventoryLocked(s, time.Now())
		a.mu.Unlock()
		if err == nil && share != originalShare {
			err = errSteamGuestSharing
		}
		if err != nil {
			a.auditSteamGuestStartupWait(s, "interrupted", "warn", "The game no longer confirms the original Steam invitation during startup.")
			return err
		}
		if !stillWaiting {
			a.auditSteamGuestStartupWait(s, "completed", "info", "Planet Crafter reached the menu or reported its loaded inventory.")
			return nil
		}
	}
}

// Compare canonical, verified records. A local control or comment cannot
// enter the projected gameplay settings returned by the manifest snapshot.
func steamGuestManifestDifference(local, offered []sessionFile) steamGuestReuseKind {
	incoming := make(map[string]sessionFile, len(offered))
	for _, f := range offered {
		incoming[f.Path] = f
	}
	kind := steamReuseExact
	mark := func(f sessionFile) {
		switch {
		case runtimePluginPath(f.Path) || f.Path == sessionMenuPatcher:
			kind = steamReusePluginDifference
		case sessionConfigForPath(f.Path) == nil && kind != steamReusePluginDifference:
			kind = steamReuseAssetDifference
		case kind == steamReuseExact:
			kind = steamReuseSettingsDifference
		}
	}
	for _, f := range local {
		if incoming[f.Path] != f {
			mark(f)
		}
		delete(incoming, f.Path)
	}
	for _, f := range incoming {
		mark(f)
	}
	return kind
}

// A missing, additional or different plugin on disk is only a restart reason
// when the bridge attests to all of the actual runtime DLLs for this process.
// The actual file records here cannot approve or supply host files.
func steamGuestDeployedDLLs(files map[string]modpackLocal, offered []packItem) ([]sessionFile, bool) {
	if len(files) == 0 || len(files) > sessionMaxFiles ||
		launchBridgeVersion(setupInspection{InstalledSHA256: files[modpackID(bridgeDLL)].digest}) == "" {
		return nil, false
	}
	approved := make([]sessionFile, 0, len(files))
	target := packItemsByID(offered)
	different := false
	for id, f := range files {
		if !f.verifiedRead() || !modpackSHA256Pattern.MatchString(f.digest) {
			return nil, false
		}
		name := sessionHostDir + path.Base(f.path)
		if id == "modconfmenu" || id == "modconfmenu.addon" {
			name = sessionMenuDir + path.Base(f.path)
		}
		approved = append(approved, sessionFile{Path: name, SHA256: f.digest})
		pin, required := target[id]
		if !required && f.copies == 1 && approvedViewer(id, f.digest) {
			continue
		}
		different = different || !required || pin.SHA256 != f.digest
	}
	for id := range target {
		if _, deployed := files[id]; !deployed {
			different = true
		}
	}
	return approved, different
}

func (a *App) inspectSteamGuestReuse(ctx context.Context, s *guestSession, manifest sessionManifest, items []packItem) (steamGuestReuse, error) {
	live, err := a.steamGuestRunEvidence(s)
	if err != nil {
		switch err {
		case errSteamInventory:
			return steamGuestReuse{kind: steamReuseInventoryUnavailable}, nil
		case errSteamGuestDeploymentUnverified:
			return steamGuestReuse{kind: steamReuseDeploymentUnverified}, nil
		default:
			return steamGuestReuse{}, err
		}
	}
	result := steamGuestReuse{live: live}
	if live.stage.Root != "" {
		result = a.inspectSteamRetainedRun(ctx, result, manifest)
	} else {
		result = a.inspectSteamBaseRun(ctx, s, result, manifest, items)
	}
	if err := ctx.Err(); err != nil {
		return steamGuestReuse{}, err
	}
	if result.kind == steamReuseExact || result.kind.differs() {
		next, err := a.steamGuestRunEvidence(s)
		if err == errGuestSessionChanged || err == errSteamGuestSharingDisabled {
			return steamGuestReuse{}, err
		}
		if err != nil || !live.sameRuntime(next) || live.share != next.share ||
			!steamInviteMatches(next.loaded, result.proof.expected) {
			return steamGuestReuse{kind: steamReuseInventoryUnavailable}, nil
		}
		result.live = next
	}
	return result, nil
}

func (a *App) inspectSteamBaseRun(ctx context.Context, s *guestSession, result steamGuestReuse, manifest sessionManifest, items []packItem) steamGuestReuse {
	local, err := scanModpackWithLinks(s.root, nil, allowVortexRead(s.manager))
	if err != nil || local.incomplete || len(local.warnings) != 0 {
		result.kind = steamReuseDeploymentUnverified
		return result
	}
	actual, different := steamGuestDeployedDLLs(local.files, items)
	if actual == nil {
		result.kind = steamReuseDeploymentUnverified
		return result
	}
	if approvedViewer(sessionViewerID, local.files[sessionViewerID].digest) && !a.profileAllowsViewer(s.root) {
		different = true
	}
	if different {
		result.proof, err = proveDeployedRuntime(ctx, s.root, s.manager, local.files, actual)
	} else {
		// Preserve the reviewed menu/dependency checks on the reuse path.
		result.proof, err = proveHostRuntime(ctx, s.root, s.manager, items, local.files)
	}
	if err != nil {
		result.kind = steamReuseDeploymentUnverified
		return result
	}
	if !steamInviteMatches(result.live.loaded, result.proof.expected) {
		result.kind = steamReuseInventoryUnavailable
		return result
	}
	result.files = local.files
	if different {
		result.kind = steamReusePluginDifference
		return result
	}
	projection, _, err := snapshotSessionManifestWithPackages(ctx, s.root, s.manager, items, false, a.dir)
	if err != nil {
		// A valid host asset can have a definitively different local copy
		// even when that copy cannot form a valid local manifest.
		result.kind, result.projection = steamGuestObservedAssetDifference(ctx, s, manifest, local.files)
		return result
	}
	result.projection = sessionFilesDigest(projection.Files)
	result.kind = steamGuestManifestDifference(projection.Files, manifest.Files)
	if result.kind == steamReuseSettingsDifference {
		result.baseline = projection
	}
	return result
}

func (a *App) inspectSteamRetainedRun(ctx context.Context, result steamGuestReuse, manifest sessionManifest) steamGuestReuse {
	stage := result.live.stage
	var signed []sessionFile
	for _, f := range stage.files {
		if sessionManifestPath(f.Path) {
			signed = append(signed, f)
		}
	}
	if sessionFilesDigest(signed) != stage.hostManifest || a.verifySessionStage(ctx, stage) != nil {
		result.kind = steamReuseDeploymentUnverified
		return result
	}
	proof, err := a.proveStagedRuntime(ctx, stage)
	if err != nil {
		result.kind = steamReuseDeploymentUnverified
		return result
	}
	if !steamInviteMatches(result.live.loaded, proof.expected) {
		result.kind = steamReuseInventoryUnavailable
		return result
	}
	result.proof, result.projection = proof, stage.hostManifest
	result.kind = steamGuestManifestDifference(signed, manifest.Files)
	return result
}

func (a *App) reviewSteamGuestReuse(ctx context.Context, s *guestSession, manifest sessionManifest, items []packItem) (steamGuestReuse, error) {
	wait, cancel := context.WithTimeout(ctx, steamGuestEvidenceWait)
	defer cancel()
	poll := time.NewTicker(steamGuestEvidencePoll)
	defer poll.Stop()
	var previous steamGuestReuse
	waitedForEvidence := false
	for {
		result, err := a.inspectSteamGuestReuse(wait, s, manifest, items)
		if err != nil && wait.Err() == nil {
			return steamGuestReuse{}, err
		}
		if wait.Err() == nil {
			if result.kind == steamReuseExact || result.confirmsDifference(previous) {
				if waitedForEvidence {
					a.sessionAudit("Steam running guest evidence recovered", "info", "The running game supplied complete evidence for the Steam invitation.")
				}
				return result, nil
			}
			if !result.kind.differs() && !waitedForEvidence {
				waitedForEvidence = true
				a.sessionUpdate(s, func(v *guestSessionView) {
					if v.Phase == "preparing" || v.Phase == "syncing" {
						v.Message = "Waiting for Planet Crafter to finish verifying its loaded mods and settings."
					}
				})
			}
			previous = result
		}
		select {
		case <-wait.Done():
			if err := ctx.Err(); err != nil {
				return steamGuestReuse{}, err
			}
			if previous.kind == steamReuseDeploymentUnverified {
				a.sessionAudit("Steam running guest deployment unverified", "warn", errSteamGuestDeploymentUnverified.Error()+".")
				return steamGuestReuse{}, errSteamGuestDeploymentUnverified
			}
			a.sessionAudit("Steam running guest inventory unavailable", "warn", "A complete and stable loaded inventory was unavailable. Player Sync left Planet Crafter open.")
			return steamGuestReuse{}, errSteamInventory
		case <-poll.C:
		}
	}
}

func (a *App) auditSteamGuestDifference(kind steamGuestReuseKind) {
	switch kind {
	case steamReusePluginDifference:
		a.sessionAudit("Steam running guest plugin difference", "info", "Verified that the running guest has a different set of plugin files from the host.")
	case steamReuseSettingsDifference:
		a.sessionAudit("Steam running guest gameplay settings difference", "info", "Verified that the running guest has different gameplay settings from the host.")
	case steamReuseAssetDifference:
		a.sessionAudit("Steam running guest asset difference", "info", "Verified that the running guest has different session assets from the host.")
	}
}

// Called after the host accepts the guest's signed readiness receipt. The
// cache borrows the verified file records and cannot authorize a later join.
func (a *App) retainSteamGuestCache(s *guestSession, m sessionManifest, running steamGuestReuse, prepared sessionStage) {
	files := guestCacheFiles(m)
	if len(files) == 0 {
		return
	}
	digest := sessionFilesDigest(m.Files)
	a.mu.Lock()
	current := a.sessionScopeLocked(s) && s.steam != nil && s.steam.manifest == digest &&
		s.view.Role == "guest" && (s.view.Phase == "joining" || s.view.Phase == "running")
	a.mu.Unlock()
	if !current {
		a.sessionAudit("guest cache scope changed", "info", "The guest invitation changed before its mod files could be retained.")
		return
	}
	if prepared.Root == "" {
		if running.kind != steamReuseExact {
			return
		}
		prepared = running.live.stage
	}
	if prepared.Root != "" {
		if prepared.launched && prepared.hostManifest == digest {
			a.queueStagedGuestCache(prepared, files)
		}
		return
	}
	if running.live.root != s.root {
		return
	}
	a.queueGuestCacheRetention(files, func(ctx context.Context, eligible []sessionFile) error {
		root, err := openLocalInstallRoot(s.root)
		if err != nil {
			return err
		}
		defer root.Close()
		var links *vortexLinkInventory
		if allowVortexRead(s.manager) {
			links = currentVortexLinks(root)
			defer links.close()
		}
		return a.retainGuestCacheFiles(ctx, eligible, func(ctx context.Context, f sessionFile) ([]byte, error) {
			id := modpackID(path.Base(f.Path))
			loc := running.files[id]
			if !loc.verifiedRead() || loc.digest != f.SHA256 || modpackID(path.Base(loc.path)) != id {
				return nil, errSteamGuestDeploymentUnverified
			}
			return sessionSourceFile(ctx, root, links, loc.path, f.Size)
		})
	})
}

// Revalidate the chosen profile on the worker. A signed runtime receipt can
// never move to another deployment, even when the replacement has the same mods.
func (a *App) validateSteamGuestReuse(ctx context.Context, s *guestSession, expected steamGuestReuse, manifest sessionManifest, items []packItem) error {
	actual, err := a.reviewSteamGuestReuse(ctx, s, manifest, items)
	if err != nil {
		return err
	}
	if actual.kind != steamReuseExact || !expected.live.sameRuntime(actual.live) ||
		!maps.Equal(actual.proof.expected, expected.proof.expected) || !maps.Equal(actual.files, expected.files) {
		return errSteamGuestDeploymentUnverified
	}
	return nil
}

// Caller holds App.mu. The fresh invitation adopts cleanup ownership only
// after its exact manifest and the current runtime have been verified.
func (a *App) adoptSteamRetainedRunLocked(s *guestSession, expected steamGuestReuse) error {
	live, err := a.steamGuestRunEvidenceLocked(s, time.Now())
	if err != nil {
		return err
	}
	if !expected.live.sameRuntime(live) || !live.menu || live.stage.Root == "" ||
		s.retainedStage.Root != live.stage.Root || s.stage.Root != "" ||
		!steamInviteMatches(live.loaded, expected.proof.expected) {
		return errSteamGuestDeploymentUnverified
	}
	s.stage, s.retainedStage = s.retainedStage, sessionStage{}
	s.shareManifest = live.share
	return nil
}
