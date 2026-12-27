"use strict";

const find = (id) => document.getElementById(id);
const labels = {
  overview: "Overview", mods: "Mod library", profiles: "ModPack Profiles", bindings: "Key bindings", session: "Session compatibility", logs: "Activity",
  friends: "Steam Friends", support: "AI Support", reports: "Reports", repairs: "Repairs", settings: "Settings",
};
const managers = {
  unknown: { name: "Read-only monitoring", hint: "Select a mod manager for manager-specific ZIPs. Eligible Player Sync installs can still use ModConfMenu." },
  vortex: { name: "Vortex", format: "vortex", hint: "Install, enable, and deploy repair packages in Vortex." },
  r2modman: { name: "r2modman", format: "thunderstore", hint: "Install repair packages in the r2modman profile you launch." },
  thunderstore: { name: "Thunderstore Mod Manager", format: "thunderstore", hint: "Install repair packages in the Thunderstore profile you launch." },
  modconfmenu: { name: "ModConfMenu only", hint: "Import Player Sync with ModConfMenu in the game. Choose this for a profile with no external mod manager." },
  manual: { name: "Manual BepInEx", hint: "Legacy DLL repair controls are available when the installation supports them." },
};
const installStatuses = {
  available: "Available", installed: "Installed · hash matches",
  updated: "Installed DLL differs", revoked: "Retired", blocked: "Blocked",
};
const lists = new Map();
const editor = find("editor");
const editorBody = find("editor-body");
const settings = find("settings-form");
const setupDialog = find("setup-dialog");
const setupProfile = find("setup-profile");
const setupButtons = ["setup-overview", "setup-repairs", "setup-settings"].map(find);
const modpackCodeLimit = 48 * 1024;
const modpackButtons = document.querySelectorAll("button[data-modpack]");
let setup;
let setupChecked = false;
let setupBusy = false;
let setupFocus;
let state;
let currentView;
let reading = false;
let operating = false;
let settingsChanged = false;
let previousFocus;
let noticeTimer;
let editorCheck;
let editorStaleMessage;
let desktopUpdateBusy = false;

function create(tag, className, content) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (content !== undefined) node.textContent = String(content);
  return node;
}

function button(label, onClick, className) {
  const node = create("button", className, label);
  node.type = "button";
  if (onClick) node.addEventListener("click", onClick);
  return node;
}

function empty(title, detail) {
  const node = create("div", "empty");
  node.append(create("strong", "", title), create("p", "", detail));
  return node;
}

function row(content, ...actions) {
  const node = create("article", "row");
  content.classList.add("row-body");
  node.append(content);
  if (actions.length) {
    const controls = create("div", "row-actions");
    controls.append(...actions);
    node.append(controls);
  }
  return node;
}

function renderList(id, records, makeRow, noRows, extra = null) {
  const key = JSON.stringify([records, extra, noRows]);
  if (key === lists.get(id)) return;
  lists.set(id, key);
  const rendered = records.map(makeRow);
  if (!rendered.length) rendered.push(empty(...noRows));
  find(id).replaceChildren(...rendered);
}

function showNotice(message) {
  clearTimeout(noticeTimer);
  const notice = find("notice");
  notice.textContent = message;
  notice.hidden = !message;
  if (message) noticeTimer = setTimeout(() => { notice.hidden = true; }, 12000);
}

async function refresh() {
  if (reading || operating) return;
  reading = true;
  const problem = find("problem");
  try {
    const response = await fetch("/api/state", { cache: "no-store" });
    if (!response.ok) throw new Error("Could not read the local app's status.");
    state = await response.json();
    if (!state.csrf) throw new Error("The local app returned an incomplete status.");
    problem.textContent = state.problem || "";
    problem.hidden = !state.problem;
    render();
    if (!setupChecked) {
      setupChecked = true;
      void detectFullAuto();
    }
  } catch (error) {
    problem.textContent = error.message || "Cannot reach the local app.";
    problem.hidden = false;
    find("monitor-status").textContent = "Cannot reach local app";
    find("monitor-dot").className = "dot offline";
  } finally {
    reading = false;
  }
}

async function mutate(path, body) {
  if (!state?.csrf) throw new Error("The local app is still connecting. Try again in a moment.");
  const response = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json", "X-CSRF-Token": state.csrf },
    body: JSON.stringify(body),
  });
  const result = await response.json().catch(() => null);
  if (!response.ok || result?.ok === false || result?.error) {
    throw new Error(result?.error || `The request failed (HTTP ${response.status}).`);
  }
  return result || {};
}

function githubLink(original, label) {
  if (!original) return null;
  try {
    const repo = /^[a-zA-Z0-9-]+\/[a-zA-Z0-9_.-]+$/.test(original);
    const url = new URL(repo ? "https://github.com/" + original : original);
    if (url.origin !== "https://github.com" || url.username || url.password) return null;
    const rendered = create("a", "", label || url.pathname.slice(1));
    rendered.href = url.href;
    rendered.target = "_blank";
    rendered.rel = "noopener noreferrer";
    return rendered;
  } catch {
    return null;
  }
}

function managerFor(kind) {
  return Object.hasOwn(managers, kind) ? managers[kind] : managers.unknown;
}

function canWriteLegacy() {
  return state.manager === "manual" && state.legacy_writes === true;
}

function listingLink(addon, manager) {
  if (!addon.verified || addon.status !== "active" || !manager.format) return null;
  const nexus = manager.format === "vortex";
  try {
    const address = new URL(nexus ? addon.vortex_listing : addon.thunderstore_listing);
    const validNexus = ["https://nexusmods.com", "https://www.nexusmods.com"].includes(address.origin) &&
      /^\/planetcrafter\/mods\/[1-9][0-9]*\/?$/.test(address.pathname);
    const validThunderstore = address.origin === "https://thunderstore.io" &&
      /^\/c\/the-planet-crafter\/p\/[a-zA-Z0-9_-]+\/[a-zA-Z0-9_-]+\/?$/.test(address.pathname);
    if (address.username || address.password || !(nexus ? validNexus : validThunderstore)) return null;
    const link = create("a", "button", nexus ? "Open Nexus Mods listing ↗" : "Open Thunderstore listing ↗");
    link.href = address.origin + address.pathname;
    link.target = "_blank";
    link.rel = "noopener noreferrer";
    return link;
  } catch {
    return null;
  }
}

function basename(path) {
  return (path || "").split(/[\\/]/).filter(Boolean).at(-1) || "";
}

function changeView() {
  const target = window.location.hash.slice(1);
  const next = Object.hasOwn(labels, target) ? target : "overview";
  for (const key of Object.keys(labels)) find(`view-${key}`).hidden = next !== key;
  for (const link of document.querySelectorAll("[data-view]")) {
    if (link.dataset.view === next) link.setAttribute("aria-current", "page");
    else link.removeAttribute("aria-current");
  }
  find("page-title").textContent = labels[next];
  document.title = `${labels[next]} · PlanetCrafter Player Sync`;
  if (currentView && currentView !== next) {
    window.scrollTo(0, 0);
    find("content").focus({ preventScroll: true });
  }
  currentView = next;
  if (state) render();
}

function levelOf(event) {
  const level = (event.level || "log").toLowerCase();
  if (level === "fatal" || level === "error") return "error";
  if (level === "warn" || level === "warning") return "warning";
  return level;
}

function logRow(event) {
  const content = create("div");
  const meta = create("p", "row-meta", event.source || "Unknown source");
  const timestamp = new Date(event.time);
  if (event.time && Number.isFinite(timestamp.getTime())) {
    const time = create("time", "", timestamp.toLocaleTimeString());
    time.dateTime = timestamp.toISOString();
    meta.append(" · ", time);
  }
  content.append(create("p", "log-message", event.message || ""), meta);
  const node = row(content);
  node.classList.add("log-line");
  node.prepend(create("span", `badge ${levelOf(event)}`, event.level || "Log"));
  return node;
}

const bindingStatuses = {
  unique: { name: "No overlap", style: "" },
  shared: { name: "Shared", style: "shared" },
  protected: { name: "Protected", style: "online" },
  conflict: { name: "Conflict", style: "error" },
  advisory: { name: "Unresolved", style: "warning" },
  disabled: { name: "Disabled", style: "" },
  unbound: { name: "Unbound", style: "" },
};
const bindingDevices = { keyboard: "Keyboard", mouse: "Mouse", gamepad: "Gamepad" };

function bindingStatus(row) {
  return Object.hasOwn(bindingStatuses, row.status) ? row.status : "advisory";
}

function bindingDevice(row) {
  const raw = String(row.device || "").trim().toLowerCase();
  if (Object.hasOwn(bindingDevices, raw)) return raw;
  if (raw === "controller" || raw === "joystick") return "gamepad";
  return "other";
}

function needsBindingReview(row) {
  const status = bindingStatus(row);
  return status === "conflict" || status === "advisory";
}

function bindingRow(row) {
  const kind = bindingStatus(row);
  const status = bindingStatuses[kind];
  const device = bindingDevice(row);
  const tr = create("tr");
  const label = create("th");
  label.scope = "row";
  label.append(create("strong", "", row.action || "Unlabelled action"));
  const source = [row.mod, row.section, row.context].filter(Boolean);
  if (source.length) label.append(create("p", "row-meta", [...new Set(source)].join(" · ")));
  if (row.editable) label.append(create("p", "row-meta", "Editable in ModConfMenu"));
  const keys = create("td");
  keys.append(create("span", "binding-device", bindingDevices[device] || row.device || "Unknown device"));
  if (row.chord) keys.append(create("kbd", "binding-chord", row.chord));
  else keys.append(create("span", "row-meta", "No binding reported"));
  const review = create("td");
  review.append(create("span", `badge ${status.style}`, status.name));
  if (row.reason) review.append(create("p", "row-meta", row.reason));
  tr.append(label, keys, review);
  return tr;
}

function setText(id, value) {
  const node = find(id);
  if (node.textContent !== value) node.textContent = value;
}

function renderBindingTime(generated) {
  const timestamp = new Date(Number(generated) * 1000);
  const key = generated ? timestamp.valueOf() : 0;
  if (key === lists.get("binding-time")) return;
  lists.set("binding-time", key);
  const target = find("binding-time");
  if (!key || !Number.isFinite(key)) {
    target.textContent = "No snapshot yet";
    return;
  }
  const date = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "medium" }).format(timestamp);
  const time = create("time", "", date);
  time.dateTime = timestamp.toISOString();
  target.replaceChildren("Last snapshot ", time);
}

function renderBindings() {
  const snapshot = state.bindings || {};
  const hasProfile = Boolean(state.root) && snapshot.status !== "unselected";
  const entries = hasProfile && Array.isArray(snapshot.rows) ? snapshot.rows : [];
  const device = find("binding-device").value;
  const status = find("binding-status").value;
  const query = find("binding-filter").value.trim().toLowerCase();
  const filtered = entries.filter((entry) => {
    if (device && device !== bindingDevice(entry)) return false;
    if (status && (status === "review" ? !needsBindingReview(entry) : status !== bindingStatus(entry))) return false;
    const terms = [entry.action, entry.mod, entry.section, entry.chord, entry.device, entry.context, entry.reason,
      bindingStatuses[bindingStatus(entry)].name];
    return !query || terms.join(" ").toLowerCase().includes(query);
  });

  const staleFlag = Boolean(snapshot.stale) || snapshot.status === "stale";
  const stale = hasProfile && staleFlag && (Boolean(snapshot.generated) || entries.length > 0);
  const fresh = snapshot.status === "ready" && !staleFlag;
  const invalid = snapshot.status === "invalid";
  const freshness = find("binding-freshness");
  const freshnessText = !hasProfile ? "No profile selected" : stale ? "Last known snapshot" :
    fresh ? "Current snapshot" : invalid ? "Snapshot unavailable" : "Waiting for game";
  setText("binding-freshness", freshnessText);
  freshness.className = `badge ${fresh ? "online" : stale || invalid ? "warning" : ""}`;
  renderBindingTime(hasProfile ? snapshot.generated : 0);

  const problem = (hasProfile && snapshot.problem) || (stale
    ? "Showing the last known bindings. Start the modded game to refresh the snapshot."
    : "");
  setText("binding-problem", problem);
  find("binding-problem").hidden = !problem;
  find("binding-problem").className = invalid && !entries.length ? "notice error" : "notice";

  const reviewCount = filtered.filter(needsBindingReview).length;
  const count = entries.length
    ? `${filtered.length} of ${entries.length} shown · ${reviewCount} ${reviewCount === 1 ? "needs" : "need"} review`
    : "";
  setText("binding-count", count);
  const key = JSON.stringify(filtered);
  if (key !== lists.get("binding-rows")) {
    find("binding-rows").replaceChildren(...filtered.map(bindingRow));
    lists.set("binding-rows", key);
  }
  find("binding-table").hidden = !filtered.length;
  find("binding-empty").hidden = Boolean(filtered.length);

  const link = find("binding-empty-link");
  link.hidden = Boolean(entries.length) || fresh;
  link.href = hasProfile ? "#repairs" : "#settings";
  if (!entries.length && !fresh) setText("binding-empty-link", hasProfile ? "Open repair packages →" : "Open Profile settings →");
  if (entries.length) {
    setText("binding-empty-title", "No bindings match these filters");
    setText("binding-empty-message", "Clear the search or choose a different device or status.");
  } else if (!hasProfile) {
    setText("binding-empty-title", "Choose a game profile");
    setText("binding-empty-message", "Select its BepInEx folder in Profile settings.");
  } else if (fresh) {
    setText("binding-empty-title", "No supported bindings reported");
    setText("binding-empty-message", "Check ModConfMenu in the current game session for individual mod controls.");
  } else {
    setText("binding-empty-title", invalid ? "Cannot read the game’s bindings" : "No game snapshot yet");
    setText("binding-empty-message", "Install the Player Sync mod version 0.3.1 or newer, then launch the selected profile modded.");
  }
}

function modRow(mod) {
  const content = create("div");
  const name = mod.name || basename(mod.path);
  const upstream = githubLink(mod.upstream);
  const meta = create("p", "row-meta");
  meta.append(upstream || document.createTextNode("No GitHub repository linked"));
  if (mod.source) meta.append(` · Log source ${mod.source}`);
  content.append(create("h3", "", name), create("p", "row-meta monospace", mod.path), meta);
  const edit = button("Edit mapping", () => editMod(mod));
  edit.setAttribute("aria-label", `Edit mapping for ${name}`);
  return row(content, edit);
}

function draftRow(draft) {
  const content = create("div");
  const kind = draft.kind === "repair" ? "Repair request" : "Bug report";
  const summary = (draft.summary || "").trim();
  content.append(create("h3", "", summary ? excerpt(summary, 120) : kind));
  const attachments = [kind];
  if (draft.log) attachments.push("Log excerpt");
  if (draft.screenshot) attachments.push("Screenshot");
  content.append(create("p", "row-meta", attachments.join(" · ")));
  return row(content, button("Review draft", () => editReport(draft)));
}

function excerpt(value, limit) {
  return value.length <= limit ? value : value.slice(0, limit - 1) + "…";
}

function repairRow(repair) {
  const content = create("div");
  const badges = { active: "Active", revoked: "Retired", local: "Local repair" };
  const status = [badges[repair.status] || "Repair"];
  if (repair.status !== "local") status.push(repair.verified ? "Signature verified" : "Signature not verified");
  if (repair.installed) status.push(typeof repair.installed === "string" ? repair.installed : repair.installed.state || "Installed");
  content.append(create("h3", "", [repair.mod, repair.version].filter(Boolean).join(" · ")));
  content.append(create("p", "row-meta", status.join(" · ")));
  if (repair.notes) content.append(create("p", "row-meta", repair.notes));
  if (repair.reason) content.append(create("p", "row-meta", repair.reason));
  const upstream = githubLink(repair.pr, "View upstream pull request ↗");
  if (upstream) {
    const meta = create("p", "row-meta");
    meta.append(upstream);
    content.append(meta);
  }
  const actions = [];
  const closed = state.root && !state.game_open && state.game_state !== "unknown";
  if (canWriteLegacy() && repair.installed) {
    const undo = button("Undo repair", () => editRepair(repair, true));
    undo.disabled = !closed;
    actions.push(undo);
  } else if (canWriteLegacy() && repair.status === "active" && repair.verified) {
    const apply = button("Apply repair", () => editRepair(repair, false), "primary");
    apply.disabled = !closed || !state.connected;
    actions.push(apply);
  }
  return row(content, ...actions);
}

function addonRow(addon) {
  const content = create("div");
  const title = create("h3", "", [addon.name || addon.plugin, addon.version].filter(Boolean).join(" · "));
  const status = addon.status === "revoked" ? "Retired" : installStatuses[addon.install_state] || "In the registry";
  const f7Status = f7RowStatus(addon);
  const meta = create("p", "row-meta", [status, f7Status, addon.target && `Target ${addon.target}`].filter(Boolean).join(" · "));
  content.append(title, meta);
  if (addon.reason) content.append(create("p", "row-meta", addon.reason));
  const action = button("Package details", () => editAddon(addon));
  action.setAttribute("aria-label", `Package details for ${addon.name || addon.plugin}`);
  return row(content, action);
}

function f7RowStatus(addon) {
  if (addon.f7_pending) return "ModConfMenu restart queued";
  if (addon.f7_disabled) return "Disabled in ModConfMenu";
  if (addon.f7_loaded) return "Load seen in log";
  return "";
}

function localF7Row(addon) {
  const content = create("div");
  content.append(create("h3", "", addon.name));
  content.append(create("p", "row-meta", f7RowStatus(addon) || "Local installation"));
  return row(content, button("ModConfMenu details", () => editAddon(addon)));
}

const sessionPlugins = {
  "local.planetcrafter.playersync": { name: "PlanetCrafter Player Sync", registryID: "player-sync" },
  "local.planetcrafter.rovergears": { name: "Rover Gears" },
  "com.frozenshtoldts.inventorystacking": { name: "Inventory Stacking" },
  "deadinternet.planetcrafter.equipmentextend": { name: "Equipment Extend" },
};

const sessionIssues = {
  missing: ["Required mod missing", "Install and enable the build requested by the host in your active profile."],
  version: ["Version differs", "Compare installed and required versions with the host, then update the active profile."],
  hash: ["Build differs", "Replace the DLL through your mod manager with the matching build. Two releases can report the same version."],
  settings: ["Gameplay settings differ", "Compare this mod’s gameplay settings with the host in ModConfMenu."],
  "host-only": ["Host-only mod", "Disable this mod in your guest profile."],
  prohibited: ["Mod prohibited", "Disable this mod in your guest profile."],
  extra: ["Extra mod", "Disable this mod or ask the host to allow it."],
  "no-handshake": ["Compatibility data missing", "Install the compatible Player Sync add-on and turn on Share mod inventory when joining under Session compatibility in ModConfMenu."],
  inventory: ["Mod inventory unavailable", "Ask the host to check the Session compatibility status in ModConfMenu. Check your own status and retry when both are ready."],
  invalid: ["Compatibility data rejected", "Confirm that both players are using compatible Player Sync builds, then retry the join."],
};

function matchingSessionAddon(issue, plugin) {
  if (issue.kind !== "hash" || !plugin?.registryID || !/^[0-9a-f]{64}$/.test(issue.expected)) return null;
  return (state.addons || []).find((addon) =>
    addon.id === plugin.registryID && addon.status === "active" && addon.verified === true &&
    addon.plugin_sha256 === issue.expected
  );
}

function sessionIssueRow(issue) {
  const plugin = Object.hasOwn(sessionPlugins, issue.id) ? sessionPlugins[issue.id] : null;
  const [label, guidance] = Object.hasOwn(sessionIssues, issue.kind)
    ? sessionIssues[issue.kind]
    : ["Compatibility issue", "Check the host’s requirements in ModConfMenu."];
  const body = create("div");
  body.append(create("h3", "", plugin?.name || issue.id || label));
  if (issue.id) body.append(create("p", "row-meta", label));
  if (issue.kind !== "settings" && (issue.expected || issue.actual)) {
    const values = [issue.expected && `Host ${issue.expected}`, issue.actual && `Guest ${issue.actual}`].filter(Boolean);
    body.append(create("p", "row-meta", values.join(" · ")));
  }
  const hasSettingsSuggestion = issue.kind === "settings" && /^(R1|I1):/.test(issue.expected);
  body.append(create("p", "row-meta", hasSettingsSuggestion
    ? "In ModConfMenu → PlanetCrafter Player Sync → Session compatibility, open Review settings to compare the suggested values. Leave the session before applying settings."
    : guidance));
  const addon = matchingSessionAddon(issue, plugin);
  const node = addon ? row(body, button("Review matching package", () => editAddon(addon))) : row(body);
  node.classList.add("session-issue");
  return node;
}

function renderSessionCompatibility() {
  const result = state.session_compatibility || {};
  const hasIssues = result.status === "mismatch";
  const messages = {
    missing: ["No recent report", "Start the selected profile modded and try joining the host. Compatibility issues from managed sessions appear here."],
    stale: ["Check expired", "This check has expired or belongs to a previous game session. Try joining again for a current check."],
    invalid: ["Unable to read the check", "Use Session compatibility in ModConfMenu to check the current game’s status."],
    unselected: ["No profile selected", "Choose the BepInEx installation you use for multiplayer in Profile settings."],
  };
  const notification = Object.hasOwn(messages, result.status) ? messages[result.status] : messages.missing;
  const status = find("session-status");
  const issueStatus = result.live ? "Mods changed while connected" : "Join rejected";
  setText("session-status", hasIssues ? issueStatus : notification[0]);
  status.className = hasIssues ? "badge warning" : "badge";
  setText("session-time", hasIssues ? new Date(result.updated * 1000).toLocaleString() : "");
  find("session-time").hidden = !hasIssues;
  find("session-select-profile").hidden = Boolean(state.root);
  find("session-truncated").hidden = !hasIssues || !result.truncated;
  find("session-next").hidden = !hasIssues;
  setText("session-manager", state.manager === "unknown"
    ? "Use the mod manager that owns your current profile to make changes."
    : managerFor(state.manager).hint);
  const packageStates = (state.addons || []).map((addon) =>
    [addon.id, addon.status, addon.verified, addon.plugin_sha256, addon.install_state]);
  renderList("session-issues", hasIssues ? result.issues || [] : [], sessionIssueRow, notification, packageStates);
}

function renderDesktopUpdate() {
  const update = state.desktop_update || {};
  find("desktop-update-version").textContent = update.current ? "Version " + update.current : "";
  let message = update.message || "";
  if (!update.supported) {
    message = "To enable automatic updates, quit Player Sync from the tray. On Windows, open player-sync.exe. On Linux, run player-sync.";
  }
  if (update.available && ["staged", "downloading", "rolled-back"].includes(update.status)) {
    message = "Version " + update.available + " · " + message;
  }
  if (update.status === "staged" && state.game_open === false) {
    message = "Version " + update.available + " is ready. Choose Quit in the tray and reopen Player Sync.";
  }
  const status = find("desktop-update-status");
  if (status.textContent !== message) status.textContent = message;
  find("desktop-update-controls").hidden = !update.supported;
  const checking = ["checking", "downloading", "staged"].includes(update.status);
  find("desktop-update-check").disabled = desktopUpdateBusy || !update.enabled || checking;
  const toggle = find("desktop-update-toggle");
  toggle.textContent = update.enabled ? "Pause automatic updates" : "Resume automatic updates";
  toggle.disabled = desktopUpdateBusy;
}

async function changeDesktopUpdate(action) {
  if (desktopUpdateBusy || !state?.desktop_update?.supported) return;
  desktopUpdateBusy = true;
  renderDesktopUpdate();
  try {
    await mutate("/api/desktop-update", {action});
  } catch (error) {
    showNotice(error.message || "Could not change the desktop update setting.");
  } finally {
    desktopUpdateBusy = false;
    renderDesktopUpdate();
    await refresh();
  }
}

find("desktop-update-check").addEventListener("click", () => changeDesktopUpdate("check"));
find("desktop-update-toggle").addEventListener("click", () => {
  void changeDesktopUpdate(state?.desktop_update?.enabled ? "pause" : "resume");
});

function render() {
  const mods = state.mods || [];
  const events = [...(state.events || [])].reverse();
  const drafts = state.drafts || [];
  const repairs = state.repairs || [];
  const addons = visibleAddons();
  checkEditor();
  window.steamFriends?.update();
  if (currentView === "profiles" || currentView === "overview") {
    window.modpackProfiles?.render();
    window.syncLauncher?.render();
  }
  for (const control of modpackButtons) control.disabled = !state.root;
  if (setupDialog.open) updateSetupAction();
  const connected = Boolean(state.connected);
  find("connection").className = `badge connection ${connected ? "online" : "offline"}`;
  find("connection").lastElementChild.textContent = connected ? "Service connected" : "Service offline";
  find("monitor-status").textContent = state.root ? "Log monitor running" : "Waiting for a game profile";
  find("monitor-dot").className = state.root ? "dot online" : "dot";
  find("game-status").textContent = !state.root ? "No profile selected" : state.game_open ? "Game running" :
    state.game_state === "unknown" ? "Game status unknown" : "Game closed";

  if (!settingsChanged) {
    settings.elements.root.value = state.root || "";
    settings.elements.manager.value = Object.hasOwn(managers, state.manager) ? state.manager : "unknown";
    find("profile-manager-hint").textContent = managerFor(state.manager).hint;
    settings.elements.server.value = state.server || "";
    settings.elements.public_key.value = state.public_key || "";
  }
  const roots = state.roots || [];
  const rootsKey = JSON.stringify(roots);
  if (rootsKey !== lists.get("profile-roots")) {
    const suggested = roots.map((root) => {
      const option = create("option");
      option.value = root;
      return option;
    });
    find("profile-roots").replaceChildren(...suggested);
    lists.set("profile-roots", rootsKey);
  }

  if (currentView === "overview") {
    renderDesktopUpdate();
    window.sessionOnboarding?.render();
    setText("overview-check", state.session_compatibility?.status === "mismatch"
      ? "Review session differences" : "Session compatibility");
    find("mods-count").textContent = mods.length;
    find("errors-count").textContent = events.filter((event) => levelOf(event) === "error").length;
    find("drafts-count").textContent = drafts.length;
    find("repairs-count").textContent = addons.filter((addon) => addon.status === "active").length;
    renderList("overview-events", events.slice(0, 4), logRow, ["No log activity yet", "Launch The Planet Crafter with BepInEx to see mod activity here."]);
    renderList("overview-drafts", drafts.slice(0, 3), draftRow, ["No drafts to review", "Use ModConfMenu → Player Sync during play to prepare a report, then return here to review it."]);
  } else if (currentView === "mods") {
    const query = find("mod-filter").value.trim().toLowerCase();
    const filtered = mods.filter((mod) => `${mod.name || ""} ${mod.path || ""} ${mod.source || ""}`.toLowerCase().includes(query));
    renderList("mod-list", filtered, modRow, [query ? "No matching mods" : "No mods detected", state.root ? "Check that the active profile contains a BepInEx plugins folder." : "Connect your profile in Settings to load its mod library."]);
  } else if (currentView === "bindings") {
    renderBindings();
  } else if (currentView === "session") {
    renderSessionCompatibility();
  } else if (currentView === "logs") {
    const level = find("log-level").value;
    const query = find("log-filter").value.trim().toLowerCase();
    const filtered = events.filter((event) =>
      (!level || levelOf(event) === level) && `${event.source || ""} ${event.message || ""}`.toLowerCase().includes(query));
    renderList("log-list", filtered, logRow, ["No matching log activity", "Change filters or launch the game with the selected profile."]);
    const counters = (state.stats || []).map((stat) => {
      const entry = create("div");
      entry.append(create("dt", "", stat.name), create("dd", "", stat.count));
      return entry;
    });
    find("stats-list").replaceChildren(...counters);
  } else if (currentView === "reports") {
    renderList("draft-list", drafts, draftRow, ["No local drafts", "Select New report or use ModConfMenu → Player Sync inside the game."]);
    find("new-report").disabled = false;
  } else if (currentView === "repairs") {
    const manager = managerFor(state.manager);
    find("repair-manager").textContent = manager.name;
    find("repair-manager-hint").textContent = manager.hint;
    find("manager-problem").textContent = state.manager_problem || "";
    find("manager-problem").hidden = state.manager !== "manual" || !state.manager_problem;
    find("registry-problem").textContent = state.addons_problem || "";
    find("registry-problem").hidden = !state.addons_problem;
    const catalogue = find("public-catalogue");
    catalogue.hidden = true;
    try {
      const address = new URL(state.server);
      if (!address.username && !address.password && (address.protocol === "https:" || address.origin.startsWith("http://127.0.0.1:"))) {
        catalogue.href = address.origin + "/";
        catalogue.hidden = false;
      }
    } catch {
      // Settings will show any error returned by the desktop app.
    }
    const detail = connected ? "Packages for this profile appear as they are published." : "Connect to your coordination service in Settings to check for packages.";
    renderList("addon-list", addons, addonRow, ["No packages in this feed", detail]);
    const localF7 = state.root && state.f7 &&
      (state.f7.f7_release || (state.f7.f7_ownership && state.f7.f7_ownership !== "absent")) &&
      !addons.some(isPlayerSync);
    find("f7-local").hidden = !localF7;
    if (localF7) {
      const local = { ...state.f7, id: "player-sync", name: "PlanetCrafter Player Sync", status: "local", f7_export: false };
      renderList("f7-local", [local], localF7Row, ["No Player Sync installation detected"]);
    }
    const legacy = canWriteLegacy() ? repairs : repairs.filter((repair) => repair.installed);
    find("legacy-repairs").hidden = !legacy.length;
    find("legacy-note").textContent = canWriteLegacy()
      ? "Close the game before applying or undoing an older DLL repair."
      : "Older repairs are shown for reference. Use the mod manager to reinstall the original mod and redeploy its files before switching to a repair package.";
    renderList("repair-list", legacy, repairRow, ["No legacy repairs", "Current packages appear in the registry."], [connected, state.game_open, state.root, canWriteLegacy()]);
  }
}

function openEditor(title) {
  previousFocus = document.activeElement;
  editorCheck = null;
  editorStaleMessage = "The profile or package status changed. Close and reopen Package details to review the current options.";
  delete editor.dataset.stale;
  find("editor-title").textContent = title;
  editorBody.replaceChildren();
  const form = create("form", "fields");
  editorBody.append(form);
  return form;
}

function addField(form, label, control) {
  const text = create("label", "", label);
  control.id = `editor-${control.name}`;
  text.htmlFor = control.id;
  form.append(text, control);
}

function input(name, value = "", type = "text") {
  const node = create("input");
  node.name = name;
  node.type = type;
  node.value = value;
  node.autocomplete = "off";
  return node;
}

function textarea(name, value, rows, limit) {
  const node = create("textarea");
  node.name = name;
  node.value = value || "";
  node.rows = rows;
  node.maxLength = limit;
  return node;
}

function options(name, values, selected) {
  const select = create("select");
  select.name = name;
  for (const [value, label] of values) {
    const option = create("option", "", label);
    option.value = value;
    select.append(option);
  }
  if (selected) select.value = selected;
  return select;
}

function checkbox(name, text, required = false) {
  const wrapper = create("label", "check");
  const control = input(name, "", "checkbox");
  control.required = required;
  wrapper.append(control, text);
  return wrapper;
}

function finishEditor(form, submitLabel, operation, extra, keepOpen = false) {
  const error = create("p", "field-error operation-error");
  error.hidden = true;
  error.setAttribute("role", "alert");
  const actions = create("div", "actions");
  const submit = button(submitLabel, null, "primary");
  submit.type = "submit";
  if (extra) actions.append(extra);
  actions.append(button("Cancel", () => editor.close()), submit);
  form.append(error, actions);
  form.addEventListener("submit", (event) => {
    event.preventDefault();
    runEditorOperation(form, error, operation, keepOpen);
  });
  editor.showModal();
}

async function runEditorOperation(form, error, operation, keepOpen) {
  if (operating || editor.dataset.stale) return;
  const values = new FormData(form);
  operating = true;
  error.hidden = true;
  const controls = [...form.elements].filter((control) => !control.disabled && (keepOpen || control.tagName === "BUTTON"));
  for (const control of controls) control.disabled = true;
  find("close-editor").disabled = true;
  try {
    const message = await operation(values);
    if (message) showNotice(message);
    if (!keepOpen) editor.close();
  } catch (failure) {
    error.textContent = failure.message;
    error.hidden = false;
  } finally {
    for (const control of controls) control.disabled = false;
    find("close-editor").disabled = false;
    operating = false;
    await refresh();
  }
}

function openModpack(action) {
  if (!state?.root || editor.open || setupDialog.open) return;
  const sharing = action === "generate";
  const root = state.root;
  const manager = state.manager;
  const form = openEditor(sharing ? "Share modpack" : "Review a modpack code");
  editorCheck = () => state.root !== root || state.manager !== manager;
  editorStaleMessage = "The selected profile changed. Close this dialog and open it again to check the new profile.";
  form.append(create("p", "dialog-text", sharing
    ? "The code contains DLL file IDs, known versions, and SHA-256 checksums. Send it to the other player separately from the game invite."
    : "Paste a code or open a ModPack file from another player to compare it with your selected profile."));
  form.append(create("p", "hint", `Selected profile · ${managerFor(manager).name}`));
  const results = create("section", "modpack-results");
  results.setAttribute("aria-label", sharing ? "Generated code" : "Comparison results");
  if (sharing) {
    form.append(checkbox("share", "Generate a code with this profile’s DLL file IDs, versions, and checksums.", true));
  } else {
    appendModpackInput(form, results);
  }
  form.append(results);
  finishEditor(form, sharing ? "Generate code" : "Compare modpacks", async (values) => {
    results.replaceChildren();
    const code = sharing ? undefined : String(values.get("code") || "").trim();
    if (!sharing && !code) throw new Error("Paste a modpack code or open a ModPack file first.");
    if (/^PCSMP[23]\./.test(code) && window.modpackProfiles) {
      editor.close();
      window.modpackProfiles.importCode(code);
      return;
    }
    const result = await mutate("/api/modpack", { action, root, code });
    renderModpackResults(form, results, result, sharing, root);
  }, null, true);
}

function appendModpackInput(form, results, addInputField = addField) {
  const code = textarea("code", "", 4, modpackCodeLimit);
  code.required = true;
  code.spellcheck = false;
  code.autocomplete = "off";
  code.className = "monospace modpack-code";
  addInputField(form, "Modpack code", code);

  const picker = input("pack-file", "", "file");
  picker.accept = ".pcmodpack";
  const error = create("p", "field-error");
  error.setAttribute("role", "alert");
  error.hidden = true;
  let selection = 0;
  addInputField(form, "Open ModPack file (.pcmodpack)", picker);
  form.append(error);
  code.addEventListener("input", () => {
    selection++;
    error.hidden = true;
    results.replaceChildren();
  });
  picker.addEventListener("change", async () => {
    const file = picker.files[0];
    picker.value = "";
    if (!file) return;
    const reading = ++selection;
    code.value = "";
    error.hidden = true;
    results.replaceChildren();
    try {
      if (!/\.pcmodpack$/i.test(file.name) || file.size > modpackCodeLimit + 1) {
        throw new Error("Choose a .pcmodpack file up to 48 KiB plus a line break.");
      }
      const text = (await file.text()).trim();
      if (reading !== selection || !form.isConnected) return;
      if (text.length > modpackCodeLimit || !/^PCSMP[123]\.[A-Za-z0-9_-]+$/.test(text)) {
        throw new Error("The file does not contain a supported ModPack code.");
      }
      code.value = text;
    } catch (failure) {
      if (reading !== selection || !form.isConnected) return;
      error.textContent = failure.message;
      error.hidden = false;
    }
  });
  return code;
}

function appendModpackSave(form, results, actions, root, code) {
  const saved = create("div", "export-path");
  saved.hidden = true;
  const save = button("Save ModPack file", () => {
    void runEditorOperation(form, form.querySelector(".operation-error"), async () => {
      saved.hidden = true;
      saved.replaceChildren();
      const result = await mutate("/api/modpack", { action: "save", root, code });
      if (!result.path) throw new Error("The saved ModPack file path was unavailable.");
      const file = exportPathField("modpack-saved-path", result.path, "ModPack file saved here");
      saved.replaceChildren(file.label, file.field, create("p", "hint", "Send this file or copy the modpack code."));
      saved.hidden = false;
    }, true);
  });
  save.dataset.packageAction = "true";
  actions.append(save);
  results.append(actions, saved);
}

function communitySourceLink(value, label) {
  if (typeof value !== "string" || value.length > 512) return null;
  const allowed = [
    /^https:\/\/www\.nexusmods\.com\/planetcrafter\/mods\/[1-9]\d{0,9}$/,
    /^https:\/\/thunderstore\.io\/c\/the-planet-crafter\/p\/\w{1,64}\/\w{1,80}\/$/,
    /^https:\/\/github\.com\/[a-z0-9][a-z0-9-]{0,38}\/[\w.-]{1,100}(?:\/releases(?:\/tag\/[A-Za-z0-9][\w.+-]{0,95})?)?$/,
  ];
  if (!allowed.some(pattern => pattern.test(value)) || new URL(value).href !== value) return null;
  const link = create("a", "button", label);
  link.href = value;
  link.target = "_blank";
  link.rel = "noopener noreferrer";
  link.title = value;
  return link;
}

function modpackReleaseLink(value, label, asset = false) {
  if (!value) return null;
  try {
    const url = new URL(value);
    const tag = /^\/[\w.-]+\/[\w.-]+\/releases\/tag\/[\w.-]+$/;
    const download = /^\/[\w.-]+\/[\w.-]+\/releases\/download\/[\w.-]+\/[\w.-]+\.zip$/i;
    if (url.origin !== "https://github.com" || url.username || url.password ||
        url.search || url.hash || !(asset ? download : tag).test(url.pathname)) return null;
    const link = create("a", "button", label);
    link.href = url.href;
    link.rel = "noopener noreferrer";
    link.target = "_blank";
    link.dataset.packageAction = "true";
    return link;
  } catch {
    return null;
  }
}

function showMatchingSetup(entry) {
  return setup?.available && entry.id === "playersyncplugin" &&
    (entry.status === "missing" || entry.status === "mismatch") && entry.sha256 === setup.bundle_sha256;
}

function verifiedModpackSource(entry) {
  return entry.source === "github" || entry.source === "manager";
}

function modpackItem(entry, sharing) {
  const statusLabels = {
    installed: "Matches shared build",
    missing: "Missing locally",
    mismatch: "Build differs",
    ambiguous: "Multiple local copies",
  };
  const details = create("details", "modpack-item");
  const summary = create("summary", "", entry.id);
  const unknown = !verifiedModpackSource(entry);
  const badge = create("span", `badge${!sharing && entry.status !== "installed" ? " warning" : ""}`,
    sharing ? "Included" : statusLabels[entry.status] || "Review required");
  summary.append(badge);
  if (unknown) summary.append(create("span", "badge warning", "Needs review"));
  details.append(summary);
  const hashes = create("dl", "manager-steps");
  const fields = [
    [sharing ? "Version" : "Shared version", entry.version || "Unknown"],
    [sharing ? "SHA-256" : "Shared SHA-256", entry.sha256],
  ];
  if (!sharing) fields.push(["Local SHA-256", entry.installed_sha256 ||
    (entry.status === "missing" ? "No matching file ID" : "Unavailable")]);
  for (const [label, value] of fields) {
    hashes.append(create("dt", "", label), create("dd", label.includes("SHA-256") ? "monospace" : "", value));
  }
  details.append(hashes);
  if (unknown) details.append(create("p", "hint", "No verified release source for this DLL. Confirm the build with the other player."));
  if (sharing || entry.status === "installed") return details;

  const links = create("div", "toolbar");
  if (verifiedModpackSource(entry)) {
    const release = modpackReleaseLink(entry.release_url, "Review verified release ↗");
    const archive = modpackReleaseLink(entry.manager_url, "Open verified manager ZIP ↗", true);
    if (release) links.append(release);
    if (archive) links.append(archive);
  }
  if (showMatchingSetup(entry)) {
    const setupLink = button("Open Full-Auto setup", () => {
      editor.close();
      openSetup();
      setupFocus = find(currentView === "overview" ? "overview-compare" : "modpack-review");
    });
    setupLink.dataset.packageAction = "true";
    links.append(setupLink);
  }
  if (links.childElementCount) details.append(links);
  if (entry.status === "ambiguous") {
    details.append(create("p", "hint", "Review the local copies in your mod manager before importing a build."));
  }
  return details;
}

function renderModpackResults(form, results, result, sharing, root) {
  const entries = result.entries || [];
  const warnings = [...(result.warnings || [])];
  const unknown = entries.filter((entry) => !verifiedModpackSource(entry)).length;
  if (unknown > 0) warnings.push(unknown === 1
    ? "One DLL needs review because its release source is unverified."
    : `${unknown} DLLs need review because their release sources are unverified.`);
  const matches = entries.filter((entry) => entry.status === "installed").length;
  const summary = create("strong", "", sharing ? `${entries.length} DLLs in the code` :
    `${matches} of ${entries.length} shared DLLs match this profile`);
  summary.setAttribute("role", "status");
  results.append(summary);
  if (sharing && result.code) {
    const code = textarea("generated-code", result.code, 4, modpackCodeLimit);
    code.className = "monospace modpack-code";
    code.readOnly = true;
    code.spellcheck = false;
    addField(results, "Code to send to the other player", code);
    const copy = button("Copy code", async () => {
      code.select();
      try {
        await navigator.clipboard.writeText(code.value);
        copy.textContent = "Copied";
      } catch {
        copy.textContent = "Code selected";
      }
    });
    copy.dataset.packageAction = "true";
    const actions = create("div", "toolbar");
    actions.append(copy);
    appendModpackSave(form, results, actions, root, result.code);
  }
  if (warnings.length) {
    const list = create("ul", "notice");
    for (const warning of warnings) list.append(create("li", "", warning));
    results.append(list);
  }
  if (!sharing) {
    results.append(create("p", "hint", "Review differences with the other player, then make any agreed changes through your mod manager."));
  }
  if (!entries.length) return;
  const list = create("div", "modpack-list");
  const ordered = sharing ? entries : [...entries].sort((left, right) =>
    Number(left.status === "installed") - Number(right.status === "installed"));
  for (const entry of ordered) list.append(modpackItem(entry, sharing));
  results.append(list);
}

function visibleAddons() {
  const addons = state.addons || [];
  if (!setup?.available) return addons;
  const versionRank = (version) => /^\d{1,4}\.\d{1,4}\.\d{1,4}$/.test(version)
    ? version.split(".").reduce((rank, part) => rank * 10000 + Number(part), 0)
    : Infinity;
  return addons.filter((addon) => !isPlayerSync(addon) || versionRank(addon.version) >= versionRank(setup.version));
}

async function readSetup() {
  const response = await fetch("/api/setup", { cache: "no-store", signal: AbortSignal.timeout(8000) });
  if (!response.ok) throw new Error("Could not check game installations. Try again.");
  return response.json();
}

function candidatesForManager(candidates, manager) {
  return (candidates || []).filter(candidate => {
    if (candidate.manager === manager) return true;
    return candidate.game_folder && candidate.manager === "unknown" &&
      ["vortex", "modconfmenu", "manual"].includes(manager);
  });
}

function attachManagerDiscovery(form, roots, status, afterScan) {
  const { root, manager } = form.elements;
  let sequence = 0;
  let autofilled = "";
  root.addEventListener("input", () => {
    ++sequence;
    autofilled = "";
    status.textContent = "";
  });
  manager.addEventListener("change", async () => {
    const request = ++sequence;
    const selected = manager.value;
    if (!selected || selected === "unknown") {
      status.textContent = "Enter a BepInEx path to use read-only monitoring.";
      return;
    }
    const original = root.value.trim();
    status.textContent = "Searching for game installations…";
    try {
      const found = await readSetup();
      if (request !== sequence || manager.value !== selected || root.value.trim() !== original) return;
      const matches = candidatesForManager(found.candidates, selected);
      roots.replaceChildren(...matches.map(candidate => new Option(candidate.path, candidate.path)));
      const only = matches.length === 1 ? matches[0] : null;
      if (only && (!original || original === autofilled)) {
        root.value = autofilled = only.path;
      }
      status.textContent = only && !only.bepinex ? "Game detected. Install or deploy BepInEx 5, then check again."
        : only ? (root.value === only.path ? "Installation detected." : "A matching installation is available in the folder list.")
        : matches.length ? "Choose a detected folder."
        : "No matching folder detected. Deploy your mods or enter the path.";
      afterScan?.(found);
    } catch (failure) {
      if (request === sequence) status.textContent = failure.message;
    }
  });
}

async function detectFullAuto() {
  try {
    setup = await readSetup();
  } catch {
    try {
      const response = await fetch("/api/desktop-info", { cache: "no-store", signal: AbortSignal.timeout(2000) });
      if (response.status === 404) return;
      if (!response.ok) throw new Error("The monitor did not return its edition.");
      const info = await response.json();
      if (info.fullAuto !== true) return;
      setup = {
        edition: "full-auto", version: info.version, root: state.root, manager: state.manager,
        scanPending: true,
      };
    } catch {
      // Try again after the next successful status refresh.
      setupChecked = false;
      return;
    }
  }
  if (setup.edition === "full-auto" || setup.available) {
    for (const control of setupButtons) control.hidden = false;
  }
  render();
}

function openSetup(recheck = true) {
  if (!setup || setupDialog.open || editor.open) return;
  setupFocus = document.activeElement;
  clearSetupHandoff();
  showSetupError("");
  renderSetup(true);
  setupDialog.showModal();
  if (recheck) void refreshSetup();
}

function setupProfileChanged() {
  return setupProfile.elements.root.value.trim() !== (setup?.root || "") ||
    setupProfile.elements.manager.value !== (setup?.manager || "unknown");
}

function setupNextStep() {
  const root = setupProfile.elements.root;
  const manager = setupProfile.elements.manager;
  if (setup.scanPending) return ["Retry setup", refreshSetup];
  if (!setup.available) return ["Review repairs", () => leaveSetup("repairs")];
  if (!root.value.trim()) return ["Choose a profile", () => root.focus()];
  const dependency = find("setup-candidate-help").querySelector("a");
  if (dependency && (setupProfileChanged() || !setup.root)) return ["Get BepInEx ↗", () => dependency.click()];
  if (setupProfileChanged()) return ["Use this profile", () => setupProfile.requestSubmit()];
  if (setup.problem) return ["Review mod library", () => leaveSetup("mods")];
  const missing = find("setup-checks").querySelector("a");
  if (missing) return [setup.bepinex ? "Get ModConfMenu ↗" : "Get BepInEx ↗", () => missing.click()];
  if (setup.f7_log_error && !setup.action) return ["Review activity", () => leaveSetup("logs")];
  if (setup.f7_disabled || setup.f7_ownership === "ambiguous" || setup.f7_flags_verified === false) {
    return ["Review mod library", () => leaveSetup("mods")];
  }
  if (setup.installed_matches) return ["Continue to Overview", () => leaveSetup("overview")];
  if (setup.f7_pending) return ["Review pending import", () => leaveSetup("repairs")];
  const prepared = find("setup-package-path");
  if (setup.action === "export" && prepared) {
    return ["Copy import path", () => prepared.parentElement.querySelector("button").click()];
  }
  if (setup.action) return null;
  if (manager.value === "unknown") return ["Choose a manager", () => manager.focus()];
  const claim = find("setup-claim")?.querySelector("input");
  if (claim) return ["Review ownership", () => claim.focus()];
  return ["Review mod library", () => leaveSetup("mods")];
}

function leaveSetup(view) {
  setupFocus = null;
  setupDialog.close();
  window.location.hash = view;
  changeView();
  if (view === "overview") {
    const createProfile = find("onboarding-create");
    (createProfile.disabled ? find("onboarding-manager") : createProfile).focus({ preventScroll: true });
    find("onboarding-profile-step").scrollIntoView({ block: "center" });
  }
}

function updateSetupAction() {
  const action = find("setup-action");
  const next = find("setup-next");
  const step = setupNextStep();
  next.hidden = !step;
  next.disabled = setupBusy;
  next.textContent = step?.[0] || "";
  action.hidden = Boolean(step);
  action.disabled = setupBusy;
  const label = setup?.action === "export" ? "Prepare import ZIP"
    : setup?.installed_sha256 ? "Update Player Sync add-on" : "Install Player Sync add-on";
  action.textContent = label;
  const claim = find("setup-claim");
  if (claim) claim.hidden = setupProfileChanged();
}

function setupDependency(name, url, note) {
  const p = create("p", "dialog-text");
  const link = create("a", "", name);
  link.href = url;
  link.target = "_blank";
  link.rel = "noopener noreferrer";
  p.append(note + " ", link);
  return p;
}

function bepinexHelp() {
  return setupDependency("Open the BepInEx package ↗",
    "https://thunderstore.io/c/the-planet-crafter/p/BepInEx/BepInExPack/",
    "Install BepInEx 5 in this profile, then run the game modded once and check again.");
}

function renderSetupCandidateHelp() {
  const help = find("setup-candidate-help");
  const candidate = (setup.candidates || []).find((item) => item.path === setupProfile.elements.root.value.trim());
  help.hidden = !candidate || candidate.bepinex;
  help.replaceChildren(...(help.hidden ? [] : [bepinexHelp()]));
}

function setupStartupStatus(snapshot) {
  if (snapshot.f7_disabled) return "Player Sync is disabled in ModConfMenu.";
  if (snapshot.f7_pending) return "A change is queued for the next modded startup.";
  if (snapshot.f7_log_error) return "Latest startup log shows a load error.";
  if (snapshot.f7_loaded && snapshot.f7_log_version) return `Version ${snapshot.f7_log_version} loaded.`;
  if (snapshot.f7_loaded) return "ModConfMenu registered Player Sync. Restart modded to check its version.";
  if (snapshot.f7_log_version) return `Version ${snapshot.f7_log_version} seen. Check the next modded startup.`;
  return "Start the selected profile modded and check again.";
}

function renderSetup(resetProfile = false) {
  const candidates = setup.candidates || [];
  const root = setupProfile.elements.root;
  const manager = setupProfile.elements.manager;
  const suggested = candidates.map((candidate) => {
    const option = create("option");
    option.value = candidate.path;
    option.label = managerFor(candidate.manager).name;
    return option;
  });
  find("setup-roots").replaceChildren(...suggested);
  if (resetProfile) {
    const only = candidates.length === 1 ? candidates[0] : null;
    root.value = setup.root || only?.path || "";
    const chosen = setup.root ? setup.manager : only?.manager;
    const selector = options("manager", Object.entries(managers).map(([key, value]) => [key, value.name]), chosen || "unknown");
    manager.replaceChildren(...selector.options);
    manager.value = Object.hasOwn(managers, chosen) ? chosen : "unknown";
    find("setup-discovery").textContent = "Choose a detected folder or enter the path to the profile you launch.";
  }
  renderSetupCandidateHelp();

  const checks = find("setup-checks");
  if (setup.scanPending) {
    checks.replaceChildren(create("p", "dialog-text", "The profile check did not complete. Choose Check again to retry."));
    updateSetupAction();
    return;
  }
  const checklist = create("dl", "manager-steps");
  const installed = setup.installed_matches ? `Version ${setup.version} verified.`
    : setup.installed_version ? `Version ${setup.installed_version} detected.`
    : setup.f7_path ? "A DLL was found. Its version is unverified." : "No DLL detected.";
  const owner = {
    unclaimed: "Unclaimed",
    modconfmenu: "ModConfMenu",
    external: "Managed outside ModConfMenu",
    ambiguous: "Conflicting copies",
  }[setup.f7_ownership];
  const entries = [
    ["Included version", setup.available ? setup.version : "Bundle unavailable."],
    ["BepInEx 5", setup.bepinex ? "Detected." : setup.problem ? "Could not verify." : "Not detected in the selected profile."],
    ["ModConfMenu", setup.modconfmenu ? "Detected." : setup.problem || !setup.bepinex ? "Could not verify." : "Not detected in the selected profile."],
    ["Player Sync on disk", installed],
    ["Game startup log", setupStartupStatus(setup)],
  ];
  for (const [title, detail] of entries) checklist.append(create("dt", "", title), create("dd", "", detail));
  if (owner) checklist.append(create("dt", "", "DLL ownership"), create("dd", "", owner));
  checks.replaceChildren(checklist);
  if (setup.problem || setup.reason) checks.append(create("p", "dialog-text", setup.problem || setup.reason));
  if (!setup.problem && setup.root && !setup.bepinex) checks.append(bepinexHelp());
  if (!setup.problem && setup.bepinex && !setup.modconfmenu) {
    checks.append(setupDependency("Open the ModConfMenu listing ↗", "https://www.nexusmods.com/planetcrafter/mods/300",
      "Install ModConfMenu in the selected profile and check again."));
  }
  if (setup.installed_matches && !setup.f7_disabled && !setup.f7_log_error && !setup.problem &&
      (setup.f7_log_version !== setup.version || !setup.f7_loaded)) {
    checks.append(create("p", "hint", "You can share and compare mod lists now. Launch this profile modded again to verify the in-game version."));
  }
  if (setup.f7_claim && setup.f7_path && setup.installed_version && !setup.installed_matches && setup.manager !== "manual") {
    appendSetupF7Claim(checks);
  }
  updateSetupAction();
}

function appendSetupF7Claim(container) {
  const snapshot = setup;
  const claim = create("section", "f7-instructions");
  claim.id = "setup-claim";
  const confirmation = checkbox("setup-confirmed", "I installed this copy manually or through ModConfMenu and want ModConfMenu to manage it.");
  const control = confirmation.querySelector("input");
  const confirm = button("Set ModConfMenu ownership", () => runSetupOperation(async () => {
    if (!control.checked || setupProfileChanged()) return;
    await mutate("/api/f7-ownership", {
      id: "player-sync", root: snapshot.root, path: snapshot.f7_path, confirmed: true,
    });
    showSetupHandoff("ModConfMenu ownership recorded. Prepare the ModConfMenu import ZIP to continue.");
  }));
  confirm.disabled = true;
  control.addEventListener("change", () => { confirm.disabled = !control.checked; });
  claim.append(create("h3", "", "Existing copy has no recorded owner"), confirmation, confirm);
  container.append(claim);
}

function showSetupError(message) {
  const error = find("setup-error");
  error.textContent = message;
  error.hidden = !message;
}

function clearSetupHandoff() {
  const handoff = find("setup-handoff");
  handoff.hidden = true;
  handoff.replaceChildren();
}

function showSetupHandoff(message, path, format, manager) {
  const handoff = find("setup-handoff");
  handoff.replaceChildren(create("p", "notice", message));
  handoff.hidden = false;
  if (!path) return;
  const steps = {
    vortex: "In Vortex, choose Install From File, select the ZIP, enable the mod, and deploy.",
    thunderstore: `In ${managerFor(manager).name}, open the selected profile and use Import local mod to select the ZIP.`,
    modconfmenu: "Launch the selected profile modded. In ModConfMenu, choose Import mod and select the ZIP.",
  };
  const exported = exportPathField("setup-package-path", path, "Verified ZIP saved here");
  handoff.append(exported.label, exported.field);
  if (format === "modconfmenu" && path.startsWith("/")) {
    const proton = exportPathField("setup-proton-path", "Z:" + path.replaceAll("/", "\\"), "Proton file picker path");
    handoff.append(proton.label, proton.field);
  }
  if (steps[format]) handoff.append(create("p", "dialog-text", steps[format]));
  handoff.append(create("p", "hint", "After import, launch the profile modded again and choose Check again to verify startup."));
}

function setSetupBusy(busy) {
  setupBusy = busy;
  for (const control of setupProfile.elements) control.disabled = busy;
  find("setup-refresh").disabled = busy;
  const claim = find("setup-claim");
  if (claim) {
    const confirmed = claim.querySelector("input");
    confirmed.disabled = busy;
    claim.querySelector("button").disabled = busy || !confirmed.checked;
  }
  updateSetupAction();
}

async function refreshSetup() {
  if (setupBusy) return;
  const previous = setup;
  const resetProfile = !setupProfileChanged();
  showSetupError("");
  setSetupBusy(true);
  try {
    setup = await readSetup();
    if (setupDialog.open) {
      if (setup.installed_matches || setup.root !== previous.root || setup.manager !== previous.manager ||
          setup.format !== previous.format || setup.revision !== previous.revision) clearSetupHandoff();
      renderSetup(resetProfile);
    }
  } catch (failure) {
    showSetupError(failure.message);
  } finally {
    setSetupBusy(false);
    window.sessionOnboarding?.render();
  }
}

async function runSetupOperation(operation, resetProfile = false) {
  if (setupBusy || operating) return;
  showSetupError("");
  operating = true;
  find("close-setup").disabled = true;
  setSetupBusy(true);
  try {
    await operation();
    setup = await readSetup();
    renderSetup(resetProfile);
  } catch (failure) {
    showSetupError(failure.message);
  } finally {
    operating = false;
    find("close-setup").disabled = false;
    setSetupBusy(false);
    await refresh();
  }
}

function saveSetupProfile(event) {
  event.preventDefault();
  const root = setupProfile.elements.root.value.trim();
  const manager = setupProfile.elements.manager.value;
  if (!state || !root) return;
  void runSetupOperation(async () => {
    await mutate("/api/settings", { root, manager, server: state.server, public_key: state.public_key || "" });
    clearSetupHandoff();
  }, true);
}

function applySetupAction() {
  const { action, root, manager, revision, format } = setup;
  if (!action || setupProfileChanged()) return;
  void runSetupOperation(async () => {
    clearSetupHandoff();
    const result = await mutate("/api/setup", { action, root, manager, revision });
    showSetupHandoff(result.message, action === "export" ? result.path : null, format, manager);
  });
}

function editMod(mod) {
  const form = openEditor("Edit mod mapping");
  form.append(create("p", "dialog-text monospace", mod.path));
  const upstream = input("upstream", mod.upstream || "");
  upstream.placeholder = "https://github.com/owner/repository";
  addField(form, "Upstream GitHub repository", upstream);
  addField(form, "BepInEx log source", input("source", mod.source || ""));
  form.append(create("p", "hint", "Use the source name from the Activity view. Clear a field to remove its mapping."));
  finishEditor(form, "Save mapping", async (values) => {
    await mutate("/api/map", { path: mod.path, upstream: String(values.get("upstream")).trim(), source: String(values.get("source")).trim() });
    return "Mod mapping saved.";
  });
}

function editReport(draft = {}, fromFriend = false) {
  const form = openEditor(draft.id ? "Review report draft" : "New report");
  if (fromFriend) {
    form.append(create("p", "dialog-text", "Ask your friend before including anything they shared during the support session."));
  }
  addField(form, "Report type", options("kind", [["bug", "Bug report"], ["repair", "Request a repair"]], draft.kind));
  const mod = input("mod", draft.mod || "");
  mod.maxLength = 240;
  mod.setAttribute("list", "report-mods");
  mod.placeholder = "Mod name, if known";
  addField(form, "Affected mod", mod);
  const knownMods = create("datalist");
  knownMods.id = "report-mods";
  for (const entry of state.mods || []) {
    const option = create("option");
    option.value = entry.name || basename(entry.path);
    knownMods.append(option);
  }
  form.append(knownMods);
  const summary = textarea("summary", draft.summary, 3, 4000);
  summary.required = true;
  summary.placeholder = "What happened? Include steps to reproduce the issue.";
  addField(form, "Summary", summary);
  addField(form, "Log excerpt", textarea("log", draft.log, 6, 65536));
  form.append(create("p", "hint", "Edit the log excerpt or clear it to send without logs. Review text and screenshots for personal details."));
  if (draft.id && draft.screenshot) {
    const screenshot = create("img", "screenshot");
    screenshot.alt = "Screenshot attached to the local report draft";
    screenshot.src = `/api/screenshot?id=${encodeURIComponent(draft.id)}`;
    form.append(screenshot, checkbox("screenshot", "Include this screenshot"));
  }
  if (state.server) {
    form.append(create("p", "hint", `Report destination ${state.server}`));
  }
  form.append(checkbox("consent", "I reviewed this report and want to share it with the triage team.", true));
  const discard = draft.id ? button("Discard draft", () => {
    editor.close();
    confirmDiscard(draft);
  }, "danger") : null;
  finishEditor(form, "Send report", async (values) => {
    const body = {
      id: draft.id || "", kind: values.get("kind"), mod: String(values.get("mod") || "").trim(),
      summary: String(values.get("summary") || "").trim(), log: values.get("log"),
      screenshot: values.has("screenshot"), consent: values.has("consent"),
    };
    if (!body.summary) throw new Error("Enter a summary before sending.");
    const encoder = new TextEncoder();
    if (encoder.encode(body.summary).length > 4000 || encoder.encode(body.mod).length > 240) {
      throw new Error("Shorten the summary or affected mod name before sending.");
    }
    if (encoder.encode(body.log).length > 65536) {
      throw new Error("Shorten the log excerpt to 64 KB or less before sending.");
    }
    const result = await mutate("/api/report", body);
    return result.id ? `Report sent. Reference ${result.id}.` : "Report sent to the triage team.";
  }, discard);
}

function confirmDiscard(draft) {
  const form = openEditor("Discard local draft?");
  form.append(create("p", "dialog-text", "This removes the draft and its local screenshot."));
  finishEditor(form, "Discard draft", async () => {
    await mutate("/api/discard", { id: draft.id });
    return "Draft discarded.";
  });
}

function managerSteps(manager, listing) {
  if (manager.format === "vortex") {
    return [
      listing
        ? "Open the Nexus Mods listing and use its mod manager download. Enable the repair and select Deploy Mods in Vortex."
        : "In Vortex, open the Mods tab and choose Install From File. Select the exported ZIP, enable the repair, then select Deploy Mods.",
      listing
        ? "Use Vortex to check for updates. Select the updated repair and deploy it."
        : "Check the Player Sync registry for a newer version. Import its ZIP, disable the previous repair version, and deploy.",
      "Disable or remove the repair from the Mods tab, then deploy. Keep the original mod installed.",
    ];
  }
  return [
    listing
      ? "Open the Thunderstore listing and use Install with Mod Manager for your active profile."
      : `Open the active profile in ${manager.name}. In Settings, look for Import local mod and select the exported ZIP.`,
    listing
      ? "Use the manager’s update action in the installed mods list."
      : "Check the Player Sync registry for a newer version. Import its ZIP and disable the previous repair version.",
    `Disable or uninstall the repair from the installed mods list in ${manager.name}. Keep the original mod installed.`,
  ];
}

function appendManagerSteps(form, manager, listing) {
  const actions = ["Install", "Update", "Disable or remove"];
  const steps = create("dl", "manager-steps");
  managerSteps(manager, listing).forEach((instruction, index) => {
    steps.append(create("dt", "", actions[index]), create("dd", "", instruction));
  });
  form.append(steps);
}

function isPlayerSync(addon) {
  return addon.id === "player-sync";
}

function packageActionState(addon) {
  if (!addon) return "";
  return JSON.stringify([
    state.root, state.manager, state.connected, state.addons_problem,
    addon.status, addon.install_state, addon.verified, addon.vortex_listing, addon.thunderstore_listing,
    addon.f7_ownership, addon.f7_path, addon.f7_export, addon.f7_claim, addon.f7_release,
    addon.f7_claim_path, addon.f7_pending, addon.f7_disabled,
  ]);
}

function watchPackageDetails(addon) {
  const expected = packageActionState(addon);
  editorCheck = () => {
    const current = addon.status === "local" && state.f7
      ? { ...state.f7, status: "local", f7_export: false }
      : (state.addons || []).find((candidate) => candidate.id === addon.id && candidate.version === addon.version);
    return packageActionState(current) !== expected;
  };
}

function checkEditor() {
  if (!editor.open || !editorCheck || editor.dataset.stale || operating || !editorCheck()) return;
  editor.dataset.stale = "true";
  const status = create("p", "notice", editorStaleMessage);
  status.setAttribute("role", "status");
  const form = editorBody.querySelector("form");
  form.prepend(status);
  for (const action of form.querySelectorAll("[data-package-action], button[type=submit]")) {
    if (action instanceof HTMLButtonElement) action.disabled = true;
    else {
      action.removeAttribute("href");
      action.setAttribute("aria-disabled", "true");
      action.classList.add("disabled");
    }
  }
}

function appendF7Instructions(form, addon) {
  const block = create("section", "f7-instructions");
  block.append(create("h3", "", "Import through ModConfMenu"));
  const labels = {
    absent: "No existing Player Sync DLL detected",
    unclaimed: "Existing copy has no recorded owner",
    modconfmenu: "ModConfMenu owns the active copy",
    external: "The copy is managed outside ModConfMenu",
    ambiguous: "Multiple or conflicting copies detected",
  };
  const ownership = labels[addon.f7_ownership];
  if (ownership) block.append(create("p", "dialog-text", ownership));
  if (addon.f7_disabled) {
    block.append(create("p", "hint", "Player Sync is disabled in ModConfMenu. Enable it there and restart the game if prompted."));
  }
  if (addon.f7_pending) {
    block.append(create("p", "hint", "Replacement is queued. Quit and relaunch modded to finish the import."));
  }
  if (addon.f7_loaded) {
    block.append(create("p", "hint", "Player Sync startup was seen in the game log."));
  }
  if (addon.f7_log_evidence) {
    const evidence = create("details", "package-hashes");
    evidence.append(create("summary", "", "ModConfMenu startup evidence"), create("code", "monospace", addon.f7_log_evidence));
    block.append(evidence);
  }
  if (addon.f7_problem) block.append(create("p", "dialog-text", addon.f7_problem));
  if (addon.f7_ownership === "external") {
    block.append(create("p", "hint", "Update a manager-installed copy through its manager. To switch a v0.1 DLL you installed by hand to ModConfMenu, close the game and move only that DLL out of BepInEx/plugins. Keep PlayerSync/outbox in place."));
  }
  if (addon.f7_export) {
    const steps = create("ol", "f7-steps");
    for (const text of [
      "Export the ModConfMenu ZIP below. Start The Planet Crafter modded using this profile.",
      "Open ModConfMenu → Import mod → Choose file and select the ZIP. Review which file will be installed. Cancel any unexpected overwrite.",
      "A new enabled add-on loads automatically when the loader is available. If it stays absent, use Load new mods when offered or restart. Restart for a replacement.",
      "Open ModConfMenu → PlanetCrafter Player Sync. Use the ModConfMenu mod list to change its enabled state.",
    ]) steps.append(create("li", "", text));
    if (addon.f7_ownership === "absent") {
      block.append(create("p", "hint", "Choose one install route. After importing through ModConfMenu, use ModConfMenu to update this copy."));
    }
    block.append(steps);
  }
  if (addon.f7_claim && addon.f7_path && state.root) {
    const root = state.root;
    const claim = button("Set ModConfMenu ownership…", () => {
      editor.close();
      confirmF7Ownership(addon, root);
    });
    claim.dataset.packageAction = "true";
    block.append(claim);
  }
  if (addon.f7_release && (addon.f7_claim_path || addon.f7_path) && state.root) {
    const root = state.root;
    const release = button("Clear ModConfMenu ownership…", () => {
      editor.close();
      confirmF7Ownership(addon, root, true);
    });
    release.dataset.packageAction = "true";
    block.append(release);
  }
  form.append(block);
}

function confirmF7Ownership(addon, root, release = false) {
  const form = openEditor(release ? "Clear ModConfMenu ownership for this copy?" : "Use ModConfMenu to manage this copy?");
  watchPackageDetails(addon);
  const path = release ? addon.f7_claim_path || addon.f7_path : addon.f7_path;
  const explanation = release
    ? "This clears the ownership preference in Player Sync. Any existing DLL and drafts stay on disk. Before switching managers, close the game and remove the old ModConfMenu-imported DLL if it is still present. Then select your manager in Profile settings."
    : "Choose this only if you installed the existing Player Sync DLL manually or imported it through ModConfMenu. If a mod manager installed it, update it through that manager.";
  form.append(create("p", "dialog-text", explanation));
  form.append(create("p", "hint", "Selected BepInEx folder"), create("p", "monospace ownership-path", root));
  form.append(create("p", "hint", "DLL path relative to that folder"), create("p", "monospace ownership-path", path));
  if (!release) form.append(create("p", "hint", "This records ownership for the selected profile. It leaves the DLL and all draft reports in place."));
  const confirmation = release ? "Clear the registered ModConfMenu ownership for this path." : "I confirmed that ModConfMenu can manage this copy.";
  form.append(checkbox("confirmed", confirmation, true));
  finishEditor(form, release ? "Clear ModConfMenu ownership" : "Confirm ModConfMenu ownership", async (values) => {
    await mutate("/api/f7-ownership", { id: addon.id, root, path, confirmed: values.has("confirmed"), ...(release ? { release: true } : {}) });
    return release ? "ModConfMenu ownership cleared. Existing game files were kept." :
      "ModConfMenu ownership recorded. Reopen Package details to export the ModConfMenu ZIP.";
  });
}

function editAddon(addon) {
  const manager = managerFor(state.manager);
  const title = [addon.name || addon.plugin, addon.version].filter(Boolean).join(" · ");
  const form = openEditor(title);
  watchPackageDetails(addon);
  form.classList.add("package-details");
  const active = addon.status === "active";
  const f7OwnsCopy = isPlayerSync(addon) && addon.f7_ownership === "modconfmenu";
  const installStatus = addon.status === "revoked" ? "Retired" : installStatuses[addon.install_state] || "In the registry";
  const signatureStatus = addon.verified ? "Signature verified" : "Signature not verified";
  const listing = f7OwnsCopy ? null : listingLink(addon, manager);
  form.append(create("p", "dialog-text", addon.status === "local" ? "Local installation" : `${installStatus} · ${signatureStatus}`));
  if (addon.target) form.append(create("p", "hint", `Target ${addon.target}`));
  if (addon.plugin) form.append(create("p", "hint", `Package DLL ${addon.plugin}`));
  if (addon.notes) form.append(create("p", "package-notes", addon.notes));
  if (addon.reason) form.append(create("p", "dialog-text", addon.reason));

  const sourceLinks = [githubLink(addon.upstream, "Upstream repository ↗"), githubLink(addon.pr, "Repair pull request ↗")].filter(Boolean);
  if (sourceLinks.length) {
    const links = create("div", "toolbar package-links");
    links.append(...sourceLinks);
    form.append(links);
  }
  if (addon.status === "revoked") {
    form.append(create("p", "dialog-text", "Disable this repair in your manager if it is installed. Check the author’s releases for the upstream fix."));
  }
  if (manager.format && !f7OwnsCopy && addon.status !== "local") {
    form.append(create("h3", "", `Manage with ${manager.name}`));
    if (isPlayerSync(addon)) {
      form.append(create("p", "dialog-text", "Switching from a manually installed v0.1 DLL to this manager? Close the game and move the old PlayerSyncPlugin.dll out of BepInEx/plugins before importing. Keep PlayerSync/outbox to preserve drafts."));
    }
    appendManagerSteps(form, manager, listing);
    if (active) {
      form.append(create("p", "hint", "Local ZIP imports do not receive native manager update notices. Use the manager listing when available or check this registry for new versions."));
    }
  } else if (!isPlayerSync(addon)) {
    form.append(create("p", "dialog-text", "To export a manager package, select Vortex, r2modman, or Thunderstore Mod Manager in Profile settings."));
  }
  if (isPlayerSync(addon)) appendF7Instructions(form, addon);

  const hashes = [
    ["Plugin SHA-256", addon.plugin_sha256],
    [isPlayerSync(addon) ? "Vortex / ModConfMenu ZIP SHA-256" : "Vortex ZIP SHA-256", addon.vortex_sha256],
    ["Thunderstore ZIP SHA-256", addon.thunderstore_sha256],
  ].filter((entry) => entry[1]);
  if (hashes.length) {
    const details = create("details", "package-hashes");
    details.append(create("summary", "", "Verification hashes"));
    for (const [label, hash] of hashes) {
      const group = create("div");
      group.append(create("strong", "", label), create("code", "monospace", hash));
      details.append(group);
    }
    form.append(details);
  }

  const pathNotice = create("div", "export-path");
  pathNotice.hidden = true;
  pathNotice.setAttribute("aria-live", "polite");
  form.append(pathNotice);
  const error = create("p", "field-error");
  error.setAttribute("role", "alert");
  error.hidden = true;
  form.append(error);
  const actions = create("div", "actions");
  actions.append(button("Done", () => editor.close()));
  const allowed = manager.format && !f7OwnsCopy && active && addon.verified && addon.install_state !== "blocked" &&
    state.connected && !state.addons_problem && state.root;
  if (allowed) {
    const exportButton = button("Export ZIP", () => exportAddon(addon, manager.format, exportButton, pathNotice, error), listing ? "" : "primary");
    exportButton.dataset.packageAction = "true";
    actions.append(exportButton);
  }
  if (isPlayerSync(addon) && addon.f7_export && active && addon.verified &&
    state.connected && !state.addons_problem && state.root) {
    const exportF7 = button("Export ModConfMenu ZIP", () => exportAddon(addon, "modconfmenu", exportF7, pathNotice, error),
      allowed ? "" : "primary");
    exportF7.dataset.packageAction = "true";
    actions.append(exportF7);
  }
  if (listing) {
    listing.dataset.packageAction = "true";
    listing.classList.add("primary");
    actions.append(listing);
  }
  form.append(actions);
  form.addEventListener("submit", (event) => event.preventDefault());
  editor.showModal();
}

function exportPathField(id, value, title) {
  const path = input(id, value);
  path.readOnly = true;
  path.id = id;
  const label = create("label", "", title);
  label.htmlFor = id;
  const copy = button("Copy path", async () => {
    path.select();
    try {
      await navigator.clipboard.writeText(value);
      copy.textContent = "Copied";
    } catch {
      copy.textContent = "Path selected";
    }
  });
  const field = create("div", "export-path-field");
  field.append(path, copy);
  return { path, label, field };
}

async function exportAddon(addon, format, control, output, error) {
  if (operating || editor.dataset.stale) return;
  operating = true;
  control.disabled = true;
  const doneButton = editorBody.querySelector(".actions button");
  doneButton.disabled = true;
  find("close-editor").disabled = true;
  error.hidden = true;
  const labelText = control.textContent;
  control.textContent = "Exporting ZIP…";
  try {
    const result = await mutate("/api/export", { id: addon.id, version: addon.version, format });
    if (!result.path) throw new Error("Export completed without returning a file path.");
    const exported = exportPathField("exported-package-path", result.path, "Verified ZIP saved here");
    output.replaceChildren(exported.label, exported.field);
    if (format === "modconfmenu" && result.path.startsWith("/")) {
      const winePath = "Z:" + result.path.replaceAll("/", "\\");
      const proton = exportPathField("proton-package-path", winePath, "Proton file picker path");
      output.append(proton.label, proton.field, create("small", "hint",
        "If the ModConfMenu file picker shows Windows drive letters, try the Proton path under Z:."));
    } else {
      const destination = format === "modconfmenu" ? "Paste this path into ModConfMenu → Import mod → Choose file." :
        "Paste this path into your mod manager’s file picker.";
      output.append(create("small", "hint", destination));
    }
    output.hidden = false;
    exported.path.focus();
    exported.path.select();
  } catch (failure) {
    error.textContent = failure.message;
    error.hidden = false;
  } finally {
    operating = false;
    control.disabled = false;
    doneButton.disabled = false;
    find("close-editor").disabled = false;
    control.textContent = labelText;
  }
}

function editRepair(repair, undo) {
  if (!canWriteLegacy()) return;
  const form = openEditor(undo ? "Undo this repair?" : "Apply this repair?");
  form.append(create("p", "dialog-text", undo
    ? `Restore the recorded original for ${repair.mod} ${repair.version}. Undo requires the current DLL to match the recorded repair.`
    : `Apply the verified repair for ${repair.mod} ${repair.version} to a matching DLL in this profile.`));
  const candidates = (state.mods || []).filter((mod) =>
    basename(mod.path).toLowerCase() === (repair.mod || "").toLowerCase());
  if (!undo) {
    const selector = options("path", [["", "Choose the installed DLL"], ...candidates.map((mod) => [mod.path, mod.path])]);
    selector.required = true;
    if (candidates.length === 1) selector.value = candidates[0].path;
    addField(form, "Target DLL", selector);
  }
  form.append(create("p", "hint", "Close The Planet Crafter and finish any mod manager deployment before changing its files."));
  finishEditor(form, undo ? "Undo repair" : "Apply repair", async (values) => {
    if (!undo) await mutate("/api/apply", { id: repair.id, path: values.get("path") });
    else await mutate("/api/undo", { id: repair.id });
    return undo ? "Repair undone." : "Repair applied.";
  });
}

find("close-editor").addEventListener("click", () => editor.close());
for (const control of modpackButtons) {
  control.addEventListener("click", () => openModpack(control.dataset.modpack));
}
for (const control of setupButtons) control.addEventListener("click", () => openSetup());
find("close-setup").addEventListener("click", () => setupDialog.close());
find("setup-refresh").addEventListener("click", refreshSetup);
find("setup-action").addEventListener("click", applySetupAction);
find("setup-next").addEventListener("click", () => {
  if (!setupBusy && !operating) setupNextStep()?.[1]();
});
setupProfile.addEventListener("submit", saveSetupProfile);
setupProfile.addEventListener("input", () => {
  clearSetupHandoff();
  updateSetupAction();
  renderSetupCandidateHelp();
});
setupProfile.elements.root.addEventListener("change", () => {
  const root = setupProfile.elements.root.value.trim();
  const candidate = (setup.candidates || []).find((item) => item.path === root);
  const selected = setupProfile.elements.manager.value;
  if (!candidate || candidatesForManager([candidate], selected).length) return;
  const manager = root === setup.root ? setup.manager : candidate?.manager;
  setupProfile.elements.manager.value = Object.hasOwn(managers, manager) ? manager : "unknown";
  updateSetupAction();
});
attachManagerDiscovery(setupProfile, find("setup-roots"), find("setup-discovery"), (result) => {
  if (!setupDialog.open) return;
  setup.candidates = result.candidates;
  updateSetupAction();
  renderSetupCandidateHelp();
});
setupDialog.addEventListener("cancel", (event) => {
  if (operating) event.preventDefault();
});
setupDialog.addEventListener("close", () => {
  if (!setupDialog.open && setupFocus?.isConnected) setupFocus.focus();
});
document.querySelector(".skip").addEventListener("click", (event) => {
  event.preventDefault();
  find("content").focus();
});
editor.addEventListener("cancel", (event) => {
  if (operating) event.preventDefault();
});
editor.addEventListener("close", () => {
  if (!editor.open && !setupDialog.open && previousFocus?.isConnected) previousFocus.focus();
});
for (const id of ["mod-filter", "log-filter", "log-level", "binding-filter", "binding-device", "binding-status"]) {
  find(id).addEventListener("input", () => { if (state) render(); });
}
find("new-report").addEventListener("click", () => { if (state) editReport(); });
settings.addEventListener("input", () => { settingsChanged = true; });
settings.elements.root.addEventListener("change", () => {
  if (!state) return;
  const existing = settings.elements.root.value.trim() === (state.root || "");
  if (!existing && settings.elements.manager.value && settings.elements.manager.value !== "unknown") return;
  settings.elements.manager.value = existing && Object.hasOwn(managers, state.manager) ? state.manager : "";
  find("profile-manager-hint").textContent = existing
    ? managerFor(state.manager).hint
    : "Use the saved choice for this profile or select a manager. New profiles default to read-only.";
});
settings.elements.manager.addEventListener("change", () => {
  find("profile-manager-hint").textContent = managerFor(settings.elements.manager.value).hint;
});
attachManagerDiscovery(settings, find("profile-roots"), find("profile-discovery"));
settings.addEventListener("submit", async (event) => {
  event.preventDefault();
  if (operating) return;
  operating = true;
  const submit = settings.querySelector('[type="submit"]');
  const error = find("settings-error");
  error.hidden = true;
  submit.disabled = true;
  try {
    const values = new FormData(settings);
    const body = Object.fromEntries([...values.entries()].map(([key, value]) => [key, String(value).trim()]));
    await mutate("/api/settings", body);
    settingsChanged = false;
    showNotice("Profile settings saved.");
  } catch (failure) {
    error.textContent = failure.message;
    error.hidden = false;
  } finally {
    submit.disabled = false;
    operating = false;
    await refresh();
  }
});
window.addEventListener("hashchange", changeView);
changeView();
refresh();
setInterval(refresh, 2000);
