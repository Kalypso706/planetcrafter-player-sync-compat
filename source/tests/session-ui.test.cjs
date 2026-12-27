const test = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { runInNewContext } = require("node:vm");

const script = (name) => readFileSync(join(__dirname, "../internal/desktop/web", name), "utf8");
const flush = () => new Promise((resolve) => setImmediate(resolve));

class Element {
  constructor(tag, className = "", content = "") {
    this.tag = tag;
    this.className = className;
    this.textContent = content;
    this.children = [];
    this.events = new Map();
    this.hidden = this.disabled = this.open = false;
    this.classList = { toggle() {} };
  }
  append(...children) { this.children.push(...children); }
  replaceChildren(...children) { this.children = children; }
  setAttribute() {}
  focus() {}
  showModal() { this.open = true; }
  close() {
    this.open = false;
    return this.dispatch("close");
  }
  addEventListener(event, callback) { this.events.set(event, callback); }
  dispatch(event) { return this.events.get(event)?.({ preventDefault() {} }); }
  matches(selector) { return selector === ":disabled" && this.disabled; }
}

function elementsWithin(node) {
  return [node, ...node.children.flatMap(elementsWithin)];
}

function setup(role, active = false, codeHost = false) {
  const elements = new Map();
  const body = new Element("body");
  const play = new Element("button");
  const find = (id) => {
    if (id === "guest-session-host-code" && !codeHost) return null;
    if (!elements.has(id)) elements.set(id, new Element("div"));
    return elements.get(id);
  };
  const create = (...args) => new Element(...args);
  const button = (label, callback, className) => {
    const result = create("button", className, label);
    if (callback) result.addEventListener("click", callback);
    return result;
  };
  let response = { phase: "idle" };
  let interval;
  const actions = [];
  const ctx = {
    AbortSignal,
    create,
    button,
    find,
    Option: class {},
    state: { root: "/game/BepInEx", manager: "vortex", csrf: "fixture", game_open: false },
    window: { modpackProfiles: { snapshot: () => active ? { active: { id: "example", name: "Example" }, revision: "profiles" } : null } },
    document: {
      body,
      querySelector(selector) {
        if (selector === "dialog[open]") return body.children.find(node => node.tag === "dialog" && node.open);
        if (selector === "[data-launch] .primary") return play;
        throw new Error(`Unexpected selector ${selector}`);
      },
    },
    setText(id, content) { find(id).textContent = content; },
    setInterval(callback, delay) {
      assert.equal(delay, 1500);
      interval = callback;
    },
    showNotice() {},
    async fetch(url) {
      assert.equal(url, "/api/guest-session");
      return { ok: true, json: async () => response };
    },
    async mutate(url, data) {
      assert.equal(url, "/api/guest-session");
      actions.push(JSON.parse(JSON.stringify(data)));
      const phase = { create: "waiting", join: "reviewing", approve: "syncing", end: "ended" }[data.action];
      response = {
        phase, role, generation: "this-session",
        ...(phase === "waiting" ? { code: "S2-ONE-TIME", expires: Date.now() / 1000 + 60 } : {}),
        required: [{ id: "required", name: "Game Mod.dll", size: 1024 }],
        ui: [{ id: "localhud", name: "Local HUD" }],
      };
      return response;
    },
  };
  runInNewContext(script("guest-session.js"), ctx);
  ctx.window.guestSession.render(true, active);
  const update = async (overrides) => {
    if (overrides) response = { ...response, ...overrides };
    await interval();
  };
  const dialog = body.children.find(node => node.tag === "dialog");
  return { actions, find, dialog, ready: ctx.window.guestSession.ready, update, ctx };
}

test("Steam host approval survives polling and stays bound to the reviewed request", async () => {
  const ui = setup("host", true);
  await flush();
  ui.ctx.state.game_open = true;
  await ui.update({ phase: "idle" });
  ui.ctx.state.steam_invite_bridge = "ready";
  ui.ctx.state.steam_invite_world = "hosting";
  await ui.update({ phase: "steamConfirm", role: "host", steamInvite: true, generation: "first" });
  ui.find("guest-session-details").dispatch("click");
  const approval = () => elementsWithin(ui.dialog).find(node => node.textContent === "Share mods with this friend");
  const previous = approval();
  await ui.update({ generation: "second" });
  previous.dispatch("click");
  assert.equal(ui.actions.length, 0);
  await ui.update({});
  approval().dispatch("click");
  await flush();
  assert.deepEqual(ui.actions[0], { action: "approve", generation: "second" });
});

test("Steam guest approves only the invitation they reviewed", async () => {
  const ui = setup("guest");
  await flush();
  ui.ctx.state.game_open = true;
  await ui.update({ phase: "reviewing", role: "guest", steamInvite: true, generation: "first" });
  ui.find("guest-session-details").dispatch("click");
  const approve = () => elementsWithin(ui.dialog).find(node => node.textContent === "Approve and join");
  const old = approve();
  await ui.update({ generation: "second" });
  old.dispatch("click");
  assert.equal(ui.actions.length, 0);
  approve().dispatch("click");
  await flush();
  assert.deepEqual(ui.actions, [{ action: "approve", generation: "second", uiIDs: [] }]);
});

test("A host that requires loaded-mod proof keeps guest approval gated on consent", async () => {
  const ui = setup("guest");
  await flush();
  await ui.update({ phase: "reviewing", role: "guest", steamInvite: true, generation: "first", requiresShare: true });
  ui.find("guest-session-details").dispatch("click");
  const approve = () => elementsWithin(ui.dialog).find(node => node.textContent === "Approve and join");
  assert.equal(approve().disabled, true);
  approve().dispatch("click");
  assert.deepEqual(ui.actions, []);
  const consent = () => elementsWithin(ui.dialog).find(node => node.type === "checkbox");
  consent().checked = true;
  consent().dispatch("change");
  assert.equal(approve().disabled, false);
  await ui.update({ generation: "second" });
  assert.equal(consent().checked, false);
  assert.equal(approve().disabled, true);
  consent().checked = true;
  consent().dispatch("change");
  approve().dispatch("click");
  await flush();
  assert.deepEqual(ui.actions, [{ action: "approve", generation: "second", uiIDs: [], shareManifest: true }]);
});

test("Required Steam sharing follows the profile once when the guest review opens", async () => {
  const ui = setup("guest");
  await flush();
  const consent = () => elementsWithin(ui.dialog).find(node => node.type === "checkbox");
  const approve = () => elementsWithin(ui.dialog).find(node => node.textContent === "Approve and join");
  await ui.update({ phase: "preparing", role: "guest", steamInvite: true, generation: "first" });
  ui.find("guest-session-details").dispatch("click");
  assert.equal(consent(), undefined);
  await ui.update({ phase: "reviewing", requiresShare: true, sharingDefault: true });
  assert.equal(consent().checked, true);
  assert.equal(approve().disabled, false);
  assert.deepEqual(ui.actions, []);
  const previous = consent();
  previous.checked = false;
  previous.dispatch("change");
  await ui.update({ message: "The mod list is ready." });
  assert.equal(consent().checked, false);
  assert.equal(approve().disabled, true);
  approve().dispatch("click");
  assert.deepEqual(ui.actions, []);

  await ui.update({ generation: "opt-out", sharingDefault: false });
  assert.equal(consent().checked, false);
  assert.equal(approve().disabled, true);
  previous.checked = true;
  previous.dispatch("change");
  approve().dispatch("click");
  assert.deepEqual(ui.actions, []);

  await ui.update({ generation: "optional", requiresShare: false, sharingDefault: true });
  assert.equal(consent().checked, false);
  await ui.update({ generation: "required", requiresShare: true });
  assert.equal(consent().checked, true);
  await ui.update({ message: "Review the verified inventory." });
  assert.equal(consent().checked, true);
  assert.deepEqual(ui.actions, []);
  approve().dispatch("click");
  await flush();
  assert.deepEqual(ui.actions, [{ action: "approve", generation: "required", uiIDs: [], shareManifest: true }]);
});

test("Code-session review uses the guest's profile when the host requirement is unknown", async () => {
  const ui = setup("guest");
  await flush();
  const consent = () => elementsWithin(ui.dialog).find(node => node.type === "checkbox");
  const approve = () => elementsWithin(ui.dialog).find(node => node.textContent === "Approve and sync");
  await ui.update({ phase: "reviewing", role: "guest", generation: "opt-out", sharingDefault: false });
  ui.find("guest-session-details").dispatch("click");
  assert.equal(consent().checked, false);
  await ui.update({ generation: "first", sharingDefault: true });
  assert.equal(consent().checked, true);
  assert.deepEqual(ui.actions, []);
  consent().checked = false;
  consent().dispatch("change");
  await ui.update({ message: "Ready to review the mod list." });
  assert.equal(consent().checked, false);
  approve().dispatch("click");
  await flush();
  assert.deepEqual(ui.actions, [{ action: "approve", generation: "first", uiIDs: [] }]);
});

test("Steam owns Play through the transient ready phase and shows temporary settings only during the session", async () => {
  const ui = setup("guest");
  await flush();
  await ui.update({ phase: "ready", role: "guest", steamInvite: true, generation: "automatic", readyUntil: Date.now() / 1000 + 60 });
  assert.equal(ui.ready(), false);
  assert.match(ui.find("guest-session-status").textContent, /No need to press Play again/);
  await ui.update({ phase: "joining", hostSettings: { status: "temporary", count: 7 } });
  const session = ui.ctx.window.guestSession;
  assert.equal(session.hostSettingsText(session.current()), "Using host settings for 7 mods this session.");
  await ui.update({ phase: "ended" });
  assert.equal(session.hostSettingsText(session.current()), "");
  assert.deepEqual(ui.actions, []);
});

test("Held Steam joins are cancellable in game until launch or release", async () => {
  const ui = setup("guest");
  await flush();
  ui.ctx.state.game_open = true;
  const end = ui.find("guest-session-end");
  for (const phase of ["reviewing", "joining", "launching", "running"]) {
    await ui.update({ phase, role: "guest", steamInvite: true, generation: "held" });
    assert.equal(end.hidden, false);
    assert.equal(end.disabled, ["launching", "running"].includes(phase));
  }
  await ui.update({ phase: "joining" });
  end.dispatch("click");
  await flush();
  assert.deepEqual(ui.actions, [{ action: "end", generation: "held" }]);
});

test("Automatic Steam host keeps each approval scoped to its friend", async () => {
  const ui = setup("host", true);
  await flush();
  ui.ctx.state.game_open = true;
  await ui.update({ phase: "steamWaiting", role: "host", steamInvite: true, generation: "listener" });
  assert.equal(ui.find("guest-session-status").textContent, "Your world is ready for guests.");
  const first = { generation: "first", peer: "first-friend", phase: "steamConfirm" };
  const second = { generation: "second", peer: "second-friend", phase: "steamConfirm" };
  await ui.update({ phase: "steamConfirm", role: "host", steamInvite: true, generation: first.generation,
    parentGeneration: "listener", peers: [first, second] });
  ui.find("guest-session-details").dispatch("click");
  const controls = label => elementsWithin(ui.dialog).filter(node => node.textContent === label);
  const [stale] = controls("Share mods with this friend");
  await ui.update({ generation: second.generation, peers: [second] });
  stale.dispatch("click");
  assert.deepEqual(ui.actions, []);
  controls("Share mods with this friend")[0].dispatch("click");
  await flush();
  assert.deepEqual(ui.actions, [{ action: "approve", generation: "second" }]);
  await ui.update({ phase: "running", role: "host", steamInvite: true, generation: second.generation,
    parentGeneration: "listener", peers: [{ ...second, phase: "running" }] });
  assert.equal(ui.find("guest-session-status").textContent, "Invitation ready. Check your world in Planet Crafter to see who joined.");
  ui.dialog.close();
  ui.find("guest-session-end").dispatch("click");
  await flush();
  assert.deepEqual(ui.actions[1], { action: "end", generation: "listener" });
});

test("Host invitation status conceals guest transfer metadata and keeps world admission separate", async () => {
  const ui = setup("host", true);
  await flush();
  const message = "Staging guest-mod.zip in a temporary profile";
  await ui.update({
    role: "host", phase: "running", steamInvite: true, generation: "invitation", parentGeneration: "world",
    message, cacheBytes: 4096, downloadBytes: 8192,
    required: [{ id: "private-package", name: "Guest Mod.dll", size: 4096 }],
    hostSettings: { count: 7, status: "staged" },
    peers: [{ generation: "invitation", peer: "friend", phase: "running", message }],
  });
  ui.find("guest-session-details").dispatch("click");
  const visible = [ui.find("guest-session-status").textContent, ...elementsWithin(ui.dialog).map(node => node.textContent)].join(" ");
  assert.match(visible, /Check your world in Planet Crafter/);
  assert.doesNotMatch(visible, /connected|temporary|guest-mod|Guest Mod|private-package|KiB|verified|downloaded|Host settings/i);
  assert.equal(ui.ctx.window.guestSession.hostSettingsText(ui.ctx.window.guestSession.current()), "");
  assert.deepEqual(ui.actions, []);
});

test("Changing roles closes the old approval and removes its session details", async () => {
  const ui = setup("host", true);
  await flush();
  const controls = label => elementsWithin(ui.dialog).find(node => node.textContent === label);
  await ui.update({
    role: "guest", phase: "reviewing", steamInvite: true, generation: "same",
    sharingDefault: true, requiresShare: true, required: [{ id: "private", name: "Private guest mod" }],
  });
  ui.find("guest-session-details").dispatch("click");
  const guestApproval = controls("Approve and join");
  assert.equal(guestApproval.disabled, false);
  assert.ok(controls("Private guest mod"));
  await ui.update({
    role: "host", phase: "steamConfirm", parentGeneration: "world",
    peers: [{ generation: "same", peer: "request", phase: "steamConfirm" }],
  });
  guestApproval.dispatch("click");
  assert.equal(controls("Private guest mod"), undefined);
  assert.equal(controls("Approve and join"), undefined);
  const hostApproval = controls("Share mods with this friend");
  assert.ok(hostApproval);
  await ui.update({ role: "guest", phase: "reviewing", sharingDefault: false });
  hostApproval.dispatch("click");
  assert.equal(controls("Approve and join").disabled, true, "sharing approval must be selected again for a new role");
  assert.equal(controls("Share mods with this friend"), undefined);
  assert.deepEqual(ui.actions, []);
});

test("Guest reviews the host build and enables Play on the receipt without a personal profile", async () => {
  const ui = setup("guest");
  await flush();
  assert.equal(ui.find("guest-session-host").disabled, true);
  assert.equal(ui.find("guest-session-join").disabled, false);
  assert.equal(ui.ready(), false);
  ui.find("guest-session-join").dispatch("click");
  const input = elementsWithin(ui.dialog).find(node => node.tag === "input");
  input.value = "S-RETIRED";
  await elementsWithin(ui.dialog).find(node => node.tag === "form").dispatch("submit");
  assert.equal(ui.actions.length, 0);
  input.value = "s2-one-time";
  await elementsWithin(ui.dialog).find(node => node.tag === "form").dispatch("submit");
  assert.deepEqual(ui.actions, [{ action: "join", code: "S2-ONE-TIME" }]);
  assert.equal(ui.ready(), false);
  assert.ok(elementsWithin(ui.dialog).some(node => node.textContent === "Game Mod.dll"));
  const addon = elementsWithin(ui.dialog).find(node => node.type === "checkbox");
  addon.checked = true;
  addon.dispatch("change");
  elementsWithin(ui.dialog).find(node => node.textContent === "Approve and sync").dispatch("click");
  await flush();
  assert.deepEqual(ui.actions[1], {
    action: "approve", generation: "this-session", uiIDs: ["localhud"],
  });
  assert.equal(ui.ready(), false);
  await ui.update({ phase: "ready", readyUntil: Date.now() / 1000 + 60 });
  assert.equal(ui.dialog.open, false);
  assert.equal(ui.ready(), true);
  assert.equal(ui.ctx.window.guestSession.current().generation, "this-session");
  assert.equal(ui.actions.length, 2);
});

test("Host waits for the receipt and a live receipt clears the dialog code", async () => {
  const ui = setup("host", true, true);
  await flush();
  ui.find("guest-session-host").dispatch("click");
  assert.equal(ui.actions.length, 0, "the direct launch button cannot create a code session");
  const codeHost = ui.find("guest-session-host-code");
  ui.ctx.window.guestSession.render(true, true, true);
  assert.equal(codeHost.disabled, true);
  assert.equal(ui.find("guest-session-join").disabled, true);
  codeHost.dispatch("click");
  assert.equal(ui.actions.length, 0);
  ui.ctx.window.guestSession.render(true, true, false);
  codeHost.dispatch("click");
  await flush();
  assert.ok(elementsWithin(ui.dialog).some(node => node.value === "S2-ONE-TIME"));
  assert.equal(ui.ready(), false);
  ui.dialog.close();
  assert.equal(elementsWithin(ui.dialog).some(node => node.value === "S2-ONE-TIME"), false);
  await ui.update({ phase: "ready", code: "", readyUntil: Date.now() / 1000 + 60 });
  assert.equal(ui.ready(), true);
  await ui.update({ phase: "ready", readyUntil: Date.now() / 1000 - 1 });
  assert.equal(ui.ready(), false);
});
