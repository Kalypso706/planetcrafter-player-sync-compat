const test = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { runInNewContext } = require("node:vm");

const script = readFileSync(join(__dirname, "../internal/desktop/web/lean/preflight.js"), "utf8");
const drain = () => new Promise(resolve => setImmediate(resolve));
const options = '"C:\\Program Files\\Player Sync\\player-sync-steam.exe" %command%';

function setup({ view = { state: "ready", available: true, options }, clipboard = {} } = {}) {
  const elements = new Map();
  const calls = [];
  const actions = [];
  let periodic;
  let preparation = { phase: "idle" };
  const find = id => {
    if (!elements.has(id)) {
      elements.set(id, {
        hidden: true, value: "", textContent: "",
        addEventListener(event, callback) { this[event] = callback; },
        select() { this.selected = true; },
        focus() { this.focused = true; }
      });
    }
    return elements.get(id);
  };
  const window = {};
  runInNewContext(script, {
    window, find, navigator: { clipboard }, state: { csrf: "fixture" },
    setText: (id, text) => { find(id).textContent = text; },
    setInterval: callback => { periodic = callback; },
    request: async (...args) => {
      calls.push(args);
      if (args[0] === "/api/steam-launch-options") return view;
      assert.equal(args[0], "/api/preflight");
      return preparation;
    },
    mutate: async (path, body) => {
      assert.equal(path, "/api/steam-launch-options");
      actions.push(body.action);
      view = body.action === "restore" ? { state: "disabled", can_enable: true } : { state: "waiting" };
      return { ok: true };
    }
  });
  return {
    calls, actions, find, setupView: window.steamSetup,
    async advanced() {
      find("advanced-panel").hidden = false;
      find("steam-launch-options-advanced").open = true;
      find("steam-launch-options-advanced").toggle();
      await drain();
    },
    async updateOptions(next) {
      view = next;
      await periodic();
    },
    async update(next) {
      preparation = next;
      await drain();
      await periodic();
    }
  };
}

test("opening Join shows automatic Steam setup and waits for readiness without copying or launching", async () => {
  const copied = [];
  const ui = setup({
    view: { state: "waiting", available: true, options },
    clipboard: { writeText: async input => copied.push(input) }
  });
  const { setupView, find } = ui;
  assert.equal(find("steam-launch-options").hidden, true);
  assert.deepEqual(ui.calls, [["/api/preflight"]]);
  setupView.show(true);
  await drain();
  assert.equal(find("steam-launch-options").hidden, false);
  assert.equal(find("steam-launch-options-value").hidden, true);
  assert.match(find("steam-launch-options-status").textContent, /Steam → Exit/);
  await ui.updateOptions({ state: "ready", available: true, options });
  assert.match(find("steam-launch-options-status").textContent, /setup is ready/);
  assert.deepEqual(copied, []);
  assert.deepEqual(ui.actions, []);
  assert(ui.calls.every(([endpoint]) => ["/api/steam-launch-options", "/api/preflight"].includes(endpoint)));
});

test("if copying is unavailable the exact options can be selected and copied manually", async () => {
  const ui = setup({ view: { state: "custom", available: true, options } });
  await ui.advanced();
  assert.equal(ui.find("steam-launch-options-text").value, options);
  assert.equal(ui.find("steam-launch-options-value").hidden, false);
  await ui.find("steam-launch-options-copy").click();
  assert.equal(ui.find("steam-launch-options-text").selected, true);
  assert.match(ui.find("steam-launch-options-copy-status").textContent, /Copy the selected text/);
});

test("an older response does not claim automatic setup is ready", async () => {
  const ui = setup({ view: { available: true, options } });
  ui.setupView.show(true);
  await drain();
  assert.match(ui.find("steam-launch-options-status").textContent, /setup is unavailable/);
  await ui.advanced();
  assert.equal(ui.find("steam-launch-options-text").value, options);
});

test("Advanced Options can undo automatic setup and enable it again", async () => {
  const ui = setup({ view: { state: "ready", can_restore: true } });
  await ui.advanced();
  assert.equal(ui.find("steam-launch-options-restore").hidden, false);
  assert.equal(ui.find("steam-launch-options-enable").hidden, true);
  ui.find("steam-launch-options-restore").click();
  await drain();
  assert.deepEqual(ui.actions, ["restore"]);
  assert.equal(ui.find("steam-launch-options-restore").hidden, true);
  assert.equal(ui.find("steam-launch-options-enable").hidden, false);
  assert.match(ui.find("steam-launch-options-advanced-status").textContent, /setup is off/);
  ui.find("steam-launch-options-enable").click();
  await drain();
  assert.deepEqual(ui.actions, ["restore", "enable"]);
  assert.match(ui.find("steam-launch-options-advanced-status").textContent, /Steam → Exit/);
});

test("guest observes preparation status with no extra manual actions", async () => {
  const ui = setup();
  await ui.update({ role: "host", phase: "hostReady", generation: "host", link: "hidden payload" });
  assert.equal(ui.setupView.currentPreparation(), null);
  await ui.update({ role: "guest", phase: "preparing", generation: "guest", link: "hidden payload" });
  const progress = ui.setupView.currentPreparation();
  assert.equal(progress.phase, "preparing");
  assert.equal(progress.generation, "guest");
  assert.equal(progress.link, undefined);
  assert(ui.calls.every(call => call.length === 1 && call[0] === "/api/preflight"));
});
