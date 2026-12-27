package desktop

import (
	"context"
	"sync"
	"time"
)

const (
	supportTTL       = 10 * time.Minute
	supportPairTTL   = 2 * time.Minute
	supportStepTTL   = 60 * time.Second
	supportPoll      = 2 * time.Second
	supportReplyPoll = 5 * time.Second
	supportHeartbeat = 8 * time.Second
	supportSilence   = 4 * supportHeartbeat
)

type supportSummary struct {
	Version             string `json:"version"`
	Updates             bool   `json:"updates"`
	Manager             string `json:"manager"`
	ProfileCount        int    `json:"profileCount"`
	ActiveProfile       bool   `json:"activeProfile"`
	BridgeReady         bool   `json:"bridgeReady"`
	GameRunning         bool   `json:"gameRunning"`
	CompatibilityIssues int    `json:"compatibilityIssues,omitempty"`
	PlayRole            string `json:"playRole,omitempty"`
}

type supportProposal struct {
	ID   uint64 `json:"id"`
	Step string `json:"step"`
}

type supportInstruction struct {
	supportProposal
	Revision uint64 `json:"revision"`
	Expires  int64  `json:"expires"`
}

type supportResult struct {
	ID      uint64 `json:"id"`
	Outcome string `json:"outcome"`
}

type supportView struct {
	Role       string           `json:"role,omitempty"`
	Phase      string           `json:"phase"`
	Expires    int64            `json:"expires,omitempty"`
	Phrase     string           `json:"phrase,omitempty"`
	Reason     string           `json:"reason,omitempty"`
	Peer       *supportSummary  `json:"peer,omitempty"`
	Proposal   *supportProposal `json:"proposal,omitempty"`
	Result     *supportResult   `json:"result,omitempty"`
	Code       string           `json:"code,omitempty"`
	ReviewStep string           `json:"reviewStep,omitempty"`
}

type supportCoordinator struct {
	mu      sync.Mutex
	parent  context.Context
	session *supportSession
}

// The coordinator mutex protects session state. The network worker alone owns
// relay capabilities and sequence numbers. Its callbacks verify the session
// pointer, so an older worker cannot update a replacement session.
type supportSession struct {
	role, phase, phrase, reason string
	expires                     time.Time
	cancel                      context.CancelFunc
	peer                        *supportSummary
	proposal                    *supportInstruction
	result                      *supportResult
	setup                       supportSummary
	root, libraryRevision       string
	revision, lastID            uint64
}

func (s *supportSession) view(now time.Time) supportView {
	if s == nil {
		return supportView{Phase: "idle"}
	}
	if s.phase != "ended" && !now.Before(s.expires) {
		return supportView{Role: s.role, Phase: "ended", Reason: "expired"}
	}
	v := supportView{Phase: s.phase, Role: s.role, Reason: s.reason}
	if s.phase != "ended" {
		v.Expires, v.Phrase, v.Peer, v.Result = s.expires.Unix(), s.phrase, s.peer, s.result
		if s.proposal != nil && now.Unix() < s.proposal.Expires {
			v.Proposal = &s.proposal.supportProposal
		}
	}
	return v
}

func (s *supportSession) end(reason string) {
	s.phase, s.reason, s.phrase = "ended", reason, ""
	s.peer, s.proposal, s.result = nil, nil, nil
	s.setup, s.root, s.libraryRevision = supportSummary{}, "", ""
	s.cancel()
}

func (a *App) finishSupport(s *supportSession, reason string) {
	a.support.mu.Lock()
	if a.support.session != s || s.phase == "ended" {
		a.support.mu.Unlock()
		return
	}
	s.end(reason)
	a.support.mu.Unlock()
	a.supportAudit("session " + reason)
}

func (a *App) supportAudit(code string) {
	// Every caller supplies constant state/outcome names, never wire data.
	a.flag("AI Support "+code, "info", "AI Support: "+code+".")
}

func validSupportStep(step string) bool {
	switch step {
	case "manager", "profiles", "activate", "import", "guest", "host", "compare", "bridge", "updates":
		return true
	}
	return false
}

func (a *App) currentSupportSetup() (supportSummary, string, string, error) {
	a.mu.Lock()
	root := a.config.Root
	v := supportSummary{Version: DesktopVersion, Manager: selectedManager(a.config, root), GameRunning: a.gameOpen}
	for _, addon := range a.addons {
		if addon.ID == bridgeID && addon.Verified && addon.Status == "active" && addon.InstallState == "installed" && !a.f7.F7Disabled {
			v.BridgeReady = true
			break
		}
	}
	if session := a.sessionCompatibility; session.Status == "mismatch" && session.Live && !a.bindings.Stale &&
		time.Since(time.Unix(session.Updated, 0)) <= sessionResultMaxAge {
		v.CompatibilityIssues = len(session.Issues)
	}
	a.mu.Unlock()
	v.Updates = a.desktopUpdateSnapshot().Supported
	a.play.mu.Lock()
	if p := a.play.attempt; p != nil && p.ended == "" && p.root == root {
		v.PlayRole = "host"
		if p.guest {
			v.PlayRole = "guest"
		}
	}
	a.play.mu.Unlock()
	library, revision, err := loadPackLibrary(a.dir)
	if err == nil {
		v.ProfileCount = len(library.Profiles)
		v.ActiveProfile = library.Activations[root].Active != nil
	}
	return v, root, revision, err
}
