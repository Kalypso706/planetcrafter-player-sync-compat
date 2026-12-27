package main

import (
	"slices"
	"strings"
	"testing"
)

func TestProfileIdentityOnlyForOwnedMonitor(t *testing.T) {
	parent := []string{"A=1", vaultDesktopEnv + "=stale", strings.ToLower(vaultDesktopEnv) + "=other", "B=2"}
	if got := desktopChildEnvironment(parent, ""); !slices.Equal(got, []string{"A=1", "B=2"}) {
		t.Fatal("attached desktop inherited an unrelated handoff")
	}
	want := []string{"A=1", "B=2", vaultDesktopEnv + "=current"}
	if got := desktopChildEnvironment(parent, "current"); !slices.Equal(got, want) {
		t.Fatal("owned desktop did not receive an isolated handoff")
	}
}
