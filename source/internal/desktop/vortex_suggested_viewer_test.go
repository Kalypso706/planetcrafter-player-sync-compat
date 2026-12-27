package desktop

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

func TestVortexViewerResultFresh(t *testing.T) {
	now := time.Now()
	request := vortexViewerRequest{
		vortexHostRequest: vortexHostRequest{Schema: 1, ID: strings.Repeat("1", 32), Expires: now.Add(vortexHostExpiry).UnixMilli()},
		Size:              1000,
	}
	for _, tc := range []struct {
		name string
		id   string
		at   int64
		want bool
	}{
		{"same request", request.ID, now.UnixMilli(), true},
		{"different request", strings.Repeat("2", 32), now.UnixMilli(), false},
		{"old result", request.ID, now.Add(-time.Second).UnixMilli(), false},
		{"future result", request.ID, now.Add(time.Minute).UnixMilli(), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := vortexViewerResult{vortexHostResult: vortexHostResult{Schema: 1, ID: tc.id, UpdatedMS: tc.at}}
			if got := vortexViewerResultFresh(request, result, now); got != tc.want {
				t.Fatalf("vortexViewerResultFresh = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestVortexViewerClaimGatesLaunchUntilManagerSettles(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	now := time.Now()
	request := vortexViewerRequest{
		vortexHostRequest: vortexHostRequest{
			Schema: 1, ID: strings.Repeat("1", 32), Game: "planetcrafter", Manager: "vortex",
			Expires: now.Add(vortexHostExpiry).UnixMilli(),
		},
		Size: 1000,
	}
	write := func(file string, value any) {
		t.Helper()
		payload, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		if err := writeVortexBootstrapFile(dir, file, payload); err != nil {
			t.Fatal(err)
		}
	}
	profile := vortexGameProfiles{GameID: request.Game, Instance: request.Manager}
	view := vortexProfilesView{Fresh: true, UpdatedMS: now.UnixMilli()}
	write(vortexViewerClaimFile, request)
	if !vortexViewerPending(dir, profile, view, now) {
		t.Fatal("a claimed request must gate launches")
	}
	write(vortexViewerResultFile, vortexViewerResult{vortexHostResult: vortexHostResult{
		Schema: 1, ID: request.ID, Status: "settled", UpdatedMS: now.Add(time.Millisecond).UnixMilli(),
	}})
	if !vortexViewerPending(dir, profile, view, now) {
		t.Fatal("an older idle snapshot cannot settle a claim")
	}
	view.UpdatedMS += 2
	if vortexViewerPending(dir, profile, view, now) {
		t.Fatal("the matching fresh manager snapshot settles the claim")
	}
	if err := clearExpiredViewerRequest(dir, now); err == nil {
		t.Fatal("cleanup must preserve a claim until it expires")
	}
	if err := clearExpiredViewerRequest(dir, now.Add(vortexHostExpiry+time.Second)); err != nil {
		t.Fatal(err)
	}
}
