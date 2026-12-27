package desktop

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestGameLaunchReservationRequiresStableStartup(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	a.checkGame = func(context.Context) (bool, error) { return false, nil }
	starts := 0
	a.startLaunch = func(_ modpackLaunchCommand, exit func(error)) error {
		starts++
		exit(errors.New("helper exited after handing Play to Steam"))
		return nil
	}
	dispatch := func() error {
		a.launchMu.Lock()
		defer a.launchMu.Unlock()
		a.operations.Lock()
		defer a.operations.Unlock()
		return a.dispatchGameLaunch(t.Context(), modpackLaunchCommand{}, steamLaunchBaseline{}, nil, nil)
	}
	if err := dispatch(); err != nil {
		t.Fatal(err)
	}
	start := a.gameLaunch.dispatched
	a.mu.Lock()
	a.observeGameLaunchLocked(true, nil, start.Add(time.Second))
	a.observeGameLaunchLocked(false, nil, start.Add(2*time.Second))
	a.observeGameLaunchLocked(true, nil, start.Add(30*time.Second))
	a.mu.Unlock()
	if err := dispatch(); !errors.Is(err, errGameLaunchPending) || starts != 1 {
		t.Fatalf("helper exit or a process gap allowed a duplicate launch: starts=%d error=%v", starts, err)
	}
	a.mu.Lock()
	a.observeGameLaunchLocked(true, nil, start.Add(30*time.Second+gameLaunchConfirmWindow))
	a.mu.Unlock()
	if err := dispatch(); err != nil || starts != 2 || a.counters["Game launch startup observed"] != 1 {
		t.Fatalf("a completed startup prevented a fresh Play after closure: starts=%d error=%v", starts, err)
	}
	a.mu.Lock()
	a.observeGameLaunchLocked(false, nil, a.gameLaunch.expires)
	a.mu.Unlock()
	if a.counters["Game launch startup unconfirmed"] != 1 {
		t.Fatal("unconfirmed Steam startup did not reach the bounded ledger")
	}
}

func TestGameLaunchChecksColdSteamLogForSessionOwner(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	a.guestSession = &guestSession{view: guestSessionView{Phase: "ready"}}
	client := t.TempDir()
	gameCommand := modpackLaunchCommand{executable: filepath.Join(client, "steam.exe")}
	a.checkGame = func(context.Context) (bool, error) {
		now := time.Now()
		writeSteamFixture(t, filepath.Join(client, filepath.FromSlash(steamLaunchLogPath)),
			steamTestLaunchLine(now, "ExecuteSteamURL: steam://rungame/1284190/"+steamTestHost+"/"+steamTestConnect)+"\n")
		return false, nil
	}
	a.startLaunch = func(modpackLaunchCommand, func(error)) error {
		t.Fatal("an external Steam launch raced the desktop")
		return nil
	}
	a.launchMu.Lock()
	a.operations.Lock()
	err := a.dispatchGameLaunch(t.Context(), gameCommand, steamLaunchBaseline{}, func(time.Time) error {
		t.Fatal("the session claimed runtime ownership during a competing launch")
		return nil
	}, nil)
	a.operations.Unlock()
	a.launchMu.Unlock()
	if !errors.Is(err, errGameLaunchSteam) || a.gameLaunch != nil {
		t.Fatalf("a cold Steam log was ignored during session launch: %v", err)
	}
}

func TestGameLaunchReservationAcceptsVerifiedFreshBridge(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	now := time.Now()
	previous, current := steamTestID("a"), steamTestID("b")
	a.gameLaunch = &gameLaunchReservation{
		runtimeRoot: a.runtimeRootLocked(), priorBinding: previous,
		dispatched: now, expires: now.Add(nativeStartupTimeout),
	}
	a.gameOpen = true
	a.bindings = bindingView{Session: previous, Status: "ready", Generated: now.Unix()}
	a.observeGameLaunchBridgeLocked(previous, now)
	if a.gameLaunch == nil {
		t.Fatal("the previous binding settled a new startup")
	}
	a.bindings.Session, a.bindings.Generated = current, now.Add(-time.Second).Unix()
	a.observeGameLaunchBridgeLocked(current, now)
	if a.gameLaunch == nil {
		t.Fatal("an older binding settled a new startup")
	}
	a.bindings.Generated = now.Unix()
	a.observeGameLaunchBridgeLocked(current, now)
	if a.gameLaunch != nil || a.counters["Game launch startup confirmed by bridge"] != 1 {
		t.Fatal("the verified current binding did not settle startup before an immediate invite")
	}
}

func TestSteamRestartChecksNewerPlayOfSameTarget(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	client := t.TempDir()
	log := filepath.Join(client, filepath.FromSlash(steamLaunchLogPath))
	command := modpackLaunchCommand{executable: filepath.Join(client, "steam.exe")}
	now := time.Now().Truncate(time.Second)
	first := now.Add(-3 * time.Second)
	action := "ExecuteSteamURL: steam://rungame/1284190/" + steamTestHost + "/" + steamTestConnect
	initial := steamTestLaunchLine(first, action) + "\n"
	baseline := a.steamRestartBaselineLocked(syncDigest([]byte(steamTestConnect)), first.Add(time.Second))
	library := "GameAction [AppID 1284190, ActionID 19] : LaunchApp changed task to "
	for _, tc := range []struct {
		name, extra string
		want        bool
	}{
		{name: "correlated original"},
		{name: "another Play of the same invitation", extra: steamTestLaunchLine(now, action), want: true},
		{name: "Play from the Steam library", extra: steamTestLaunchLine(now, library+"UpdatingAppTicket with <fixture>"), want: true},
		{name: "completed Steam library launch", extra: steamTestLaunchLine(now, library+"UpdatingAppTicket with <fixture>") + "\n" +
			steamTestLaunchLine(now, library+"Completed with <fixture>")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeSteamFixture(t, log, initial+tc.extra+"\n")
			competing, err := a.peekSteamRestartCompetition(t.Context(), command, baseline)
			if err != nil || competing != tc.want {
				t.Fatalf("Steam dispatch conflict = %v, want %v (error %v)", competing, tc.want, err)
			}
		})
	}
}

func TestSteamRestartDetectsSameSecondReplayAfterObservedInvite(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	client := t.TempDir()
	log := filepath.Join(client, filepath.FromSlash(steamLaunchLogPath))
	command := modpackLaunchCommand{executable: filepath.Join(client, "steam.exe")}
	now := time.Now().Truncate(time.Second)
	line := steamTestLaunchLine(now, "ExecuteSteamURL: steam://rungame/1284190/"+steamTestHost+"/"+steamTestConnect) + "\n"
	writeSteamFixture(t, log, line+line)
	observations, err := recentSteamLaunchObservations(client, now)
	if err != nil || len(observations) != 2 {
		t.Fatalf("could not read the duplicate original Steam records: %v", err)
	}
	for _, o := range observations {
		a.announceSteamLaunchLocked(o, now)
	}
	baseline := a.steamRestartBaselineLocked(syncDigest([]byte(steamTestConnect)), now)
	if competing, err := a.peekSteamRestartCompetition(t.Context(), command, baseline); competing || err != nil {
		t.Fatalf("the original Steam records were treated as a second Play: %v", err)
	}
	writeSteamFixture(t, log, line+line+line+line)
	if competing, err := a.peekSteamRestartCompetition(t.Context(), command, baseline); !competing || err != nil {
		t.Fatalf("the same-second replay did not defer the desktop launch: %v", err)
	}
}

func TestSteamRestartCorrelatesDelayedColdLaunchPrompt(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	client := t.TempDir()
	log := filepath.Join(client, filepath.FromSlash(steamLaunchLogPath))
	command := modpackLaunchCommand{executable: filepath.Join(client, "steam.exe")}
	now := time.Now().Truncate(time.Second)
	urlAt := now.Add(-7 * time.Second)
	startAt := now.Add(-6 * time.Second)
	promptAt := now.Add(-time.Second)
	url := "ExecuteSteamURL: steam://rungame/1284190/" + steamTestHost + "/" + steamTestConnect
	library := "GameAction [AppID 1284190, ActionID 19] : LaunchApp "
	prompt := `waiting for user response to ShowGameArgs "` + steamTestConnect + `"`
	logText := steamTestLaunchLine(urlAt, url) + "\n" +
		steamTestLaunchLine(startAt, library+"changed task to UpdatingAppTicket with <fixture>") + "\n" +
		steamTestLaunchLine(promptAt, library+prompt) + "\n"
	writeSteamFixture(t, log, logText)
	observations, err := recentSteamLaunchObservations(client, now)
	if err != nil || len(observations) != 3 {
		t.Fatalf("could not read the cold Steam action: %v", err)
	}
	for _, o := range observations {
		if o.library {
			advanceSteamLibraryLaunch(&a.steamLibraryLaunch, o)
		} else {
			a.announceSteamLaunchLocked(o, now)
		}
	}
	b := a.steamRestartBaselineLocked(syncDigest([]byte(steamTestConnect)), now)
	if competing, err := a.peekSteamRestartCompetition(t.Context(), command, b); competing || err != nil {
		t.Fatalf("Steam's original launch prompt competed with its own invite: %v", err)
	}
	newPrompt := "GameAction [AppID 1284190, ActionID 20] : LaunchApp " + prompt
	writeSteamFixture(t, log, logText+steamTestLaunchLine(now, newPrompt)+"\n")
	if competing, err := a.peekSteamRestartCompetition(t.Context(), command, b); !competing || err != nil {
		t.Fatalf("a second Steam action was mistaken for the original prompt: %v", err)
	}
}

func TestSteamRestartReconstructsOneInviteWhileWatcherIsBehind(t *testing.T) {
	stamp := time.Now().Truncate(time.Second).Add(-time.Second)
	received := stamp.Add(500 * time.Millisecond)
	url := steamTestLaunchLine(stamp, "ExecuteSteamURL: steam://rungame/1284190/"+steamTestHost+"/"+steamTestConnect) + "\n"
	prompt := func(id string) string {
		return steamTestLaunchLine(stamp, "GameAction [AppID 1284190, ActionID "+id+
			`] : LaunchApp waiting for user response to ShowGameArgs "`+steamTestConnect+`"`) + "\n"
	}
	start := steamTestLaunchLine(stamp, "GameAction [AppID 1284190, ActionID 19] : LaunchApp changed task to UpdatingAppTicket with <fixture>") + "\n"
	for _, tc := range []struct {
		name, entries string
		want          bool
	}{
		{name: "one mirrored pair", entries: url + url},
		{name: "third URL record", entries: url + url + url, want: true},
		{name: "two mirrored pairs", entries: url + url + url + url, want: true},
		{name: "same-second cold startup and its prompt", entries: url + url + start + prompt("19")},
		{name: "distinct second prompt action", entries: url + url + start + prompt("19") + prompt("20"), want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
			client := t.TempDir()
			log := filepath.Join(client, filepath.FromSlash(steamLaunchLogPath))
			command := modpackLaunchCommand{executable: filepath.Join(client, "steam.exe")}
			baseline := a.steamRestartBaselineLocked(syncDigest([]byte(steamTestConnect)), received)
			writeSteamFixture(t, log, tc.entries)
			if competing, err := a.peekSteamRestartCompetition(t.Context(), command, baseline); competing != tc.want || err != nil {
				t.Fatalf("bounded Steam log conflict = %v, want %v (error %v)", competing, tc.want, err)
			}
			observations, err := recentSteamLaunchObservations(client, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range observations {
				if o.library {
					advanceSteamLibraryLaunch(&a.steamLibraryLaunch, o)
				} else {
					a.announceSteamLaunchLocked(o, time.Now())
				}
			}
			if competing := a.steamRestartCompetingLaunchLocked(baseline, time.Now()); competing != tc.want {
				t.Fatalf("watcher Steam log conflict = %v, want %v", competing, tc.want)
			}
		})
	}
}

func TestSteamRestartRetainsDifferentSourceConflictWhenLogReadAndWatcherOverlap(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	stamp := time.Now().Truncate(time.Second).Add(-time.Second)
	target := syncDigest([]byte(steamTestConnect))
	baseline := a.steamRestartBaselineLocked(target, stamp.Add(500*time.Millisecond))
	first, second := t.TempDir(), t.TempDir()
	o := steamLaunchObservation{at: stamp, target: target}
	a.announceSteamLaunchLocked(scopeSteamLaunchObservation(first, o), time.Now())
	command := modpackLaunchCommand{executable: filepath.Join(second, "steam.exe")}
	line := steamTestLaunchLine(stamp, "ExecuteSteamURL: steam://rungame/1284190/"+steamTestHost+"/"+steamTestConnect)
	writeSteamFixture(t, filepath.Join(second, filepath.FromSlash(steamLaunchLogPath)), line+"\n")
	if competing, err := a.peekSteamRestartCompetition(t.Context(), command, baseline); !competing || err != nil {
		t.Fatalf("a second Steam source bypassed the launch check: %v", err)
	}
	a.announceSteamLaunchLocked(scopeSteamLaunchObservation(second, o), time.Now())
	if !a.steamRestartCompetingLaunchLocked(baseline, time.Now()) {
		t.Fatal("the watcher lost the competing Steam source")
	}
}
