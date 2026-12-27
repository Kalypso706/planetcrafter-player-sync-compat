package desktop

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"testing"
	"time"
)

// Exercise the packaged Electron helper against the real monitor on an
// isolated port. Only native secure storage is substituted.
func TestProfileVaultShellExchange(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node is needed for the desktop identity exchange")
	}
	var token, owner [32]byte
	rand.Read(token[:])
	rand.Read(owner[:])
	t.Setenv(profileVaultDesktopTokenEnv, hex.EncodeToString(token[:]))
	a := newWorkflowTestApp(t, defaultService)
	server := httptest.NewUnstartedServer(a.Handler())
	a.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	const js = `
const {makeProfileVaultPoll} = require("../../desktop-shell/profile-vault.cjs");
const input = JSON.parse(require("node:fs").readFileSync(0, "utf8"));
let reads = 0;
const poll = makeProfileVaultPoll({
  origin: input.origin, csrf: input.csrf, token: Buffer.from(input.token, "hex"),
  stopping: () => false, audit: () => { process.exitCode = 1; },
  loadKey: async () => { reads++; return input.owner; },
  request: async (path, options) => {
    const r = await fetch(input.origin + path, {...options, redirect: "error"});
    return {status:r.status, body:await r.text()};
  },
});
poll().then(() => { if (reads !== input.expectedReads) process.exitCode = 2; });`
	for step, reads := range []int{0, 1, 0} {
		a.mu.Lock()
		a.config.ProfileVaultEnabled = step > 0
		a.mu.Unlock()
		input, err := json.Marshal(map[string]any{
			"origin": server.URL, "csrf": a.csrf, "token": hex.EncodeToString(token[:]),
			"owner": base64.RawURLEncoding.EncodeToString(owner[:]), "expectedReads": reads,
		})
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, node, "-e", js)
		cmd.Stdin = bytes.NewReader(input)
		if err := cmd.Run(); err != nil {
			t.Fatalf("desktop identity exchange step %d failed: %v", step, err)
		}
		a.mu.Lock()
		ok := a.profileVault.hasOwner == (step > 0) && (step == 0 || a.profileVault.owner == owner)
		a.mu.Unlock()
		if !ok {
			t.Fatalf("wrong owner state after step %d", step)
		}
	}
}
