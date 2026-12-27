const test = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { runInNewContext } = require("node:vm");

const source = readFileSync(join(__dirname, "../internal/desktop/web/vortex-profiles.js"), "utf8");
const deployed = {
  fresh: true,
  active_id: "alpha",
  deployed_id: "alpha",
  profiles: [{ id: "alpha", name: "Exploration" }, { id: "beta", name: "Construction" }],
};
const flush = () => new Promise((resolve) => setImmediate(resolve));

function setup(...responses) {
  const elements = new Map();
  const find = (id) => {
    if (!elements.has(id)) {
      const handlers = new Map();
      elements.set(id, {
        value: "",
        textContent: "",
        replaceChildren(...options) { this.options = options; },
        addEventListener(event, handler) { handlers.set(event, handler); },
        dispatch(event) { return handlers.get(event)?.(); },
      });
    }
    return elements.get(id);
  };
  const visits = [];
  let capture;
  const context = {
    AbortSignal,
    state: { manager: "vortex", root: "C:\\Games\\Planet Crafter\\BepInEx" },
    window: {
      modpackProfiles: {
        async createFromInstalled(options) { capture = options.verifyVortexProfile; },
      },
    },
    find,
    Option: class {
      constructor(label, value) {
        this.label = label;
        this.value = value;
      }
    },
    fetch: async (url, options) => {
      assert.equal(url, "/api/vortex-profiles");
      assert.equal(options.cache, "no-store");
      visits.push(url);
      assert.notEqual(responses.length, 0, "unexpected profile request");
      const profile = await responses.shift();
      return { ok: true, json: async () => profile };
    },
  };
  runInNewContext(source, context);
  const render = (connected = true) => context.window.vortexProfiles.render(connected);
  return {
    context,
    find,
    render,
    visits,
    capture: () => capture,
    select: find("vortex-profile"),
    copy: find("vortex-profile-copy"),
  };
}

test("Overview shows Vortex names and only the deployed profile can be captured", async () => {
  const ui = setup(deployed);
  ui.render();
  await flush();
  assert.deepEqual(Array.from(ui.select.options, (option) => option.label),
    ["Choose a Vortex profile", "Exploration · deployed", "Construction"]);
  assert.equal(ui.select.value, "alpha");
  assert.equal(ui.copy.disabled, false);
  ui.select.value = "beta";
  ui.select.dispatch("change");
  assert.equal(ui.copy.disabled, true);
  assert.match(ui.find("vortex-profile-status").textContent, /deploy/i);
});

test("an active profile with pending deployment cannot be captured", async () => {
  const ui = setup({ ...deployed, deployed_id: "" });
  ui.render();
  await flush();
  assert.equal(ui.select.value, "alpha");
  assert.equal(ui.select.options[1].label, "Exploration · active");
  assert.equal(ui.copy.disabled, true);
});

test("capture checks Vortex again when the inventory scan starts or completes", async () => {
  const ui = setup(deployed, deployed, deployed, { ...deployed, fresh: false });
  ui.render();
  await flush();
  await ui.copy.dispatch("click");
  await flush();
  assert.equal(await ui.capture()(), "Exploration");
  await assert.rejects(ui.capture()(), /could not be confirmed/);
  assert.equal(ui.visits.length, 4);
});

test("a response from the previous game folder cannot populate the picker", async () => {
  let resolveOld;
  const oldRead = new Promise((resolve) => { resolveOld = resolve; });
  const ui = setup(oldRead, { ...deployed, fresh: false, profiles: [] });
  ui.render();
  ui.context.state = { ...ui.context.state, root: "D:\\Games\\Planet Crafter\\BepInEx" };
  ui.render();
  await flush();
  resolveOld(deployed);
  await flush();
  assert.equal(ui.select.options.length, 1);
  assert.equal(ui.copy.disabled, true);
  assert.equal(ui.find("vortex-profile-help").hidden, false);
});

test("other managers skip Vortex profile requests", () => {
  const ui = setup();
  ui.context.state.manager = "r2modman";
  ui.render();
  assert.equal(ui.find("vortex-profiles").hidden, true);
  assert.equal(ui.visits.length, 0);
});
