const test = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { runInNewContext } = require("node:vm");

const script = readFileSync(join(__dirname, "../internal/desktop/web/lean/presence.js"), "utf8");
const drain = () => new Promise(resolve => setImmediate(resolve));

function setup() {
  const elements = new Map();
  const find = id => {
    if (!elements.has(id)) {
      elements.set(id, { children: [], replaceChildren(...children) { this.children = children; } });
    }
    return elements.get(id);
  };
  let snapshot = { phase: "waitingSteam" };
  let failRead = false;
  let poll;
  let reads = 0;
  runInNewContext(script, {
    state: { csrf: "fixture" },
    find,
    create: (tag, className, textContent) => ({ tag, className, textContent }),
    setText: (id, text) => { find(id).textContent = text; },
    setInterval: cb => { poll = cb; },
    request: async (...args) => {
      assert.deepEqual(args, ["/api/presence"]);
      reads++;
      if (failRead) throw Error("unavailable");
      return snapshot;
    }
  });
  return {
    find, reads: () => reads,
    failRead: () => { failRead = true; },
    update: async next => {
      await drain();
      if (next) snapshot = next;
      await poll();
    }
  };
}

test("Steam presence displays without authentication controls and displays advisory roster rows", async () => {
  const ui = setup();
  await ui.update({ phase: "waitingSteam", message: "Open Steam and sign in." });
  assert.equal(ui.find("presence-status").textContent, "Open Steam and sign in.");
  assert.equal(ui.find("presence-friends").hidden, true);
  await ui.update({
    phase: "online", friendsAvailable: true,
    peers: [
      { steamId: "76561197960265900", name: "Host player", state: "hosting", link: "ignored capability" },
      { steamId: "76561197960265902", name: "Guest player", state: "preparing" },
      { steamId: "not a Steam ID", name: "Invalid peer", state: "idle" }
    ]
  });
  assert.equal(ui.find("presence-friends").hidden, false);
  assert.deepEqual(Array.from(ui.find("presence-friends").children, row => [row.tag, row.textContent]), [
    ["li", "Host player · Hosting"], ["li", "Guest player · Preparing"]
  ]);
  assert.equal(ui.find("presence-hint").textContent, "Availability is estimated from Steam contacts. Send game invitations through Steam.");
  assert.ok(ui.reads() >= 2);
});

test("failed presence reads hide stale online peers and leave Steam invitation guidance alone", async () => {
  const ui = setup();
  await ui.update({
    phase: "online",
    peers: [{ steamId: "76561197960265900", name: "Host player", state: "hosting" }]
  });
  assert.equal(ui.find("presence-friends").hidden, false);
  ui.failRead();
  await ui.update();
  assert.equal(ui.find("presence-friends").hidden, true);
  assert.deepEqual(Array.from(ui.find("presence-friends").children), []);
  assert.equal(ui.find("presence-hint").hidden, true);
  assert.match(ui.find("presence-status").textContent, /Retrying/);
});
