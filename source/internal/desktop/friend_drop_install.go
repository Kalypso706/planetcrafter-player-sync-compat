package desktop

import (
	"context"
	"errors"
	"time"
)

func (a *App) installFriendDrop(form friendDropForm) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	s := a.friendDrop
	binding := a.presence
	if s == nil || s.phase != "received" || s.supportPatch || s.review == nil || s.review.Digest != form.Digest ||
		!a.presenceCurrentLocked(binding, time.Now()) || binding.id != s.self {
		return errors.New("Review the mod ZIP received by the current Steam account before installing it.")
	}
	if a.gameOpen || a.modManagerBlockedLocked() {
		return errors.New("Close Planet Crafter and finish the current session before installing the mod.")
	}
	ctx, cancel := context.WithTimeout(binding.ctx, modManagerOperationTimeout)
	scope := a.profileInventoryScopeLocked()
	data := s.archive
	s.phase, s.message = "applying", "Verifying your reviewed ZIP and current Managed profile."
	a.friendDropAuditLocked("installs approved", "info", "The recipient chose to install a received mod in the Managed profile.")
	go func() {
		defer cancel()
		err := a.applyFriendDropZIP(ctx, scope, data, form.Digest, form.Revision)
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.friendDrop != s || s.phase != "applying" {
			return
		}
		if err != nil {
			s.phase, s.message = "received", redact(err.Error())
			a.friendDropAuditLocked("installs deferred", "warn", "The reviewed mod installation did not complete. The archive remains in the inbox.")
			return
		}
		s.finish("installed", "Installed the reviewed ZIP in your Managed profile for the next launch.")
		a.friendDropAuditLocked("installs completed", "info", "The recipient installed a reviewed mod from the inbox.")
	}()
	return nil
}

func (a *App) applyFriendDropZIP(ctx context.Context, scope profileInventoryScope, data []byte, digest, revision string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !a.modManagerMu.TryLock() {
		return errors.New("Wait for the current Mod Manager operation, then try again.")
	}
	defer a.modManagerMu.Unlock()
	snapshot, err := a.modManagerSnapshot(ctx, scope)
	if err != nil {
		return err
	}
	if !snapshot.view.Prepared {
		return errors.New("Prepare a Managed copy in Mod Manager before installing the mod.")
	}
	if snapshot.view.Revision == "" || snapshot.view.Revision != revision {
		return errors.New("The Managed profile changed. Refresh it before installing the mod.")
	}
	if snapshot.view.Busy {
		return errors.New("Close Planet Crafter and finish the current session before installing the mod.")
	}
	return a.changeModManager(ctx, managerRequest{Action: "install", Archive: data, Digest: digest, Revision: revision}, snapshot)
}

func (a *App) runFriendDropPatch(s *friendDropSession) {
	ticker := time.NewTicker(friendDropApplyInterval)
	defer ticker.Stop()
	for {
		a.mu.Lock()
		if a.friendDrop != s || s.phase != "queued" {
			a.mu.Unlock()
			return
		}
		if s.ctx.Err() != nil || !a.config.SupportPatches || a.profileInventoryScopeLocked() != s.scope {
			s.finish("failed", "Automatic support update canceled because Steam or the selected installation changed.")
			a.friendDropAuditLocked("support updates revoked", "warn", "The original Steam or installation permission expired before the update applied.")
			a.mu.Unlock()
			return
		}
		busy := a.gameOpen || a.modManagerBlockedLocked()
		data := s.archive
		if !busy {
			s.phase, s.message = "applying", "Verifying the signed update against the installed mod."
		}
		a.mu.Unlock()

		if !busy {
			ctx, cancel := context.WithTimeout(s.ctx, modManagerOperationTimeout)
			wait, err := a.applyFriendDropPatch(ctx, s.scope, data)
			cancel()
			if a.completeFriendDropPatch(s, wait, err) {
				return
			}
		}
		select {
		case <-s.ctx.Done():
			// Finish the canceled queue on the next iteration.
		case <-ticker.C:
		}
	}
}

func (a *App) completeFriendDropPatch(s *friendDropSession, wait bool, err error) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.friendDrop != s || s.phase != "applying" {
		return true
	}
	if wait && s.ctx.Err() == nil {
		s.phase, s.message = "queued", "Signed support update is waiting for the game and Mod Manager to be idle."
		a.counters["Friend mod delivery support update deferred"]++
		return false
	}
	if err != nil || wait {
		message := "Signed support update could not be applied before its sharing permission expired."
		if err != nil {
			message = redact(err.Error())
		}
		s.finish("failed", message)
		a.friendDropAuditLocked("support updates failed", "warn", "The queued support update could not be verified or applied.")
		return true
	}
	s.finish("installed", "The signed support update was applied to the existing mod in your Managed profile for the next launch.")
	a.friendDropAuditLocked("support updates completed", "info", "Applied a verified support update to the matching installed mod.")
	return true
}
