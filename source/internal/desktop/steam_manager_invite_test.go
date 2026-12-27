package desktop

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func steamManagerInviteFixture(t *testing.T) (*App, *guestSession, *hostLaunchJob) {
	t.Helper()
	root := temporaryRoot(t).Name()
	a := newPackExchangeTestApp(t, root)
	a.config.Managers[root] = "r2modman"
	if err := a.save(a.config); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	game, epoch, target := steamTestID("1"), steamTestID("2"), strings.Repeat("a", 64)
	digest := strings.Repeat("b", 64)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	a.gameOpen = true
	a.bindings = bindingView{Status: "ready", Session: game, Generated: now.Unix()}
	a.steamInvitePresence = steamInvitePresence{
		root: root, session: game, self: steamTestHost, polled: now, hasInventory: true,
		context: steamInviteContext{World: "hosting", Phase: "hosting", Epoch: epoch, Target: target},
	}
	s := &guestSession{root: root, manager: "r2modman", ctx: ctx, cancel: cancel,
		view: guestSessionView{Role: "host", Phase: "preparing"},
		steam: &steamInviteState{
			originalGame: game, game: game, self: steamTestHost, hostEpoch: epoch,
			target: target, heartbeat: now, loaded: []string{digest},
		},
	}
	a.guestSession = s
	j := &hostLaunchJob{
		form: hostLaunchForm{Root: root, Manager: "r2modman", Source: "manager"}, selected: "r2modman",
		ctx: ctx, cancel: cancel, game: game, managerSteamSelf: steamTestHost, managerSource: true,
		view: hostLaunchView{Phase: "hosting"}, expected: map[string]bool{digest: true},
		managerReview: &managerHostTarget{
			root: root, selection: managerSelection{Root: root, Manager: "r2modman",
				Selection: strings.Repeat("c", 64), Status: managerSelectionReady},
			hostDispatchReview: hostDispatchReview{
				manager: "r2modman",
				files:   map[string]modpackLocal{"example": {digest: digest}},
				profile: packProfile{Items: []packItem{{ID: "example", SHA256: digest, Role: "required"}}},
			},
			manifest: sessionManifest{Files: []sessionFile{{Path: sessionHostDir + "example.dll", SHA256: digest}}},
		},
	}
	a.hostLaunch = j
	return a, s, j
}

func TestSteamManagerInviteUsesLaunchTargetWithoutSavedProfile(t *testing.T) {
	a, s, j := steamManagerInviteFixture(t)
	library, _, err := loadPackLibrary(a.dir)
	if err != nil || library.Activations[s.root].Active != nil {
		t.Fatal("this test must not use a saved host profile")
	}
	for range 2 {
		target, legacy, err := a.steamManagerTargetForOffer(t.Context(), s)
		if err != nil || legacy != nil || target == nil || target.review != j.managerReview ||
			!target.matchesFiles(j.managerReview.manifest, j.managerReview.files, j.expected) {
			t.Fatalf("the offer did not reuse the verified launch target: %v", err)
		}
	}
	target, _, err := a.steamManagerTargetForOffer(t.Context(), s)
	if err != nil || target == nil {
		t.Fatal(err)
	}
	changedManifest := sessionManifest{Files: []sessionFile{
		{Path: sessionHostDir + "example.dll", SHA256: strings.Repeat("d", 64)},
	}}
	if target.matchesFiles(changedManifest, j.managerReview.files, j.expected) ||
		target.matchesFiles(j.managerReview.manifest, map[string]modpackLocal{}, j.expected) ||
		target.matchesFiles(j.managerReview.manifest, j.managerReview.files, map[string]bool{}) {
		t.Fatal("a changed manifest, deployment, or loaded roster matched the launch target")
	}
}

func TestSteamManagerInviteAcceptsOnlyTheReviewedRoverFirstLaunchDefaults(t *testing.T) {
	const settingsPath = "config/local.planetcrafter.rovergears.cfg"
	const observedDefaults = "[General]\nEnabled = true\nRequireTransmissionChip = true\n" +
		"[Speed]\nLowPercent = 25\nTrailPercent = 50\nFullPercent = 100\nOverdrivePercent = 125\n"
	rover := sessionFile{Path: sessionHostDir + "RoverGears.dll", SHA256: sessionRoverGearsSHA, Size: 5459968}
	other := sessionFileRecord(sessionHostDir+"Another.dll", localArchiveTestDLL())
	defaults := sessionFileRecord(settingsPath, []byte(observedDefaults))
	custom := sessionFileRecord(settingsPath, []byte(strings.Replace(observedDefaults, "LowPercent = 25", "LowPercent = 30", 1)))
	unchanged := []sessionFile{rover, other}
	withSettings := func(settings sessionFile) []sessionFile {
		return append(slices.Clone(unchanged), settings)
	}
	for _, test := range []struct {
		name         string
		prior, live  []sessionFile
		alterTarget  func(*steamManagerInviteTarget)
		alterRuntime func(map[string]modpackLocal, map[string]bool)
		want         bool
		startupAudit bool
	}{
		{name: "defaults generated during Host startup", prior: unchanged, live: withSettings(defaults), want: true, startupAudit: true},
		{name: "preexisting custom settings unchanged", prior: withSettings(custom), live: withSettings(custom), want: true},
		{name: "settings missing after startup", prior: unchanged, live: unchanged},
		{name: "new custom settings", prior: unchanged, live: withSettings(custom)},
		{name: "existing settings replaced", prior: withSettings(custom), live: withSettings(defaults)},
		{name: "changed existing file", prior: unchanged, live: []sessionFile{
			rover, sessionFileRecord(other.Path, []byte("changed")), defaults,
		}},
		{name: "extra runtime file", prior: unchanged, live: append(withSettings(defaults), sessionFileRecord("plugins/Extra.dll", []byte("extra")))},
		{name: "unapproved Rover build", prior: unchanged, live: withSettings(defaults), alterTarget: func(target *steamManagerInviteTarget) {
			target.review.files["rovergears"] = modpackLocal{digest: strings.Repeat("1", 64)}
		}},
		{name: "external launch", prior: unchanged, live: withSettings(defaults), alterTarget: func(target *steamManagerInviteTarget) { target.external = true }},
		{name: "no manager launch", prior: unchanged, live: withSettings(defaults), alterTarget: func(target *steamManagerInviteTarget) { target.launch = nil }},
		{name: "deployment changed", prior: unchanged, live: withSettings(defaults), alterRuntime: func(files map[string]modpackLocal, _ map[string]bool) {
			delete(files, "another")
		}},
		{name: "runtime proof changed", prior: unchanged, live: withSettings(defaults), alterRuntime: func(_ map[string]modpackLocal, expected map[string]bool) {
			delete(expected, rover.SHA256)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			a, _, launch := steamManagerInviteFixture(t)
			files := map[string]modpackLocal{"rovergears": {digest: rover.SHA256}, "another": {digest: other.SHA256}}
			expected := map[string]bool{rover.SHA256: true, other.SHA256: true}
			launch.expected = expected
			launch.managerReview.manifest.Files = slices.Clone(test.prior)
			launch.managerReview.files = files
			target := &steamManagerInviteTarget{launch: launch, review: launch.managerReview, expected: expected}
			liveFiles := map[string]modpackLocal{"rovergears": files["rovergears"], "another": files["another"]}
			liveExpected := map[string]bool{rover.SHA256: true, other.SHA256: true}
			if test.alterTarget != nil {
				test.alterTarget(target)
			}
			if test.alterRuntime != nil {
				test.alterRuntime(liveFiles, liveExpected)
			}
			if matched := a.steamManagerFilesMatch(target, sessionManifest{Files: test.live}, liveFiles, liveExpected); matched != test.want {
				t.Fatalf("matched %t, want %t", matched, test.want)
			}
			if (a.counters["Temporary session Steam manager startup defaults verified"] == 1) != test.startupAudit {
				t.Fatal("startup settings verification was not audited once for the new file only")
			}
			if !slices.Equal(launch.managerReview.manifest.Files, test.prior) {
				t.Fatal("offer changed the immutable launch manifest")
			}
		})
	}
}

func TestSteamManagerInviteRefusesRuntimeChange(t *testing.T) {
	for _, c := range []struct {
		name   string
		change func(*App, *guestSession, *hostLaunchJob)
	}{
		{"failed launch", func(a *App, s *guestSession, j *hostLaunchJob) { j.view.Phase = "failed" }},
		{"different world", func(a *App, s *guestSession, j *hostLaunchJob) {
			a.steamInvitePresence.context.Epoch = steamTestID("3")
		}},
		{"different process", func(a *App, s *guestSession, j *hostLaunchJob) {
			a.bindings.Session = steamTestID("4")
			a.steamInvitePresence.session = a.bindings.Session
			s.steam.game, s.steam.originalGame = a.bindings.Session, a.bindings.Session
		}},
		{"different account in same process", func(a *App, s *guestSession, j *hostLaunchJob) {
			a.steamInvitePresence.self, s.steam.self = steamTestOther, steamTestOther
		}},
		{"different manager", func(a *App, s *guestSession, j *hostLaunchJob) {
			a.config.Managers[s.root] = "thunderstore"
		}},
		{"same process with a manual root", func(a *App, s *guestSession, j *hostLaunchJob) {
			root := filepath.Join(t.TempDir(), "BepInEx")
			a.config.Root, a.steamInvitePresence.root = root, root
			a.config.Managers[root], s.root, s.manager = "manual", root, "manual"
		}},
		{"exact loaded hash proof changed", func(a *App, s *guestSession, j *hostLaunchJob) {
			s.steam.loaded = []string{strings.Repeat("e", 64)}
		}},
		{"missing reviewed target", func(a *App, s *guestSession, j *hostLaunchJob) { j.managerReview = nil }},
	} {
		t.Run(c.name, func(t *testing.T) {
			a, s, j := steamManagerInviteFixture(t)
			c.change(a, s, j)
			if target, legacy, err := a.steamManagerTargetForOffer(t.Context(), s); target != nil ||
				legacy != nil || !errors.Is(err, errSteamManagerHostHold) {
				t.Fatalf("the invitation did not reject changed host evidence: %v", err)
			}
		})
	}
}

func TestSteamManagerInviteKeepsExternalBindingUntilProcessRetirement(t *testing.T) {
	a, s, j := steamManagerInviteFixture(t)
	a.hostLaunch = nil
	target := &steamManagerInviteTarget{
		selected: s.manager, game: s.steam.originalGame, self: s.steam.self,
		review: j.managerReview, expected: j.expected, external: true,
	}
	a.steamManagerHost = target
	if got, legacy, err := a.steamManagerTargetForOffer(t.Context(), s); got != target || legacy != nil || err != nil {
		t.Fatalf("a second invite did not reuse the exact external target: %v", err)
	}
	a.config.Managers[s.root], s.manager = "manual", "manual"
	if got, legacy, err := a.steamManagerTargetForOffer(t.Context(), s); got != nil || legacy != nil ||
		!errors.Is(err, errSteamManagerHostHold) {
		t.Fatalf("the same host process fell back to a manual profile: %v", err)
	}
	a.clearSteamInvitePresenceLocked()
	if a.steamManagerHost != target {
		t.Fatal("an observation gap retired a live process target")
	}
	a.retireBindingLocked(target.game)
	a.clearSteamInvitePresenceLocked()
	if a.steamManagerHost != nil {
		t.Fatal("a retired process kept its external manager target")
	}
}

func TestSteamManagerInviteBlocksOfferWhenDeploymentProofIsLost(t *testing.T) {
	a, s, _ := steamManagerInviteFixture(t)
	// The selected root still belongs to the authenticated running game, but
	// the manager's deployment evidence is absent. No relay access is needed.
	if err := a.offerSteamInviteSession(packExchangeHTTP{}, s); !errors.Is(err, errSteamManagerHostHold) {
		t.Fatalf("wanted a manager safety hold before publication: %v", err)
	}
	if s.steam.offer != nil || s.steam.tx != nil || s.steam.drop != nil ||
		a.counters["Temporary session Steam manager offer held"] != 1 {
		t.Fatal("the rejected deployment reached offer publication or lost the audit event")
	}
}

func TestSteamManagerInviteKeepsExplicitLegacyLaunch(t *testing.T) {
	a, s, j := steamManagerInviteFixture(t)
	j.managerSource = false
	j.legacyReview = &j.managerReview.hostDispatchReview
	j.managerReview = nil
	if target, legacy, err := a.steamManagerTargetForOffer(t.Context(), s); target != nil || legacy != j || err != nil {
		t.Fatalf("explicit legacy launch lost its verified runtime: %v", err)
	}
	j.game = steamTestID("8")
	if target, legacy, err := a.steamManagerTargetForOffer(t.Context(), s); target != nil ||
		legacy != nil || !errors.Is(err, errSteamManagerHostHold) {
		t.Fatalf("legacy selection was used for an unrelated process: %v", err)
	}
}

func TestSteamManagerInviteRetiresConfirmedPreviousLaunch(t *testing.T) {
	for _, verified := range []bool{true, false} {
		a, s, old := steamManagerInviteFixture(t)
		old.dispatched = time.Now().Add(-time.Minute)
		if !verified {
			old.observedSession, old.game, old.view.Phase = old.game, "", "failed"
		}
		a.gameOpen = false
		a.observeConfirmedGameExitLocked(time.Now())

		// A later authenticated bridge must not try to reverify the old
		// job or attach its inventory to the newly launched process.
		fresh := steamTestID("9")
		a.gameOpen = true
		a.bindings = bindingView{Status: "ready", Session: fresh, Generated: time.Now().Unix()}
		a.observeHostLaunchBridgeLocked(steamInviteBridgeForm{
			Session: fresh, Self: steamTestHost, Loaded: []string{strings.Repeat("d", 64)},
			Context: &steamInviteContext{World: "hosting", Phase: "hosting"},
		}, time.Now())
		if a.hostLaunch != nil || old.ctx.Err() == nil || !a.bindingRetiredLocked(s.steam.originalGame) ||
			a.bindingRetiredLocked(fresh) || a.counters["Host launch proofs retired"] != 1 {
			t.Fatal("old Host job or stale loaded evidence survived confirmed process retirement")
		}
	}
}

func TestSteamManagerInviteCloseCheckCannotRetireNewLaunch(t *testing.T) {
	a, s, job := steamManagerInviteFixture(t)
	now := time.Now()
	job.dispatched = now
	a.retireClosedHostLaunchLocked(job, now.Add(-time.Second), now)
	if a.hostLaunch != job || job.ctx.Err() != nil {
		t.Fatal("a process check that began before launch retired the job")
	}
	anotherJob := *job
	a.hostLaunch = &anotherJob
	a.retireClosedHostLaunchLocked(job, now, now)
	if a.hostLaunch != &anotherJob || anotherJob.ctx.Err() != nil {
		t.Fatal("a closed observation for another job retired the replacement")
	}
	a.gameLaunch = &gameLaunchReservation{runtimeRoot: s.root, expires: now.Add(time.Minute)}
	a.retireClosedHostLaunchLocked(&anotherJob, now, now)
	if a.hostLaunch != &anotherJob || anotherJob.ctx.Err() != nil {
		t.Fatal("the game absence during Steam's startup window retired an active launch")
	}
	a.gameLaunch = nil
	a.retireClosedHostLaunchLocked(&anotherJob, now, now)
	if a.hostLaunch != nil || anotherJob.ctx.Err() == nil {
		t.Fatal("the same completed job survived a confirmed closed process")
	}
}

func TestSteamManagerInviteClosedUnboundFailureRemainsVisible(t *testing.T) {
	a, _, old := steamManagerInviteFixture(t)
	now := time.Now()
	old.game, old.view.Phase, old.view.Message = "", "failed", "Review the startup failure."
	a.gameOpen = false
	a.retireClosedHostLaunchLocked(old, now, now)
	if a.hostLaunch != old || !old.closedUnbound || a.hostLaunchSnapshotLocked(now).Message != old.view.Message {
		t.Fatal("closed game observation erased the failed Host launch instructions")
	}
	a.gameOpen = true
	a.observeHostLaunchBridgeLocked(steamInviteBridgeForm{
		Session: steamTestID("9"), Self: steamTestHost, Loaded: []string{strings.Repeat("d", 64)},
		Context: &steamInviteContext{World: "hosting", Phase: "hosting"},
	}, now)
	if a.hostLaunch != nil || old.ctx.Err() == nil {
		t.Fatal("the later authenticated process could not supersede the closed Host attempt")
	}
}

func TestSteamManagerInviteUnretiredProcessCannotChangeBeforeProof(t *testing.T) {
	a, _, j := steamManagerInviteFixture(t)
	now := time.Now()
	j.observedSession, j.game = j.game, ""
	j.dispatched, j.view.Phase = now.Add(-time.Second), "verifying"
	a.observeHostLaunchBridgeLocked(steamInviteBridgeForm{
		Session: steamTestID("8"), Self: steamTestHost,
		Loaded:  []string{strings.Repeat("b", 64)},
		Context: &steamInviteContext{World: "hosting", Phase: "hosting"},
	}, now)
	if a.hostLaunch != j || j.game != "" || j.view.Phase != "failed" || j.ctx.Err() == nil {
		t.Fatal("a later process bypassed verification for a launch that had not yet retired")
	}
}

func TestSteamManagerInviteExternalKeepsKnownLoadedSelectionWithEqualDLLs(t *testing.T) {
	a, s, j := steamManagerInviteFixture(t)
	a.hostLaunch = nil
	loaded := j.managerReview.selection
	a.managerFollow.loadedGame, a.managerFollow.loaded = s.steam.originalGame, loaded
	second := *j.managerReview
	second.selection.Selection = strings.Repeat("d", 64)
	target := &steamManagerInviteTarget{
		selected: s.manager, game: s.steam.originalGame, self: s.steam.self,
		review: &second, expected: j.expected, external: true,
	}
	a.steamManagerHost = target
	if !target.matchesFiles(j.managerReview.manifest, j.managerReview.files, j.expected) {
		t.Fatal("the two manager selections must have identical DLL files for this check")
	}
	if got, _, err := a.steamManagerTargetForOffer(t.Context(), s); got != nil || !errors.Is(err, errSteamManagerHostHold) {
		t.Fatalf("the external offer relabeled the loaded manager profile: %v", err)
	}
	a.managerFollow.loadedGame, a.managerFollow.loaded = "", managerSelection{}
	a.managerFollow.solo = &soloManagerLaunchProof{
		selection: loaded, expected: j.expected, priorSession: steamTestID("5"), deadline: time.Now().Add(time.Minute),
	}
	if got, _, err := a.steamManagerTargetForOffer(t.Context(), s); got != nil || !errors.Is(err, errSteamManagerHostHold) {
		t.Fatalf("the external offer relabeled a pending Solo launch: %v", err)
	}
	a.managerFollow.solo = nil
	a.managerFollow.loadedGame, a.managerFollow.loaded = s.steam.originalGame, second.selection
	if got, _, err := a.steamManagerTargetForOffer(t.Context(), s); got != target || err != nil {
		t.Fatalf("the original loaded manager selection failed to verify: %v", err)
	}
}
