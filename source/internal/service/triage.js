"use strict";

const byId = id => document.getElementById(id);
const feedback = byId("feedback");
const profileFeedback = byId("profile-feedback");
let maintainerSession = new AbortController();
let profileRead = null;

function add(container, tag, text, className) {
  const node = document.createElement(tag);
  node.textContent = text;
  if (className) node.className = className;
  container.append(node);
  return node;
}

async function request(path, options = {}) {
  const headers = new Headers(options.headers);
  headers.set("Authorization", "Bearer " + byId("token").value);
  const signals = [maintainerSession.signal, AbortSignal.timeout(30000)];
  if (options.signal) signals.push(options.signal);
  const response = await fetch(path, {
    ...options, headers, signal: AbortSignal.any(signals), cache: "no-store", redirect: "error"
  });
  if (!response.ok) {
    const error = new Error((await response.text()).trim() || "Request failed");
    error.status = response.status;
    throw error;
  }
  return response;
}

function send(path, method, value) {
  return request(path, {
    method,
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(value)
  });
}

function action(button, run) {
  button.type = "button";
  button.addEventListener("click", async () => {
    const session = maintainerSession.signal;
    button.disabled = true;
    feedback.textContent = "";
    try {
      await run();
    } catch (error) {
      if (!session.aborted) feedback.textContent = error.message;
    } finally {
      button.disabled = false;
    }
  });
}

async function loadReports() {
  const session = maintainerSession.signal;
  const root = byId("reports");
  root.replaceChildren();
  const response = await request("/api/triage");
  const reports = await response.json();
  if (session.aborted) return;
  const groups = new Map();
  for (const report of reports) {
    const id = report.group_id || report.id;
    if (!groups.has(id)) groups.set(id, []);
    groups.get(id).push(report);
  }
  const grouped = Array.from(groups.values());
  grouped.sort((a, b) => Date.parse(b[0].group_last_at || b[0].received_at) - Date.parse(a[0].group_last_at || a[0].received_at));
  for (const evidence of grouped) {
    const report = evidence[0];
    const card = add(root, "article", "", "card");
    const groupStatus = report.group_status || report.status;
    const groupCount = report.group_count || 1;
    add(card, "small", report.kind + " · " + groupStatus + " · " + groupCount + (groupCount === 1 ? " submission" : " submissions"));
    add(card, "h3", report.mod || "Unassigned report");
    add(card, "p", report.summary);
    const dateLabel = time => new Date(time).toLocaleString();
    add(card, "p", "First " + dateLabel(report.group_first_at || report.received_at) +
      " · Last " + dateLabel(report.group_last_at || report.received_at));
    const path = "/api/triage/" + encodeURIComponent(report.id);
    const status = document.createElement("select");
    status.setAttribute("aria-label", "Report group status");
    for (const state of ["new", "triaged", "in-progress", "resolved"]) {
      const opt = add(status, "option", state);
      opt.value = state;
      opt.selected = state === groupStatus;
    }
    card.append(status);
    action(add(card, "button", "Save group status"), async () => {
      await send(path, "PATCH", { status: status.value });
      await loadReports();
    });
    const records = add(card, "details", "");
    add(records, "summary", evidence.length + (evidence.length === 1 ? " evidence record" : " evidence records"));
    for (const entry of evidence.slice().reverse()) {
      const row = add(records, "section", "", "card");
      add(row, "small", dateLabel(entry.received_at) + " · " + entry.id);
      if (entry.submission_count > 1) {
        add(row, "p", entry.submission_count + " submissions with identical evidence");
      }
      add(row, "p", entry.summary);
      if (entry.log) {
        const details = add(row, "details", "");
        add(details, "summary", "Log excerpt");
        add(details, "pre", entry.log);
      }
      if (entry.screenshot) {
        const details = add(row, "details", "");
        add(details, "summary", "Screenshot");
        const image = add(details, "img", "");
        image.src = "data:image/png;base64," + entry.screenshot;
        image.alt = "Player-submitted game screenshot";
        image.loading = "lazy";
      }
      action(add(row, "button", "Delete evidence"), async () => {
        if (!confirm("Delete this evidence and all submissions that used it?")) return;
        await request("/api/triage/" + encodeURIComponent(entry.id), { method: "DELETE" });
        await loadReports();
      });
    }
  }
  if (!reports.length) add(root, "p", "No reports in the queue.", "card");
  feedback.textContent = groups.size + (groups.size === 1 ? " report group loaded" : " report groups loaded");
}

function clearProfile() {
  profileRead?.abort();
  profileRead = null;
  byId("profile-state").replaceChildren();
  profileFeedback.textContent = "";
}

function clearPrivateResults() {
  maintainerSession.abort();
  maintainerSession = new AbortController();
  clearProfile();
  byId("reports").replaceChildren();
  feedback.textContent = "";
}

function lockDesk() {
  byId("token").value = "";
  byId("profile-reference").value = "";
  clearPrivateResults();
}

function showWhen(container, label, time) {
  if (time > 0) add(container, "p", label + " " + new Date(time).toLocaleString());
}

function statusLine(container, state, fields) {
  const status = fields.map(([key, label]) => {
    return label + " " + (["unknown", "no", "yes"][state[key]] || "unknown");
  }).join(" · ");
  add(container, "p", status);
}

function showSettings(container, state) {
  if (!state.settings?.length) {
    add(container, "p", "No settings recorded.");
    return;
  }
  const list = add(container, "ul", "");
  for (const setting of state.settings) {
    add(list, "li", "[" + setting.section + "] " + setting.key + " = " + setting.value);
  }
}

const disableReasons = new Map([
  ["player", "Disabled by player"],
  ["preference", "Player preference"],
  ["error", "Error"],
  ["automatic", "Automatic disable"]
]);
const reasonSources = new Map([
  ["manual", "reported by player"],
  ["explicit-guard", "reported by a game guard"]
]);

function showMod(container, mod) {
  const record = add(container, "details", "");
  add(record, "summary", mod.id + (mod.version ? " · " + mod.version : ""));
  function renderMod() {
    if (!record.open) return;
    record.removeEventListener("toggle", renderMod);
    statusLine(record, mod, [
      ["installed", "Installed"], ["managerEnabled", "Enabled in manager"],
      ["loaded", "Loaded in game"], ["active", "Active in game"],
      ["enabled", "Enabled in game settings"]
    ]);
    if (mod.managerPackage) add(record, "small", "Manager package " + mod.managerPackage);
    if (mod.sha256) add(record, "p", "SHA-256 " + mod.sha256, "digest");
    showWhen(record, "Observed", mod.observedAt);
    if (mod.reason !== "unknown" || [mod.managerEnabled, mod.active, mod.enabled].includes(1)) {
      const reason = disableReasons.get(mod.reason) || "Unknown";
      const source = reasonSources.get(mod.reasonSource);
      add(record, "p", "Disable reason " + reason + (source ? " (" + source + ")" : ""));
    }
    add(record, "h4", "Saved settings");
    showSettings(record, mod);
    if (!mod.lastUsed) {
      add(record, "p", "No last-used state recorded.");
      return;
    }
    const used = mod.lastUsed;
    add(record, "h4", "Settings at last use");
    showWhen(record, "Last used", used.at);
    if (used.version) add(record, "p", "Version " + used.version);
    if (used.sha256) add(record, "p", "SHA-256 " + used.sha256, "digest");
    statusLine(record, used, [["active", "Active in game"], ["enabled", "Enabled in game settings"]]);
    showSettings(record, used);
  }
  record.addEventListener("toggle", renderMod);
}

function showProfileState(vault) {
  const root = byId("profile-state");
  for (const profile of vault.profiles) {
    const section = add(root, "details", "", "card");
    const managerLabel = profile.manager === "managed" ? "Player Sync Managed" : profile.manager;
    add(section, "summary", managerLabel + " · " + profile.id.slice(0, 12) + " · " +
      profile.mods.length + (profile.mods.length === 1 ? " mod" : " mods"));
    showWhen(section, "Inventory updated", profile.observedAt);
    showWhen(section, "Last played", profile.lastPlayedAt);
    for (const mod of profile.mods) showMod(section, mod);
  }
}

async function loadProfile(event) {
  event.preventDefault();
  const reference = byId("profile-reference").value.trim().toLowerCase();
  clearProfile();
  if (!/^[a-f0-9]{64}$/.test(reference)) {
    profileFeedback.textContent = "Enter the player's 64-character profile reference.";
    return;
  }
  if (!byId("token").value) {
    profileFeedback.textContent = "Enter your maintainer token to look up a profile.";
    return;
  }
  const button = byId("load-profile");
  button.disabled = true;
  profileFeedback.textContent = "Looking up profile…";
  const read = new AbortController();
  profileRead = read;
  try {
    const response = await request("/api/triage/profiles/" + reference, { signal: read.signal });
    const vault = await response.json();
    if (read.signal.aborted) return;
    showProfileState(vault);
    byId("profile-reference").value = "";
    profileFeedback.textContent = vault.profiles.length ? "Saved profile state loaded." : "No profiles saved.";
  } catch (error) {
    if (read.signal.aborted) return;
    const messages = {
      401: "The maintainer token was not accepted.",
      403: "Profile access was denied.",
      404: "No shared profile matches this reference.",
      503: "Profile storage is unavailable."
    };
    byId("profile-state").replaceChildren();
    profileFeedback.textContent = messages[error.status] || "Could not load profile state.";
  } finally {
    if (profileRead === read) profileRead = null;
    if (!profileRead) button.disabled = false;
  }
}

async function loadPatches() {
  const root = byId("patches");
  const response = await fetch("/api/patches");
  if (!response.ok) throw new Error("Could not read the patch catalogue");
  const rows = await response.json();
  root.replaceChildren();
  for (const row of rows.slice().reverse()) {
    const card = add(root, "article", "", "card");
    add(card, "h3", row.patch.mod + " · " + row.patch.version);
    add(card, "p", row.status + " · " + row.reason);
    if (row.status === "active") {
      const reason = add(card, "input", "");
      reason.placeholder = "Reason shown to players";
      reason.setAttribute("aria-label", "Withdrawal reason");
      action(add(card, "button", "Withdraw repair"), async () => {
        if (!confirm("Withdraw this repair for all users?")) return;
        await send("/api/patches/" + encodeURIComponent(row.patch.id) + "/revoke", "POST", { reason: reason.value });
        await loadPatches();
        feedback.textContent = "Repair withdrawn";
      });
    }
  }
  if (!rows.length) add(root, "p", "No repairs published.", "card");
}

action(byId("connect"), loadReports);
byId("profile-lookup-form").addEventListener("submit", loadProfile);
byId("profile-reference").addEventListener("input", clearProfile);
byId("clear-profile").addEventListener("click", () => {
  clearProfile();
  byId("profile-reference").value = "";
});
byId("token").addEventListener("input", clearPrivateResults);
byId("lock").addEventListener("click", () => {
  lockDesk();
  byId("token").focus();
});
window.addEventListener("pagehide", lockDesk);
action(byId("publish"), async () => {
  const file = byId("patch").files[0];
  if (!file || file.size > 20 * 1024 * 1024) throw new Error("Choose a signed patch JSON up to 20 MiB");
  if (!confirm("Publish this signed manual repair and its notes to the public catalogue?")) return;
  const patch = JSON.parse(await file.text());
  await send("/api/patches", "POST", { patch, upstream: byId("upstream").value.trim() });
  await loadPatches();
  feedback.textContent = "Repair published";
});
loadPatches().catch(error => { feedback.textContent = error.message; });
