const test = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { runInNewContext } = require("node:vm");

const web = join(__dirname, "../internal/desktop/web");
const source = readFileSync(join(web, "support.js"), "utf8");
const idle = { phase: "idle" };
const active = { role: "player", phase: "active" };
const ended = { phase: "ended", reason: "closed" };
const flush = () => new Promise((resolve) => setImmediate(resolve));

function setup(initial, ...replies) {
  const elements = new Map();
  const requests = [];
  const events = [];
  const polls = [];
  const modalButtons = [];
  let status = initial;
  const find = (id) => {
    if (!elements.has(id)) {
      const handlers = new Map();
      elements.set(id, {
        textContent: "", value: "", disabled: false, hidden: false, children: [],
        addEventListener(event, handler) { handlers.set(event, handler); },
        async click(event = "click") { return handlers.get(event)?.({ preventDefault() {} }); },
        replaceChildren(...children) { this.children = children; },
        matches(selector) { return selector === ":disabled" && this.disabled; },
        focus() { events.push(`focus:${id}`); },
      });
    }
    return elements.get(id);
  };
  const create = (tag, className, content) => ({ tag, className, textContent: content });
  const context = {
    AbortSignal, currentView: "support", state: { csrf: "local" },
    find,
    create,
    button(label, click) { return { label, click }; },
    managerFor: (manager) => ({ name: manager === "vortex" ? "Vortex" : "Read-only monitoring" }),
    setText(id, value) { find(id).textContent = value; },
    changeView() { events.push("navigate"); },
    showNotice(message) { events.push(message); },
    openSetup() { events.push("open bridge setup"); },
    setTimeout(fn) { polls.push(fn); },
    Option: class {
      constructor(label, value) { this.label = label; this.value = value; }
    },
    document: {
      querySelector() { return null; },
      querySelectorAll() {
        return [{
          insertBefore(element) { modalButtons.push(element); },
        }];
      },
    },
    window: {
      location: { hash: "#support" },
      modpackProfiles: {
        async importCode(code, options) {
          assert.equal(code, "");
          assert.equal(options.guided, true);
          events.push("open import review");
          return true;
        },
        compareActive(role) {
          events.push(`open comparison:${role}`);
          return true;
        },
      },
    },
    async fetch(url) {
      assert.equal(url, "/api/support");
      return { ok: true, json: async () => status };
    },
    async mutate(url, body) {
      assert.equal(url, "/api/support");
      requests.push({ ...body });
      assert.ok(replies.length > 0, "unexpected support action");
      return replies.shift();
    },
  };
  runInNewContext(source, context);
  return { find, context, events, requests, modalButtons,
    async update(next) {
      status = next;
      await polls.shift()();
    },
  };
}

test("support entry and the update launcher are discoverable from Overview", () => {
  const html = readFileSync(join(web, "index.html"), "utf8");
  const app = readFileSync(join(web, "app.js"), "utf8");
  assert.match(html, /data-view="support">AI Support/);
  assert.match(html, /id="view-overview"[\s\S]*?href="#support">AI Support/);
  assert.match(html, /<script src="\/support.js" defer>/);
  assert.match(app, /quit Player Sync from the tray\. On Windows, open player-sync\.exe/);
});

test("an invite is only visible while waiting and player confirmation is explicit", async () => {
  const invite = "PSHELP-TEST-DISPLAY";
  const ui = setup(idle, { role: "player", phase: "starting", code: invite }, active);
  await flush();
  await ui.find("support-start").click();
  await flush();
  assert.equal(ui.find("support-invite").value, "");
  await ui.update({ role: "player", phase: "waiting" });
  assert.equal(ui.find("support-invite").value, invite);
  await ui.update({ role: "player", phase: "confirm", phrase: "4FC-EFE" });
  assert.equal(ui.find("support-phrase").textContent, "4FC-EFE");
  assert.equal(ui.find("support-invite").value, "");
  assert.deepEqual(ui.requests, [{ action: "start" }]);
  await ui.find("support-confirm").click();
  await flush();
  assert.deepEqual(ui.requests, [{ action: "start" }, { action: "confirm", phrase: "4FC-EFE" }]);
  assert.equal(ui.find("support-bar").hidden, false);
});

test("guest suggestion changes only focus after the player reviews", async () => {
  const suggestion = { id: 1, step: "guest" };
  const ui = setup({ ...active, proposal: suggestion }, { ...active, reviewStep: "guest" });
  ui.find("play-role").value = "host";
  await flush();
  assert.equal(ui.find("support-review-link").hidden, false);
  assert.deepEqual(ui.events, []);
  assert.deepEqual(ui.requests, []);
  await ui.find("support-review").click();
  await flush();
  assert.deepEqual(ui.requests, [{ action: "review", id: 1 }]);
  assert.equal(ui.context.window.location.hash, "#overview");
  assert.equal(ui.find("play-role").value, "host");
  assert.ok(ui.events.includes("focus:play-role"));
  assert.ok(ui.events.some((event) => event.includes("Set Playing as to Guest")));
});

test("review uses the local import form and declines do not navigate", async () => {
  const ui = setup({ ...active, proposal: { id: 1, step: "import" } }, { ...active, reviewStep: "import" }, active);
  await flush();
  await ui.find("support-review").click();
  await flush();
  assert.ok(ui.events.includes("open import review"));
  await ui.update({ ...active, proposal: { id: 2, step: "bridge" } });
  await ui.find("support-decline").click();
  await flush();
  assert.deepEqual(ui.requests, [{ action: "review", id: 1 }, { action: "decline", id: 2 }]);
  assert.ok(!ui.events.includes("open bridge setup"));
});

test("an unknown suggestion cannot invoke any action", async () => {
  const ui = setup({ ...active, proposal: { id: 1, step: "constructor" } });
  await flush();
  assert.ok(ui.find("support-review-link").hidden);
  await ui.find("support-review").click();
  await flush();
  assert.deepEqual(ui.events, []);
  assert.deepEqual(ui.requests, []);
});

test("helper status and typed suggestions stay inside the support panel", async () => {
  const waiting = { role: "helper", phase: "waiting", phrase: "4FC-EFE" };
  const ready = { role: "helper", phase: "active", peer: { manager: "vortex", profileCount: 1, version: "0.5.4", updates: false } };
  const ui = setup(idle, waiting, { ...ready, proposal: { id: 1, step: "manager" } }, ended);
  await flush();
  ui.find("support-code").value = "PSHELP-TEST-DISPLAY";
  await ui.find("support-join").click("submit");
  await flush();
  assert.equal(ui.find("support-code").value, "");
  assert.equal(ui.find("support-confirm").hidden, true);
  assert.equal(ui.find("support-helper").hidden, true);
  await ui.update(ready);
  assert.ok(ui.find("support-peer").children.some(({ textContent }) => textContent === "Vortex"));
  assert.ok(ui.find("support-peer").children.some(({ textContent }) => textContent === "Launcher required"));
  ui.find("support-step").value = "manager";
  await ui.find("support-suggest").click("submit");
  await flush();
  assert.equal(ui.find("support-send").disabled, true);
  assert.deepEqual(ui.requests.at(-1), { action: "suggest", step: "manager" });
  await ui.modalButtons[0].click();
  assert.equal(ui.find("support-bar").hidden, true);
  assert.equal(ui.find("support-peer").children.length, 0);
});

test("ending support prevents a delayed review from opening a screen", async () => {
  let resolveReview;
  const pending = new Promise((resolve) => { resolveReview = resolve; });
  const ui = setup({ ...active, proposal: { id: 1, step: "import" } }, pending, ended);
  await flush();
  await ui.find("support-review").click();
  await ui.find("support-end").click();
  resolveReview({ ...active, reviewStep: "import" });
  await flush();
  assert.deepEqual(ui.requests, [{ action: "review", id: 1 }, { action: "end" }]);
  assert.deepEqual(ui.events, ["Support session ended."]);
  assert.equal(ui.find("support-bar").hidden, true);
});
