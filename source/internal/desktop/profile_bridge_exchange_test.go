package desktop

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"planetcrafter-player-sync/internal/liverepair"
	"planetcrafter-player-sync/internal/service"
)

func TestProfileVaultBridgeToService(t *testing.T) {
	dll := os.Getenv("PLAYER_SYNC_PROFILE_TEST_DLL")
	if dll == "" {
		t.Skip("set PLAYER_SYNC_PROFILE_TEST_DLL to the compiled ProfileStateTests.dll")
	}
	cmd := exec.CommandContext(t.Context(), "dotnet", dll, t.TempDir())
	cmd.Env = append(os.Environ(), "PLAYER_SYNC_PROFILE_FIXTURE_EXPORT=1")
	output, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	server, err := service.New(service.Options{StateDir: t.TempDir(), ProfileVaultKey: bytes.Repeat([]byte{4}, 32)})
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewTLSServer(server.PublicHandler())
	defer api.Close()
	client := testVaultOwner(t, 7)
	testVaultTLS(client, api)
	const session = "0123456789abcdef0123456789abcdef"
	var prior vaultProfile
	var tag string
	var first int64
	count := 0
	for _, line := range bytes.Split(output, []byte("\n")) {
		if !bytes.HasPrefix(line, []byte("{")) {
			continue
		}
		doc, err := parseVaultRuntime(bytes.TrimSpace(line), session, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		next := vaultProfile{ID: strings.Repeat("b", 64), Manager: "guest", ObservedAt: doc.Generated}
		mods := make(map[string]vaultMod)
		observeVaultRuntime(mods, doc, liverepair.Receipt{Role: "guest", Session: session}, &next)
		next.Mods = sortedVaultMods(mods)
		merged := mergeVaultProfile(prior, next)
		data, err := json.Marshal(vaultDocument{Schema: 1, SupportAccess: true, Profiles: []vaultProfile{merged}})
		if err != nil || bytes.Contains(data, []byte(session)) {
			t.Fatal("could not produce a private profile record")
		}
		tag, err = client.Put(t.Context(), data, tag)
		if err != nil {
			t.Fatal(err)
		}
		raw, got, err := client.Get(t.Context())
		var saved vaultDocument
		if err != nil || got != tag || json.Unmarshal(raw, &saved) != nil || len(saved.Profiles) != 1 {
			t.Fatal("profile readback failed")
		}
		prior = saved.Profiles[0]
		if count == 0 {
			first = doc.Generated
		}
		row := prior.Mods[0]
		if row.ID != "custom.example" || row.LastUsedAt != first || row.LastUsed == nil ||
			row.LastUsed.Enabled != vaultYes || row.Enabled != vaultYes-count || row.Reason != "unknown" {
			t.Fatal("enabled-to-disabled transition changed last-used state or inferred intent")
		}
		count++
	}
	if count != 2 {
		t.Fatal("expected two game observations")
	}
}
