"use strict";

const fs = require("node:fs/promises");
const path = require("node:path");
const { randomUUID } = require("node:crypto");
const { setTimeout: delay } = require("node:timers/promises");

const [runRoot, vortexExe, extensionPath, playwrightPath, version] = process.argv.slice(2);
const fixtureName = "Player Sync Manager Fixture";
const fixtureID = "playersync-manager-fixture";
const fixtureExecutable = "Planet Crafter.exe";
const nonce = /^[a-f0-9]{32}$/;
const pathKey = value => typeof value === "string" ? path.normalize(value).toLowerCase() : "";

async function readFresh(filename, started) {
  try {
    const info = await fs.lstat(filename);
    if (!info.isFile() || info.size === 0 || info.size > 512 * 1024) return undefined;
    const value = JSON.parse(await fs.readFile(filename, "utf8"));
    if (value.schema === 1 && Number.isSafeInteger(value.updated_ms)
        && value.updated_ms >= started && value.updated_ms <= Date.now() + 1000) return value;
  } catch (error) {
    if (error.code !== "ENOENT" && !(error instanceof SyntaxError)) throw error;
  }
  return undefined;
}

async function poll(stage, timeout, read) {
  const deadline = Date.now() + timeout;
  while (Date.now() < deadline) {
    const value = await read();
    if (value !== undefined) return value;
    await delay(200);
  }
  throw new Error(stage + " timed out after " + timeout / 1000 + " seconds");
}

function safeWindowURL(raw) {
  if (!raw) return "empty";
  try {
    const url = new URL(raw);
    if (url.protocol === "file:") {
      const leaf = url.pathname.split("/").pop();
      if (["index.html", "splash.html", "error.html"].includes(leaf)) return "file:" + leaf;
      return "file:other";
    }
    return ["https:", "http:", "about:", "data:", "chrome-error:", "devtools:"].includes(url.protocol) ? url.protocol : "other";
  } catch {
    return "unknown";
  }
}

async function startupEvidence(app, userData) {
  const patterns = {
    mainEntry: /\[elevation-trace\] main entry/i,
    appStartup: /Vortex Version|starting application/i,
    fileValidation: /start file validation|done file validation|not validating vortex files/i,
    integrityFailure: /file manipulated|file missing|installation corrupted/i,
    persistenceFailure: /persistence data invalid|database.*(?:locked|open.failed)/i,
    documentsFailure: /DocumentsPathMissing|Documents.*(?:missing|misconfigured)/i,
    rendererCreated: /creating main window/i,
    rendererReady: /window ready/i,
    rendererFailure: /failed to load page|error loading window URL|render-process-gone|failed to create main window/i,
    startupFailure: /quitting with exception|error starting application/i,
    connector: /Player Sync Vortex profile export/i,
  };
  const observations = new Set();
  for (const file of ["fixture-dialog.log", "vortex.log", path.join("temp", "startup.log")]) {
    const handle = await fs.open(path.join(userData, file), "r").catch(() => undefined);
    if (!handle) continue;
    if (file.endsWith("startup.log")) observations.add("startupInProgress");
    try {
      const info = await handle.stat();
      const limit = Math.min(info.size, 128 * 1024);
      const buffer = Buffer.alloc(limit);
      const { bytesRead } = await handle.read(buffer, 0, limit, info.size - limit);
      const data = buffer.subarray(0, bytesRead).toString("utf8");
      for (const [key, match] of Object.entries(patterns)) if (match.test(data)) observations.add(key);
      // First-run diagnostics only, on an account-free disposable runner.
      for (const line of data.split(/\r?\n/).filter(s => s.trim()).slice(-6)) {
        if (/password|token|authorization|credential|cookie|secret|api.?key/i.test(line)) continue;
        observations.add(line.replace(/\b(?:https?|file|nxm):\/\/\S+/gi, safeWindowURL)
          .replace(/[\w-]{30,}/g, "[redacted]").slice(0, 145));
      }
    } catch {
      observations.add("logReadFailed");
    } finally {
      await handle.close().catch(() => {});
    }
  }
  const windows = app?.windows().map(window => safeWindowURL(window.url())) ?? [];
  const nativeWindows = app ? await Promise.race([
    app.evaluate(({ BrowserWindow }) => BrowserWindow.getAllWindows().map(window => window.webContents.getURL())).catch(() => []),
    delay(1500, [], { ref: false }),
  ]) : [];
  return JSON.stringify({ playwrightWindows: windows, nativeWindows: nativeWindows.map(safeWindowURL), vortexLog: [...observations] });
}

async function installExtensions(userData, gamePath) {
  // Vortex v2.12.0 reads extended applications from userData/plugins.
  const connector = path.join(userData, "plugins", "playersync-vortex-profiles");
  const fixture = path.join(userData, "plugins", fixtureID);
  await fs.mkdir(connector, { recursive: true });
  await fs.mkdir(fixture, { recursive: true });
  for (const file of ["index.js", "info.json"]) await fs.copyFile(path.join(extensionPath, file), path.join(connector, file));
  await fs.mkdir(path.join(gamePath, "BepInEx", "plugins"), { recursive: true });
  // A header-only fixture follows Vortex's E2E format and contains no code.
  const marker = Buffer.alloc(512);
  marker.write("MZ", 0, "ascii");
  marker.writeUInt32LE(64, 60);
  marker.writeUInt32LE(0x4550, 64);
  marker.writeUInt16LE(0x8664, 68);
  await fs.writeFile(path.join(gamePath, fixtureExecutable), marker, { flag: "wx" });
  await fs.writeFile(path.join(fixture, "info.json"), JSON.stringify({
    name: fixtureName, author: "Player Sync CI", version: "1.0.0", description: "Disposable manager integration fixture",
  }), { flag: "wx" });
  await fs.writeFile(path.join(fixture, "logo.png"), Buffer.from(
    "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+j9n0AAAAASUVORK5CYII=", "base64",
  ), { flag: "wx" });
  await fs.writeFile(path.join(fixture, "index.js"), [
    "exports.default = context => {",
    "  context.registerGame({",
    "    id: " + JSON.stringify(fixtureID) + ",",
    "    name: " + JSON.stringify(fixtureName) + ",",
    "    executable: () => 'Planet Crafter.exe',",
    "    queryPath: () => process.env.PLAYER_SYNC_VORTEX_FIXTURE,",
    "    requiredFiles: ['Planet Crafter.exe'],",
    "    queryModPath: () => 'BepInEx/plugins',",
    "    mergeMods: true, logo: 'logo.png',",
    "  });",
    "  return true;",
    "};",
  ].join("\n"), { flag: "wx" });
  return JSON.parse(await fs.readFile(path.join(connector, "info.json"), "utf8")).version;
}

async function activateFixture(app, page, gamePath) {
  // Follow the pinned Vortex E2E game-management flow. Only the single native
  // directory chooser is stubbed. Any other prompt remains for the operator.
  const timeout = 15_000;
  await page.getByText("Games", { exact: true }).first().click({ timeout });
  await page.getByRole("textbox", { name: /search games/i }).first().fill(fixtureName, { timeout });
  const section = page.locator("section").filter({ has: page.getByText("All supported games", { exact: true }) });
  const tile = section.getByTestId("game-tile").and(page.getByAltText(fixtureName, { exact: true })).first().locator("..");
  await tile.hover({ timeout });
  await tile.getByRole("button", { name: "Manual add", exact: true }).click({ timeout });
  const locate = page.getByRole("dialog").filter({ hasText: "Game not discovered" }).last();
  await locate.waitFor({ state: "visible", timeout });
  await app.evaluate(({ dialog }, location) => {
    const original = dialog.showOpenDialog;
    dialog.showOpenDialog = () => {
      dialog.showOpenDialog = original;
      return Promise.resolve({ canceled: false, filePaths: [location] });
    };
  }, gamePath);
  await locate.getByRole("button", { name: "Continue", exact: true }).click({ timeout });
  const added = page.locator("section").filter({ has: page.getByText("Added games", { exact: true }) });
  const managed = added.getByTestId("game-tile").and(page.getByAltText(fixtureName, { exact: true })).first().locator("..");
  await managed.hover({ timeout });
  await managed.getByRole("button", { name: "Open", exact: true }).click({ timeout });
}

function activeFixture(snapshot, gamePath) {
  const game = snapshot?.games?.find(entry => entry.game_id === fixtureID && pathKey(entry.path) === pathKey(gamePath));
  if (game?.active_id && nonce.test(game.host_scope)
      && game.profiles?.some(profile => profile.id === game.active_id)) return game;
  return undefined;
}

async function run() {
  if (process.platform !== "win32" || process.env.GITHUB_ACTIONS !== "true"
      || process.env.RUNNER_ENVIRONMENT !== "github-hosted") {
    throw new Error("Use tests/windows_vortex_manager.ps1 on a hosted Windows runner");
  }
  const { _electron: electron } = require(playwrightPath);
  const appData = path.join(runRoot, "vortex-appdata");
  // Vortex writes startup.json under appData/Vortex even with --user-data.
  const userData = path.join(appData, "Vortex");
  const localAppData = path.join(runRoot, "vortex-localappdata");
  const gamePath = path.join(runRoot, "synthetic-game");
  const output = path.join(appData, "PlanetCrafterPlayerSync");
  const snapshot = path.join(output, "vortex-profiles.json");
  const connectorVersion = await installExtensions(userData, gamePath);
  await fs.mkdir(path.join(appData, "@vortex", "main"), { recursive: true });
  await fs.mkdir(localAppData, { recursive: true });
  const env = {
    ...process.env, APPDATA: appData, LOCALAPPDATA: localAppData, ELECTRON_APPDATA: appData, ELECTRON_USERDATA: userData,
    VORTEX_E2E: "1", VORTEX_E2E_HEADLESS: "1", VORTEX_ENABLE_LOGGING: "1", PLAYER_SYNC_VORTEX_FIXTURE: gamePath,
  };
  const started = Date.now();
  let app, page;
  let stage = "starting the unpacked Vortex application";
  const watchdog = setTimeout(async () => {
    console.error("Vortex stalled while " + stage);
    console.error(await startupEvidence(app, userData).catch(() => "No startup evidence available"));
    process.exit(1);
  }, 190_000);
  watchdog.unref();
  try {
    app = await electron.launch({
      executablePath: vortexExe, cwd: path.dirname(vortexExe), env,
      args: ["--disable-gpu"], timeout: 45_000,
    });
    const actual = await app.evaluate(({ app, dialog }) => {
      const fs = process.getBuiltinModule("fs");
      for (const name of ["showMessageBox", "showMessageBoxSync", "showErrorBox"]) {
        const original = dialog[name];
        dialog[name] = function (...args) {
          const opts = args.find(value => value?.message);
          const label = opts?.message || (name === "showErrorBox" ? args[0] : "dialog");
          fs.appendFileSync(process.getBuiltinModule("path").join(app.getPath("userData"), "fixture-dialog.log"),
            String(label).split("\n")[0].slice(0, 140) + "\n");
          return original.apply(this, args);
        };
      }
      app.setAsDefaultProtocolClient = () => false;
      return { version: app.getVersion(), userData: app.getPath("userData"), appData: app.getPath("appData") };
    });
    if (actual.version !== version || pathKey(actual.userData) !== pathKey(userData) || pathKey(actual.appData) !== pathKey(appData)) {
      throw new Error("Vortex version or private Electron data directories did not match");
    }
    console.log("Verified the real Vortex " + version + " process and isolated Electron data paths.");
    stage = "observing the real Vortex connector";
    await poll("extension snapshot from Vortex", 45_000, async () => {
      if (app.process().exitCode !== null) throw new Error("Vortex exited before the connector published a snapshot");
      const value = await readFresh(snapshot, started);
      return Array.isArray(value?.games) ? value : undefined;
    });
    console.log("Verified extension " + connectorVersion + " published a fresh snapshot in real Vortex.");
    stage = "locating the main Vortex renderer after connector startup";
    page = await poll("Vortex renderer window", 25_000, () => {
      if (app.process().exitCode !== null) throw new Error("Vortex exited after the connector started");
      return app.windows().find(window => safeWindowURL(window.url()) === "file:index.html");
    });

    stage = "activating a synthetic Vortex game through the Games page";
    await activateFixture(app, page, gamePath);
    const active = await poll("verified active fixture profile and Host scope", 30_000, async () => {
      return activeFixture(await readFresh(snapshot, started), gamePath);
    });
    if (!active.instance || !path.isAbsolute(active.staging_path) || !pathKey(active.staging_path).startsWith(pathKey(runRoot) + path.sep)) {
      throw new Error("the staging directory was not inside the disposable test");
    }
    stage = "requesting deployment from the live Vortex extension";
    const id = randomUUID().replaceAll("-", "");
    const requested = Date.now();
    const pending = path.join(output, "host-ci-" + id + ".part");
    await fs.writeFile(pending, JSON.stringify({
      schema: 1, id, scope: active.host_scope, profile_id: active.active_id,
      game_id: active.game_id, instance: active.instance, expires_ms: requested + 14_000,
    }), { flag: "wx" });
    await fs.rename(pending, path.join(output, "vortex-host-request.json"));
    const response = await poll("scoped Vortex deployment result", 88_000, async () => {
      const result = await readFresh(path.join(output, "vortex-host-result.json"), requested);
      return result?.id === id ? result : undefined;
    });
    if (response.status !== "settled") throw new Error("Vortex reported " + response.status + " for the synthetic profile deployment");
    await poll("matching Vortex deployed profile", 12_000, async () => {
      const deployed = activeFixture(await readFresh(snapshot, requested), gamePath);
      return deployed?.active_id === active.active_id && deployed?.deployed_id === active.active_id ? deployed : undefined;
    });
    console.log(JSON.stringify({ vortex: version, extension: connectorVersion, snapshot_verified: true,
      host_deployment: "settled", deployed_profile_verified: true, fixture: "synthetic game, no game launch" }));
  } catch (error) {
    const sanitize = text => text.replace(/\b(?:https?|file|nxm):\/\/[^\s]+/gi, safeWindowURL);
    const detail = sanitize(String(error.message || error).split(/\r?\n/, 1)[0]).slice(0, 320);
    const headings = page?.isClosed() === false
      ? await page.locator('[role="dialog"], h1, h2').evaluateAll(nodes => nodes
        .filter(node => node.getClientRects().length > 0).slice(0, 8)
        .map(node => (node.innerText || "").trim().split("\n")[0].slice(0, 100))).catch(() => []) : [];
    throw new Error(stage + ": " + detail + ". Visible headings: " + (headings.filter(Boolean).map(sanitize).join(" | ") || "unavailable")
      + ". Startup evidence " + await startupEvidence(app, userData)
      + ". The harness does not accept consent or account prompts.");
  } finally {
    clearTimeout(watchdog);
    if (app) {
      try {
        if (!await Promise.race([app.close().then(() => true), delay(5000, false, { ref: false })])) app.process().kill();
      } catch {
        app.process().kill();
      }
    }
  }
}

// Electron can keep a pipe open after shutdown. Allow pending writes to
// finish, then let the runner clean up only this test's process tree.
run().catch(error => {
  console.error(error.message);
  process.exitCode = 1;
}).finally(() => setTimeout(() => process.exit(process.exitCode || 0), 1000).unref());
