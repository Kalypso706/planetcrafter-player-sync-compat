package desktop

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"
)

func (a *App) runGuestSession(h packExchangeHTTP, s *guestSession, invite string) {
	a.sessionAudit("started "+s.view.Role, "info", "The desktop began preparing a temporary session.")
	var err error
	if s.view.Role == "host" {
		err = a.offerGuestSession(h, s, invite)
	} else {
		err = a.joinGuestSession(h, s, invite)
	}
	a.completeGuestSession(s, err)
}

func (a *App) verifySessionInstallation(s *guestSession, beforePlay bool) error {
	a.operations.Lock()
	a.mu.Lock()
	current := a.sessionScopeLocked(s)
	a.mu.Unlock()
	if !current {
		a.operations.Unlock()
		return errGuestSessionChanged
	}
	err := a.verifySavedManager(s.root, s.manager)
	a.operations.Unlock()
	if err != nil {
		return err
	}
	if beforePlay {
		open, err := a.launchGameRunning(s.ctx)
		if err != nil || open {
			return errors.New("Close Planet Crafter before preparing this temporary session")
		}
	}
	return nil
}

func (a *App) prepGuestSessionLaunch(s *guestSession, runtimeRoot string) (sessionLaunch, error) {
	if err := a.verifySessionInstallation(s, true); err != nil {
		return sessionLaunch{}, err
	}
	prepare := a.sessionPrepareLaunch
	if prepare == nil {
		prepare = a.prepareSessionLaunch
	}
	return prepare(s.root, s.manager, runtimeRoot, s.owner)
}

func (a *App) offerGuestSession(h packExchangeHTTP, s *guestSession, invite string) error {
	command, err := a.prepGuestSessionLaunch(s, s.root)
	if err != nil {
		return err
	}
	lib, _, err := loadPackLibrary(a.dir)
	if err != nil {
		return err
	}
	active := lib.Activations[s.root].Active
	if active == nil {
		return errors.New("Activate a host ModPack profile to choose which mods are required")
	}
	manifest, files, err := a.snapshotHostSession(s.ctx, s.root, s.manager, active.Items)
	if err != nil {
		return err
	}
	if sessionMenuHasLocalBuild(manifest.Files) {
		a.sessionAudit("temporary session local menu blocked", "warn", errSessionMenuLocalInvite.Error())
		return errSessionMenuLocalInvite
	}
	validate := func(ctx context.Context) error {
		if err := a.verifySessionInstallation(s, false); err != nil {
			return err
		}
		return a.verifyHostSession(ctx, s.root, s.manager, active.Items, manifest)
	}
	a.mu.Lock()
	s.launch = command
	s.validate = validate
	a.mu.Unlock()
	return sessionOffer(s.ctx, h, invite, manifest, files, sessionHostHooks{
		LocalOnly: a.sessionLocalOnly,
		Offered: func(expires time.Time) {
			a.sessionUpdate(s, func(v *guestSessionView) {
				v.Phase, v.Message, v.Expires = "waiting", "Share this one-time code with the guest.", expires.Unix()
				v.Required = guestSessionFiles(manifest.Files, false)
				v.HostSettings = guestSessionSettings(manifest.Files, "offered")
			})
		},
		Validate: validate,
		Ready:    func(r sessionReceipt) { a.sessionReady(s, r) },
		Audit:    func(event string) { a.sessionAudit(event, "info", "Temporary session "+event+".") },
	})
}

func (a *App) joinGuestSession(h packExchangeHTTP, s *guestSession, invite string) error {
	if err := a.verifySessionInstallation(s, true); err != nil {
		return err
	}
	var approvedUI []string
	var cached map[string][]byte
	validate := func(ctx context.Context) error {
		if err := a.verifySessionInstallation(s, false); err != nil {
			return err
		}
		a.mu.Lock()
		stage := s.stage
		a.mu.Unlock()
		return a.verifySessionStage(ctx, stage)
	}
	return sessionJoin(s.ctx, h, invite, sessionGuestHooks{
		LocalOnly: a.sessionLocalOnly,
		Review: func(ctx context.Context, manifest sessionManifest) ([]string, error) {
			a.noteGuestHistoryManifest(s, manifest)
			if sessionMenuHasLocalBuild(manifest.Files) {
				a.sessionAudit("temporary session local menu blocked", "warn", errSessionMenuLocalInvite.Error())
				return nil, errSessionMenuLocalInvite
			}
			localPackages, err := a.verifiedSessionPackageFiles(ctx, s.root, s.manager, manifest)
			if err != nil {
				return nil, err
			}
			var missing []string
			cached, missing, err = a.sessionCachePlan(ctx, manifest)
			if err != nil {
				return nil, err
			}
			maps.Copy(cached, localPackages)
			var cacheBytes int64
			for _, contents := range cached {
				cacheBytes += int64(len(contents))
			}
			choices := a.sessionUIChoices(ctx, s.root, s.manager, manifest)
			sharingDefault := a.guestSharingDefault(ctx, s.root)
			if !a.sessionUpdate(s, func(v *guestSessionView) {
				v.Phase, v.Message = "reviewing", "Review the host’s files for this temporary session."
				v.Required, v.UI = guestSessionFiles(manifest.Files, false), guestSessionFiles(choices, true)
				v.HostSettings = guestSessionSettings(manifest.Files, "offered")
				v.SharingDefault = sharingDefault
				v.CacheHits, v.CacheBytes = len(cached), cacheBytes
				if deadline, ok := ctx.Deadline(); ok {
					v.Expires = deadline.Unix()
				}
			}) {
				return nil, errGuestSessionChanged
			}
			select {
			case approvedUI = <-s.approve:
				return missing, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		Prepare: func(ctx context.Context, m sessionManifest, downloads map[string][]byte) (sessionPrepared, error) {
			stage, err := a.prepareSessionStage(ctx, s.root, s.manager, m, cached, downloads, approvedUI)
			cached = nil
			if err != nil {
				return sessionPrepared{}, err
			}
			a.mu.Lock()
			s.stage = stage
			share := s.shareManifest
			a.mu.Unlock()
			if err := a.applyGuestSharing(stage, share); err != nil {
				return sessionPrepared{}, err
			}
			a.sessionAudit("files staged", "info", fmt.Sprintf("Temporary session reused %d cached files and downloaded %d bytes.", stage.CacheHits, stage.DownloadBytes))
			if err := a.verifySessionStage(ctx, stage); err != nil {
				return sessionPrepared{}, err
			}
			command, err := a.prepGuestSessionLaunch(s, stage.Root)
			if err != nil {
				return sessionPrepared{}, err
			}
			a.mu.Lock()
			s.launch = command
			s.validate = validate
			s.view.CacheHits, s.view.DownloadBytes = stage.CacheHits, stage.DownloadBytes
			a.mu.Unlock()
			return preparedSessionProof(stage.Digest, stage.UI), nil
		},
		Validate: validate,
		Ready:    func(r sessionReceipt) { a.sessionReady(s, r) },
		Audit:    func(event string) { a.sessionAudit(event, "info", "Temporary session "+event+".") },
	})
}
