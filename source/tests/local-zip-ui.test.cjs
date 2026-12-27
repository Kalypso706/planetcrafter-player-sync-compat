const test = require("node:test");
const assert = require("node:assert/strict");
const { readFileSync } = require("node:fs");
const { join } = require("node:path");
const { runInNewContext } = require("node:vm");

const code = readFileSync(join(__dirname, "../internal/desktop/web/local-mod.js"), "utf8");
const source = "https://www.nexusmods.com/planetcrafter/mods/197";
const archiveHash = "a".repeat(64);
const buildHash = "b".repeat(64);
const file = { name: "Architect.zip", size: 100 };
const flush = () => new Promise(resolve => setImmediate(resolve));

class Element {
  constructor(tag, textContent) {
    this.tag = tag;
    this.textContent = textContent;
    this.children = [];
    this.listeners = new Map();
    this.isConnected = true;
  }
  append(...children) { this.children.push(...children); }
  replaceChildren(...children) { this.children = children; }
  addEventListener(type, handler) { this.listeners.set(type, handler); }
  dispatch(type) { return this.listeners.get(type)?.(); }
  setAttribute() {}
  querySelector() { return null; }
  focus() { this.focused = true; }
}

function descendants(node) {
  return [node, ...node.children.flatMap(descendants)];
}

function setup({ targetHash = "", reviewError = "" } = {}) {
  const requests = [];
  const changes = [];
  const nodes = {};
  const selected = { id: targetHash ? "architect" : "@architect", role: "required", source_ref: source, sha256: targetHash };
  const profile = {
    id: "profile", name: "Co-op",
    items: [{ id: "@other", role: "optional", source_ref: source.replace("197", "321") }, selected],
  };
  const item = { ...selected, id: "architect", sha256: buildHash, version: "1.2.3" };
  const view = new Element("section");
  const dialog = new Element("dialog");
  dialog.open = true;
  view.closest = () => dialog;
  const context = {
    state: { root: "/game/BepInEx", manager: "vortex", csrf: "fixture", game_open: false },
    window: { modpackProfiles: { snapshot: () => ({ revision: "profiles" }) } },
    create: (tag, _className, content) => new Element(tag, content),
    button(label, handler) {
      const node = new Element("button", label);
      node.addEventListener("click", handler);
      return node;
    },
    options(name, _items, value) {
      const node = nodes[name] = new Element("select");
      node.value = value;
      return node;
    },
    input(name, value = "") {
      const node = nodes[name] = new Element("input");
      node.value = value;
      return node;
    },
    addField(container, _label, node) { container.append(node); },
    communitySourceLink: () => new Element("a"),
    FormData: class {
      constructor() { this.fields = {}; }
      append(name, value) { this.fields[name] = value; }
    },
    async fetch(endpoint, request) {
      assert.equal(endpoint, "/api/local-mod");
      requests.push(request.body.fields);
      const action = request.body.fields.action;
      const result = action === "review" && reviewError
        ? { ok: false, error: reviewError }
        : { ok: true, item, archive_sha256: archiveHash, files: ["Architect.dll"],
          ...(action === "install" ? { profiles: [profile], revision: "updated" } : {}) };
      return { ok: result.ok, json: async () => result };
    },
  };
  runInNewContext(code, context);
  context.window.packZips.open(profile, {
    show: () => view,
    onChange: (response) => changes.push(response),
    request: () => assert.fail("Install must save and pin in one backend action"),
    back: () => {},
    sourceRef: source,
  });
  const archive = nodes["local-zip-file"];
  return {
    requests, changes, nodes, view, archive,
    button: label => descendants(view).find(node => node.tag === "button" && node.textContent === label),
    async choose(chosen = file) {
      archive.files = [chosen];
      archive.dispatch("change");
      await flush();
    },
  };
}

test("Focused ZIP review starts on file choice and the one install action pins the reviewed build", async () => {
  const ui = setup();
  assert.equal(ui.nodes["local-zip-source"].value, source);
  assert.equal(ui.archive.focused, true);
  await ui.choose();
  assert.deepEqual(ui.requests.map(request => request.action), ["review"]);
  const install = ui.button("Install & use build");
  assert.equal(install.disabled, false);
  await install.dispatch("click");
  assert.deepEqual(ui.requests.map(request => request.action), ["review", "install"]);
  assert.equal(ui.requests[1].pin, "true");
  assert.equal(ui.requests[1].archive_sha256, archiveHash);
  assert.equal(ui.requests[1].source_ref, source);
  assert.equal(ui.changes[0].revision, "updated");
});

test("A different pinned build and a rejected ZIP both stay blocked", async () => {
  const pinned = setup({ targetHash: "c".repeat(64) });
  await pinned.choose();
  assert.equal(pinned.button("Install & use build").disabled, true);
  assert.ok(descendants(pinned.view).some(node => node.textContent?.includes("contains a different build")));
  const rejected = setup({ reviewError: "The ZIP contains an unsupported executable" });
  await rejected.choose();
  assert.equal(rejected.button("Install & use build").disabled, true);
  assert.ok(descendants(rejected.view).some(node => node.textContent?.includes("unsupported executable")));
  assert.deepEqual(rejected.requests.map(request => request.action), ["review"]);
});

test("Changing the selected archive invalidates the previous review", async () => {
  const ui = setup();
  await ui.choose();
  assert.equal(ui.button("Install & use build").disabled, false);
  await ui.choose({ name: "NotAnArchive.dll", size: 100 });
  assert.equal(ui.button("Install & use build").disabled, true);
  assert.deepEqual(ui.requests.map(request => request.action), ["review"]);
});
