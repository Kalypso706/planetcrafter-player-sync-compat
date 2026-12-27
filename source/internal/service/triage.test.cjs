const test = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { runInNewContext } = require("node:vm");

const source = readFileSync(join(__dirname, "triage.js"), "utf8");
const reference = "0123456789abcdef".repeat(4);

class Element {
  constructor() {
    this.children = [];
    this.handlers = new Map();
    this.value = "";
  }
  get renderedText() {
    return [this.textContent, ...this.children.map((child) => child.renderedText)].join(" ");
  }
  append(node) { this.children.push(node); }
  replaceChildren() { this.children = []; }
  addEventListener(event, handler) { this.handlers.set(event, handler); }
  removeEventListener(event) { this.handlers.delete(event); }
  dispatch(event) { return this.handlers.get(event)?.({ preventDefault() {} }); }
  focus() {}
}

function desk(serveProfile) {
  const elements = new Map();
  const get = (id) => {
    if (!elements.has(id)) elements.set(id, new Element());
    return elements.get(id);
  };
  const visits = [];
  runInNewContext(source, {
    AbortController, AbortSignal, Headers, window: new Element(),
    document: { getElementById: get, createElement: () => new Element() },
    fetch: async (path, options) => {
      if (path === "/api/patches") return { ok: true, json: async () => [] };
      visits.push({ path, options });
      return serveProfile();
    }
  });
  get("profile-reference").value = reference.toUpperCase();
  get("token").value = "synthetic-maintainer-test";
  return { get, visits, submit: () => get("profile-lookup-form").dispatch("submit") };
}

function profileResponse() {
  return {
    ok: true,
    json: async () => ({
      profiles: [{
        id: "1".repeat(64), manager: "vortex", observedAt: 1700000000000,
        lastPlayedAt: 1700000000000, mods: [{
          id: "example.inventory", version: "1.0", installed: 2, managerEnabled: 2,
          loaded: 2, active: 2, enabled: 1, reason: "preference", reasonSource: "manual",
          settings: [{ section: "General", key: "Enabled", value: "false" }],
          lastUsed: {
            at: 1700000000000, version: "0.5", active: 2, enabled: 2,
            settings: [{ section: "General", key: "Enabled", value: "true" }]
          }
        }]
      }]
    })
  };
}

test("authorized lookup renders current and last-used settings with the disable source", async () => {
  const ui = desk(profileResponse);
  await ui.submit();
  const request = ui.visits[0];
  assert.equal(request.path, "/api/triage/profiles/" + reference);
  assert.equal(request.options.headers.get("Authorization"), "Bearer synthetic-maintainer-test");
  assert.equal(request.options.cache, "no-store");
  assert.equal(request.options.redirect, "error");
  const mod = ui.get("profile-state").children[0].children.at(-1);
  mod.open = true;
  mod.dispatch("toggle");
  assert.match(mod.renderedText, /Enabled in game settings no/);
  assert.match(mod.renderedText, /Player preference \(reported by player\)/);
  assert.match(mod.renderedText, /Saved settings .*Enabled = false/);
  assert.match(mod.renderedText, /Settings at last use .*Version 0\.5 .*Enabled = true/);
  ui.get("lock").dispatch("click");
  assert.equal(ui.get("token").value, "");
  assert.equal(ui.get("profile-reference").value, "");
  assert.equal(ui.get("profile-state").children.length, 0);
});

test("locking while a lookup is pending discards the response", async () => {
  let finish;
  const ui = desk(() => new Promise((resolve) => { finish = resolve; }));
  const pending = ui.submit();
  ui.get("lock").dispatch("click");
  assert.equal(ui.visits[0].options.signal.aborted, true);
  finish(profileResponse());
  await pending;
  assert.equal(ui.get("profile-state").children.length, 0);
  assert.equal(ui.get("profile-feedback").textContent, "");
});

test("malformed references stay local and lookup errors do not render response details", async () => {
  const ui = desk(() => ({ ok: false, status: 404, text: async () => "private server detail" }));
  ui.get("profile-reference").value = "bad/ref";
  await ui.submit();
  assert.equal(ui.visits.length, 0);
  ui.get("profile-reference").value = reference;
  await ui.submit();
  assert.equal(ui.visits.length, 1);
  assert.equal(ui.get("profile-feedback").textContent, "No shared profile matches this reference.");
});
