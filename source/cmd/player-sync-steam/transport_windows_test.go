//go:build windows && amd64

package main

import (
	"testing"
	"unsafe"
)

func TestSteamPreparationHost(t *testing.T) {
	for _, test := range []struct {
		code string
		want uint64
	}{
		{"jMqaBJqzfJB0001", 76561198999999999},
		{"SYPNQ4CuzFzF0001", ^uint64(0)},
		{"TYPNQ4CuzFzF0001", 0}, // Value above uint64.
		{"BA0001", 0},           // Noncanonical encoding of B.
		{"B00x1", 0},
		{"A0001", 0},
		{"", 0},
	} {
		if got := steamPreparationHost(test.code); got != test.want {
			t.Errorf("host for synthetic invite %q = %d, want %d", test.code, got, test.want)
		}
	}
}

func TestSteamPreparationReply(t *testing.T) {
	link := steamPreparationOrigin + "123abc_DEF"
	if got := steamPreparationLink("PSREADY1 " + link); got != link {
		t.Fatal("expected the preparation link")
	}
	for _, reply := range []string{
		"PSREADY1 " + link + "\n",
		"PSREADY1  " + link,
		"PSREADY1 " + steamPreparationOrigin,
		"PSREADY1 https://playersync.active-iq.com.evil.example/prepare#abc",
		"PSREADY1 http://playersync.active-iq.com/prepare#abc",
		"PSREADY1 https://playersync.active-iq.com/prepare?x=abc#abc",
		"OTHER " + link,
	} {
		if steamPreparationLink(reply) != "" {
			t.Error("accepted an unrelated or malformed reply")
		}
	}
}

func TestSteamPreparationWindowsABI(t *testing.T) {
	if unsafe.Sizeof(steamPreparationIdentity{}) != 136 ||
		unsafe.Offsetof(steamPreparationMessage{}.peer) != 16 ||
		unsafe.Offsetof(steamPreparationMessage{}.size) != 8 ||
		unsafe.Sizeof(steamPreparationGameInfo{}) != 24 {
		t.Fatal("Steamworks message, identity or friend-game ABI changed")
	}
}
