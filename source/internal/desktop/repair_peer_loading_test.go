package desktop

import (
	"context"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
)

func (a *App) captureRepairPeerFrame(s *repairPeerSession, challenge string, now time.Time) (repairPeerFrame, bool) {
	return a.captureRepairPeerFrameAt(s, challenge, func() time.Time { return now })
}

func (a *App) acceptRepairPeerFrame(s *repairPeerSession, frame repairPeerFrame, now time.Time) {
	a.acceptRepairPeerFrameAt(s, frame, func() time.Time { return now })
}

func (a *App) outgoingRepairPeerFrame(s *repairPeerSession, challenge string, now time.Time) ([]byte, bool) {
	frame, ok := a.captureRepairPeerFrame(s, challenge, now)
	if !ok {
		return nil, false
	}
	return a.encodeRepairPeerFrame(frame)
}

func TestRepairPeerProofClockFollowsPresenceLock(t *testing.T) {
	host, s, _, _, now := newRepairPeerLoadingFixture(t)
	observations := 0
	clock := func() time.Time {
		if host.mu.TryLock() {
			host.mu.Unlock()
			t.Fatal("read proof time before acquiring the state lock")
		}
		observations++
		return now
	}
	if host.currentSteamGameEvidenceLocked(now.Add(-time.Millisecond)) {
		t.Fatal("accepted presence newer than the proof clock")
	}
	frame, ok := host.captureRepairPeerFrameAt(s, steamTestID("6"), clock)
	if !ok || frame.Gate != "paired" {
		t.Fatal("fresh presence was lost while capturing the frame")
	}
	host.acceptRepairPeerFrameAt(s, repairPeerFrame{
		Protocol: repairPeerProtocol, Role: "helper", Catalog: s.catalog.Digest,
		Challenge: frame.Challenge, Ready: true, Epoch: s.epoch, EpochToken: s.epochToken,
	}, clock)
	if observations != 2 || s.phase != "paired" {
		t.Fatal("the two proofs must each use their own locked observation")
	}
	if _, ok := host.captureRepairPeerFrame(s, frame.Challenge, now.Add(steamInvitePollMaxAge)); ok {
		t.Fatal("an expired presence survived the locked proof check")
	}
}

func newRepairPeerLoadingFixture(t *testing.T) (*App, *repairPeerSession, liverepair.Receipt, steamInviteBridgeForm, time.Time) {
	t.Helper()
	host, receipt, _ := newRepairPeerHostFixture(t)
	now := time.Now()
	presence := host.steamInvitePresence
	staged := temporaryRoot(t).Name()
	host.setSessionRuntimeRootLocked(staged)
	presence.root, presence.polled = staged, now
	host.steamInvitePresence = presence
	host.bindings = bindingView{Session: receipt.Session, Status: "ready", Generated: now.Unix()}
	host.guestSession = &guestSession{
		ctx: t.Context(), root: host.config.Root, manager: selectedManager(host.config, host.config.Root),
		view:   guestSessionView{Role: "host", Phase: "running", Generation: steamTestID("3")},
		stage:  sessionStage{launched: true, Root: staged},
		launch: sessionLaunch{configuredRoot: host.config.Root, runtimeRoot: staged},
	}
	host.observeLiveRepairLocked(staged, host.liveRepairs.scope, receipt, nil, now)
	_, proof, ok := host.repairPeerHostLocked(now)
	if !ok || proof.managedGeneration != host.guestSession.view.Generation {
		t.Fatal("fixture is not the verified temporary host")
	}
	_, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	s := &repairPeerSession{role: "host", phase: "paired", confirmed: true, peerConfirmed: true,
		established: true, epoch: 1, epochToken: steamTestID("4"), host: proof, viewToken: steamTestID("5"),
		expires: now.Add(time.Minute), catalog: host.liveRepairs.catalog, cancel: cancel}
	host.repairPeer.session = s
	return host, s, receipt, steamInviteBridgeForm{
		Protocol: steamInviteBridgeProtocol, Session: receipt.Session, Self: presence.self,
		Context: &presence.context, Loaded: []string{receipt.Kit[0].SHA256},
	}, now
}

func loadRepairPeerFixtureSector(host *App, presence steamInviteBridgeForm, now time.Time) {
	world := *presence.Context
	world.World, world.Phase, world.Target = "other", "loading", ""
	presence.Context = &world
	host.steamInviteBridge(packExchangeHTTP{}, presence, now)
}

func TestRepairPeerSuspensionCancelsRequestsAndGameGrants(t *testing.T) {
	for _, test := range []struct {
		name           string
		desktop, grant bool
		outcome        string
	}{
		{"waiting for desktop review", false, false, "revoked"},
		{"waiting for F7", true, false, "revoked"},
		{"granted before load", true, true, "unconfirmed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			host, s, receipt, presence, now := newRepairPeerLoadingFixture(t)
			op := repairPeerOperation{ID: "1", Operation: "withdraw", Repair: "architect-ghost",
				Revision: 1, ExpiresAt: now.Add(30 * time.Second).Unix()}
			fromHelper := repairPeerFrame{Protocol: repairPeerProtocol, Challenge: steamTestID("6"),
				Catalog: s.catalog.Digest, Role: "helper", Ready: true,
				Epoch: s.epoch, EpochToken: s.epochToken, Request: &op}
			host.acceptRepairPeerFrame(s, fromHelper, now)
			if s.request == nil {
				t.Fatal("fixture request did not reach the host")
			}
			approval := repairPeerForm{Action: "approve", Session: s.viewToken, Epoch: s.epoch,
				Request: op.ID, Proof: s.request.Proof}
			command := ""
			if test.desktop {
				host.pollRepairChannelLocked(now, repairPollFixture(receipt, 1))
				if !host.changeRepairPeerLocked(s, approval, now) || s.command == "" {
					t.Fatal("fixture approval did not reach the local broker")
				}
				command = s.command
				delivery, ok := host.pollRepairChannelLocked(now, repairPollFixture(receipt, 2))
				if !ok || delivery.Command == nil || delivery.Command.ID != command {
					t.Fatal("fixture command did not reach F7")
				}
				if test.grant {
					intent := repairPollFixture(receipt, 3)
					intent.CommandID, intent.Intent = command, "approve"
					reply, ok := host.pollRepairChannelLocked(now, intent)
					if !ok || reply.GrantID != command {
						t.Fatal("fixture game did not receive approved grant")
					}
				}
			}
			oldProof, originalExpiry := s.host, s.expires
			loadRepairPeerFixtureSector(host, presence, now)
			if s.phase != "suspended" || s.epoch != 2 || s.host != oldProof || !s.expires.Equal(originalExpiry) ||
				s.request != nil || s.command != "" || s.result == nil || s.result.Outcome != test.outcome || host.repairChannel.pending != nil {
				t.Fatal("the accepted presence update did not pause and retire pending work")
			}
			if host.changeRepairPeerLocked(s, approval, now) {
				t.Fatal("a pre-load approval still authorized a change")
			}
			if _, ok := host.captureRepairHostProofLocked(now, receipt, host.runtimeRootLocked()); ok {
				t.Fatal("loading was accepted as live repair authority")
			}
			if command != "" {
				status, ok := host.lookupRepairCommandStatusLocked(command)
				if !ok || status.State != test.outcome {
					t.Fatal("the game receipt did not preserve the completed grant boundary")
				}
				late := repairPollFixture(receipt, 4)
				late.CommandID, late.Intent, late.Outcome = command, "result", "applied"
				reply, _ := host.pollRepairChannelLocked(now, late)
				if reply.GrantID != "" || reply.ObservedID != "" {
					t.Fatal("late F7 work reopened a paused repair")
				}
			}
			result, ok := host.captureRepairPeerFrame(s, fromHelper.Challenge, now)
			if !ok || result.Gate != "suspended" || !result.Ready || !repairPeerInterrupted(result.Result) ||
				result.Result.Outcome != test.outcome {
				t.Fatal("pause did not carry the typed result on the still-verified connection")
			}
			loadingEcho := fromHelper
			loadingEcho.Epoch, loadingEcho.EpochToken = result.Epoch, result.EpochToken
			host.acceptRepairPeerFrame(s, loadingEcho, now)
			if s.phase != "suspended" || s.request != nil {
				t.Fatal("a request during loading opened a host review")
			}
		})
	}
}

func TestRepairPeerResumesExactHostAfterFreshEmptyAcknowledgement(t *testing.T) {
	host, s, _, presence, now := newRepairPeerLoadingFixture(t)
	helper := newPackExchangeTestApp(t, "")
	_, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := &repairPeerSession{role: "helper", phase: "paired", confirmed: true, peerConfirmed: true,
		established: true, epoch: s.epoch, epochToken: s.epochToken, viewToken: steamTestID("7"),
		expires: s.expires, catalog: s.catalog, cancel: cancel}
	helper.repairPeer.session = client
	op := repairPeerForm{Action: "inspect", Session: client.viewToken, Epoch: client.epoch, Repair: "architect-ghost", Revision: 1}
	if !helper.changeRepairPeerLocked(client, op, now) {
		t.Fatal("fixture helper was not actionable")
	}
	challenge := steamTestID("8")
	fromHelper, _ := helper.captureRepairPeerFrame(client, challenge, now)
	host.acceptRepairPeerFrame(s, fromHelper, now)
	if s.request == nil || !host.changeRepairPeerLocked(s, repairPeerForm{
		Action: "approve", Session: s.viewToken, Epoch: s.epoch, Request: s.request.ID, Proof: s.request.Proof,
	}, now) {
		t.Fatal("fixture inspection did not reach host approval")
	}
	oldDisclosure, _ := host.captureRepairPeerFrame(s, challenge, now)
	if oldDisclosure.Result == nil || oldDisclosure.Result.Outcome != "shared" {
		t.Fatal("fixture did not have an approved in-flight disclosure")
	}
	publish, blockPublish := context.WithCancel(t.Context())
	defer blockPublish()
	s.cancelPublish = blockPublish
	loadRepairPeerFixtureSector(host, presence, now)
	paused, ok := host.captureRepairPeerFrame(s, challenge, now)
	if !ok || paused.Gate != "suspended" || paused.Result != nil || s.result != nil || publish.Err() == nil {
		t.Fatal("loading did not strip and cancel the prior disclosure")
	}
	// A disclosure prepared before the accepted loading update cannot start a
	// new network write. No relay is needed for this stale frame.
	if sent, err := host.publishRepairPeerFrame(t.Context(), s, nil, oldDisclosure, nil); sent || err != nil {
		t.Fatal("the old disclosure remained eligible for publication")
	}
	helper.acceptRepairPeerFrame(client, paused, now)
	helper.acceptRepairPeerFrame(client, oldDisclosure, now)
	if client.phase != "suspended" || client.request != nil || client.result != nil ||
		helper.changeRepairPeerLocked(client, op, now) {
		t.Fatal("helper retained authority or data from before loading")
	}

	host.steamInviteBridge(packExchangeHTTP{}, presence, now)
	resume, ok := host.captureRepairPeerFrame(s, challenge, now)
	if !ok || resume.Gate != "resuming" || resume.Epoch != paused.Epoch+1 || resume.EpochToken == paused.EpochToken ||
		s.phase != "resuming" {
		t.Fatal("the matching host returned without a fresh acknowledgement scope")
	}
	helper.acceptRepairPeerFrame(client, resume, now)
	ack, _ := helper.captureRepairPeerFrame(client, challenge, now)
	if ack.Epoch != resume.Epoch || ack.EpochToken != resume.EpochToken || ack.Request != nil || ack.Result != nil ||
		client.phase != "resuming" {
		t.Fatal("helper did not clear stale work before acknowledging")
	}
	op.Epoch = ack.Epoch
	if helper.changeRepairPeerLocked(client, op, now) {
		t.Fatal("helper started work before the host acknowledged the fresh epoch")
	}
	host.acceptRepairPeerFrame(s, fromHelper, now)
	invalid := ack
	invalid.EpochToken = paused.EpochToken
	host.acceptRepairPeerFrame(s, invalid, now)
	invalid, illegal := ack, *fromHelper.Request
	illegal.ID = "99"
	invalid.Request = &illegal
	host.acceptRepairPeerFrame(s, invalid, now)
	if s.phase != "resuming" || s.request != nil || s.lastID != 1 {
		t.Fatal("stale, guessed, or nonempty acknowledgement restored authority")
	}
	host.acceptRepairPeerFrame(s, ack, now)
	current, _ := host.captureRepairPeerFrame(s, challenge, now)
	helper.acceptRepairPeerFrame(client, current, now)
	if s.phase != "paired" || client.phase != "paired" || s.epoch != client.epoch ||
		s.host.epoch != presence.Context.Epoch || s.host.target != presence.Context.Target {
		t.Fatal("the exact world did not resume the original connection")
	}
	op.Epoch = fromHelper.Epoch
	if helper.changeRepairPeerLocked(client, op, now) {
		t.Fatal("a stale browser request inherited the current epoch")
	}
	op.Epoch = current.Epoch
	if !helper.changeRepairPeerLocked(client, op, now) {
		t.Fatal("fresh work was denied after both sides acknowledged")
	}
	fresh, _ := helper.captureRepairPeerFrame(client, challenge, now)
	host.acceptRepairPeerFrame(s, fresh, now)
	if s.request == nil || s.request.ID != "2" || s.request.Proof == "" {
		t.Fatal("resumption did not require a new review")
	}
}

func TestRepairPeerLoadingRejectsChangedOrStaleEvidence(t *testing.T) {
	for _, test := range []struct {
		name   string
		change func(*App, *repairPeerSession, *steamInviteBridgeForm, time.Time)
	}{
		{"unpaired", func(_ *App, s *repairPeerSession, _ *steamInviteBridgeForm, _ time.Time) {
			s.established, s.phase = false, "verify"
		}},
		{"lost bridge inventory", func(_ *App, _ *repairPeerSession, f *steamInviteBridgeForm, _ time.Time) { f.Loaded = nil }},
		{"changed managed role", func(a *App, _ *repairPeerSession, _ *steamInviteBridgeForm, _ time.Time) {
			a.guestSession.view.Role = "guest"
		}},
		{"changed managed generation", func(a *App, _ *repairPeerSession, _ *steamInviteBridgeForm, _ time.Time) {
			a.guestSession.view.Generation = steamTestID("9")
		}},
		{"changed managed launch root", func(a *App, _ *repairPeerSession, _ *steamInviteBridgeForm, _ time.Time) {
			a.guestSession.launch.runtimeRoot = a.config.Root
		}},
		{"changed self", func(_ *App, _ *repairPeerSession, f *steamInviteBridgeForm, _ time.Time) { f.Self = steamTestGuest }},
		{"changed world epoch", func(_ *App, _ *repairPeerSession, f *steamInviteBridgeForm, _ time.Time) {
			f.Context.Epoch = steamTestID("a")
		}},
		{"changed generation", func(a *App, _ *repairPeerSession, _ *steamInviteBridgeForm, _ time.Time) {
			a.liveRepairs.current.Generation++
		}},
		{"changed catalog", func(a *App, _ *repairPeerSession, _ *steamInviteBridgeForm, _ time.Time) {
			a.liveRepairs.current.CatalogSHA256 = strings.Repeat("a", 64)
		}},
		{"changed kit", func(a *App, _ *repairPeerSession, _ *steamInviteBridgeForm, _ time.Time) {
			a.liveRepairs.current.Kit = nil
		}},
		{"stale repair receipt", func(a *App, _ *repairPeerSession, _ *steamInviteBridgeForm, now time.Time) {
			a.liveRepairs.current.At = now.Add(-liveRepairMaxAge - time.Second).Unix()
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			host, s, _, presence, now := newRepairPeerLoadingFixture(t)
			test.change(host, s, &presence, now)
			loadRepairPeerFixtureSector(host, presence, now)
			if s.phase != "closed" || s.reason != "host-changed" {
				t.Fatal("loading without the exact original proof retained the connection")
			}
		})
	}
}

func TestRepairPeerPausedExpiryRevokeAndDifferentReturn(t *testing.T) {
	t.Run("expires at original deadline", func(t *testing.T) {
		host, s, _, presence, now := newRepairPeerLoadingFixture(t)
		loadRepairPeerFixtureSector(host, presence, now)
		expiry := s.expires
		if view := host.repairPeerViewLocked(expiry); view.Phase != "closed" || view.Reason != "expired" {
			t.Fatal("loading extended the original pairing lifetime")
		}
	})
	t.Run("can revoke", func(t *testing.T) {
		host, s, _, presence, now := newRepairPeerLoadingFixture(t)
		loadRepairPeerFixtureSector(host, presence, now)
		if !host.changeRepairPeerLocked(s, repairPeerForm{Action: "revoke", Session: s.viewToken}, now) ||
			s.phase != "closed" || s.reason != "revoked" {
			t.Fatal("the host could not end a paused connection")
		}
	})
	t.Run("different world target closes", func(t *testing.T) {
		host, s, _, presence, now := newRepairPeerLoadingFixture(t)
		loadRepairPeerFixtureSector(host, presence, now)
		presence.Context.Target = strings.Repeat("a", 64)
		host.steamInviteBridge(packExchangeHTTP{}, presence, now)
		if s.phase != "closed" || s.reason != "host-changed" {
			t.Fatal("the same local account could resume a different world")
		}
	})
}

func TestRepairPeerPriorProtocolCannotJoinReadyEpoch(t *testing.T) {
	host, s, _, _, _ := newRepairPeerLoadingFixture(t)
	old := repairPeerFrame{Protocol: "PSFIX/1", Role: "helper", Ready: true,
		Challenge: steamTestID("8"), Catalog: s.catalog.Digest}
	if old.valid(s, old.Challenge) {
		t.Fatal("an older helper could acknowledge readiness without an epoch")
	}
	code, err := canonicalRepairPeerInvite(repairPeerInvite + newPackInvite())
	if err != nil {
		t.Fatal(err)
	}
	oldKeys, err := deriveExchangeKeys([]byte(code), "player-sync/live-repair/v1/offer/")
	if err != nil {
		t.Fatal(err)
	}
	newKeys, err := deriveExchangeKeys([]byte(code), repairPeerDomain+"offer/")
	if err != nil || oldKeys.lookup == newKeys.lookup || host.repairPeer.session != s {
		t.Fatal("rolling versions share an offer mailbox or modified the active connection")
	}
}
