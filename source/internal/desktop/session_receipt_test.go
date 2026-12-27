package desktop

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestSessionReceiptBinding(t *testing.T) {
	public, private, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	binding, err := makeSessionBinding(strings.Repeat("a", 64))
	if err != nil {
		t.Fatal(err)
	}
	prepare := sessionPrepared{RuntimeDigest: strings.Repeat("b", 64)}
	receipt, err := signSessionReceipt(binding, prepare, private)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	got, err := verifySessionReceipt(raw, binding, public, time.Now())
	if err != nil || got.RuntimeDigest != prepare.RuntimeDigest || got.Generation != binding.Generation {
		t.Fatalf("could not verify receipt: %v", err)
	}
	if _, err := verifySessionReceipt(raw, binding, public, time.Unix(binding.Expires, 0)); err == nil {
		t.Fatal("the receipt survived its deadline")
	}
	newSession, err := makeSessionBinding(binding.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifySessionReceipt(raw, newSession, public, time.Now()); err == nil {
		t.Fatal("accepted a receipt against a fresh session with the same manifest")
	}
	newPublic, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifySessionReceipt(raw, binding, newPublic, time.Now()); err == nil {
		t.Fatal("accepted a receipt signed by a different guest")
	}
	previous := receipt
	previous.Signature = ed25519.Sign(private, bytes.Replace(previous.signingBytes(),
		[]byte(sessionReceiptDomain), []byte("player-sync/guest-session/v1/receipt\n"), 1))
	previousJSON, err := json.Marshal(previous)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifySessionReceipt(previousJSON, binding, public, time.Now()); err == nil {
		t.Fatal("accepted a receipt signed for the previous session protocol")
	}
	receipt.RuntimeDigest = strings.Repeat("c", 64)
	modified, err := json.Marshal(receipt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := verifySessionReceipt(modified, binding, public, time.Now()); err == nil {
		t.Fatal("accepted an altered runtime digest")
	}
	prepare.UI = map[string]string{"hudmetrics": sessionHudDigest}
	if _, err := signSessionReceipt(binding, prepare, private); err != nil {
		t.Fatal("the approved personal UI build was rejected")
	}
	prepare.UI["hudmetrics"] = strings.Repeat("d", 64)
	if _, err := signSessionReceipt(binding, prepare, private); err == nil {
		t.Fatal("accepted an unreviewed personal UI build")
	}
}

func TestSessionSignalDomain(t *testing.T) {
	raw := newPackInvite()
	legacy, err := packInviteKeys(raw)
	if err != nil {
		t.Fatal(err)
	}
	offer, err := sessionSignalKeys(sessionCodePrefix+raw, sessionOfferDomain)
	if err != nil {
		t.Fatal(err)
	}
	answer, err := sessionSignalKeys(raw, sessionAnswerDomain)
	if err != nil {
		t.Fatal(err)
	}
	if legacy.lookup == offer.lookup || offer.lookup == answer.lookup || answer.lookup == legacy.lookup {
		t.Fatal("different protocols can claim the same signaling record")
	}
	if _, err := sessionSignalKeys(raw, sessionOfferDomain); err == nil {
		t.Fatal("accepted an invite without the temporary session prefix")
	}
	if _, err := sessionSignalKeys("S-"+raw, sessionOfferDomain); err == nil {
		t.Fatal("accepted a previous generation code")
	}
}
