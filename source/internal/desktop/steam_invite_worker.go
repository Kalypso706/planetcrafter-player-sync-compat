package desktop

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"path"
	"strings"
	"time"
)

var errSteamInventory = errors.New("Player Sync could not verify the loaded plugins for this Steam invitation")

// Only exact approved host builds can participate in the loaded hash proof.
// Mandatory infrastructure uses the same implicit inclusion as the offer
// manifest. Known auxiliary DLLs are verified on disk without requiring a
// Chainloader entry. The guest's required transfer list is separate.
func steamHostInventoryHashes(profile, deployed []packItem) (map[string]bool, error) {
	files, err := reviewedHostRuntimeFiles(profile, deployed)
	if err != nil {
		return nil, err
	}
	return steamInviteHashes(files), nil
}

// This check authorizes installation file identities before reading metadata.
// A DLL declaration cannot make an unpinned file an approved host extra.
func reviewedHostRuntimeFiles(profile, deployed []packItem) ([]sessionFile, error) {
	target := packItemsByID(profile)
	seen := make(map[string]bool, len(deployed))
	files := make([]sessionFile, 0, len(deployed))
	bridge := modpackID(bridgeDLL)
	deployedByID := packItemsByID(deployed)
	menu := deployedByID["modconfmenu"].SHA256
	addon := deployedByID["modconfmenu.addon"].SHA256
	if err := validateSessionMenuPluginPair(menu, addon); err != nil {
		return nil, err
	}
	for _, item := range deployed {
		leaf := item.ID + ".dll"
		if item.ID == "" || modpackID(leaf) != item.ID || seen[item.ID] ||
			!modpackSHA256Pattern.MatchString(item.SHA256) {
			return nil, errors.New("the deployed host plugin inventory is ambiguous or unreadable")
		}
		seen[item.ID] = true
		dest := sessionHostDir + leaf
		if item.ID == "modconfmenu" || item.ID == "modconfmenu.addon" {
			dest = sessionMenuDir + leaf
		}
		companion := sessionCompanionForMenu(sessionFile{Path: dest, SHA256: item.SHA256}, menu)
		pin, reviewed := target[item.ID]
		if reviewed {
			if !packItemEnabled(pin, false) {
				return nil, fmt.Errorf("an excluded plugin is deployed on the host: %s", item.ID)
			}
			if (item.ID == bridge || item.ID == "modconfmenu") && !packItemEnabled(pin, true) {
				return nil, fmt.Errorf("a required session dependency is excluded from guests: %s", item.ID)
			}
			if pin.SHA256 != item.SHA256 {
				return nil, fmt.Errorf("the deployed plugin does not match the active profile pin: %s", item.ID)
			}
		} else if !companion && item.ID != bridge && item.ID != "modconfmenu" &&
			!approvedViewer(item.ID, item.SHA256) {
			return nil, fmt.Errorf("a deployed host plugin has no active profile pin: %s", item.ID)
		}
		if item.ID == bridge && launchBridgeVersion(setupInspection{InstalledSHA256: item.SHA256}) == "" {
			return nil, errors.New("the host requires the exact Player Sync bridge bundled with this desktop")
		}
		files = append(files, sessionFile{Path: dest, SHA256: item.SHA256})
	}
	if !seen[bridge] || !seen["modconfmenu"] {
		return nil, errors.New("the host requires deployed Player Sync and ModConfMenu plugins")
	}
	for _, item := range profile {
		if (item.Role == "required" || item.Role == "host-only") && !seen[item.ID] {
			return nil, fmt.Errorf("an active profile plugin is not deployed on the host: %s", item.ID)
		}
	}
	if len(files) > sessionMaxFiles {
		return nil, errors.New("the host exceeds the loaded plugin limit")
	}
	return files, nil
}

func snapshotSteamHostHashes(ctx context.Context, root, manager string, profile []packItem) (map[string]bool, error) {
	proof, _, err := snapshotSteamHostInventory(ctx, root, manager, profile)
	return proof.expected, err
}

func snapshotSteamHostInventory(ctx context.Context, root, manager string, profile []packItem) (runtimeInventory, map[string]modpackLocal, error) {
	if err := ctx.Err(); err != nil {
		return runtimeInventory{}, nil, err
	}
	inventory, err := scanModpackWithLinks(root, nil, allowVortexRead(manager))
	if err != nil || inventory.incomplete || len(inventory.warnings) != 0 {
		return runtimeInventory{}, nil, errors.New("the deployed host plugin inventory could not be verified")
	}
	proof, err := proveHostRuntime(ctx, root, manager, profile, inventory.files)
	return proof, inventory.files, err
}

func proveHostRuntime(ctx context.Context, root, manager string, profile []packItem, locs map[string]modpackLocal) (runtimeInventory, error) {
	deployed := make([]packItem, 0, len(locs))
	for _, id := range sortedModpackIDs(locs) {
		file := locs[id]
		if !file.verifiedRead() {
			return runtimeInventory{}, fmt.Errorf("could not verify one deployed copy of %s", id)
		}
		deployed = append(deployed, packItem{ID: id, SHA256: file.digest})
	}
	approved, err := reviewedHostRuntimeFiles(profile, deployed)
	if err != nil {
		return runtimeInventory{}, err
	}
	return proveDeployedRuntime(ctx, root, manager, locs, approved)
}

func (a *App) steamLoadedMatches(s *guestSession, needed map[string]bool) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	i := s.steam
	if s.view.Role == "host" && (a.steamInvitePresence.context.World != "hosting" ||
		a.steamInviteBridgeStatusLocked(time.Now()) != "ready") {
		return false
	}
	return a.sessionScopeLocked(s) && a.gameOpen && a.bindings.Session == i.game &&
		!a.bindings.Stale && time.Since(i.heartbeat) < 15*time.Second && steamInviteMatches(i.loaded, needed)
}

func (a *App) waitSteamLoadedInventory(ctx context.Context, s *guestSession) {
	wait, cancel := context.WithTimeout(ctx, 12*time.Second)
	defer cancel()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		a.mu.Lock()
		done := !a.sessionScopeLocked(s) ||
			(len(s.steam.loaded) > 0 && time.Since(s.steam.heartbeat) < 15*time.Second)
		a.mu.Unlock()
		if done {
			return
		}
		select {
		case <-wait.Done():
			return
		case <-tick.C:
		}
	}
}

func (a *App) runSteamInviteHost(h packExchangeHTTP, s *guestSession) {
	err := a.offerSteamInviteSession(h, s)
	a.completeGuestSession(s, err)
}

func (a *App) offerSteamInviteSession(h packExchangeHTTP, s *guestSession) error {
	if err := a.verifySessionInstallation(s, false); err != nil {
		return err
	}
	managerTarget, legacyLaunch, err := a.steamManagerTargetForOffer(s.ctx, s)
	if err != nil {
		a.sessionAudit("Steam manager offer held", "warn", err.Error())
		return err
	}
	effective := s.manager
	var items []packItem
	var revision string
	if managerTarget != nil {
		effective, items = managerTarget.review.manager, managerTarget.review.profile.Items
		if err := a.verifySteamManagerTarget(s.ctx, s, managerTarget); err != nil {
			a.sessionAudit("Steam manager offer held", "warn", err.Error())
			return err
		}
	} else {
		lib, reviewedRevision, err := loadPackLibrary(a.dir)
		if err != nil {
			return err
		}
		active := lib.Activations[s.root].Active
		if active == nil {
			return errors.New("Activate a host ModPack profile with the world’s required mods")
		}
		if legacyLaunch != nil {
			if !samePackTarget(legacyLaunch.legacyReview.profile, *active) {
				a.sessionAudit("Steam manager offer held", "warn", errSteamManagerHostHold.Error())
				return errSteamManagerHostHold
			}
			effective = legacyLaunch.legacyReview.manager
		}
		items, revision = active.Items, reviewedRevision
	}
	manifest, files, err := a.snapshotHostSession(s.ctx, s.root, effective, items)
	if err != nil {
		return err
	}
	digest, err := sessionManifestDigest(manifest)
	if err != nil {
		return err
	}
	proof, reviewedFiles, err := snapshotSteamHostInventory(s.ctx, s.root, effective, items)
	if err != nil {
		a.sessionAudit("Steam host inventory blocked", "warn", "The deployed host plugins did not match the active profile.")
		return err
	}
	expected := proof.expected
	if managerTarget != nil && !a.steamManagerFilesMatch(managerTarget, manifest, reviewedFiles, expected) ||
		legacyLaunch != nil && !maps.Equal(legacyLaunch.legacyReview.files, reviewedFiles) {
		a.sessionAudit("Steam manager offer held", "warn", errSteamManagerHostHold.Error())
		return errSteamManagerHostHold
	}
	a.auditRuntimeInventory("The Steam host's reviewed deployment", proof)
	boundReview := managerTarget != nil || legacyLaunch != nil
	hold := func() error {
		a.sessionAudit("Steam manager offer held", "warn", errSteamManagerHostHold.Error())
		return errSteamManagerHostHold
	}
	boundLocked := func(now time.Time) bool {
		switch {
		case managerTarget != nil:
			return a.steamManagerInviteCurrentLocked(s, managerTarget, now)
		case legacyLaunch != nil:
			return a.steamLegacyHostCurrentLocked(s, legacyLaunch, now)
		}
		return a.sessionScopeLocked(s)
	}
	validate := func(ctx context.Context) error {
		a.waitSteamLoadedInventory(ctx, s)
		if !a.steamLoadedMatches(s, expected) {
			a.sessionAudit("Steam host proof blocked", "warn", "The running host did not report the exact approved plugin builds.")
			if boundReview {
				return hold()
			}
			return errSteamInventory
		}
		if err := a.verifySteamHostSharing(s); err != nil {
			return err
		}
		if err := a.verifySessionInstallation(s, false); err != nil {
			return err
		}
		if managerTarget != nil {
			if err := a.verifySteamManagerTarget(ctx, s, managerTarget); err != nil {
				a.sessionAudit("Steam manager offer held", "warn", err.Error())
				return err
			}
		} else {
			_, current, err := loadPackLibrary(a.dir)
			if err != nil || revision != current {
				return errGuestSessionChanged
			}
			if legacyLaunch != nil {
				if err := legacyLaunch.legacyReview.verifyManager(ctx, s.root, s.manager); err != nil {
					a.sessionAudit("Steam manager offer held", "warn", errSteamManagerHostHold.Error())
					return errSteamManagerHostHold
				}
			}
		}
		deployed, err := scanModpackWithLinks(s.root, nil, allowVortexRead(effective))
		if err != nil || deployed.incomplete || len(deployed.warnings) != 0 || !maps.Equal(reviewedFiles, deployed.files) {
			a.sessionAudit("Steam host inventory changed", "warn", "The deployed DLLs changed after the Steam offer was reviewed.")
			if boundReview {
				return hold()
			}
			return errSteamInventory
		}
		if err := a.verifyHostSession(ctx, s.root, effective, items, manifest); err != nil {
			if boundReview {
				return hold()
			}
			return err
		}
		if boundReview {
			a.mu.Lock()
			current := boundLocked(time.Now())
			a.mu.Unlock()
			if !current {
				return hold()
			}
		}
		return nil
	}
	if err := validate(s.ctx); err != nil {
		return err
	}
	code := sessionCodePrefix + newPackInvite()
	a.mu.Lock()
	if !boundLocked(time.Now()) {
		a.mu.Unlock()
		if boundReview {
			return hold()
		}
		return errGuestSessionChanged
	}
	s.steam.drop = newFriendDropLink(a, s, friendDropTransport{exchange: h, localOnly: a.sessionLocalOnly}, code, digest)
	drop := s.steam.drop
	a.mu.Unlock()
	return sessionOffer(s.ctx, h, code, manifest, files, sessionHostHooks{
		LocalOnly: a.sessionLocalOnly,
		Delivery:  drop,
		Offered: func(expires time.Time) {
			var queued bool
			a.mu.Lock()
			if a.sessionScopeLocked(s) {
				steam := s.steam
				if a.steamInvitePresence.context.Enforce != steam.requiresShare {
					a.counters["Steam invitation host sharing policy changed"]++
					a.stopSteamHostPeerLocked(s, errSteamSharingChanged.Error(), time.Now())
					a.mu.Unlock()
					return
				}
				if !boundLocked(time.Now()) {
					s.view.Phase, s.view.Message = "failed", errSteamManagerHostHold.Error()
					steam.hostUnavailable = true
					a.queueSteamHostUnavailableLocked(s, time.Now())
					s.cancel()
					a.mu.Unlock()
					a.sessionAudit("Steam manager offer held", "warn", errSteamManagerHostHold.Error())
					return
				}
				steam.deadline = minTime(steam.deadline, expires)
				frame := steamInviteFrame{Version: steamInviteFrameVersion, Kind: "offer", ID: steam.native.ID,
					Expires: steam.deadline.Unix(), Manifest: digest, Code: code, Target: steam.target,
					Epoch: steam.hostEpoch, RequireShare: steam.requiresShare}
				steam.manifest, steam.expected = digest, expected
				steam.offer = &frame
				steam.tx = steamInvitePacket(steam.native.Peer, frame)
				queued = steam.tx != nil
				s.view.Phase, s.view.Message = "waiting", "Waiting for the guest to verify the Steam invitation."
				s.view.Required = guestSessionFiles(manifest.Files, false)
				s.view.HostSettings = guestSessionSettings(manifest.Files, "offered")
				s.view.Expires = steam.deadline.Unix()
				if !queued {
					s.cancel()
				}
			}
			a.mu.Unlock()
			if queued {
				a.sessionAudit("Steam offer queued", "info", "Queued a one-time offer for the approved Steam peer.")
			}
		},
		AnswerClaimed: func(ctx context.Context) error {
			a.mu.Lock()
			err := a.claimSteamHostAnswerLocked(ctx, s, time.Now())
			a.mu.Unlock()
			if err == nil && boundReview {
				// Revalidate after the peer claims its offer and before it
				// receives any file. A deploy may have changed while waiting.
				return validate(ctx)
			}
			return err
		},
		Validate: validate,
		AcceptDeparture: func(now time.Time) bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return boundLocked(now) && a.acceptSteamGuestDepartureLocked(s, now)
		},
		Ready: func(receipt sessionReceipt) {
			a.mu.Lock()
			if boundLocked(time.Now()) {
				s.steam.offer, s.steam.tx = nil, nil
				s.view.Phase, s.view.Message = "running", "The Steam guest verified the temporary session."
				s.view.ReadyUntil, s.view.Expires = receipt.Expires, receipt.Expires
			}
			a.mu.Unlock()
		},
		Audit: func(event string) { a.sessionAudit(event, "info", "Steam invitation "+event+".") },
	})
}

func (a *App) runSteamInviteGuest(h packExchangeHTTP, s *guestSession, code string) {
	err := a.joinSteamInviteSession(h, s, code)
	a.completeGuestSession(s, err)
}

func steamInviteRequiredPlugins(manifest sessionManifest) []packItem {
	var items []packItem
	for _, file := range manifest.Files {
		if !strings.HasPrefix(file.Path, sessionHostDir) && !strings.HasPrefix(file.Path, sessionMenuDir) &&
			!strings.HasPrefix(file.Path, sessionPackageDir) {
			continue
		}
		if id := modpackID(path.Base(file.Path)); id != "" {
			items = append(items, packItem{ID: id, SHA256: file.SHA256, Role: "required"})
		}
	}
	return items
}

var errSteamGuestNeedsHostProfile = errors.New("Close Planet Crafter, then accept a fresh Steam invitation so Player Sync can load the host’s mods first.")

func (a *App) joinSteamInviteSession(h packExchangeHTTP, s *guestSession, code string) error {
	if err := a.verifySessionInstallation(s, false); err != nil {
		return err
	}
	_, revision, err := loadPackLibrary(a.dir)
	if err != nil {
		return err
	}
	var manifest sessionManifest
	var items []packItem
	var preparedStage sessionStage
	var running steamGuestReuse
	var settingsTransfer *steamInviteSettingsTransfer
	var settingsApplied bool
	var settingsDownloadBytes int64
	hold := func() error {
		a.sessionAudit("Steam guest needs host profile", "warn", errSteamGuestNeedsHostProfile.Error())
		return errSteamGuestNeedsHostProfile
	}
	validateSelection := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := a.verifySessionInstallation(s, false); err != nil {
			return err
		}
		_, current, err := loadPackLibrary(a.dir)
		if err != nil || current != revision {
			return errGuestSessionChanged
		}
		return ctx.Err()
	}
	validate := func(ctx context.Context) error {
		if err := validateSelection(ctx); err != nil {
			return err
		}
		if settingsApplied {
			if err := a.verifyHostSession(ctx, s.root, s.manager, items, running.baseline); err != nil {
				return err
			}
			return a.verifySteamInviteSettings(ctx, s, settingsTransfer)
		}
		if preparedStage.Root != "" {
			_, err := a.verifyPreparedGuestReuse(ctx, s, s.steam.manifest, false)
			return err
		}
		return a.validateSteamGuestReuse(ctx, s, running, manifest, items)
	}
	a.mu.Lock()
	drop := s.steam.drop
	a.mu.Unlock()
	return sessionJoin(s.ctx, h, code, sessionGuestHooks{
		LocalOnly: a.sessionLocalOnly,
		Delivery:  drop,
		Review: func(ctx context.Context, offered sessionManifest) ([]string, error) {
			digest, err := sessionManifestDigest(offered)
			if err != nil || digest != s.steam.manifest {
				return nil, errSessionData
			}
			manifest = offered
			a.noteGuestHistoryManifest(s, offered)
			items = steamInviteRequiredPlugins(manifest)
			if s.preparation != nil {
				a.waitSteamLoadedInventory(ctx, s)
				preparedStage, err = a.verifyPreparedGuestReuse(ctx, s, digest, true)
				if err != nil {
					a.sessionAudit("prepared guest reuse rejected", "warn", "The prepared game or files changed before the Steam invitation could be verified.")
					return nil, err
				}
				return nil, nil
			}
			if err := a.waitSteamGuestStartupInventory(ctx, s); err != nil {
				return nil, err
			}
			running, err = a.reviewSteamGuestReuse(ctx, s, manifest, items)
			if err != nil {
				return nil, err
			}
			if running.kind == steamReuseExact {
				return nil, nil
			}
			a.auditSteamGuestDifference(running.kind)
			if running.kind == steamReuseSettingsDifference && running.live.stage.Root == "" {
				settingsTransfer = steamInviteSettingsReview(manifest, running.baseline, running.proof.expected)
			}
			if settingsTransfer == nil {
				return nil, hold()
			}
			// The running bridge can apply this one settings change in memory.
			// An invitation received by an open game never downloads DLLs.
			if !a.sessionUpdate(s, func(v *guestSessionView) {
				v.Phase, v.Message = "syncing", "Preparing temporary host settings."
				v.Required = guestSessionFiles(manifest.Files, false)
				v.HostSettings = guestSessionSettings(manifest.Files, "offered")
			}) {
				return nil, errGuestSessionChanged
			}
			return []string{settingsTransfer.wanted.SHA256}, nil
		},
		Prepare: func(ctx context.Context, m sessionManifest, downloads map[string][]byte) (sessionPrepared, error) {
			if settingsTransfer != nil {
				revalidate := func(ctx context.Context) error {
					if err := validateSelection(ctx); err != nil {
						return err
					}
					return a.verifyHostSession(ctx, s.root, s.manager, items, running.baseline)
				}
				var err error
				settingsApplied, err = a.applySteamInviteSettings(ctx, s, settingsTransfer, nil, downloads, revalidate)
				if err != nil {
					return sessionPrepared{}, err
				}
				if !settingsApplied {
					return sessionPrepared{}, hold()
				}
				settingsDownloadBytes = int64(len(downloads[settingsTransfer.wanted.SHA256]))
			}
			if err := validate(ctx); err != nil {
				return sessionPrepared{}, err
			}
			a.mu.Lock()
			if !a.sessionScopeLocked(s) {
				a.mu.Unlock()
				return sessionPrepared{}, errGuestSessionChanged
			}
			if running.live.stage.Root != "" {
				if err := a.adoptSteamRetainedRunLocked(s, running); err != nil {
					a.mu.Unlock()
					return sessionPrepared{}, err
				}
			}
			if preparedStage.Root != "" {
				s.steam.expected = s.preparation.expected
			} else {
				s.steam.expected = running.proof.expected
			}
			a.mu.Unlock()
			if preparedStage.Root != "" {
				a.sessionAudit("prepared guest runtime reused", "info", "Verified the prepared files for the current Steam invitation without another launch.")
				return preparedSessionProof(preparedStage.Digest, preparedStage.UI), nil
			}
			a.auditRuntimeInventory("The running Steam guest deployment", running.proof)
			if running.live.stage.Root != "" {
				a.sessionAudit("Steam retained guest runtime reused", "info", "Verified the running temporary files for the new Steam invitation without another launch.")
				return preparedSessionProof(running.live.stage.Digest, running.live.stage.UI), nil
			}
			a.sessionAudit("Steam running guest reused", "info", "Verified the running game for the Steam invitation without another launch.")
			return sessionPrepared{RuntimeDigest: sessionFilesDigest(m.Files)}, nil
		},
		Validate: validate,
		ReturnedToMenu: func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return a.guestSession == s && s.view.ReturnedToMenu
		},
		Ready: func(receipt sessionReceipt) {
			status := "matched"
			if settingsApplied {
				status = "temporary"
			} else if preparedStage.Root != "" {
				status = "staged"
			}
			settings := guestSessionSettings(manifest.Files, status)
			updated := a.sessionUpdate(s, func(v *guestSessionView) {
				v.Phase, v.Message = "joining", "The signed session is ready. Waiting for Planet Crafter to resume the invitation."
				if settingsApplied {
					v.Message = "The signed session is ready. Waiting for Planet Crafter to resume the invitation with the temporary host settings."
					v.DownloadBytes = settingsDownloadBytes
				}
				v.ReadyUntil = receipt.Expires
				v.HostSettings = settings
			})
			if updated {
				if status == "matched" && settings.Count > 0 {
					a.sessionAudit("gameplay settings matched", "info", fmt.Sprintf("Verified settings for %d mods in the current guest profile against the host offer.", settings.Count))
				}
				a.retainSteamGuestCache(s, manifest, running, preparedStage)
			}
		},
		Audit: func(event string) { a.sessionAudit(event, "info", "Steam invitation "+event+".") },
	})
}
