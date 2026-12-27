"use strict";

const test = require("node:test");
const assert = require("node:assert/strict");
const { EventEmitter } = require("node:events");
const fs = require("node:fs/promises");
const os = require("node:os");
const path = require("node:path");
const { setTimeout: sleep } = require("node:timers/promises");
const { gatherGames, gatherProfileInventory, watchProfiles, writeSnapshot, readHostRequestShape, readBootstrapRequestShape, bootstrapFiles, matchingBootstrapProfile,
  readViewerRequestShape, viewerFiles, sameViewerProfileState } =
  require("../vortex-extension/index.js");

const gamePath = path.join(os.tmpdir(), "Example Planet Crafter");
const staging = path.join(os.tmpdir(), "Example Vortex Staging");
const isGameExecutable = async filename => filename === path.join(gamePath, "Planet Crafter.exe");

function fixture() {
  return {
    app: { instanceId: "vortex-instance" },
    persistent: {
      deployment: { needToDeploy: { planet: false }, purged: {} },
      profiles: {
        active: { gameId: "planet", name: "Active setup", modState: {} },
        inactive: { gameId: "planet", name: "Second setup" },
        removed: { gameId: "planet", name: "Pending removal", pendingRemove: true },
        unrelated: { gameId: "other", name: "Another game" },
      },
    },
    settings: {
      gameMode: { discovered: { planet: { path: gamePath }, other: { path: path.join(os.tmpdir(), "Other") } } },
      profiles: { activeProfileId: "active", nextProfileId: "active" },
    },
    session: { base: { activity: { mods: [] } } },
  };
}

test("export Planet Crafter names without marking an unobserved deployment", async () => {
  const state = fixture();
  const result = await gatherGames(state, undefined, isGameExecutable);
  assert.deepEqual(result, { games: [{
    path: gamePath,
    profiles: [{ id: "active", name: "Active setup" }, { id: "inactive", name: "Second setup" }],
    active_id: "active",
    deployed_id: "",
  }], omitted: 0 });
  state.settings.profiles.nextProfileId = "inactive";
  const switching = await gatherGames(state, { id: "active", gameId: "planet", confirmed: true }, isGameExecutable);
  assert.equal(switching.games[0].active_id, "");
  assert.equal(switching.games[0].deployed_id, "");
});

test("omit unsupported or duplicate profile identifiers and nonprinting names", async () => {
  const state = fixture();
  state.persistent.profiles["bad id"] = { gameId: "planet", name: "Invalid ID" };
  state.persistent.profiles["ACTIVE"] = { gameId: "planet", name: "Duplicate ID" };
  state.persistent.profiles.badName = { gameId: "planet", name: "Hello\nworld" };
  const result = await gatherGames(state, undefined, isGameExecutable);
  assert.equal(result.omitted, 3);
  assert.deepEqual(result.games[0].profiles.map(profile => profile.id), ["active", "inactive"]);
});

function startWatch(t, state, options = {}) {
  const handlers = new Map();
  const watchers = [];
  const snapshots = [];
  const api = {
    events: new EventEmitter(),
    getState: () => state,
    onAsync: (event, handler) => handlers.set(event, handler),
    onStateChange: (key, callback) => watchers.push({ key: key.join("."), callback }),
  };
  const stop = watchProfiles(api, os.tmpdir(), () => {}, {
    gather: (next, deployed) => gatherGames(next, deployed, isGameExecutable, () => staging),
    write: async (_directory, snapshot, current) => {
      if (!current()) return false;
      snapshots.push(snapshot);
      return true;
    },
    ...options,
  });
  t.after(stop);
  const changed = key => watchers.forEach(watch => {
    if (!key || key === watch.key) watch.callback();
  });
  async function snapshotAfter(action = () => {}) {
    const previous = snapshots.length;
    await action();
    for (let attempt = 0; snapshots.length === previous && attempt < 100; attempt++) await sleep(10);
    assert.ok(snapshots.length > previous, "profile export published a snapshot");
    const latest = snapshots.at(-1);
    assert.equal(latest.schema, 1);
    assert.ok(latest.updated_ms > 0);
    return latest.games[0];
  }
  return { handlers, changed, snapshotAfter, latest: () => snapshots.at(-1), events: api.events };
}

test("require a short-lived scoped Host request without paths or commands", () => {
  const now = Date.now();
  const request = {
    schema: 1, id: "1".repeat(32), scope: "2".repeat(32),
    profile_id: "active", game_id: "planet", instance: "vortex-instance", expires_ms: now + 500,
  };
  assert.equal(readHostRequestShape(request, now), request);
  for (const variant of [
    { ...request, expires_ms: now },
    { ...request, expires_ms: now + 20_000 },
    { ...request, id: "../target" },
    { ...request, game_id: "bad path" },
    { ...request, command: "anything" },
    { ...request, staging_path: staging },
  ]) assert.equal(readHostRequestShape(variant, now), undefined);
});

test("Vortex bootstrap accepts only a short-lived offer scoped to Planet Crafter", () => {
  const now = Date.now();
  const request = {
    schema: 1, id: "1".repeat(32), scope: "2".repeat(32), profile_id: "active",
    game_id: "planetcrafter", instance: "vortex-instance", expires_ms: now + 500,
    sha256: "3".repeat(64), size: 500,
  };
  assert.deepEqual(readBootstrapRequestShape(request, now), request);
  const reuse = { ...request, loader_id: "BepInEx-5.4.23.6" };
  assert.deepEqual(readBootstrapRequestShape(reuse, now), reuse);
  for (const variant of [
    { ...request, archive: staging },
    { ...request, size: 100 << 20 },
    { ...request, sha256: ".".repeat(64) },
    { ...request, game_id: "another-game" },
    { ...request, expires_ms: now },
    { ...request, loader_id: "BepInEx.." },
    { ...request, loader_id: "BepInEx/.." },
  ]) assert.equal(readBootstrapRequestShape(variant, now), undefined);
});

test("Viewer deployment requests only identify the active Planet Crafter profile", () => {
  const now = Date.now();
  const request = {
    schema: 1, id: "a".repeat(32), scope: "b".repeat(32), profile_id: "active",
    game_id: "planetcrafter", instance: "vortex-instance", expires_ms: now + 1000, size: 256,
  };
  assert.deepEqual(readViewerRequestShape(request, now), request);
  for (const variant of [
    { ...request, archive: staging },
    { ...request, sha256: "f".repeat(64) },
    { ...request, game_id: "another-game" },
    { ...request, expires_ms: now - 1 },
    { ...request, size: (64 << 10) + 1 },
    { ...request, profile_id: "../different" },
  ]) assert.equal(readViewerRequestShape(variant, now), undefined);
});

test("Viewer installer uses the exact DLL from the Nexus ZIP", () => {
  const dll = "BepInEx/plugins/InterplanetaryInventoryViewer.dll";
  assert.deepEqual(viewerFiles([dll, "README.txt"], "planetcrafter"), [
    { source: dll, destination: path.normalize(dll), type: "copy" },
  ]);
  for (const files of [
    ["README.txt"], [dll, dll], [dll, "winhttp.dll"], [dll, "BepInEx/plugins/../other.dll"],
  ]) assert.equal(viewerFiles(files, "planetcrafter"), undefined);
  assert.equal(viewerFiles([dll], "other-game"), undefined);
});

test("Viewer deploy preserves existing mod selections and checks enablement", () => {
  const before = { loader: { enabled: true }, optional: { enabled: false } };
  const installed = { ...before, viewer: { enabled: false } };
  const enabled = { ...installed, viewer: { enabled: true } };
  assert.ok(sameViewerProfileState(before, before));
  assert.ok(sameViewerProfileState(before, installed, "viewer"));
  assert.ok(sameViewerProfileState(before, enabled, "viewer", true));
  assert.equal(sameViewerProfileState(before, enabled, "viewer"), false);
  assert.equal(sameViewerProfileState(before, enabled, "loader", true), false);
  assert.equal(sameViewerProfileState(before, { ...enabled, loader: { enabled: false } }, "viewer", true), false);
});

test("Vortex bootstrap installer preserves only scoped loader and mod paths", () => {
  const inputs = [
    "winhttp.dll",
    "doorstop_config.ini",
    ".doorstop_version",
    "BepInEx/core/BepInEx.dll",
    "BepInEx/patchers/ModConfMenu.Patcher.dll",
    "BepInEx/plugins/ModConfMenu/ModConfMenu.dll",
    "BepInEx/plugins/ModConfMenu/ModConfMenu.Addon.dll",
    "BepInEx/plugins/ModConfMenu/fonts/OFL.txt",
    "BepInEx/plugins/Local-PlayerSync/PlayerSyncPlugin.dll",
  ].map(name => "playersync-prerequisites/" + name);
  const result = bootstrapFiles(inputs, "planetcrafter");
  assert.equal(result.length, inputs.length);
  assert.equal(result.at(-1).destination, path.join("BepInEx", "plugins", "Local-PlayerSync", "PlayerSyncPlugin.dll"));
  assert.equal(bootstrapFiles(inputs, "another-game"), undefined);
  assert.equal(bootstrapFiles(inputs.slice(1), "planetcrafter"), undefined);
  assert.equal(bootstrapFiles(inputs.slice(4), "planetcrafter", true).length, 5);
  assert.equal(bootstrapFiles(inputs.slice(5), "planetcrafter", true), undefined);
  assert.equal(bootstrapFiles(inputs, "planetcrafter", true), undefined);
  for (const bad of [
    "winhttp.DLL", "Planet Crafter.exe", "BepInEx/plugins/ModConfMenu/../extra.dll", "BepInEx/core/file.dll:ads",
  ]) assert.equal(bootstrapFiles([...inputs, "playersync-prerequisites/" + bad], "planetcrafter"), undefined);
});

test("Vortex reuse retains only the package owning the verified loader", () => {
  const state = {
    persistent: {
      profiles: { original: { modState: { loader: { enabled: true }, optional: { enabled: false } } } },
      mods: { planetcrafter: { loader: { installationPath: "loader" } } },
      deployment: { needToDeploy: { planetcrafter: false } },
    },
  };
  const request = { loader_id: "loader", profile_id: "original", game_id: "planetcrafter" };
  assert.equal(matchingBootstrapProfile(state, request, "original"), true);
  state.persistent.deployment.needToDeploy.planetcrafter = true;
  assert.equal(matchingBootstrapProfile(state, request, "original"), false);
  state.persistent.deployment.needToDeploy.planetcrafter = false;
  state.persistent.profiles.original.modState.optional.enabled = true;
  assert.equal(matchingBootstrapProfile(state, request, "original"), false);
});

test("route Host deployment through Vortex for the exact current profile", async t => {
  const state = fixture();
  const results = [];
  let pending;
  const watch = startWatch(t, state, {
    stagingFor: () => staging, isGameFile: isGameExecutable, requestMS: 5,
    getRequest: async () => {
      const request = pending;
      pending = undefined;
      return request && { request, claim: async () => !request.withdrawn };
    },
    writeHostResult: async (_appData, result) => { results.push(result); },
  });
  const active = await watch.snapshotAfter();
  assert.equal(active.deployed_id, "");
  assert.equal(active.active_id, "active");
  assert.match(active.host_scope, /^[a-f\d]{32}$/);
  const request = {
    schema: 1, id: "1".repeat(32), scope: active.host_scope,
    profile_id: "active", game_id: "planet", instance: "vortex-instance", expires_ms: Date.now() + 2000,
  };
  const resultsAfter = async (next) => {
    const size = results.length;
    pending = next;
    for (let attempt = 0; results.length === size && attempt < 100; attempt++) await sleep(10);
    assert.equal(results.length, size + 1);
    return results.at(-1);
  };
  let deployments = 0;
  watch.events.on("deploy-mods", async (done, profileId, progress, options) => {
    deployments++;
    assert.equal(profileId, "active");
    assert.equal(progress, undefined);
    assert.deepEqual(options, { failOnError: true });
    await watch.handlers.get("will-deploy")(profileId);
    await watch.handlers.get("did-deploy")(profileId);
    done();
  });
  assert.equal((await resultsAfter({ ...request, profile_id: "inactive" })).status, "refused");
  state.session.base.activity.mods = ["deployment"];
  assert.equal((await resultsAfter(request)).status, "refused");
  state.session.base.activity.mods = [];
  assert.equal((await resultsAfter(request)).status, "settled");
  assert.equal(deployments, 1);
  assert.equal((await resultsAfter(request)).status, "refused");
  state.persistent.profiles.active.modState = { changed: { enabled: true } };
  watch.changed();
  assert.equal((await resultsAfter(request)).status, "refused");
  assert.equal(deployments, 1);
});

test("Vortex callbacks that skipped deployment cannot confirm a Host profile", async t => {
  const state = fixture();
  let pending;
  let reported;
  const watch = startWatch(t, state, {
    stagingFor: () => staging, isGameFile: isGameExecutable, requestMS: 5,
    getRequest: async () => {
      const request = pending;
      pending = undefined;
      return request && { request, claim: async () => true };
    },
    writeHostResult: async (_appData, result) => { reported = result; },
  });
  const active = await watch.snapshotAfter();
  watch.events.on("deploy-mods", done => done());
  pending = {
    schema: 1, id: "1".repeat(32), scope: active.host_scope,
    profile_id: "active", game_id: "planet", instance: "vortex-instance", expires_ms: Date.now() + 2000,
  };
  for (let attempt = 0; !reported && attempt < 100; attempt++) await sleep(10);
  assert.equal(reported?.status, "failed");
});

test("observe full deployment completion, mod changes and profile switches", async t => {
  const state = fixture();
  const { handlers, changed, snapshotAfter } = startWatch(t, state);
  assert.equal((await snapshotAfter()).deployed_id, "");
  const begin = () => {
    state.session.base.activity.mods = ["deployment"];
    state.persistent.deployment.needToDeploy.planet = true;
    return handlers.get("will-deploy")("active");
  };
  const complete = () => {
    state.session.base.activity.mods = [];
    state.persistent.deployment.needToDeploy.planet = false;
    changed();
  };
  assert.equal((await snapshotAfter(begin)).deployed_id, "");
  assert.equal((await snapshotAfter(() => handlers.get("did-deploy")("active"))).deployed_id, "");
  const deployed = await snapshotAfter(complete);
  assert.equal(deployed.deployed_id, "active");
  assert.equal(deployed.staging_path, staging);
  assert.equal(deployed.game_id, "planet");
  assert.equal(deployed.instance, "vortex-instance");
  const changedMods = await snapshotAfter(() => {
    state.persistent.profiles.active.modState = { sample: { enabled: true } };
    changed();
  });
  assert.equal(changedMods.deployed_id, "");
  assert.equal(changedMods.staging_path, undefined);

  await snapshotAfter(begin);
  await snapshotAfter(() => handlers.get("did-deploy")("active"));
  await snapshotAfter(complete);
  const switched = await snapshotAfter(() => {
    state.settings.profiles.nextProfileId = "inactive";
    changed();
  });
  assert.equal(switched.active_id, "");
  assert.equal(switched.deployed_id, "");
});

test("failed or purged deployments cannot be confirmed by a later state update", async t => {
  const state = fixture();
  const { handlers, changed, snapshotAfter } = startWatch(t, state);
  await snapshotAfter();
  const runDeployment = async () => {
    state.session.base.activity.mods = ["deployment"];
    state.persistent.deployment.needToDeploy.planet = true;
    await handlers.get("will-deploy")("active");
    await handlers.get("did-deploy")("active");
  };
  await snapshotAfter(runDeployment);
  const failed = await snapshotAfter(() => {
    state.session.base.activity.mods = [];
    changed();
  });
  assert.equal(failed.deployed_id, "");
  const reset = await snapshotAfter(() => {
    state.persistent.deployment.needToDeploy.planet = false;
    changed();
  });
  assert.equal(reset.deployed_id, "");
  await snapshotAfter(runDeployment);
  await snapshotAfter(() => handlers.get("will-purge")("active"));
  const purged = await snapshotAfter(() => {
    state.session.base.activity.mods = [];
    state.persistent.deployment.needToDeploy.planet = false;
    changed();
  });
  assert.equal(purged.deployed_id, "");
});

test("write complete JSON atomically and preserve the prior snapshot on supersession", async t => {
  const appData = await fs.mkdtemp(path.join(os.tmpdir(), "player-sync-vortex-"));
  const directory = path.join(appData, "PlanetCrafterPlayerSync");
  const filename = path.join(directory, "vortex-profiles.json");
  t.after(async () => {
    await fs.unlink(filename).catch(err => { if (err.code !== "ENOENT") throw err; });
    await fs.rmdir(directory).catch(err => { if (err.code !== "ENOENT") throw err; });
    await fs.rmdir(appData);
  });
  const original = { schema: 1, updated_ms: 100, games: [] };
  assert.equal(await writeSnapshot(appData, original, () => true), true);
  assert.equal(await writeSnapshot(appData, { ...original, updated_ms: 200 }, () => false), false);
  assert.deepEqual(JSON.parse(await fs.readFile(filename, "utf8")), original);
  assert.deepEqual(await fs.readdir(directory), ["vortex-profiles.json"]);
});

test("duplicate repair restores the standalone mod if Vortex leaves a duplicate", async t => {
  const {repairDuplicates, duplicatePlan} = require("../vortex-extension/index.js");
  const dir = await fs.mkdtemp(path.join(os.tmpdir(), "playersync-heal-"));
  t.after(() => fs.rm(dir, {recursive:true, force:true}));
  const state=fixture();
  const profile=state.persistent.profiles.active;
  const scope={ gamePath:dir, staging:path.join(dir,"mods"), profile_id:"active",
    game_id:"planet", instance:"test", token:"initial", modState:profile.modState };
  const plugins=path.join(dir,"BepInEx","plugins");
  state.persistent.mods={planet:{}};
  for(const name of ["bundle","standalone"]){
    const base=path.join(scope.staging,name);
    await fs.mkdir(base,{recursive:true});
    await fs.mkdir(path.join(plugins,name),{recursive:true});
    await fs.writeFile(path.join(base,"RoverGears.dll"),"same");
    await fs.link(path.join(base,"RoverGears.dll"),path.join(plugins,name,"RoverGears.dll"));
    profile.modState[name]={enabled:true};
    state.persistent.mods.planet[name]={installationPath:name};
  }
  await fs.writeFile(path.join(scope.staging,"bundle","Other.dll"),"other");
  const request={profile_id:"active",expires_ms:Date.now()+10000,
    repair:"rovergears:"+require("node:crypto").createHash("sha256").update("same").digest("hex")};
  const calls=[];
  const actions={setModsEnabled:async(_,id,ids,on)=>{
    assert.equal(id,"active");
    assert.deepEqual(ids,["standalone"]);
    calls.push(on);
    profile.modState.standalone.enabled=on;
  }};
  let deployments=0;
  await assert.rejects(repairDuplicates({getState:()=>state}, actions, scope,request,
    ()=>scope,async()=>{deployments++;}),/did not retain/);
  assert.deepEqual(calls,[false,true]);
  assert.equal(deployments,2);
  assert.equal(profile.modState.standalone.enabled,true);
  await fs.writeFile(path.join(scope.staging,"standalone","Other.dll"),"unrelated");
  await assert.rejects(duplicatePlan(state,scope,request.repair),/no safe standalone/);
});

test("repair requests require a bounded DLL ID and exact pin",()=>{
  const now=Date.now();
  const r={schema:1,id:"1".repeat(32),scope:"2".repeat(32),game_id:"planetcrafter",
    instance:"test",profile_id:"profile",expires_ms:now+1000,repair:"rovergears:"+ "a".repeat(64)};
  assert.equal(readHostRequestShape(r,now),r);
  for(const repair of ["../"+r.repair,"modconfmenu:"+ "b".repeat(64),"rovergears:latest"]){
    assert.equal(readHostRequestShape({...r,repair},now),undefined);
  }
});

test("template follows only enabled mods from the assigned Vortex profile",()=>{
 const {templateSelection}=require("../vortex-extension/index.js");
 const s=fixture();
 s.persistent.mods={planet:{gameplay:{installationPath:"Enabled mod",attributes:{version:"1.2.0"}},other:{installationPath:"Disabled"}}};
 const profile={game_id:"planet",modState:{gameplay:{enabled:true},other:{enabled:false}}};
 assert.deepEqual(templateSelection(s,profile),[{id:"gameplay",folder:"Enabled mod",version:"1.2.0"}]);
});

test("export staged packages for inactive profiles with identical display names", async () => {
  const state = fixture();
  state.settings.profiles = { activeProfileId: "unrelated", nextProfileId: "unrelated" };
  state.persistent.profiles.inactive.name = state.persistent.profiles.active.name;
  state.persistent.profiles.active.modState = {
    example: { enabled: true }, local: { enabled: false }, noStaging: { enabled: true },
    missing: { enabled: true }, notInstalled: { enabled: true }, "EXAMPLE": { enabled: true },
    "broken\nid": { enabled: true }, confusing: { enabled: true }, Confusing: { enabled: true },
  };
  state.persistent.profiles.inactive.modState = { example: { enabled: false }, local: { enabled: true } };
  state.persistent.mods = { planet: {
    example: { state: "installed", archiveId: "archive-example", installationPath: "Example mod",
      attributes: { source: "nexus", version: "1.2.0", modId: 123, fileId: 456, downloadGame: "planetcrafter" } },
    local: { state: "installed", installationPath: "Local mod", attributes: { version: "2.0" } },
    noStaging: { state: "installed", installationPath: "../invalid" },
    notInstalled: { state: "downloaded", installationPath: "Only downloaded" },
    collision: { state: "installed", installationPath: "Collision" },
    shadow: { state: "installed", installationPath: "collision" },
  } };
  const result = await gatherGames(state, undefined, isGameExecutable);
  const inventory = gatherProfileInventory(state, result, (_state, gameID) => gameID === "planet" ? staging : null, 123);
  assert.equal(result.games[0].deployed_id, "");
  assert.equal(result.games[0].staging_path, undefined);
  assert.equal(inventory.schema, 1);
  assert.equal(inventory.updated_ms, 123);
  assert.equal(inventory.instance, "vortex-instance");
  assert.equal(inventory.omitted_packages, 3);
  assert.equal(inventory.missing_metadata, 1);
  assert.equal(inventory.omitted_selections, 5);
  const game = inventory.games[0];
  assert.equal(game.game_id, "planet");
  assert.equal(game.path, gamePath);
  assert.equal(game.staging_path, staging);
  assert.deepEqual(game.packages.map(mod => mod.id), ["example", "local"]);
  assert.deepEqual(game.packages[0], {
    id: "example", installation_path: "Example mod", version: "1.2.0", source: "nexus",
    mod_id: "123", file_id: "456", source_game_id: "planetcrafter", archive_id: "archive-example",
  });
  assert.deepEqual(game.profiles, [{
    id: "active", name: "Active setup", omitted: 5,
    mods: [{ id: "example", enabled: true }, { id: "local", enabled: false },
      { id: "missing", enabled: true }, { id: "notInstalled", enabled: true }],
  }, {
    id: "inactive", name: "Active setup", omitted: 0,
    mods: [{ id: "example", enabled: false }, { id: "local", enabled: true }],
  }]);
});

test("publish the sidecar before the matching legacy snapshot and refresh installed mods", async t => {
  const state = fixture();
  state.settings.profiles = { activeProfileId: "unrelated", nextProfileId: "unrelated" };
  state.persistent.profiles.active.modState.example = { enabled: true };
  state.persistent.mods = { planet: {
    example: { state: "installed", installationPath: "Example mod", attributes: { version: "1.0" } },
  } };
  let latest, refused = false;
  const watch = startWatch(t, state, {
    stagingFor: () => staging,
    writeInventory: async (_appData, inventory, current, filename) => {
      assert.equal(filename, "vortex-profile-inventory.json");
      assert.ok(current());
      if (refused) throw new Error("storage unavailable");
      latest = inventory;
      return true;
    },
  });
  const game = await watch.snapshotAfter();
  assert.equal(latest.updated_ms, watch.latest().updated_ms);
  assert.equal(game.staging_path, latest.games[0].staging_path);
  assert.equal(game.instance, latest.instance);
  assert.equal(game.game_id, latest.games[0].game_id);
  assert.equal(game.active_id, "");
  assert.equal(game.deployed_id, "");
  assert.equal(game.host_scope, undefined);
  assert.equal(latest.games[0].packages[0].version, "1.0");
  await watch.snapshotAfter(() => {
    state.persistent.mods.planet.example.attributes.version = "2.0";
    watch.changed("persistent.mods");
  });
  assert.equal(latest.updated_ms, watch.latest().updated_ms);
  assert.equal(latest.games[0].packages[0].version, "2.0");
  refused = true;
  const fallback = await watch.snapshotAfter(() => watch.changed("persistent.mods"));
  assert.ok(latest.updated_ms < watch.latest().updated_ms);
  assert.equal(fallback.profiles.length, 2);
  assert.equal(fallback.host_scope, undefined);
});

test("limit exported inventory size while reporting incomplete profiles", async () => {
  const state = fixture();
  const packages = Object.fromEntries(Array.from({ length: 180 }, (_, n) => {
    const id = "mod-" + n + "-example-inventory";
    return [id, { state: "installed", installationPath: id }];
  }));
  state.persistent.mods = { planet: packages };
  for (let i = 0; i < 100; i++)
    state.persistent.profiles["other-" + i] = { gameId: "planet", name: "Additional profile", modState: {} };
  const result = await gatherGames(state, undefined, isGameExecutable);
  const snapshot = gatherProfileInventory(state, result, () => staging);
  assert.ok(Buffer.byteLength(JSON.stringify(snapshot)) <= (512 << 10));
  assert.ok(snapshot.omitted_profiles + snapshot.omitted_selections > 0);
  assert.equal(snapshot.games[0].profiles[0].id, "active");
  assert.equal(snapshot.games[0].profiles[0].mods.length, 180);
  assert.ok(snapshot.games[0].profiles.some(profile => profile.omitted > 0));
});

test("distinguish known empty profiles from missing Vortex metadata", async () => {
  const state = fixture();
  state.persistent.profiles.inactive.modState = [];
  const result = await gatherGames(state, undefined, isGameExecutable);
  const offline = gatherProfileInventory(state, result, () => staging);
  assert.deepEqual(offline.games, []);
  assert.equal(offline.omitted_profiles, 2);
  state.persistent.mods = { planet: {} };
  const ready = gatherProfileInventory(state, result, () => staging);
  assert.equal(ready.omitted_profiles, 1);
  assert.deepEqual(ready.games[0].profiles.map(entry => [entry.id, entry.mods]), [["active", []]]);
});
