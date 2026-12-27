"use strict";

const assert = require("node:assert/strict");
const test = require("node:test");
const { EventEmitter } = require("node:events");
const { origin, localURL, externalURL, probeMonitor,
  connectMonitor, restrictWindow, stopOwnedMonitor, closeToTray, focusWindow,
  makeAttentionPoll, showAttentionNotification, showLinuxAttentionNotification, makeRestartPoll } = require("./policy.cjs");

test("only the explicit loopback origin is allowed inside the window", () => {
  assert.equal(localURL(origin + "/#repairs"), true);
  for (const address of [
    "file:///home/example", "http://localhost:48120", origin + "8/",
    "blob:" + origin + "/opaque", "http://127.0.0.1:48120@example.invalid", "https://127.0.0.1:48120"
  ]) assert.equal(localURL(address), false, address);
  assert.equal(externalURL("https://example.invalid/mod"), "https://example.invalid/mod");
  assert.equal(externalURL("https://user@example.invalid/"), null);
  assert.equal(externalURL("file:///example"), null);
});

test("probe checks the product, protocol and CSRF value and rejects redirects", async () => {
  const { version, edition, protocol } = require("./package.json");
  const info = { product: "planetcrafter-player-sync", protocol, version, edition, fullAuto: true, csrf: "0".repeat(32) };
  const marker = (body, status = 200) => path => {
    assert.equal(path, "/api/desktop-info");
    return { body: JSON.stringify(body), status };
  };
  assert.deepEqual(await probeMonitor(marker(info)), { state: "ready", csrf: info.csrf });
  for (const response of [
    marker(info, 307),
    marker({ ...info, product: "another-product" }),
    marker({ ...info, protocol: 1 }),
    marker({ ...info, protocol: 2 }),
    marker({ ...info, protocol: 3 }),
    marker({ ...info, protocol: 4 }),
    marker({ ...info, version: "0.8.0" }),
    marker({ ...info, version: "0.7.4" }),
    marker({ ...info, edition: "player-sync-lean-session" }),
    marker({ ...info, fullAuto: false }),
    marker({ ...info, csrf: "" }),
    marker(null)
  ]) {
    assert.deepEqual(await probeMonitor(response), { state: "incompatible" });
  }
  assert.deepEqual(await probeMonitor(() => {
    throw Object.assign(new Error("refused"), { code: "ECONNREFUSED" });
  }), { state: "absent" });
});

test("a compatible running monitor is reused and an incompatible port is preserved", async () => {
  const options = { start: () => assert.fail("spawned on an occupied port"),
    probe: async () => ({ state: "ready", csrf: "example" }) };
  assert.deepEqual(await connectMonitor(options), { mode: "attached", csrf: "example" });
  await assert.rejects(connectMonitor({ ...options, probe: async () => ({ state: "incompatible" }) }), /occupied/);
});

test("starts one monitor when absent and bounds the wait for evidence", async () => {
  let starts = 0;
  let probes = 0;
  const options = {
    wait: async () => {},
    start: () => { starts++; return { stopped: () => false }; },
    probe: async () => probes++ < 2 ? { state: "absent" } : { state: "ready", csrf: "example" }
  };
  assert.deepEqual(await connectMonitor(options), { mode: "started", csrf: "example" });
  assert.equal(starts, 1);
  await assert.rejects(connectMonitor({ ...options, attempts: 1, probe: async () => ({ state: "absent" }) }), /timeout/);
  const abort = new AbortController();
  abort.abort();
  await assert.rejects(connectMonitor({ ...options, signal: abort.signal }), { name: "AbortError" });
});

test("the supervised shell waits for its launcher's monitor only", async () => {
  let probes = 0;
  const opts = {
    ownedPID: 44,
    wait: async () => {},
    start: () => assert.fail("the launcher owns monitor startup"),
    probe: async () => probes++ === 0 ? { state: "absent" } : { state: "ready", csrf: "example", pid: 44 }
  };
  assert.deepEqual(await connectMonitor(opts), { mode: "started", csrf: "example" });
  await assert.rejects(connectMonitor({ ...opts, ownedPID: 45 }), /different local monitor/);
});

test("restart needs a clean renderer and a lease from the launcher-owned monitor", async () => {
  const checks = [
    { name: "attached", pid: 0, releases: 0, posts: 0, resumes: 0 },
    { name: "other owner", gotPID: 9, releases: 0, posts: 0, resumes: 0 },
    { name: "busy", status: "blocked", releases: 0, posts: 0, resumes: 0 },
    { name: "invalid target", target: "../../bad", releases: 0, posts: 0, resumes: 0 },
    { name: "dirty renderer", dirty: true, releases: 0, posts: 0, resumes: 0 },
    { name: "recent input delays automatic restart", recent: true, releases: 0, posts: 0, resumes: 0 },
    { name: "apply can restart after recent input", recent: true, apply: true, releases: 0, posts: 1, resumes: 1 },
    { name: "apply still requires a clean renderer", dirty: true, apply: true, releases: 0, posts: 0, resumes: 0 },
    { name: "monitor declines", response: 409, releases: 1, posts: 1, resumes: 0 },
    { name: "other version", granted: "1.1.9", releases: 1, posts: 1, resumes: 0 },
    { name: "granted", releases: 0, posts: 1, resumes: 1 }
  ];
  for (const options of checks) {
    let releases = 0, posts = 0, resumes = 0;
    const update = makeRestartPoll({
      ownedPID: options.pid ?? 44,
      mayRestart: () => true,
      freeze: async explicit => {
        assert.equal(explicit, options.apply === true);
        return options.dirty || options.recent && !explicit ? null : async () => { releases++; };
      },
      restart: async version => { assert.equal(version, "1.1.2"); resumes++; },
      probe: async () => ({ state: "ready", pid: options.gotPID ?? 44, csrf: "example" }),
      request: async (path, req) => {
        assert.equal(path, "/api/desktop-update");
        if (!req) return { status: 200, body: JSON.stringify({
          status: options.status ?? "ready", target: options.target ?? "1.1.2", apply_requested: options.apply
        }) };
        posts++;
        assert.equal(req.headers["X-CSRF-Token"], "example");
        assert.equal(req.headers.Origin, origin);
        assert.deepEqual(JSON.parse(req.body), { action: "claim-restart", version: "1.1.2" });
        return { status: options.response ?? 200, body: JSON.stringify({ ok: true, restart: true, version: options.granted ?? "1.1.2" }) };
      }
    });
    await update();
    assert.deepEqual({ releases, posts, resumes }, {
      releases: options.releases, posts: options.posts, resumes: options.resumes
    }, options.name);
  }
});

test("sandbox policy denies off-origin resources and device access", () => {
  const contents = new EventEmitter();
  const session = new EventEmitter();
  contents.session = session;
  const callbacks = {};
  session.webRequest = { onBeforeRequest: cb => { callbacks.request = cb; } };
  session.setPermissionCheckHandler = cb => { callbacks.check = cb; };
  session.setPermissionRequestHandler = cb => { callbacks.permission = cb; };
  session.setDevicePermissionHandler = cb => { callbacks.device = cb; };
  contents.setWindowOpenHandler = cb => { callbacks.newWindow = cb; };
  const audits = [];
  const links = [];
  restrictWindow(contents, event => audits.push(event), url => links.push(url));
  assert.equal(callbacks.check(), false);
  assert.equal(callbacks.device(), false);
  callbacks.permission(null, "camera", permitted => assert.equal(permitted, false));
  callbacks.request({ url: origin + "/style.css", resourceType: "stylesheet" }, result => assert.deepEqual(result, { cancel: false }));
  callbacks.request({ url: "https://example.invalid", resourceType: "xhr" }, result => assert.deepEqual(result, { cancel: true }));
  assert.deepEqual(callbacks.newWindow({ url: "https://example.invalid" }), { action: "deny" });
  assert.deepEqual(links, ["https://example.invalid/"]);
  assert.deepEqual(callbacks.newWindow({ url: "file:///example" }), { action: "deny" });
  const prevented = () => audits.push("prevented");
  contents.emit("will-frame-navigate", { url: origin, isMainFrame: true, preventDefault: () => assert.fail() });
  contents.emit("will-redirect", { url: "https://example.invalid", isMainFrame: true, preventDefault: prevented });
  contents.emit("will-attach-webview", { preventDefault: prevented });
  session.emit("will-download", { preventDefault: prevented });
  assert.equal(audits.filter(x => x === "prevented").length, 3);
  assert.equal(audits.filter(x => x === "blocked").length, 8);
});

test("the tray keeps the monitor running and quit terminates only the child", () => {
  const calls = [];
  const add = event => () => calls.push(event);
  const window = { hide: add("hide"), show: add("show"), focus: add("focus"),
    isDestroyed: () => false, isVisible: () => false, isMinimized: () => true, restore: add("restore") };
  const event = { preventDefault: add("prevent") };
  closeToTray(event, false, window, s => calls.push(s));
  focusWindow(window, s => calls.push(s));
  closeToTray(event, true, window, () => assert.fail());
  stopOwnedMonitor(undefined);
  stopOwnedMonitor({ exitCode: 1, signalCode: null, kill: () => assert.fail() });
  stopOwnedMonitor({ exitCode: null, signalCode: null, kill: add("kill") });
  assert.deepEqual(calls, ["prevent", "hide", "hidden", "reopened", "restore", "show", "focus", "kill"]);
});

function attentionMarker(attention) {
  const { version, edition, protocol } = require("./package.json");
  return { status: 200, body: JSON.stringify({
    product: "planetcrafter-player-sync", protocol, version, edition, fullAuto: true,
    csrf: "0".repeat(32), attention
  }) };
}

test("Steam notifications are deduplicated by action token and use fixed display text", async () => {
  const rows = [
    { phase: "steamConfirm", token: "a".repeat(64), message: "private peer name" },
    { phase: "reviewing", token: "b".repeat(64), message: "private file" }
  ];
  const notices = [];
  const audits = [];
  const poll = makeAttentionPoll({
    request: async path => {
      assert.equal(path, "/api/desktop-info?attention=1");
      return attentionMarker(rows);
    },
    background: () => true,
    notify: message => notices.push(message),
    audit: event => audits.push(event)
  });
  await poll();
  await poll();
  assert.deepEqual(notices, [
    "A Steam guest is waiting for your review in Player Sync.",
    "Review the files needed for the Steam invitation in Player Sync."
  ]);
  assert.deepEqual(audits, []);
});

test("attention polling skips the focused window and discards an in-flight result on focus", async () => {
  let background = false;
  let reads = 0;
  let reply;
  const notices = [];
  const poll = makeAttentionPoll({
    request: () => {
      reads++;
      return new Promise(resolve => { reply = resolve; });
    },
    background: () => background,
    notify: message => notices.push(message),
    audit: () => assert.fail()
  });
  await poll();
  assert.equal(reads, 0);
  background = true;
  const reading = poll();
  await poll();
  assert.equal(reads, 1);
  background = false;
  reply(attentionMarker([{ phase: "reviewing", token: "d".repeat(64) }]));
  await reading;
  assert.deepEqual(notices, []);
});

test("native Steam notification clicks only open the desktop and release the notice", () => {
  class Notification extends EventEmitter {
    static isSupported() { return true; }
    constructor(options) {
      super();
      this.options = options;
    }
    show() { this.emit("show"); }
    close() { this.emit("close"); }
  }
  const retained = new Set();
  const audits = [];
  let opens = 0;
  showAttentionNotification(Notification, "icon", "Review the invitation.", retained,
    () => { opens++; }, event => audits.push(event));
  assert.equal(opens, 0);
  assert.equal(retained.size, 1);
  const [notice] = retained;
  assert.equal(notice.options.body, "Review the invitation.");
  assert.equal(notice.options.silent, true);
  notice.emit("click");
  notice.emit("click");
  assert.equal(opens, 1);
  assert.equal(retained.size, 0);
  assert.deepEqual(audits, ["attention-shown", "attention-opened"]);
});

const linuxAttentionBody = "A Steam guest is waiting for your review in Player Sync.";

function linuxAttentionFixture(notifications = new Set()) {
  const children = [];
  const audits = [];
  const timers = new Map();
  let opens = 0;
  let failures = 0;
  const notify = overrides => showLinuxAttentionNotification({
    notifications, body: linuxAttentionBody,
    open: () => opens++, audit: event => audits.push(event), fallback: () => failures++,
    env: {},
    spawn: (file, args, options) => {
      const child = new EventEmitter();
      child.stdout = new EventEmitter();
      child.signals = [];
      child.kill = signal => child.signals.push(signal);
      children.push({ file, args, options, child });
      return child;
    },
    schedule: (finish, delay) => {
      assert.equal(delay, 12000);
      const timer = Symbol("notification deadline");
      timers.set(timer, finish);
      return timer;
    },
    cancelTimer: timer => timers.delete(timer),
    ...overrides
  });
  return {
    children, audits, notify, timers, notifications,
    get opens() { return opens; }, get failures() { return failures; }
  };
}

test("a Linux notification waiting for D-Bus does not delay the next attention poll", async () => {
  const fixture = linuxAttentionFixture();
  let reads = 0;
  const poll = makeAttentionPoll({
    request: async () => {
      reads++;
      return attentionMarker([{ phase: "steamConfirm", token: String(reads).repeat(64) }]);
    },
    background: () => true,
    notify: body => fixture.notify({ body }),
    audit: event => fixture.audits.push(event)
  });

  await poll();
  await poll();
  assert.equal(reads, 2);
  assert.equal(fixture.children.length, 2);
  assert.equal(fixture.notifications.size, 2);
  assert.deepEqual(fixture.audits, []);
  for (const notice of fixture.notifications) notice.close();
  assert.equal(fixture.timers.size, 0);
});

test("Linux passes fixed notice text and only the desktop notification environment", () => {
  const fixture = linuxAttentionFixture();
  const sessionEnv = {
    DBUS_SESSION_BUS_ADDRESS: "unix:path=/run/user/1000/bus", DISPLAY: ":17",
    WAYLAND_DISPLAY: "wayland-1", XDG_RUNTIME_DIR: "/run/user/1000", LANG: "C.UTF-8"
  };
  fixture.notify({ env: {
    ...sessionEnv, PATH: "/other", HOME: "/private", PS_PROFILE_VAULT_DESKTOP_TOKEN: "test-only",
    STEAM_USER: "test-person", SSH_AUTH_SOCK: "/private/agent"
  } });
  const [{ file, args, options, child }] = fixture.children;
  const { productName } = require("./package.json");
  assert.equal(file, "/usr/bin/notify-send");
  assert.deepEqual(args, [
    "--app-name=" + productName, "--hint=boolean:suppress-sound:true", "--expire-time=10000",
    "--action=default=Open Player Sync", "--", productName, linuxAttentionBody
  ]);
  assert.deepEqual(options, { shell: false, stdio: ["ignore", "pipe", "ignore"], env: sessionEnv });
  assert.equal(fixture.opens, 0);
  child.stdout.emit("data", Buffer.from("de"));
  child.stdout.emit("data", Buffer.from("fault\n"));
  assert.equal(fixture.opens, 0);
  child.emit("close", 0, null);
  child.emit("close", 0, null);
  assert.deepEqual(fixture.audits, ["attention-shown", "attention-opened"]);
  assert.equal(fixture.opens, 1);
  assert.equal(fixture.failures, 0);
  assert.equal(fixture.notifications.size, 0);
  assert.equal(fixture.timers.size, 0);

  fixture.notify({ body: "A peer supplied this message." });
  assert.equal(fixture.children.length, 1);
  assert.equal(fixture.failures, 1);
});

test("Linux bounds notification output and timeout and ignores late callbacks", () => {
  const fixture = linuxAttentionFixture();
  fixture.notify();
  fixture.notify();
  const [old, current] = fixture.children.map(({ child }) => child);
  const [timeout] = fixture.timers.values();
  timeout();
  old.stdout.emit("data", Buffer.from("default\n"));
  old.emit("close", 0, null);
  timeout();
  assert.deepEqual(old.signals, ["SIGKILL"]);
  assert.deepEqual(current.signals, []);
  assert.equal(fixture.opens, 0);
  assert.equal(fixture.failures, 1);
  assert.equal(fixture.notifications.size, 1);
  current.stdout.emit("data", Buffer.alloc(64, 65));
  current.stdout.emit("data", Buffer.from("default\n"));
  current.emit("close", 0, null);
  assert.deepEqual(current.signals, ["SIGKILL"]);
  assert.equal(fixture.opens, 0);
  assert.equal(fixture.failures, 2);
  assert.deepEqual(fixture.audits, ["attention-failed", "attention-failed"]);
  assert.equal(fixture.notifications.size, 0);
  assert.equal(fixture.timers.size, 0);
});

test("Linux falls back on an unavailable helper or invalid action and accepts quiet expiration", () => {
  const fixture = linuxAttentionFixture();
  fixture.notify({ spawn: () => { throw new Error("unavailable"); } });
  fixture.notify();
  fixture.notify();
  fixture.notify();
  const [unavailable, invalid, expired] = fixture.children.map(({ child }) => child);
  unavailable.emit("error", new Error("unavailable"));
  unavailable.emit("error", new Error("late failure"));
  unavailable.emit("close", -2, null);
  invalid.stdout.emit("data", Buffer.from("name\ndefault\n"));
  invalid.emit("close", 0, null);
  expired.emit("close", 0, null);
  assert.deepEqual(fixture.audits, ["attention-failed", "attention-failed", "attention-failed", "attention-shown"]);
  assert.equal(fixture.opens, 0);
  assert.equal(fixture.failures, 3);
  assert.equal(fixture.notifications.size, 0);
  assert.equal(fixture.timers.size, 0);
});

test("Linux eviction, explicit close, and desktop quit stop only the owned notification children", () => {
  class Notification extends EventEmitter {
    static isSupported() { return true; }
    show() { this.emit("show"); }
    close() { this.emit("close"); }
  }
  const fixture = linuxAttentionFixture();
  fixture.notify();
  for (let i = 0; i < 15; i++) {
    showAttentionNotification(Notification, "icon", linuxAttentionBody, fixture.notifications,
      () => assert.fail("no click"), () => {});
  }
  assert.equal(fixture.notifications.size, 16);
  fixture.notify();
  const [old, current] = fixture.children.map(({ child }) => child);
  const [currentTimeout] = fixture.timers.values();
  assert.equal(fixture.notifications.size, 16);
  assert.deepEqual(old.signals, ["SIGKILL"]);
  assert.deepEqual(current.signals, []);
  const currentNotice = [...fixture.notifications].at(-1);
  currentNotice.close();
  currentNotice.close();
  currentTimeout();
  current.stdout.emit("data", Buffer.from("default\n"));
  current.emit("close", 0, null);
  assert.deepEqual(current.signals, ["SIGKILL"]);
  assert.equal(fixture.notifications.size, 15);

  fixture.notify();
  const quit = fixture.children[2].child;
  // The shell's before-quit handler closes each retained wrapper.
  for (const notice of fixture.notifications) notice.close();
  quit.stdout.emit("data", Buffer.from("default\n"));
  quit.emit("close", 0, null);
  assert.deepEqual(quit.signals, ["SIGKILL"]);
  assert.equal(fixture.opens, 0);
  assert.equal(fixture.failures, 0);
  assert.deepEqual(fixture.audits, ["attention-suppressed"]);
  assert.equal(fixture.notifications.size, 0);
  assert.equal(fixture.timers.size, 0);
});
