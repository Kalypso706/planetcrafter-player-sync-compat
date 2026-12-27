package desktop

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestVortexHealRoundTrip(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("Node required")
	}
	ext, _ := filepath.Abs("../../vortex-extension/index.js")
	config := t.TempDir()
	t.Setenv("APPDATA", config)
	t.Setenv("XDG_CONFIG_HOME", config)
	root := temporaryRoot(t).Name()
	staging := t.TempDir()
	game := filepath.Dir(root)
	for _, f := range []string{filepath.Join(game, "Planet Crafter.exe"), filepath.Join(staging, "bundle", "other.dll")} {
		writeSteamFixture(t, f, "fixture")
	}
	for _, name := range []string{"bundle", "single"} {
		f := filepath.Join(staging, name, "RoverGears.dll")
		writeSteamFixture(t, f, name)
		dst := filepath.Join(root, "plugins", name, "RoverGears.dll")
		if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.Link(f, dst); err != nil {
			t.Fatal(err)
		}
	}
	const script = `
const {watchProfiles}=require(process.argv[1]);
const [config,game,stage]=process.argv.slice(2);
const fs=require("node:fs"),path=require("node:path");
const profile={name:"Host",gameId:"planetcrafter",modState:{bundle:{enabled:true},single:{enabled:true}}};
const state={app:{instanceId:"test"},persistent:{profiles:{active:profile},
mods:{planetcrafter:{bundle:{installationPath:"bundle"},single:{installationPath:"single"}}},
deployment:{needToDeploy:{planetcrafter:false},purged:{}}},
settings:{profiles:{activeProfileId:"active"},gameMode:{discovered:{planetcrafter:{path:game}}}},
session:{base:{activity:{mods:[]}}}};
const handlers={},events=new (require("node:events").EventEmitter)();
const api={getState:()=>state,events,onAsync:(k,v)=>handlers[k]=v,onStateChange:()=>{}};
events.on("deploy-mods",async(done,id)=>{
 await handlers["will-deploy"](id);
 if(!profile.modState.single.enabled) fs.unlinkSync(path.join(game,"BepInEx","plugins","single","RoverGears.dll"));
 await handlers["did-deploy"](id);done();
});
watchProfiles(api,config,()=>{},{stagingFor:()=>stage,requestMS:15,heartbeatMS:150,
 bootstrapActions:{setModsEnabled:async(api,id,ids,on)=>{
 if(id!=="active"||ids.join()!=="single"||on) throw Error("unexpected action");
 profile.modState={...profile.modState,single:{enabled:false}};
 }}});
setInterval(()=>{},1000);
`
	ctx, cancel := context.WithTimeout(t.Context(), 18*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, "-e", script, ext, config, game, staging)
	var logs strings.Builder
	cmd.Stderr = &logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		cmd.Wait()
		if logs.Len() > 0 {
			t.Log(logs.String())
		}
	}()
	var v vortexGameProfiles
	for ctx.Err() == nil {
		v, err = readVortexProfileGame(game)
		if err == nil && v.HostScope != "" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	app := newPackExchangeTestApp(t, root)
	app.checkGame = func(context.Context) (bool, error) { return false, nil }
	dir, err := vortexHostFolder()
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	if err := app.dispatchVortexHost(ctx, dir, root, v); err != nil {
		t.Fatal(err)
	}
	pins := []packItem{{ID: "rovergears", SHA256: syncDigest([]byte("bundle")), Role: "required"}}
	for i := 0; i < 2; i++ {
		if err := app.healVortexDuplicates(ctx, root, "active", pins); err != nil {
			t.Fatal(err)
		}
	}
	if app.counters["Vortex duplicate repaired"] != 1 {
		t.Fatal("expected exactly one repair")
	}
	if _, err := os.Stat(filepath.Join(staging, "single", "RoverGears.dll")); err != nil {
		t.Fatal("staging modified")
	}
}
