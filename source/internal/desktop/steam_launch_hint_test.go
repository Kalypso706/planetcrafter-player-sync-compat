package desktop

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func steamTestLaunchLine(at time.Time, action string) string {
	return "[" + at.Format("2006-01-02 15:04:05") + "] " + action
}

func observeGuestPlayGame(t *testing.T, a *App) {
	t.Helper()
	now := time.Now().Truncate(time.Second)
	uri := "steam://rungame/1284190/" + steamTestHost + "/" + steamTestConnect
	prefix := "GameAction [AppID 1284190, ActionID 11] : LaunchApp "
	for _, text := range []string{
		"ExecuteSteamURL: steam://open/" + uri, "ExecuteSteamURL: " + uri,
		prefix + `waiting for user response to ShowGameArgs "` + steamTestConnect + `"`,
		prefix + `continues with user response "accepted"`,
		prefix + `continues with user response "accepted"`,
	} {
		o, rejected := parseSteamLaunchLogLine(steamTestLaunchLine(now, text), now)
		if rejected {
			t.Fatal("Steam Play Game fixture rejected")
		}
		a.announceSteamLaunchLocked(o, now)
	}
}

func TestSteamLaunchGuestReservationIsNotAuthorization(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	a.gameOpen = false
	observeGuestPlayGame(t, a)
	checks := 0
	inspect := func(context.Context) steamRouteView {
		checks++
		return steamRouteView{State: "enabled", Message: "Profile verified", Revision: "internal"}
	}
	a.checkSteamLaunchRoute(t.Context(), inspect)
	a.checkSteamLaunchRoute(t.Context(), inspect)
	hint := a.snapshot().SteamLaunchHint
	if checks != 1 || hint == nil || !hint.PendingLaunch || hint.Preflight != "enabled" ||
		a.guestSession != nil || !a.deferForSteamLaunch() {
		t.Fatal("Play Game should reserve one launch without creating a guest or starting Steam")
	}
	if _, err := a.startHostLaunch(hostLaunchForm{Root: a.config.Root, Profile: "host", Revision: "1"}); err == nil ||
		a.counters["Host launches deferred for Steam invitation"] != 1 {
		t.Fatal("a competing Host action was allowed")
	}
	if a.pendingSteamLaunchLocked(now.Add(steamLaunchHintOpenWait)) {
		t.Fatal("a prompt without a verified invitation kept the launch reserved")
	}
	a.gameOpen = true
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if a.guestSession == nil || a.snapshot().SteamLaunchHint.PendingLaunch || a.guestSession.view.Role != "guest" {
		t.Fatal("the actual native ticket could not take over")
	}
}

func TestSteamLaunchGuestPreflightIgnoresChangedProfile(t *testing.T) {
	a, _, _ := steamInviteFixture(t)
	a.gameOpen = false
	observeGuestPlayGame(t, a)
	a.checkSteamLaunchRoute(t.Context(), func(context.Context) steamRouteView {
		a.config.Managers[a.config.Root] = "vortex"
		return steamRouteView{State: "enabled"}
	})
	if a.snapshot().SteamLaunchHint != nil || a.deferForSteamLaunch() || a.counters["Steam guest preflight discarded"] != 1 {
		t.Fatal("a stale route check affected a different manager")
	}
}

func TestSteamLaunchLogRecognizesExactActionSequence(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	uri := "steam://rungame/1284190/" + steamTestHost + "/" + steamTestConnect
	action := "GameAction [AppID 1284190, ActionID 13] : LaunchApp "
	actions := []string{
		`ExecuteSteamURL: "` + uri + `"`,
		"ExecuteSteamURL: steam://open/" + uri,
		action + `waiting for user response to ShowGameArgs "` + steamTestConnect + `"`,
		action + `continues with user response "accepted"`,
	}
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	a.gameOpen, a.gameState = false, "closed"
	for i, line := range actions {
		observation, rejected := parseSteamLaunchLogLine(steamTestLaunchLine(now, line), now)
		if rejected || (observation.target == "" && !observation.response) {
			t.Fatalf("launch action %d was not recognized", i)
		}
		a.announceSteamLaunchLocked(observation, now)
	}
	if a.counters["Steam launch requests observed"] != 1 ||
		a.counters["Steam launch confirmations observed"] != 1 ||
		a.counters["Steam launch prompt responses observed"] != 1 || a.counters["Steam launch log duplicates"] != 1 {
		t.Fatal("Steam's repeated launch records did not produce one coherent hint")
	}
	if got := a.snapshot().SteamLaunchHint; got == nil || got.Phase != "requested" {
		t.Fatal("the prompt response should leave the app waiting for the game")
	}
	if a.guestSession != nil || !a.steamInvitePresence.polled.IsZero() {
		t.Fatal("a Steam log created a session")
	}
	for _, line := range []string{
		"ExecuteSteamURL: " + uri + "?args=extra",
		"ExecuteSteamURL: " + strings.Replace(uri, "1284190", "1284191", 1),
		"Unrelated Steam entry " + uri,
		action + `waiting for user response to ShowGameArgs "invalid"`,
	} {
		if o, _ := parseSteamLaunchLogLine(steamTestLaunchLine(now, line), now); o.target != "" || o.response {
			t.Fatal("an unrelated or invalid log record became a hint")
		}
	}
	if o, _ := parseSteamLaunchLogLine(steamTestLaunchLine(now.Add(-time.Minute), actions[0]), now); o.target != "" {
		t.Fatal("old log records should not become hints")
	}
}

func TestSteamLaunchLogTailsOnlyNewCompleteRecords(t *testing.T) {
	now := time.Now().Truncate(time.Second)
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "logs"), 0700); err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(root, filepath.FromSlash(steamLaunchLogPath))
	line := steamTestLaunchLine(now, "ExecuteSteamURL: steam://rungame/1284190/"+steamTestHost+"/"+steamTestConnect) + "\n"
	if err := os.WriteFile(log, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	var cursor steamLaunchTail
	read := func(want int) steamLaunchLogScan {
		t.Helper()
		hints, scan, err := cursor.read(root, now)
		if err != nil || len(hints) != want {
			t.Fatalf("got %d new hints, want %d (%v)", len(hints), want, err)
		}
		return scan
	}
	appendLog := func(s string) {
		t.Helper()
		f, err := os.OpenFile(log, os.O_WRONLY|os.O_APPEND, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(s); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	read(0)
	appendLog(line[:len(line)/2])
	read(0)
	appendLog(line[len(line)/2:])
	read(1)
	read(0)
	diagnostic := steamTestLaunchLine(now, `steam-runtime-launch-client\0--alongside-steam\0`+strings.Repeat("x", 850))
	appendLog(diagnostic + "\n" + line)
	if scan := read(1); scan.runtimeDiagnostics != 1 || scan.dropped != 0 {
		t.Fatal("a complete Proton diagnostic caused a false launch coverage gap")
	}
	appendLog(diagnostic[:805])
	if scan := read(0); scan.runtimeDiagnostics != 1 || scan.dropped != 0 {
		t.Fatal("a partial Proton diagnostic caused a false launch coverage gap")
	}
	appendLog(diagnostic[805:] + "\n" + line)
	if scan := read(1); scan.runtimeDiagnostics != 0 || scan.dropped != 0 {
		t.Fatal("a continued diagnostic was counted twice")
	}
	for _, prefix := range []string{"GameAction ", "ExecuteSteamURL: ", "other ", "steam-runtime-launch-clientX"} {
		appendLog(steamTestLaunchLine(now, prefix+diagnostic) + "\n" + line)
		if scan := read(1); scan.dropped != 1 || scan.runtimeDiagnostics != 0 {
			t.Fatal("an oversized unrecognized or actionable log entry was hidden")
		}
	}
	if err := os.Rename(log, log+".rotated"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(log, []byte(line), 0600); err != nil {
		t.Fatal(err)
	}
	if scan := read(0); scan.rotations != 1 {
		t.Fatal("log replacement did not start a new EOF baseline")
	}
	appendLog(strings.Repeat("x", steamLaunchLogWindow+128) + "\n" + line)
	if scan := read(1); scan.dropped == 0 {
		t.Fatal("oversized input did not record a dropped log window")
	}
	if err := os.WriteFile(log, []byte(line[:len(line)/2]), 0600); err != nil {
		t.Fatal(err)
	}
	if scan := read(0); scan.rotations != 1 {
		t.Fatal("truncation did not start a new EOF baseline")
	}
	appendLog(line[len(line)/2:] + line)
	read(1)
}

func TestSteamLaunchHintUsesOnlyCorrelatedBridgeAndExpires(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	a.gameState = "running"
	a.announceSteamLaunchLocked(steamLaunchObservation{target: strings.Repeat("a", 64), at: now}, now)
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	if a.steamLaunchHint.generation != "" || a.steamLaunchHint.view.Phase != "game_unverified" {
		t.Fatal("the game was credited with an unrelated Steam hint")
	}
	at := now.Add(time.Second)
	a.announceSteamLaunchLocked(steamLaunchObservation{target: syncDigest([]byte(steamTestConnect)), at: at}, at)
	a.steamInviteBridge(packExchangeHTTP{}, f, at)
	hint := a.snapshot().SteamLaunchHint
	if hint == nil || hint.Phase != "bridge_verified" {
		t.Fatal("the matching game invitation was not linked")
	}
	raw, err := json.Marshal(hint)
	if err != nil || strings.Contains(string(raw), steamTestConnect) ||
		strings.Contains(string(raw), steamTestHost) || strings.Contains(string(raw), syncDigest([]byte(steamTestConnect))) {
		t.Fatal("Steam launch status exposed invitation data")
	}
	actual := a.guestSession
	previousHint := a.steamLaunchHint
	wrongAccount := f
	wrongAccount.Self = steamTestOther
	a.steamInviteBridge(packExchangeHTTP{}, wrongAccount, at)
	if a.snapshot().SteamLaunchHint != nil || a.guestSession != actual || actual.ctx.Err() != nil {
		t.Fatal("account change kept the hint or altered an authorized session")
	}
	a.steamLaunchHint = previousHint
	a.config.Root = "/another/profile"
	a.refreshSteamLaunchHintLocked(at)
	if a.snapshot().SteamLaunchHint != nil {
		t.Fatal("a launch hint outlived its profile")
	}
	a.steamLaunchHint = steamLaunchHintState{}
	a.announceSteamLaunchLocked(steamLaunchObservation{target: strings.Repeat("a", 64), at: at}, at)
	a.refreshSteamLaunchHintLocked(at.Add(steamLaunchHintOpenWait))
	if a.steamLaunchHint.view.Phase != "expired" {
		t.Fatal("an unverified launch remained pending")
	}
	a.refreshSteamLaunchHintLocked(at.Add(steamLaunchHintTTL))
	if a.steamLaunchHint.view.Phase != "" {
		t.Fatal("an expired launch hint was retained")
	}
}

func TestSteamLaunchHintWaitsForSlowOpenGameWithoutExtendingPlay(t *testing.T) {
	a, f, start := steamInviteFixture(t)
	a.gameState = "running"
	target := syncDigest([]byte(steamTestConnect))
	a.announceSteamLaunchLocked(steamLaunchObservation{target: target, at: start}, start)
	for _, elapsed := range []time.Duration{steamLaunchHintOpenWait, 97 * time.Second} {
		now := start.Add(elapsed)
		a.refreshSteamLaunchHintLocked(now)
		h := a.steamLaunchHint
		if h.view.Phase != "game_unverified" || !strings.HasPrefix(h.view.Message, "Keep Planet Crafter open.") ||
			h.generation != "" || a.pendingSteamLaunchLocked(now) || a.guestSession != nil {
			t.Fatal("a slow game was told to launch again or the log claimed a session")
		}
	}
	now := start.Add(99 * time.Second)
	a.bindings.Generated = now.Unix()
	a.steamInviteBridge(packExchangeHTTP{}, f, now)
	a.refreshSteamLaunchHintLocked(now)
	if a.steamLaunchHint.view.Phase != "bridge_verified" || a.steamLaunchHint.generation == "" {
		t.Fatal("a fresh matching callback at the late menu was ignored")
	}
	a.refreshSteamLaunchHintLocked(start.Add(steamLaunchHintTTL))
	if a.steamLaunchHint.view.Phase != "" {
		t.Fatal("the advisory outlived its deadline")
	}
}

func TestSteamInviteFailedReturnToMenuEndsOnlyGuestAttempt(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	h := packExchangeHTTP{}
	a.announceSteamLaunchLocked(steamLaunchObservation{target: syncDigest([]byte(steamTestConnect)), at: now}, now)
	a.steamInviteBridge(h, f, now)
	s := a.guestSession
	steamTestMarkReady(s, f, "joining", now)
	v := steamTestGrantProof(t, a, &f, now)
	f.Pending, f.Applied = nil, []string{v.Decision.ID}
	f.Context.Phase = "joining"
	a.steamInviteBridge(h, f, now)
	f.Applied, f.Context.Phase = nil, "menu"
	a.steamInviteBridge(h, f, now.Add(time.Second))
	if s.view.Phase != "failed" || s.view.Admission != "unconfirmed" || s.ctx.Err() == nil || s.view.ReadyUntil != 0 ||
		a.steamLaunchHint.view.Phase != "failed" {
		t.Fatal("returning to the menu left the joining attempt active")
	}
}
