package desktop

import (
	"context"
	"time"
)

type sessionInboxConfig struct {
	Version      int    `json:"version"`
	Root         string `json:"root"`
	PeerDigest   string `json:"peer_sha256"`
	Materializer string `json:"materializer"`
	Archive      string `json:"archive"`
}

type sessionInboxRuntime struct {
	config sessionInboxConfig
	queue  chan sessionInboxCapture
}

type sessionInboxCapture struct {
	session *guestSession
	stage   sessionStage
}

func sessionInboxPeerDigest(peer string) string {
	return syncDigest([]byte("playersync/session-inbox/v1\n" + peer))
}

// Caller holds App.mu. Steam owns admission and this hook only schedules the
// confirmed inbound payload. A bridge poll never waits for file or process I/O.
func (a *App) queueSessionInboxLocked(s *guestSession, now time.Time) {
	inbox := a.sessionInbox
	if inbox == nil || s.inboxQueued || s.manager != "r2modman" ||
		inbox.config.Root != s.root || !a.sessionScopeLocked(s) ||
		!a.currentSteamGuestAdmissionLocked(s, now) {
		return
	}
	s.inboxQueued = true
	if sessionInboxPeerDigest(s.steam.native.Peer) != inbox.config.PeerDigest {
		a.counters["Session inbox other host skipped"]++
		return
	}
	if a.runtimeRoot == "" {
		// The selected profile itself already passed exact deployment checks.
		a.counters["Session inbox existing deployment reused"]++
		return
	}
	for _, stage := range []sessionStage{s.stage, s.retainedStage} {
		if stage.Root == a.runtimeRoot && stage.launched && stage.hostManifest != "" && !s.cleaning {
			select {
			case inbox.queue <- sessionInboxCapture{s, stage}:
				s.inboxCapturing = true
				a.counters["Session inbox captures queued"]++
			default:
				s.inboxQueued = false
				a.counters["Session inbox capture deferred"]++
			}
			return
		}
	}
	a.counters["Session inbox verified stage unavailable"]++
	a.record(event{now.UTC(), "warn", "Player Sync", "The admitted guest session had no verified temporary profile to save to the inbox."})
}

func (a *App) runSessionInbox(ctx context.Context, inbox *sessionInboxRuntime, capture func(context.Context, sessionInboxConfig, sessionStage) error, publish func(context.Context, sessionInboxConfig) (bool, error)) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	lastPublishIssue := ""
	for {
		select {
		case <-ctx.Done():
			return
		case item := <-inbox.queue:
			captureCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
			err := capture(captureCtx, inbox.config, item.stage)
			cancel()
			a.mu.Lock()
			item.session.inboxCapturing = false
			a.mu.Unlock()
			if err != nil {
				a.flag("Session inbox captures failed", "warn", "The admitted session could not be saved to the local inbox. The existing profile remains available.")
			} else {
				lastPublishIssue = ""
				a.flag("Session inbox captures verified", "info", "The verified guest profile is ready to save after the game and r2modman close.")
			}
		case <-ticker.C:
			if applied, err := publish(ctx, inbox.config); err != nil {
				if issue := err.Error(); lastPublishIssue != issue {
					lastPublishIssue = issue
					a.flag("Session inbox publish deferred", "warn", issue)
				}
			} else {
				lastPublishIssue = ""
				if applied {
					a.flag("Session inbox profiles updated", "info", "Saved the verified host’s profile to the local r2modman inbox.")
				}
			}
		}
	}
}
