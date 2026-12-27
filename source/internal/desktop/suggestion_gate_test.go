package desktop

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func pendingSuggestionFixture(a *App) {
	a.suggestions.selection = a.suggestionSelectionLocked()
	a.suggestions.rows = []suggestionRow{{Key: strings.Repeat("a", 64), State: "pending"}}
}

func TestSuggestionGateDoesNotHoldForBackgroundChecking(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	now := time.Now()
	a.suggestions.started = now
	if err := a.gameLaunchBlockedLocked(steamLaunchBaseline{}, now); err != nil {
		t.Fatalf("initial suggestion check blocked launch: %v", err)
	}
	if a.counters["Game launches continued with optional suggestions"] != 1 {
		t.Fatal("an optional background check was not recorded")
	}
	if err := a.gameLaunchBlockedLocked(steamLaunchBaseline{}, now.Add(suggestionsCheckTimeout)); err != nil {
		t.Fatalf("offline timeout delayed launch: %v", err)
	}

	pendingSuggestionFixture(a)
	a.suggestions.checked = true
	for _, state := range []string{"pending", "accepted", "installed", "later", "skipped"} {
		a.suggestions.rows[0].State = state
		err := a.gameLaunchBlockedLocked(steamLaunchBaseline{}, now)
		if state == "pending" || state == "accepted" {
			if !errors.Is(err, errSuggestionsPending) {
				t.Fatalf("state %s did not require review: %v", state, err)
			}
		} else if err != nil {
			t.Fatalf("state %s should allow launch: %v", state, err)
		}
	}
}

func TestSuggestionGateRecoversLateManagerReviewHold(t *testing.T) {
	a := newPackExchangeTestApp(t, temporaryRoot(t).Name())
	err := errors.New("Launch review ended")
	if got := a.initializationSuggestionDispatchErrorLocked(err); got != err {
		t.Fatalf("attributed an unrelated launch error to suggestions: %v", got)
	}
	pendingSuggestionFixture(a)
	var recovery *initializationRecovery
	got := a.initializationSuggestionDispatchErrorLocked(err)
	if !errors.As(got, &recovery) || recovery.action != recoveryReviewSuggestions || !errors.Is(got, err) {
		t.Fatalf("missing scoped review action with original error: %v", got)
	}
	a.managerFollow.generation++
	if got := a.initializationSuggestionDispatchErrorLocked(err); got != err {
		t.Fatalf("announced stale review: %v", got)
	}
}

func TestSteamGuestInvitationContinuesWithOptionalSuggestions(t *testing.T) {
	for _, state := range []string{"checking", "pending", "accepted"} {
		t.Run(state, func(t *testing.T) {
			a, f, now := steamInviteFixture(t)
			pending := 0
			if state == "checking" {
				a.suggestions.started = now
			} else {
				pendingSuggestionFixture(a)
				a.suggestions.rows[0].State = state
				pending = 1
			}
			view, _ := a.steamInviteBridge(packExchangeHTTP{}, f, now)
			if !view.Armed || view.SuggestionsDeferred || view.SuggestionsPending != pending ||
				view.Decision != nil || len(view.TX) != 1 || a.guestSession == nil || a.guestSession.steam.native != *f.Pending {
				t.Fatalf("optional suggestions delayed the invite: %+v", view)
			}
			if got := a.counters["Steam guest invitations continued with optional suggestions"]; got != 1 {
				t.Fatalf("expected one observed invitation decision, got %d", got)
			}
		})
	}
}

func TestSuggestionDeploymentHoldsGuestTicketUntilFilesAreStable(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	pendingSuggestionFixture(a)
	a.suggestions.deployment = &suggestionDeployment{view: suggestionDeploymentView{Status: "deploying"}}
	h := packExchangeHTTP{}
	for i := range 3 {
		view, _ := a.steamInviteBridge(h, f, now.Add(time.Duration(i)*time.Second))
		if !view.Armed || !view.SuggestionsDeferred || view.SuggestionsPending != 1 ||
			len(view.SuggestionsRevision) != 64 || view.Decision != nil ||
			len(view.TX) != 0 || a.guestSession != nil {
			t.Fatalf("a held ticket advanced or was cancelled: %+v", view)
		}
	}
	if got := a.counters["Steam guest invitations deferred for suggestions"]; got != 3 {
		t.Fatalf("expected three observed gate checks, got %d", got)
	}
	a.suggestions.deployment = nil
	view, _ := a.steamInviteBridge(h, f, now.Add(3*time.Second))
	if view.SuggestionsDeferred || view.SuggestionsPending != 1 || a.guestSession == nil ||
		a.guestSession.steam.native != *f.Pending || len(view.TX) != 1 {
		t.Fatalf("completion did not release the same Steam invitation: %+v", view)
	}
}

func TestSteamHostRequestsContinueWithOptionalSuggestionsAfterDeployment(t *testing.T) {
	a, f, now := steamInviteFixture(t)
	pendingSuggestionFixture(a)
	a.suggestions.deployment = &suggestionDeployment{view: suggestionDeploymentView{Status: "deploying"}}
	h := packExchangeHTTP{}
	a.steamHostOfferWorker = func(_ packExchangeHTTP, _ *guestSession) {}
	target := syncDigest([]byte(steamTestConnect))
	f.Pending = nil
	f.Context = &steamInviteContext{World: "hosting", Phase: "hosting", Epoch: steamTestID("d"), Target: target}
	f.RX = []friendPacket{hostTestHello(steamTestHost, "1", target, now.Add(5*time.Second))}
	view, _ := a.steamInviteBridge(h, f, now)
	host := a.guestSession.steam.host
	if !view.HostActive || !view.SuggestionsDeferred || len(host.peers) != 0 || len(view.TX) != 0 {
		t.Fatalf("host authorized a new request during deployment: %+v", view)
	}
	a.suggestions.deployment = nil
	now = now.Add(6 * time.Second)
	view, _ = a.steamInviteBridge(h, f, now)
	if view.SuggestionsDeferred || len(host.peers) != 0 {
		t.Fatalf("expired request was revived after deployment: %+v", view)
	}
	f.RX = []friendPacket{hostTestHello(steamTestHost, "2", target, now.Add(time.Minute))}
	view, _ = a.steamInviteBridge(h, f, now)
	if !view.HostActive || view.SuggestionsDeferred || view.SuggestionsPending != 1 || len(host.peers) != 1 {
		t.Fatalf("optional suggestions blocked a fresh host request: %+v", view)
	}
	if got := a.counters["Steam host requests continued with optional suggestions"]; got != 1 {
		t.Fatalf("expected one observed eligible host request, got %d", got)
	}
}
