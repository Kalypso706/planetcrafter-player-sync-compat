"use strict";

const { app, BrowserWindow, Menu, Notification, Tray, clipboard, dialog, nativeImage, safeStorage, shell } = require("electron");
const { spawn } = require("node:child_process");
const { randomBytes } = require("node:crypto");
const net = require("node:net");
const path = require("node:path");
const readline = require("node:readline");
const { origin, monitorRequest, probeMonitor, connectMonitor, restrictWindow,
  stopOwnedMonitor, closeToTray, focusWindow, makeAttentionPoll, showAttentionNotification,
  showLinuxAttentionNotification, makeRestartPoll } = require("./policy.cjs");
const { makeProfileVaultPoll, ownerKey } = require("./profile-vault.cjs");

const { productName: title } = require("./package.json");
const icon = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAABAAAAAQAQMAAAAlPW0iAAAABlBMVEUZJi5m7rImGlNlAAAAO0lEQVR4AQEwAM//AAAAAAAAAAAAAA/gAA/wAA4wAA4wAA/wAA/gAA4AAA4AAA4AAA4AAAAAAAAAAAAAhBAEkdZVU2MAAAAASUVORK5CYII=";
const abortStartup = new AbortController();
const supervised = process.env.PS_DESKTOP_SUPERVISED === "1";
const trial = supervised && process.env.PS_DESKTOP_UPDATE_TRIAL === "1";
let profileVaultToken;
if (supervised && /^[0-9a-f]{64}$/.test(process.env.PS_PROFILE_VAULT_DESKTOP_TOKEN ?? "")) {
  profileVaultToken = Buffer.from(process.env.PS_PROFILE_VAULT_DESKTOP_TOKEN, "hex");
}
delete process.env.PS_PROFILE_VAULT_DESKTOP_TOKEN;
const ownedPID = supervised && /^\d{1,12}$/.test(process.env.PS_DESKTOP_UPDATE_MONITOR_PID ?? "")
  ? Number(process.env.PS_DESKTOP_UPDATE_MONITOR_PID) : 0;
let ownedMonitor;
let window;
let tray;
let quitting = false;
let monitorReady = false;
let windowReady = false;
let linkDialogOpen = false;
let flushTimer;
let attentionTimer;
let updateTimer;
let profileVaultTimer;
let flushing = false;
let launcherControl;
let launcherOutput;
let trialConfirmed;
const trialConfirmation = trial ? new Promise(resolve => { trialConfirmed = resolve; }) : null;
const auditQueue = new Map();
const notifications = new Set();

function audit(event) {
  if (quitting) return;
  auditQueue.set(event, (auditQueue.get(event) ?? 0) + 1);
  if (monitorReady && !flushing && !flushTimer) flushTimer = setTimeout(flushAudit, 250);
}

async function flushAudit() {
  flushTimer = undefined;
  if (quitting) return;
  flushing = true;
  try {
    const monitor = await probeMonitor();
    if (monitor.state !== "ready") throw new Error("Monitor unavailable");
    for (const [event, queued] of auditQueue) {
      if (quitting) break;
      const count = Math.min(queued, 1024);
      const body = JSON.stringify({ event, count });
      const response = await monitorRequest("/api/desktop-event", {
        method: "POST", body, headers: {
          Origin: origin, "X-CSRF-Token": monitor.csrf, "Content-Type": "application/json",
          "Content-Length": Buffer.byteLength(body)
        }
      });
      if (response.status !== 200) throw new Error("Monitor rejected desktop event");
      const unsent = auditQueue.get(event) - count;
      if (unsent) auditQueue.set(event, unsent);
      else auditQueue.delete(event);
    }
  } catch {
    // Retain pending counters and avoid flooding an unavailable monitor.
    console.warn("Player Sync could not record desktop activity in the local monitor.");
  } finally {
    flushing = false;
    if (!quitting && auditQueue.size) flushTimer = setTimeout(flushAudit, 2500);
  }
}

function startMonitor() {
  const file = process.platform === "win32" ? "player-sync-monitor.exe" : "player-sync-monitor";
  const executable = path.join(process.resourcesPath, file);
  profileVaultToken ??= randomBytes(32);
  const child = spawn(executable, ["-no-browser"], {
    shell: false, windowsHide: true, stdio: "ignore",
    env: { ...process.env, PS_PROFILE_VAULT_DESKTOP_TOKEN: profileVaultToken.toString("hex") }
  });
  ownedMonitor = child;
  let stopped = false;
  const onStop = () => {
    stopped = true;
    if (ownedMonitor === child) ownedMonitor = undefined;
    if (!quitting && monitorReady) audit("window-error");
  };
  child.once("error", onStop);
  child.once("exit", onStop);
  return { stopped: () => stopped };
}

async function offerExternal(url) {
  if (linkDialogOpen || quitting || !window?.isVisible()) return;
  linkDialogOpen = true;
  try {
    const answer = await dialog.showMessageBox(window, {
      type: "question",
      title,
      message: "Open an external link?",
      detail: url,
      buttons: ["Cancel", "Copy link", "Open in browser"],
      defaultId: 0,
      cancelId: 0,
      noLink: true
    });
    if (quitting) return;
    if (answer.response === 1) {
      clipboard.writeText(url);
      audit("link-copied");
    }
    if (answer.response === 2) {
      await shell.openExternal(url);
      audit("link-opened");
    }
  } catch {
    audit("window-error");
  } finally {
    linkDialogOpen = false;
  }
}

async function freezeForUpdate(explicit) {
  const contents = window.webContents;
  const frozen = await contents.executeJavaScript(`(() => {
    const state = document.getElementById("desktop-update-state");
    const safe = ${explicit ? 'state?.dataset.applySafe === "true"' : 'state?.dataset.dirty === "false"'};
    if (!safe || document.querySelector("dialog[open]") || document.documentElement.inert) return false;
    document.documentElement.inert = true;
    state.dataset.updateFrozen = "true";
    return true;
  })()`);
  if (!frozen) return null;
  return async () => {
    if (contents.isDestroyed()) return;
    try {
      await contents.executeJavaScript(`(() => {
        const state = document.getElementById("desktop-update-state");
        if (state?.dataset.updateFrozen !== "true") return;
        delete state.dataset.updateFrozen;
        document.documentElement.inert = false;
      })()`);
    } catch {
      // The page may already have navigated or closed.
    }
  };
}

function signalLauncher(line) {
  return new Promise((resolve, reject) => {
    launcherOutput.write(line + "\n", error => error ? reject(error) : resolve());
  });
}

function launcherCommand(command) {
  if (command === "focus") focusDesktop();
  if (command === "quit") app.quit();
  if (command === "trial-confirmed") trialConfirmed?.();
}

function connectLauncher() {
  const port = process.env.PS_DESKTOP_CONTROL_PORT || "";
  const token = process.env.PS_DESKTOP_CONTROL_TOKEN || "";
  // Only this main process needs the credential. Do not pass it to subprocesses.
  delete process.env.PS_DESKTOP_CONTROL_PORT;
  delete process.env.PS_DESKTOP_CONTROL_TOKEN;
  if (process.platform !== "win32" || (!port && !token)) {
    // Linux and older launchers still own the stdio channel.
    launcherOutput = process.stdout;
    launcherOutput.on("error", () => app.quit());
    launcherControl = readline.createInterface({ input: process.stdin, terminal: false });
    launcherControl.on("close", () => {
      if (!quitting) app.quit();
    });
    launcherControl.on("line", launcherCommand);
    return Promise.resolve();
  }
  if (!/^\d{1,5}$/.test(port) || Number(port) < 1 || Number(port) > 65535 || !/^[a-f0-9]{64}$/.test(token)) {
    return Promise.reject(new Error("Player Sync has invalid desktop launcher settings."));
  }
  return new Promise((resolve, reject) => {
    const connection = net.createConnection({ host: "127.0.0.1", port: Number(port) });
    launcherControl = { close: () => connection.end() };
    launcherOutput = connection;
    let payload = "";
    const deadline = setTimeout(() => connection.destroy(new Error("Desktop launcher did not respond.")), 12000);
    connection.setEncoding("utf8");
    connection.once("connect", () => {
      connection.write(token + "\n", error => {
        if (error) reject(new Error("Player Sync could not connect to its launcher."));
        else {
          clearTimeout(deadline);
          resolve();
        }
      });
    });
    connection.on("data", chunk => {
      const frames = (payload + chunk).split("\n");
      payload = frames.pop();
      if (payload.length > 128 || frames.some(frame => frame.length > 128)) {
        connection.destroy(new Error("Desktop launcher sent an invalid command."));
        return;
      }
      for (const frame of frames) launcherCommand(frame);
    });
    connection.on("error", () => {
      process.exitCode = 1;
      reject(new Error("Player Sync lost its desktop launcher connection."));
    });
    connection.on("close", () => {
      clearTimeout(deadline);
      reject(new Error("Player Sync could not connect to its launcher."));
      if (!quitting) app.quit();
    });
  });
}

function focusDesktop() {
  if (windowReady && !quitting) focusWindow(window, audit);
}

function flashAttention(enabled) {
  if (quitting || !window || window.isDestroyed() || (enabled && window.isFocused())) return;
  try {
    window.flashFrame(enabled);
  } catch {
    audit("window-error");
  }
}

function trialRendererReady(contents) {
  return contents.executeJavaScript(`(() => {
    const marker = document.getElementById("desktop-update-state");
    const connection = document.getElementById("connection");
    if (!marker || !connection) return false;
    if (connection.classList.contains("online")) return true;
    return new Promise(resolve => {
      const finish = ready => {
        observer.disconnect();
        clearTimeout(timer);
        resolve(ready);
      };
      const observer = new MutationObserver(() => {
        if (connection.classList.contains("online")) finish(true);
      });
      const timer = setTimeout(() => finish(false), 7000);
      observer.observe(connection, { attributes: true, attributeFilter: ["class"] });
    });
  })()`);
}

async function openWindow() {
  const monitor = await connectMonitor({ start: startMonitor, ownedPID, signal: abortStartup.signal });
  if (quitting) return;
  monitorReady = true;
  audit(monitor.mode);
  const appIcon = nativeImage.createFromDataURL(icon);
  window = new BrowserWindow({
    title, width: 1260, height: 840, minWidth: 720, minHeight: 520,
    show: false, backgroundColor: "#19262e", icon: appIcon,
    webPreferences: {
      contextIsolation: true, sandbox: true, nodeIntegration: false,
      webSecurity: true, allowRunningInsecureContent: false, webviewTag: false,
      navigateOnDragDrop: false, spellcheck: false, devTools: false, partition: "player-sync"
    }
  });
  restrictWindow(window.webContents, audit, offerExternal);
  window.webContents.on("render-process-gone", () => audit("window-error"));
  window.on("close", event => closeToTray(event, quitting, window, audit));
  if (process.platform === "linux") window.on("focus", () => flashAttention(false));
  try {
    tray = new Tray(appIcon);
    tray.setToolTip(title);
    tray.setContextMenu(Menu.buildFromTemplate([
      { label: "Show Player Sync", click: focusDesktop },
      { label: "Quit Player Sync", click: () => app.quit() }
    ]));
    tray.on("click", focusDesktop);
  } catch {
    audit("window-error");
  }
  await window.loadURL(origin + "/");
  if (trial && !quitting) {
    if (!ownedPID || !(await trialRendererReady(window.webContents))) {
      throw new Error("The new desktop did not initialize its update controls.");
    }
    await signalLauncher("PLAYER_SYNC_WINDOW_READY");
    await trialConfirmation;
  }
  if (!quitting) {
    windowReady = true;
    window.show();
    if (profileVaultToken) {
      const profileKeyFile = path.join(app.getPath("userData"), "profile-vault-key.v1");
      const pollProfileVault = makeProfileVaultPoll({
        origin, request: monitorRequest, csrf: monitor.csrf, token: profileVaultToken, audit,
        stopping: () => quitting,
        loadKey: () => ownerKey(profileKeyFile, safeStorage, process.platform)
      });
      void pollProfileVault();
      profileVaultTimer = setInterval(() => { void pollProfileVault(); }, 3500);
    }
    const notifyAttention = process.platform === "linux"
      ? body => showLinuxAttentionNotification({
        body, notifications, open: focusDesktop, audit, fallback: () => flashAttention(true)
      })
      : body => showAttentionNotification(Notification, appIcon, body, notifications, focusDesktop, audit);
    const pollAttention = makeAttentionPoll({
      background: () => !quitting && window && !window.isDestroyed() &&
        (!window.isVisible() || window.isMinimized() || !window.isFocused()),
      notify: notifyAttention,
      audit
    });
    attentionTimer = setInterval(() => { void pollAttention(); }, 1500);
    if (ownedPID) {
      const pollRestart = makeRestartPoll({
        ownedPID,
        mayRestart: () => !quitting && !linkDialogOpen && window && !window.isDestroyed(),
        freeze: freezeForUpdate,
        restart: async version => {
          await signalLauncher("PLAYER_SYNC_UPDATE_RESTART " + version);
          app.quit();
        }
      });
      updateTimer = setInterval(() => { void pollRestart(); }, 3000);
    }
  }
}

if (!app.requestSingleInstanceLock()) {
  app.quit();
} else {
  app.setName(title);
  app.setAppUserModelId("io.active-iq.planetcrafter-player-sync");
  app.on("second-instance", focusDesktop);
  app.on("before-quit", () => {
    quitting = true;
    abortStartup.abort();
    clearTimeout(flushTimer);
    clearInterval(attentionTimer);
    clearInterval(updateTimer);
    clearInterval(profileVaultTimer);
    profileVaultToken?.fill(0);
    for (const notice of notifications) notice.close();
    notifications.clear();
    launcherControl?.close();
    stopOwnedMonitor(ownedMonitor);
  });
  const launcherReady = supervised ? connectLauncher() : Promise.resolve();
  Promise.all([app.whenReady(), launcherReady]).then(() => {
    Menu.setApplicationMenu(Menu.buildFromTemplate([{
      label: "Player Sync",
      submenu: [{ role: "quit", label: "Quit Player Sync" }]
    }, {
      label: "Edit",
      submenu: [{ role: "cut" }, { role: "copy" }, { role: "paste" }, { role: "selectAll" }]
    }, {
      label: "View",
      submenu: [
        { role: "zoomIn", accelerator: "CommandOrControl+=" },
        { role: "zoomOut" },
        { role: "resetZoom" },
        { type: "separator" },
        {
          label: "Zoom to 150%",
          click: () => {
            try {
              if (!window || window.isDestroyed() || window.webContents.isDestroyed()) return audit("window-error");
              window.webContents.setZoomFactor(1.5);
              audit("zoom-applied");
            } catch {
              audit("window-error");
            }
          }
        }
      ]
    }]));
    return openWindow();
  }).catch(error => {
    if (quitting) return;
    console.error("Player Sync could not open the desktop window.");
    if (!trial) dialog.showErrorBox(title, error.message);
    else process.exitCode = 1;
    app.quit();
  });
}
