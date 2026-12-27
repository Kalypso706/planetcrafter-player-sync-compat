"use strict";

const http = require("node:http");
const { spawn: spawnChild } = require("node:child_process");
const { setTimeout: delay } = require("node:timers/promises");

const origin = "http://127.0.0.1:48120";
const product = "planetcrafter-player-sync";
const desktopPackage = require("./package.json");

function parsedURL(address) {
  try {
    const url = new URL(address);
    return url.username || url.password ? null : url;
  } catch {
    return null;
  }
}

function localURL(address) {
  const url = parsedURL(address);
  return url?.protocol === "http:" && url.origin === origin;
}

function externalURL(address) {
  const url = parsedURL(address);
  return url?.protocol === "https:" && url.href.length <= 2048 ? url.href : null;
}

function monitorRequest(path, { method = "GET", headers = {}, body } = {}) {
  return new Promise((resolve, reject) => {
    const request = http.request(origin + path, { method, headers, agent: false }, response => {
      const chunks = [];
      let size = 0;
      response.on("data", chunk => {
        size += chunk.length;
        if (size > 4096) {
          request.destroy(new Error("Unexpected local monitor response size."));
        } else {
          chunks.push(chunk);
        }
      });
      response.on("error", reject);
      response.on("end", () => resolve({
        status: response.statusCode,
        body: Buffer.concat(chunks).toString("utf8")
      }));
    });
    const deadline = setTimeout(() => request.destroy(new Error("Local monitor did not respond.")), 1000);
    request.on("error", reject);
    request.on("close", () => clearTimeout(deadline));
    request.end(body);
  });
}

const attentionMessages = Object.freeze({
  steamConfirm: "A Steam guest is waiting for your review in Player Sync.",
  reviewing: "Review the files needed for the Steam invitation in Player Sync."
});
const maxAttentionNotifications = 16;
const linuxAttentionDeadline = 12000;
const linuxActionOutputLimit = 32;
const linuxNotificationEnvironment = [
  "DBUS_SESSION_BUS_ADDRESS", "DISPLAY", "WAYLAND_DISPLAY", "XDG_RUNTIME_DIR",
  "LANG", "LANGUAGE", "LC_ALL", "LC_CTYPE", "LC_MESSAGES"
];

async function probeMonitor(request = monitorRequest, includeAttention = false) {
  let response;
  try {
    response = await request(includeAttention ? "/api/desktop-info?attention=1" : "/api/desktop-info");
  } catch (error) {
    if (error.code === "ECONNREFUSED") return { state: "absent" };
    return { state: "incompatible" };
  }
  try {
    const info = JSON.parse(response.body);
    if (response.status === 200 && info?.product === product &&
        info.protocol === desktopPackage.protocol && info.edition === desktopPackage.edition &&
        info.version === desktopPackage.version && info.fullAuto === true &&
        typeof info.csrf === "string" && /^[0-9a-f]{32,128}$/.test(info.csrf)) {
      const marker = { state: "ready", csrf: info.csrf };
      if (Number.isSafeInteger(info.pid) && info.pid > 0) marker.pid = info.pid;
      if (includeAttention) {
        const attention = info.attention ?? [];
        if (!Array.isArray(attention) || attention.length > 4 || attention.some(item =>
          typeof item?.phase !== "string" || !Object.hasOwn(attentionMessages, item.phase) ||
          typeof item.token !== "string" || !/^[0-9a-f]{64}$/.test(item.token))) {
          return { state: "incompatible" };
        }
        marker.attention = attention.map(({ phase, token }) => ({ phase, token }));
      }
      return marker;
    }
  } catch {
    // An existing HTTP service may return a different format.
  }
  return { state: "incompatible" };
}

// Session generations expire. Keep one bounded set for the life of a desktop
// process and suppress excess items rather than evict a still-live request.
function makeAttentionPoll({ request = monitorRequest, background, notify, audit, now = Date.now }) {
  const shown = new Map();
  let reading = false;
  let readFailed = false;
  let full = false;
  return async function pollAttention() {
    if (reading || !background()) return;
    reading = true;
    try {
      const monitor = await probeMonitor(request, true);
      if (monitor.state !== "ready") {
        if (background() && !readFailed) {
          audit("attention-read-failed");
          readFailed = true;
        }
        return;
      }
      readFailed = false;
      const at = now();
      for (const [token, until] of shown) {
        if (until <= at) shown.delete(token);
      }
      if (shown.size < 512) full = false;
      for (const { phase, token } of monitor.attention) {
        if (!background()) return;
        if (shown.has(token)) continue;
        if (shown.size >= 512) {
          if (!full) audit("attention-suppressed");
          full = true;
          return;
        }
        shown.set(token, at + 3 * 60 * 60 * 1000);
        try {
          notify(attentionMessages[phase]);
        } catch {
          audit("attention-failed");
        }
      }
    } finally {
      reading = false;
    }
  };
}

function reserveAttentionSlot(notifications) {
  if (notifications.size >= maxAttentionNotifications) {
    const oldest = notifications.values().next().value;
    oldest.close();
    notifications.delete(oldest);
    return true;
  }
  return false;
}

function showAttentionNotification(Notification, icon, body, notifications, open, audit) {
  if (!Notification.isSupported()) throw new Error("Native notifications unavailable");
  reserveAttentionSlot(notifications);
  const notice = new Notification({ title: desktopPackage.productName, body, icon, silent: true });
  const release = () => notifications.delete(notice);
  notifications.add(notice);
  notice.once("show", () => audit("attention-shown"));
  notice.once("failed", () => {
    release();
    audit("attention-failed");
  });
  notice.once("close", release);
  notice.once("click", () => {
    release();
    audit("attention-opened");
    open();
  });
  try {
    notice.show();
  } catch (error) {
    release();
    throw error;
  }
}

function showLinuxAttentionNotification({
  body, notifications, open, audit, fallback,
  spawn = spawnChild, env = process.env, schedule = setTimeout, cancelTimer = clearTimeout
}) {
  if (!Object.values(attentionMessages).includes(body)) {
    audit("attention-failed");
    fallback();
    return;
  }
  if (reserveAttentionSlot(notifications)) audit("attention-suppressed");
  const childEnv = Object.fromEntries(linuxNotificationEnvironment
    .filter(name => Object.hasOwn(env, name) && typeof env[name] === "string")
    .map(name => [name, env[name]]));
  const notice = { close: () => finish("closed", true) };
  let child;
  let timer;
  let finished = false;
  let output = Buffer.alloc(0);
  function finish(result, stopChild = false) {
    if (finished) return;
    finished = true;
    notifications.delete(notice);
    if (timer !== undefined) cancelTimer(timer);
    output = Buffer.alloc(0);
    if (stopChild) {
      try { child?.kill("SIGKILL"); } catch {
        // The owned helper may already have stopped.
      }
    }
    if (result === "failed") {
      audit("attention-failed");
      fallback();
    } else if (result === "shown" || result === "opened") {
      audit("attention-shown");
      if (result === "opened") {
        audit("attention-opened");
        open();
      }
    }
  }
  notifications.add(notice);
  try {
    // --action waits for the notification service. Keep that wait in a
    // separate process so an absent or busy D-Bus service cannot stall UI.
    child = spawn("/usr/bin/notify-send", [
      "--app-name=" + desktopPackage.productName, "--hint=boolean:suppress-sound:true",
      "--expire-time=10000", "--action=default=Open Player Sync", "--",
      desktopPackage.productName, body
    ], { shell: false, stdio: ["ignore", "pipe", "ignore"], env: childEnv });
  } catch {
    finish("failed");
    return;
  }
  child.on("error", () => finish("failed", true));
  child.stdout.on("error", () => finish("failed", true));
  child.stdout.on("data", chunk => {
    if (finished) return;
    if (chunk.length > linuxActionOutputLimit - output.length) {
      finish("failed", true);
      return;
    }
    output = Buffer.concat([output, chunk]);
  });
  child.once("close", (code, signal) => {
    if (finished) return;
    if (code !== 0 || signal) finish("failed");
    else if (!output.length) finish("shown");
    else if (output.equals(Buffer.from("default\n"))) finish("opened");
    else finish("failed");
  });
  timer = schedule(() => finish("failed", true), linuxAttentionDeadline);
}

async function connectMonitor({ probe = probeMonitor, start, ownedPID = 0, signal, wait = delay, attempts = 36 }) {
  function connected(info, mode) {
    if (ownedPID && info.pid !== ownedPID) {
      throw new Error("A different local monitor took the port during startup.");
    }
    return { csrf: info.csrf, mode };
  }
  const initial = await probe();
  signal?.throwIfAborted();
  if (initial.state === "ready") return connected(initial, ownedPID ? "started" : "attached");
  if (initial.state !== "absent") {
    throw new Error("Port 48120 is occupied by an incompatible monitor or another service. Close it before starting Player Sync.");
  }
  const child = ownedPID ? null : start();
  for (let retry = 0; retry < attempts; retry++) {
    if (child?.stopped()) throw new Error("Player Sync could not start its monitor. Check that the archive was fully extracted.");
    await wait(250, undefined, { signal });
    const next = await probe();
    signal?.throwIfAborted();
    if (next.state === "ready") return connected(next, "started");
    if (next.state !== "absent") throw new Error("Another local service became available on port 48120.");
  }
  throw new Error("The Player Sync monitor did not start before the timeout.");
}

// The renderer may be ready while the game, a Steam invitation, or a desktop
// operation is still active. Only the owned monitor can grant a restart lease.
function makeRestartPoll({ ownedPID, mayRestart, freeze, restart, probe = probeMonitor, request = monitorRequest }) {
  let polling = false;
  return async () => {
    if (!ownedPID || polling || !mayRestart()) return;
    polling = true;
    let release;
    let accepted = false;
    try {
      const response = await request("/api/desktop-update");
      if (response.status !== 200) return;
      const { status, target, apply_requested } = JSON.parse(response.body);
      if (status !== "ready" || typeof target !== "string" || !/^(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})\.(0|[1-9]\d{0,8})$/.test(target)) return;
      const monitor = await probe();
      if (monitor.state !== "ready" || monitor.pid !== ownedPID || !mayRestart()) return;
      release = await freeze(apply_requested === true);
      if (!release || !mayRestart()) return;
      const body = JSON.stringify({ action: "claim-restart", version: target });
      const claim = await request("/api/desktop-update", {
        method: "POST", body, headers: {
          Origin: origin, "X-CSRF-Token": monitor.csrf, "Content-Type": "application/json",
          "Content-Length": Buffer.byteLength(body)
        }
      });
      if (claim.status !== 200) return;
      const decision = JSON.parse(claim.body);
      if (decision.ok !== true || decision.restart !== true || decision.version !== target || !mayRestart()) return;
      await restart(target);
      accepted = true;
    } catch {
      // The readiness lease expires if the monitor or shell stops responding.
    } finally {
      if (release && !accepted) await release();
      polling = false;
    }
  };
}

function restrictWindow(contents, audit, offerExternal) {
  const block = () => audit("blocked");
  const session = contents.session;
  session.setPermissionCheckHandler(() => {
    block();
    return false;
  });
  session.setPermissionRequestHandler((_contents, _permission, reply) => {
    block();
    reply(false);
  });
  session.setDevicePermissionHandler(() => {
    block();
    return false;
  });
  session.on("will-download", event => {
    event.preventDefault();
    block();
  });
  session.webRequest.onBeforeRequest((request, reply) => {
    const dataImage = request.resourceType === "image" && request.url.startsWith("data:image/");
    const cancel = !localURL(request.url) && !dataImage;
    if (cancel) block();
    reply({ cancel });
  });
  function restrictNavigation(event) {
    if (!event.isMainFrame || !localURL(event.url)) {
      event.preventDefault();
      block();
    }
  }
  contents.on("will-frame-navigate", restrictNavigation);
  contents.on("will-redirect", restrictNavigation);
  contents.on("will-attach-webview", event => {
    event.preventDefault();
    block();
  });
  contents.setWindowOpenHandler(({ url }) => {
    const safe = externalURL(url);
    if (safe) offerExternal(safe);
    else block();
    return { action: "deny" };
  });
}

function stopOwnedMonitor(child) {
  if (child && child.exitCode === null && child.signalCode === null) child.kill();
}

function closeToTray(event, quitting, window, audit) {
  if (quitting) return;
  event.preventDefault();
  window.hide();
  audit("hidden");
}

function focusWindow(window, audit) {
  if (!window || window.isDestroyed()) return;
  if (!window.isVisible()) audit("reopened");
  if (window.isMinimized()) window.restore();
  window.show();
  window.focus();
}

module.exports = { origin, localURL, externalURL, monitorRequest, probeMonitor,
  connectMonitor, restrictWindow, stopOwnedMonitor, closeToTray, focusWindow,
  makeAttentionPoll, showAttentionNotification, showLinuxAttentionNotification, makeRestartPoll };
