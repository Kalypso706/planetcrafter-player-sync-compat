package desktop

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVortexHostDeploymentThroughExtension(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node.js is required to exercise the Vortex extension")
	}
	extension, err := filepath.Abs(filepath.Join("..", "..", "vortex-extension", "index.js"))
	if err != nil {
		t.Fatal(err)
	}
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	t.Setenv("APPDATA", config)
	root := temporaryRoot(t).Name()
	gameDir := filepath.Dir(root)
	staging := t.TempDir()
	if err := os.WriteFile(filepath.Join(gameDir, "Planet Crafter.exe"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	const script = `
const { EventEmitter } = require("node:events");
const { watchProfiles } = require(process.argv[1]);
const [appData, gamePath, stagingPath] = process.argv.slice(2);
const state = {
  app: { instanceId: "mock-instance" },
  persistent: {
    profiles: { active: { gameId: "planet", name: "Host profile", modState: {} } },
    deployment: { needToDeploy: { planet: true }, purged: {} },
  },
  settings: {
    gameMode: { discovered: { planet: { path: gamePath } } },
    profiles: { activeProfileId: "active" },
  },
  session: { base: { activity: { mods: [] } } },
};
const handlers = new Map();
const events = new EventEmitter();
const api = {
  getState: () => state,
  onAsync: (name, fn) => handlers.set(name, fn),
  onStateChange: () => {},
  events,
};
events.on("deploy-mods", async (callback, profile, _progress, options) => {
  try {
    if (profile !== "active" || options?.failOnError !== true) throw new Error("wrong deployment request");
    state.session.base.activity.mods = ["deployment"];
    await handlers.get("will-deploy")(profile);
    await new Promise(resolve => setTimeout(resolve, 800));
    state.session.base.activity.mods = [];
    state.persistent.deployment.needToDeploy.planet = false;
    await handlers.get("did-deploy")(profile);
    callback();
  } catch (err) {
    callback(err);
  }
});
watchProfiles(api, appData, () => {}, { stagingFor: () => stagingPath, requestMS: 15 });
setInterval(() => {}, 500);
`
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", script, extension, config, gameDir, staging)
	var logs strings.Builder
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		if err := cmd.Wait(); err != nil && logs.Len() > 0 {
			t.Log(logs.String())
		}
	})
	for {
		game, err := readVortexProfileGame(gameDir)
		if err == nil && game.HostScope != "" {
			if game.ActiveID != "active" || game.DeployedID != "" {
				t.Fatal("test must start with an active profile without prior deployment")
			}
			break
		}
		select {
		case <-ctx.Done():
			t.Fatal("extension did not publish the active Vortex profile")
		case <-time.After(25 * time.Millisecond):
		}
	}
	app := newPackExchangeTestApp(t, root)
	apply, err := app.prepareVortexHostReconcile(ctx, root, nil, packPlan{})
	if err != nil {
		t.Fatal(err)
	}
	if err := apply(ctx); err != nil {
		t.Fatal(err)
	}
	deployed, err := readVortexProfileGame(gameDir)
	if err != nil || deployed.DeployedID != "active" {
		t.Fatalf("desktop did not receive the confirmed deployment: %v", err)
	}
	if app.counters["Host Vortex deployment requested"] != 1 || app.counters["Host Vortex deployment confirmed"] != 1 {
		t.Fatal("expected exactly one verified manager action")
	}

	// Cancel a second request after Vortex has claimed it. The guarded
	// integration must remain in progress until the real file handoff settles.
	apply, err = app.prepareVortexHostReconcile(ctx, root, nil, packPlan{})
	if err != nil {
		t.Fatal(err)
	}
	attempt, stopAttempt := context.WithCancel(ctx)
	defer stopAttempt()
	finished := make(chan error, 1)
	go func() { finished <- apply(attempt) }()
	dir, err := vortexHostFolder()
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	for {
		var claim vortexHostRequest
		if readVortexHostJSON(dir, vortexHostClaimFile, &claim) == nil {
			break
		}
		select {
		case err := <-finished:
			t.Fatalf("deployment ended before claiming the request: %v", err)
		case <-ctx.Done():
			t.Fatal("Vortex did not claim the deployment")
		case <-time.After(20 * time.Millisecond):
		}
	}
	stopAttempt()
	if err := hostVortexLaunchGuard(root); err == nil {
		t.Fatal("allowed another launch while cancelled Vortex deployment was running")
	}
	select {
	case err := <-finished:
		t.Fatalf("returned before Vortex settled: %v", err)
	case <-time.After(100 * time.Millisecond):
	}
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancelled launch after settlement, got %v", err)
		}
	case <-ctx.Done():
		t.Fatal("cancelled operation did not settle within its test deadline")
	}
	if err := hostVortexLaunchGuard(root); err != nil {
		t.Fatalf("settled deployment continued blocking launch: %v", err)
	}
}

func TestVortexHostRequestDoesNotReplaceLiveRequest(t *testing.T) {
	dir, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	now := time.Now()
	request := vortexHostRequest{
		Schema: 1, ID: strings.Repeat("c", 32), Scope: strings.Repeat("a", 32),
		Game: "planet", Profile: "active", Manager: "vortex", Expires: now.Add(vortexHostExpiry).UnixMilli(),
	}
	if err := writeVortexHostRequest(dir, request, now); err != nil {
		t.Fatal(err)
	}
	other := request
	other.ID = strings.Repeat("d", 32)
	if err := writeVortexHostRequest(dir, other, now); err == nil {
		t.Fatal("accepted replacing an active deployment request")
	}
	removeVortexHostRequest(dir, other.ID)
	var saved vortexHostRequest
	if err := readVortexHostJSON(dir, vortexHostRequestFile, &saved); err != nil || saved != request {
		t.Fatalf("another operation changed the active request: %v", err)
	}
	removeVortexHostRequest(dir, request.ID)
	if _, err := dir.Lstat(vortexHostRequestFile); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("did not cancel the selected request: %v", err)
	}
}

func TestVortexHostRejectsUnexpectedResultFields(t *testing.T) {
	path := t.TempDir()
	if err := os.WriteFile(filepath.Join(path, vortexHostResultFile),
		[]byte(`{"schema":1,"id":"abc","status":"settled","unexpected":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	dir, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := readVortexHostJSON(dir, vortexHostResultFile, &vortexHostResult{}); err == nil {
		t.Fatal("accepted unexpected deployment result fields")
	}
}
