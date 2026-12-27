package desktop

import (
	"testing"
	"time"
)

func TestSupportStaleAndInvalidFrames(t *testing.T) {
	a := newPackExchangeTestApp(t, "")
	now := time.Now()
	s := &supportSession{role: "player", phase: "active", revision: 3, expires: now.Add(time.Minute)}
	a.support.session = s
	frame := supportFrame{
		Protocol: supportProtocol, Challenge: "fixture-challenge",
		Suggest: &supportInstruction{supportProposal: supportProposal{ID: 20, Step: "compare"}, Revision: 2, Expires: now.Add(time.Minute).Unix()},
	}
	if !frame.valid("player", frame.Challenge) || frame.valid("helper", frame.Challenge) || frame.valid("player", "other session") {
		t.Fatal("support frame direction or session validation failed")
	}
	a.acceptSupportFrame(s, frame, now)
	if s.proposal != nil || s.result == nil || s.result.Outcome != "expired" {
		t.Fatal("stale profile revision opened a proposal")
	}
	frame.Suggest.Revision = 3
	a.acceptSupportFrame(s, frame, now)
	if s.proposal != nil {
		t.Fatal("replaying a previously rejected instruction opened a proposal")
	}
	frame.Suggest.ID++
	frame.Suggest.Expires = now.Unix()
	a.acceptSupportFrame(s, frame, now)
	if s.proposal != nil || s.result.ID != frame.Suggest.ID || s.result.Outcome != "expired" {
		t.Fatal("expired instruction opened a proposal")
	}
	var decoded supportFrame
	if decodeSupport([]byte(`{"protocol":"PSHELP/1","path":"/private"}`), &decoded) {
		t.Fatal("support decoder accepted an unknown field")
	}
}
