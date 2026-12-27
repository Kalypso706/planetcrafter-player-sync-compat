package desktop

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"time"
)

var errSteamManagerHostHold = errors.New("The running host no longer matches its reviewed manager profile. Close Planet Crafter, confirm the deployed profile in Game setup, and choose Host in Player Sync again.")

// One exact deployment belongs to one authenticated game process. Manager
// Host keeps it on the launch job. A verified external launch can publish a
// single binding on App. It is never overwritten while that process lives.
type steamManagerInviteTarget struct {
	selected, game, self string
	launch               *hostLaunchJob
	review               *managerHostTarget
	expected             map[string]bool
	external             bool
}

// The caller holds a.mu. This check deliberately does not touch a mod manager
// or the filesystem. The offer worker rechecks that evidence off the UI thread.
func (a *App) steamManagerInviteCurrentLocked(s *guestSession, target *steamManagerInviteTarget, now time.Time) bool {
	if target == nil || target.review == nil || a.hostLaunch != target.launch ||
		!a.steamHostPeerBoundLocked(s, now) || target.review.root != s.root || target.selected != s.manager ||
		target.game != s.steam.originalGame || target.self != s.steam.self ||
		!steamInviteMatches(s.steam.loaded, target.expected) {
		return false
	}
	if target.external {
		return a.steamManagerHost == target &&
			a.steamExternalSelectionMatchesLocked(s, target.review.selection, now)
	}
	launch := target.launch
	return launch != nil && launch.managerSource && launch.managerReview == target.review &&
		launch.game == target.game && launch.view.Phase == "hosting" && a.hostLaunchScopeLocked(launch)
}

func (a *App) steamHostPeerBoundLocked(s *guestSession, now time.Time) bool {
	i, p := s.steam, a.steamInvitePresence
	return i != nil && s.view.Role == "host" && a.sessionScopeLocked(s) &&
		p.root == s.root && p.session == i.originalGame && p.session == i.game && p.self == i.self &&
		p.context.World == "hosting" && p.context.Phase == "hosting" &&
		p.context.Epoch == i.hostEpoch && p.context.Target == i.target &&
		p.context.Enforce == i.requiresShare && a.steamInviteBridgeStatusLocked(now) == "ready" &&
		now.Sub(i.heartbeat) < steamInvitePollMaxAge
}

// A nil target selects the existing legacy workflow. A host that used a
// verified manager launch must use its original review even if an unrelated
// ModPack has since become active. The caller handles legacy pin checks.
func (a *App) steamManagerTargetForOffer(ctx context.Context, s *guestSession) (*steamManagerInviteTarget, *hostLaunchJob, error) {
	managed := supportedInitializationManager(s.manager) ||
		s.manager == "modconfmenu" && setupVortexMarkers(s.root)
	a.mu.Lock()
	if a.steamHostPeerBoundLocked(s, time.Now()) {
		a.retirePriorHostLaunchLocked(time.Now())
	}
	launch := a.hostLaunch
	if launch != nil && launch.managerSource && (launch.form.Root == s.root ||
		launch.game != "" && launch.game == s.steam.originalGame) {
		target := &steamManagerInviteTarget{
			selected: launch.selected, game: launch.game, self: launch.managerSteamSelf,
			launch: launch, review: launch.managerReview, expected: launch.expected,
		}
		current := a.steamManagerInviteCurrentLocked(s, target, time.Now())
		a.mu.Unlock()
		if !current {
			return nil, nil, errSteamManagerHostHold
		}
		return target, nil, nil
	}
	if launch != nil && a.steamLegacyHostCurrentLocked(s, launch, time.Now()) {
		a.mu.Unlock()
		return nil, launch, nil
	}
	prior := a.steamManagerHost
	if prior != nil && !a.bindingRetiredLocked(prior.game) && (managed || prior.game == s.steam.originalGame) {
		current := a.steamManagerInviteCurrentLocked(s, prior, time.Now())
		a.mu.Unlock()
		if !current {
			return nil, nil, errSteamManagerHostHold
		}
		return prior, nil, nil
	}
	if !managed {
		a.mu.Unlock()
		return nil, nil, nil
	}
	if !a.steamHostPeerBoundLocked(s, time.Now()) || launch != nil && launch.form.Root == s.root {
		a.mu.Unlock()
		return nil, nil, errSteamManagerHostHold
	}
	game, self := s.steam.originalGame, s.steam.self
	a.mu.Unlock()

	review, err := a.reviewManagerHostTarget(ctx, s.root, s.manager)
	if err != nil || review == nil {
		return nil, nil, errSteamManagerHostHold
	}
	proof, err := proveHostRuntime(ctx, s.root, review.manager, review.profile.Items, review.files)
	if err != nil || len(proof.expected) == 0 {
		return nil, nil, errSteamManagerHostHold
	}
	target := &steamManagerInviteTarget{
		selected: s.manager, game: game, self: self, launch: launch,
		review: review, expected: proof.expected, external: true,
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	// Another invite might have finished review while these files were read.
	// Reuse the first binding and verify it again before offering any files.
	if a.steamManagerHost != prior {
		if a.steamManagerInviteCurrentLocked(s, a.steamManagerHost, time.Now()) {
			return a.steamManagerHost, nil, nil
		}
		return nil, nil, errSteamManagerHostHold
	}
	now := time.Now()
	if a.hostLaunch != launch || !a.steamHostPeerBoundLocked(s, now) ||
		s.steam.originalGame != game || s.steam.self != self || !steamInviteMatches(s.steam.loaded, proof.expected) {
		return nil, nil, errSteamManagerHostHold
	}
	if !a.steamExternalSelectionMatchesLocked(s, review.selection, now) {
		a.counters["Steam external manager selection mismatches"]++
		a.record(event{now.UTC(), "warn", "Player Sync", "The selected manager profile is different from the one associated with the running game."})
		return nil, nil, errSteamManagerHostHold
	}
	a.steamManagerHost = target
	a.recordLoadedManagerSelectionLocked(review.selection, game)
	a.counters["Steam external manager targets verified"]++
	a.record(event{time.Now().UTC(), "info", "Player Sync", "Bound the verified manager deployment to the running Steam host."})
	return target, nil, nil
}

// The same DLL hashes can exist in two Vortex profiles with different game
// settings. Reuse a game-associated selection identity when one is known.
func (a *App) steamExternalSelectionMatchesLocked(s *guestSession, candidate managerSelection, now time.Time) bool {
	state := a.managerFollow
	game := s.steam.originalGame
	if state.loadedGame == game {
		return sameReadyManagerSelection(state.loaded, candidate)
	}
	if solo := state.solo; solo != nil && now.Before(solo.deadline) && game != solo.priorSession &&
		solo.selection.Root == s.root && solo.selection.Manager == s.manager {
		return sameReadyManagerSelection(solo.selection, candidate) && steamInviteMatches(s.steam.loaded, solo.expected)
	}
	return true
}

func (a *App) steamLegacyHostCurrentLocked(s *guestSession, launch *hostLaunchJob, now time.Time) bool {
	return a.hostLaunch == launch && !launch.managerSource && launch.legacyReview != nil &&
		a.steamHostPeerBoundLocked(s, now) && launch.form.Root == s.root && launch.selected == s.manager &&
		launch.game == s.steam.originalGame && launch.view.Phase == "hosting" &&
		a.hostLaunchScopeLocked(launch) &&
		steamInviteMatches(s.steam.loaded, launch.expected)
}

func (a *App) verifySteamManagerTarget(ctx context.Context, s *guestSession, target *steamManagerInviteTarget) error {
	a.mu.Lock()
	current := a.steamManagerInviteCurrentLocked(s, target, time.Now())
	a.mu.Unlock()
	if !current || a.verifyManagerHostTarget(ctx, target.review) != nil {
		return errSteamManagerHostHold
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.steamManagerInviteCurrentLocked(s, target, time.Now()) {
		return errSteamManagerHostHold
	}
	return nil
}

func (target *steamManagerInviteTarget) matchesFiles(manifest sessionManifest, files map[string]modpackLocal, expected map[string]bool) bool {
	if !maps.Equal(target.review.files, files) || !maps.Equal(target.expected, expected) || validateSessionConfigCoverage(manifest) != nil {
		return false
	}
	prior := target.review.manifest.Files
	liveDigest := sessionFilesDigest(manifest.Files)
	if liveDigest == sessionFilesDigest(prior) {
		return true
	}
	if target.external || target.launch == nil || !target.launch.managerSource || len(manifest.Files) != len(prior)+1 ||
		target.review.files["rovergears"].digest != sessionRoverGearsSHA || !expected[sessionRoverGearsSHA] ||
		sessionConfigOwners(prior)["rovergears"] != sessionRoverGearsSHA {
		return false
	}
	const configPath = "config/local.planetcrafter.rovergears.cfg"
	for _, file := range prior {
		if strings.EqualFold(file.Path, configPath) {
			return false
		}
	}
	// BepInEx writes these values when the exact reviewed plugin first runs.
	// The running host's snapshot must supply the file. We never create it
	// and never accept changes to existing files or additional new files.
	const defaults = "[General]\nEnabled = true\nRequireTransmissionChip = true\n" +
		"[Speed]\nLowPercent = 25\nTrailPercent = 50\nFullPercent = 100\nOverdrivePercent = 125\n"
	data, err := canonicalSessionConfig(sessionConfigForBuild(configPath, sessionRoverGearsSHA), []byte(defaults))
	if err != nil {
		return false
	}
	withDefaults := append(slices.Clone(prior), sessionFileRecord(configPath, data))
	return liveDigest == sessionFilesDigest(withDefaults)
}

func (a *App) steamManagerFilesMatch(target *steamManagerInviteTarget, manifest sessionManifest, files map[string]modpackLocal, expected map[string]bool) bool {
	if !target.matchesFiles(manifest, files, expected) {
		return false
	}
	if len(manifest.Files) == len(target.review.manifest.Files)+1 {
		a.sessionAudit("Steam manager startup defaults verified", "info", "Verified the default gameplay settings generated by the reviewed Rover Gears build on first launch.")
	}
	return true
}
