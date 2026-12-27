"use strict";

let state = null;
let library = null;
let setup = null;
let vortex = null;
let playing = null;
let launchResult = null;
let requestedUntil = 0;
let busy = false;
let reading = false;
let readPlay = false;
let profileDraft = null;
let profileCleanupReview = null;
let profileCleanupPosting = false;
let restoredProfileID = "";
let libraryWriteGeneration = 0;
let lastLibraryRead = 0;
let libraryRead = null;
let lastSetupRead = 0;
let readingSetup = false;
let setupCheck = "";
let installationDraftEdited = false;
let explicitManager = false;
let vortexUpdateStarting = false;
let vortexUpdateReadError = "";
let vortexUpdateRequestError = "";
let vortexRecoveryRole = "";
let compatibilityKey = "";
let hostLaunch = null;
let hostLaunchError = "";
let hostLaunchRequest = 0;
let hostLaunchPlanKey = "";
let hostLaunchPosting = "";
let hostLaunchDismissed = null;
let steamGuestRequested = false;
let steamGuestDismissed = "";
let steamGuestReturnAcknowledged = "";
let initialization = null;
let initializationError = "";
let initializationAttempt = null;
let initializationPosting = "";
let initializationReading = false;
let initializationReadFailed = false;
let initializationRequest = 0;
let initializationDismissed = "";
let initializationManagers = [];
let verifiedBridgeCheck = null;
let lastManagerDiscovery = 0;
let pendingDesktopWrites = 0;
let lastDesktopInput = performance.now();

const find = id => document.getElementById(id);

function create(tag, className, content) {
  const node = document.createElement(tag);
  if (className) node.className = className;
  if (content !== undefined) node.textContent = content;
  return node;
}

function button(label, activate, className) {
  const node = create("button", className, label);
  node.type = "button";
  if (activate) node.addEventListener("click", activate);
  return node;
}

function setText(id, text) {
  const target = find(id);
  if (target.textContent !== text) target.textContent = text;
}

function showNotice(message = "") {
  setText("notice", message);
  find("notice").hidden = !message;
}

async function request(path, body, permitBlocked = false) {
  const options = { cache: "no-store", signal: AbortSignal.timeout(body ? 30000 : 8000) };
  if (body) {
    if (!state?.csrf) throw new Error("Player Sync is connecting. Try again in a moment.");
    options.method = "POST";
    options.headers = { "Content-Type": "application/json", "X-CSRF-Token": state.csrf };
    options.body = JSON.stringify(body);
    pendingDesktopWrites++;
    find("desktop-update-state").dataset.dirty = "true";
    find("desktop-update-state").dataset.applySafe = "false";
  }
  try {
    const response = await fetch(path, options);
    const result = await response.json().catch(() => null);
    if (!result || !response.ok || (!permitBlocked && (result.error || result.ok === false))) {
      throw new Error(result?.error || result?.message || "Player Sync could not complete the request.");
    }
    return result;
  } finally {
    if (body) pendingDesktopWrites--;
  }
}

function mutate(path, body) {
  return request(path, body);
}

function connected() {
  return Boolean(state?.root && state.manager && state.manager !== "unknown");
}

function selectedSetup() {
  return connected() && setup?.root === state.root && setup.manager === state.manager ? setup : null;
}

function vortexUpdateView() {
  return selectedSetup()?.vortex_update;
}

function vortexUpdatePending() {
  return vortexUpdateStarting || vortexUpdateView()?.phase === "pending";
}

function vortexUpdateMessage() {
  const update = vortexUpdateView();
  return vortexUpdateStarting ? "Preparing the Vortex action…" : vortexUpdateReadError ||
    vortexUpdateRequestError || update?.message ||
    (update?.phase === "pending" ? "Waiting for Vortex to deploy and verify your profile." : "");
}

function vortexActionLabel(action) {
  if (action === "update-vortex") return "Update through Vortex";
  if (action === "confirm-vortex") return "Confirm Vortex deployment";
  if (action === "finish-vortex") return "Finish profile update";
  return "";
}

function combinedVortexSetup(inspection) {
  return Boolean(vortexActionLabel(inspection?.action)) ||
    ["vortex-update", "vortex-review"].includes(inspection?.bridge_update?.status);
}

function verifiedBridgeDependencies(inspection) {
  return Boolean(inspection?.installed_matches && inspection.bepinex && inspection.modconfmenu &&
    inspection.f7_flags_verified && inspection.f7_ownership !== "ambiguous" && !inspection.f7_disabled &&
    !inspection.f7_pending && !inspection.problem && !inspection.loader_problem);
}

function verifiedVortexDeployment(inspection) {
  return verifiedBridgeDependencies(inspection) && !inspection.action &&
    !["blocked", "pending"].includes(inspection.vortex_update?.phase);
}

function vortexSetupVerified(inspection) {
  return verifiedVortexDeployment(inspection) && !vortexUpdatePending() &&
    !vortexUpdateReadError && !vortexUpdateRequestError;
}

function savedManager() {
  return state?.manager === "unknown" ? "" : state?.manager || "";
}

function installationEdited() {
  return find("installation").value.trim() !== (state?.root || "") || find("manager").value !== savedManager();
}

function pendingInstallationDraft() {
  return installationDraftEdited && installationEdited();
}

function changeInstallationManager(manager, resetFolder = false) {
  installationDraftEdited = true;
  explicitManager = true;
  if (find("manager").value === manager && !resetFolder) return;
  find("manager").value = manager;
  find("installation").value = manager === savedManager() ? state?.root || "" : "";
  setupCheck = "";
  find("installations").replaceChildren();
  setText("discovery-status", "");
  find("setup-handoff").hidden = true;
}

function updateOptions(select, entries, preferred) {
  const signature = JSON.stringify(entries);
  if (select.dataset.options !== signature) {
    const previous = select.value;
    select.replaceChildren(...entries.map(([value, name]) => new Option(name, value)));
    select.value = entries.some(([value]) => previous && value === previous) ? previous : preferred || "";
    select.dataset.options = signature;
  }
}

function labelGroups(labels) {
  const groups = new Map();
  for (const [i, label] of labels.entries()) {
    const group = groups.get(label) || [];
    group.push(i);
    groups.set(label, group);
  }
  return groups;
}

function distinctIDFragments(ids) {
  const shortest = Math.min(...ids.map(id => id.length));
  // A common window can distinguish IDs that have identical tails.
  for (let length = Math.min(4, shortest); length <= shortest; length++) {
    for (let end = shortest; end >= length; end--) {
      const fragments = ids.map(id => id.slice(end - length, end));
      if (new Set(fragments).size === ids.length) return fragments;
    }
  }
  return ids;
}

function inventoryIDFragments(ids) {
  return ids.map(id => {
    let length = 8;
    while (length < id.length && ids.some(other => other !== id && other.slice(-length) === id.slice(-length))) {
      length++;
    }
    return id.slice(-length);
  });
}

function modCountText(count) {
  return count + (count === 1 ? " mod" : " mods");
}

function profileOptionLabels(profiles, displayName, countMods, statusSuffix = () => "") {
  const names = profiles.map(displayName);
  const namesByLabel = labelGroups(names);
  const labels = names.map((name, index) => {
    const count = countMods?.(profiles[index]);
    const detail = namesByLabel.get(name).length > 1 && Number.isInteger(count) ? " · " + modCountText(count) : "";
    return name + detail + statusSuffix(profiles[index]);
  });
  const groups = labelGroups(labels);
  const used = new Set(labels);
  for (const label of [...groups.keys()].sort()) {
    const indices = groups.get(label);
    if (indices.length < 2) continue;
    const ids = indices.map(index => profiles[index].id);
    const fragments = countMods ? distinctIDFragments(ids) : inventoryIDFragments(ids);
    const separator = countMods ? " · ID " : " · ";
    for (const [ordinal, index] of indices.entries()) {
      let choice = label + separator + fragments[ordinal];
      // A profile can itself be named after a generated display label.
      if (used.has(choice)) choice = label + separator + ids[ordinal];
      while (used.has(choice)) choice += " ·";
      used.add(choice);
      labels[index] = choice;
    }
  }
  return labels;
}

function selectedProfile() {
  return library?.profiles?.find(profile => profile.id === find("profile").value);
}

function pendingProfile() {
  const selected = selectedProfile();
  return Boolean(selected && JSON.stringify(selected) !== JSON.stringify(library?.active));
}

function profileToManage() {
  return library?.profiles?.find(profile => profile.id === find("profile-to-manage").value);
}

function savedProfileBackup() {
  return library?.backups?.find(backup => backup.id === find("profile-backup").value);
}

function profileInUse(profile) {
  return Boolean(profile && (profile.id === library?.active?.id || library?.active_ids?.includes(profile.id)));
}

const backupDateFormat = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });

function backupDate(backup) {
  if (!backup.created_at) return "Date unavailable";
  const date = new Date(backup.created_at);
  return Number.isFinite(date.getTime()) ? backupDateFormat.format(date) : "Date unavailable";
}

function drawProfileCleanup(setupMutable) {
  const profiles = library?.profiles || [];
  const labels = profileOptionLabels(profiles, profile => profile.name, profile => profile.items?.length ?? 0,
    profile => profile.id === library?.active?.id ? " · Active here" : profileInUse(profile) ? " · Active elsewhere" : "");
  const backups = library?.backups || [];
  const manage = find("profile-to-manage");
  const backupPicker = find("profile-backup");
  const chooseProfile = [["", "Choose a profile"], ...profiles.map((profile, index) => [profile.id, labels[index]])];
  updateOptions(manage, chooseProfile, library?.active?.id);
  const backupLabels = profileOptionLabels(backups, item => item.name + " · " + backupDate(item), item => item.item_count);
  updateOptions(backupPicker, [["", backups.length ? "Choose a backup" : "No profile backups"], ...backups.map(
    (item, index) => [item.id, backupLabels[index]]
  )]);
  const profile = profileToManage();
  const backup = savedProfileBackup();
  const disabled = !setupMutable || !connected() || !library?.revision;
  manage.disabled = disabled || !profiles.length;
  find("backup-profile").disabled = disabled || !profile;
  find("refresh-profile").disabled = disabled || !profile;
  find("remove-profile").disabled = disabled || !profile || profileInUse(profile);
  find("profile-remove-guidance").hidden = !profileInUse(profile);
  setText("profile-remove-guidance", profile?.id === library?.active?.id ?
    (profiles.length === 1 ? "Create and activate another profile before removing this one." :
      "Activate another profile before removing this one.") :
    "This profile is active on another installation. Switch profiles there before removing it.");
  backupPicker.disabled = disabled || !backups.length;
  find("profile-restore-actions").hidden = !backup;
  for (const id of ["profile-restore-name", "restore-profile-backup", "discard-profile-backup"]) {
    find(id).disabled = disabled || !backup;
  }
  setText("profile-backup-details", backup ?
    backup.item_count + (backup.item_count === 1 ? " saved mod entry." : " saved mod entries.") :
    backups.length ? "" : "Your profile backups will appear here.");
  const selectRestored = find("select-restored-profile");
  selectRestored.hidden = !restoredProfileID || !profiles.some(profile => profile.id === restoredProfileID);
  selectRestored.disabled = disabled || selectRestored.hidden;
  find("remove-profile-confirm").disabled = disabled;
  find("remove-profile-cancel").disabled = profileCleanupPosting;
}

function profileCleanupFeedback(status = "", error = "", restoredID = "") {
  restoredProfileID = restoredID;
  setText("profile-cleanup-status", status);
  setText("profile-cleanup-error", error);
  find("profile-cleanup-error").hidden = !error;
}

function renderDesktopUpdate() {
  const update = state?.desktop_update;
  const version = [update?.current, update?.build ? "Private build " + update.build : ""]
    .filter(Boolean).join(" · ");
  setText("desktop-version", version ? " · " + version : "");
  const description = [update?.target ? "Update " + update.target : "", update?.message];
  if (update?.status === "ready" && pendingInstallationDraft()) {
    description.push("In Game setup, choose Use installation or Discard setup edits before updating.");
  }
  setText("update-status", description.filter(Boolean).join(" · "));
  find("update-tools").hidden = !update?.supported;
  find("update-download").hidden = !update || update.supported;
  if (find("update-inbox").value !== (update?.inbox || "")) {
    find("update-inbox").value = update?.inbox || "";
  }
  find("update-check").disabled = busy || !update?.enabled || ["checking", "staging", "restarting"].includes(update?.status);
  find("update-apply").disabled = !update?.enabled || update?.status !== "ready" ||
    Boolean(update.apply_requested) || desktopWorkPending();
  find("update-toggle").disabled = busy || update?.status === "restarting";
  setText("update-toggle", update?.enabled ? "Pause automatic updates" : "Resume automatic updates");
}

function desktopWorkPending() {
  const typed = id => Boolean(find(id).value.trim());
  const editingSetup = pendingInstallationDraft();
  return !state?.csrf || state?.game_state !== "closed" || !find("connection").classList.contains("online") ||
    Boolean(pendingDesktopWrites || busy || requestedUntil || profileDraft || vortexUpdatePending() ||
    window.suggestedUpdates?.launchHold() === "deploying" ||
    hostLaunchPending() || initializationPending() ||
    steamGuestTask().visible || document.querySelector("dialog[open]") ||
    editingSetup || pendingProfile() ||
    typed("inventory-clone-name") || typed("assistant-question") || typed("profile-restore-name") ||
    (!find("assistant-draft-proposal").hidden && typed("assistant-draft-name")));
}

function publishDesktopInputState() {
  const pending = desktopWorkPending();
  const marker = find("desktop-update-state");
  marker.dataset.dirty = String(pending || performance.now() - lastDesktopInput < 15000);
  marker.dataset.applySafe = String(!pending);
}

function renderRuntimeModSnapshot(prefix, snapshot, elapsed) {
  const mods = snapshot?.mods || [];
  const changes = snapshot?.changes || [];
  const active = ["Runtime state unknown", "Inactive", "Active"];
  const enabled = ["Setting unknown", "Setting off", "Setting on"];
  const labels = {
    load: "Loaded", unload: "Unloaded", activate: "Became active", deactivate: "Became inactive",
    enable: "Setting turned on", disable: "Setting turned off", config: "Configuration changed",
  };
  const summary = snapshot ? [
    mods.length + " recognized", snapshot.unknown ? snapshot.unknown + " unrecognized" : "",
    snapshot.dropped ? snapshot.dropped + " observations or changes omitted" : "",
  ].filter(Boolean).join(" · ") : "";
  setText(prefix + "-counts", summary);
  const rows = mods.map(mod => [
    mod.source, active[mod.active] || active[0], enabled[mod.enabled] || enabled[0],
  ].join(" · "));
  const recent = changes.flatMap(change => {
    const age = elapsed + change.ageMs;
    return age > 60000 ? [] : [[change.source, labels[change.kind], Math.floor(age / 1000) + "s earlier"].join(" · ")];
  });
  function replaceList(id, values) {
    const list = find(id);
    const signature = JSON.stringify(values);
    if (list.dataset.values !== signature) {
      list.replaceChildren(...values.map(value => create("li", "", value)));
      list.dataset.values = signature;
    }
  }
  replaceList(prefix + "-rows", rows);
  replaceList(prefix + "-changes", snapshot && recent.length === 0 ? ["No changes in this sample."] : recent);
}

function drawRuntimeModStatus() {
  const view = state?.runtime_mod_status;
  const formatTime = timestamp => new Date(timestamp).toLocaleTimeString();
  const message = view?.status === "stale" ? "Last verified snapshot. " + view.message : view?.message;
  setText("runtime-mod-status", message || "Waiting for Player Sync.");
  setText("runtime-mod-timestamps", view?.snapshot ? "First seen " + formatTime(view.firstObserved) +
    " · Last sampled " + formatTime(view.generated) : "");
  find("runtime-mod-details").hidden = !view?.snapshot;
  renderRuntimeModSnapshot("runtime-mod", view?.snapshot, Math.max(0, Date.now() - (view?.generated || 0)));
  find("runtime-last-error").hidden = !(view?.lastError || view?.lastErrorUnavailable);
  setText("runtime-last-error-status", view?.lastError ? "Seen by Player Sync at " + formatTime(view.lastErrorObserved) + "." :
    view?.lastErrorUnavailable ? "The local last-error snapshot could not be verified." : "");
  renderRuntimeModSnapshot("runtime-last-error", view?.lastError, 0);
}

function closedForSetup() {
  return !state?.game_open && (!state?.game_state || state.game_state === "closed")
    && !requestedUntil && !hostLaunchPending() && !initializationPending() && !vortexUpdatePending() && !window.guestSession?.current();
}

function hostLaunchPending() {
  return hostLaunchPosting === "start" || ["checking", "starting", "verifying"].includes(hostLaunch?.phase);
}

function hostWorkflowActive() {
  return hostLaunchPending() || ["ready", "hosting"].includes(hostLaunch?.phase) ||
    initializationPosting === "host" || hasInitializationView() && initialization.role === "host" &&
      (initializationWorking() || initialization.phase === "host-ready");
}

function hostOwnsSession() {
  const current = window.guestSession?.current();
  return hostWorkflowActive() || vortexRecoveryRole === "host" || current?.role === "host" ||
    Boolean(state?.game_open && state.lifecycle?.role === "host");
}

function initializationWorking(view = initialization) {
  return ["checking", "preparing", "repairing", "launching"].includes(view?.phase);
}

function initializationPending() {
  return Boolean(initializationPosting) || initializationWorking();
}

function vanillaRequested() {
  return !find("vanilla-option").hidden && find("play-without-mods").checked;
}

const sessionManagerNames = { r2modman: "r2modman", vortex: "Vortex", thunderstore: "Thunderstore Mod Manager" };

function followsManagerSelection() {
  return Object.hasOwn(sessionManagerNames, state?.manager) ||
    !connected() && Boolean(state?.manager_selection && Object.hasOwn(sessionManagerNames, state.manager_selection.manager));
}

function managerSelectionKey(snapshot = state) {
  const selected = snapshot?.manager_selection;
  return selected ? [selected.manager, selected.root, selected.selection, selected.deploy_intent].join("\0") : "";
}

function managerSessionPlan() {
  if (vanillaRequested()) return null;
  const explicit = requestedManager();
  if (explicit) return followsManagerSelection() && connected()
    ? { kind: "blocked", message: "Save this installation choice before starting with a different manager." }
    : { kind: "initialize", manager: explicit };
  if (!followsManagerSelection()) return connected() ? null : { kind: "initialize" };
  const selected = state?.manager_selection;
  if (selected?.status === "ready" && selected.selection && selected.root &&
      selected.root === state?.root && selected.manager === state.manager) {
    return { kind: "manager", root: selected.root, manager: selected.manager, selection: selected.selection };
  }
  if (selected?.status === "empty" || selected?.status === "ready" && !connected()) {
    return { kind: "initialize", manager: selected.manager };
  }
  return { kind: "blocked" };
}

function repairDuringSessionStart(plan) {
  if (!["vortex", "r2modman", "thunderstore"].includes(savedManager()) || installationEdited() ||
      vanillaRequested() || state?.game_open) return false;
  const inspection = selectedSetup();
  return Boolean(inspection?.automatic_repair) || savedManager() !== "thunderstore" && plan?.kind === "manager" &&
    !combinedVortexSetup(inspection) && !verifiedBridgeDependencies(inspection);
}

function vortexDeploymentIntent() {
  const selected = state?.manager_selection;
  const inspection = selectedSetup();
  if (savedManager() !== "vortex" || state.game_state !== "closed" || !closedForSetup() ||
      installationEdited() || vanillaRequested() || selected?.status !== "deploying" ||
      selected.manager !== "vortex" || !selected.root || selected.root !== state.root ||
      selected.selection || !selected.name || !/^[0-9a-f]{64}$/.test(selected.deploy_intent || "")) return "";
  if (!verifiedBridgeDependencies(inspection) || inspection.automatic_repair ||
      ["blocked", "pending"].includes(inspection.vortex_update?.phase) ||
      vortexUpdateReadError || vortexUpdateRequestError) return "";
  return selected.deploy_intent;
}

function setAdvancedOptions(open) {
  find("advanced-panel").hidden = !open;
  find("advanced-options").setAttribute("aria-expanded", String(open));
  if (open && connected()) {
    if (!library || Date.now() - lastLibraryRead > 5000) void readLibrary().catch(error => showNotice(error.message));
    if (!vortex && state.manager === "vortex") void fetchVortex();
  }
  drawSetup();
  render();
}

function drawSessionWorkspace(guestTask) {
  const managed = followsManagerSelection();
  const hosting = hostOwnsSession();
  const guest = !hosting && (guestTask.visible || Boolean(state?.game_open && state.lifecycle?.role === "guest"));
  const focused = document.activeElement;
  const advanced = find("advanced-options");
  const slot = find(managed || guest ? "session-advanced-actions" : "setup-advanced-actions");
  if (advanced.parentElement !== slot) {
    slot.append(advanced);
    if (focused === advanced) advanced.focus({ preventScroll: true });
  }
  const savedLists = find("profile-selection-controls");
  const listSlot = find(managed ? "advanced-panel" : "profile-list-slot");
  if (savedLists.parentElement !== listSlot) {
    if (managed) find("advanced-guest-details").after(savedLists);
    else listSlot.prepend(savedLists);
  }
  const compact = managed || guest;
  const advancedOpen = !find("advanced-panel").hidden;
  const profiles = find("inventory-toggle");
  const profileSlot = find("advanced-profile-tools");
  if (compact && profiles.parentElement !== profileSlot) profileSlot.prepend(profiles);
  else if (!compact && profiles.parentElement === profileSlot) find("mod-manager-toggle").before(profiles);
  find("session-workspace").classList.toggle("manager-session", compact);
  find("game-setup-card").hidden = compact && !advancedOpen;
  find("session-extra-tools").hidden = compact && !advancedOpen || guestJoining(guestTask);
  find("advanced-guest-details").hidden = hosting;
  find("guest-session-statistics").hidden = !guest;
  find("check-launch").hidden = Boolean(window.guestSession?.current()) || managed && !advancedOpen;
  const panel = find("manager-session-source");
  panel.hidden = !managed || guest;
  if (panel.hidden) return;
  const selection = state?.manager_selection;
  const manager = sessionManagerNames[selection?.manager] || sessionManagerNames[state?.manager] || "Mod manager";
  const name = selection?.name ? manager + " · " + selection.name : manager;
  const loaded = state?.game_open && state?.manager_loaded_selection;
  const different = loaded && (loaded.manager !== selection?.manager ||
    loaded.root !== selection?.root || loaded.selection !== selection?.selection);
  setText("manager-selection-label", (state?.game_open && (!loaded || different) ? "Selected for next start · " : "") + name);
  const loadedLabel = find("manager-loaded-label");
  loadedLabel.hidden = !state?.game_open || Boolean(loaded && !different);
  setText("manager-loaded-label", !state?.game_open ? "" : different ?
    "Loaded now · " + (sessionManagerNames[loaded.manager] || "Mod manager") + (loaded.name ? " · " + loaded.name : "") :
    loaded ? "" : "The running game has not confirmed a manager profile.");
  const status = selection?.status;
  const plan = managerSessionPlan();
  const statuses = {
    deploying: "Finish deploying the selected profile in " + manager + ".",
    unavailable: "Open " + manager + " and verify which profile is selected.",
    empty: "No profile is selected in " + manager + ". Player Sync can help set up this installation.",
  };
  const issue = plan?.message || (plan?.kind !== "manager" ? selection?.message : "") || statuses[status] ||
    (plan?.kind === "blocked" ? "Player Sync is waiting to confirm the selected manager profile." : "");
  const willRefreshVortex = status === "unavailable" && !plan?.message && !initializationStopped() &&
    selectedSetup()?.manager === "vortex" && selectedSetup()?.automatic_repair && repairDuringSessionStart(plan);
  const willDeployVortex = Boolean(vortexDeploymentIntent());
  const deploy = willDeployVortex ? "Host or Join will ask Vortex to deploy “" + selection.name + "” on this PC before launching." : "";
  // Changes awaiting deployment belong to the next launch. Keep the
  // running Host's loaded profile and session status visible at the menu.
  const nextVortexDeployment = hosting && state?.game_open && state.manager === "vortex" && status === "deploying";
  const report = (!hostWorkflowActive() || different) && !initializationPending() &&
    !willRefreshVortex && !nextVortexDeployment ? deploy || issue : "";
  setText("manager-selection-status", report);
  find("manager-review-setup").hidden = !report || Boolean(deploy) || plan?.kind !== "blocked";
}

function requestedManager() {
  const choice = find("manager").value;
  return explicitManager && Object.hasOwn(sessionManagerNames, choice) && choice !== savedManager() ? choice : "";
}

function needsInitialization() {
  return vanillaRequested() || Boolean(requestedManager()) || !connected() ||
    !followsManagerSelection() && !library?.active?.id;
}

function hasInitializationView() {
  return Boolean(initialization?.phase && initialization.phase !== "idle" &&
    initialization.generation !== initializationDismissed);
}

function initializationStopped() {
  return !initializationPending() && Boolean(vortexRecoveryRole || initializationError ||
    hasInitializationView() && ["blocked", "cancelled"].includes(initialization.phase));
}

function guestRouteRecovery(view = initialization) {
  return view?.role === "guest" && view.phase === "blocked" &&
    ["enable-steam-route", "switch-steam-route", "review-steam-route"].includes(view.recovery);
}

function verifiedBridgeReviewCurrent() {
  const check = verifiedBridgeCheck;
  const inspection = selectedSetup();
  return Boolean(check && hasInitializationView() && initialization.phase === "blocked" &&
    initialization.recovery === "review-bridge" && check.generation === initialization.generation &&
    check.root === state?.root && check.manager === state.manager && !installationEdited() &&
    check.selection === managerSelectionKey() && verifiedBridgeDependencies(inspection) && !inspection.action &&
    !["blocked", "pending"].includes(inspection.vortex_update?.phase));
}

function reviewedDeploymentRetry() {
  const previous = (initializationError ? initializationAttempt : initialization)?.deploy_intent ||
    initializationAttempt?.deploy_intent || "";
  if (!previous) return null;
  if (previous === vortexDeploymentIntent()) return { intent: previous, eligible: true };
  const ready = managerSessionPlan();
  // Once the worker has verified a deployment, it can subsequently block
  // for another reason such as a Steam route. Its new launch token must
  // still describe the selected profile before allowing the retry.
  const sameReadyProfile = ready?.kind === "manager" && initialization?.root === ready.root &&
    initialization.selection === ready.selection;
  return { intent: "", eligible: !initializationError && sameReadyProfile };
}

function sessionVortexInspection() {
  if (installationEdited() || initializationPending()) return null;
  const bridgeReview = hasInitializationView() && initialization.phase === "blocked" &&
    initialization.recovery === "review-bridge";
  const inspection = selectedSetup();
  if (inspection?.manager !== "vortex") return null;
  const context = Boolean(vortexRecoveryRole || bridgeReview);
  const actionReady = inspection.revision && vortexActionLabel(inspection.action);
  const showBeforeSession = !hostWorkflowActive() && !optionalSavedVortexUpdate(inspection) &&
    (actionReady && !inspection.automatic_repair && !vortexDeploymentIntent() ||
      vortexUpdatePending() || inspection.vortex_update?.phase === "blocked");
  return showBeforeSession || context && (combinedVortexSetup(inspection) ||
    inspection.vortex_update || inspection.installed_matches && vortexRecoveryRole) ? inspection : null;
}

function optionalSavedVortexUpdate(inspection) {
  return followsManagerSelection() && inspection?.action === "finish-vortex" &&
    verifiedBridgeDependencies(inspection) && !vortexRecoveryRole && !vortexUpdatePending() &&
    !(hasInitializationView() && initialization.phase === "blocked" && initialization.recovery === "review-bridge");
}

function initialGuestReady() {
  return hasInitializationView() && initialization.role === "guest" && initialization.phase === "guest-ready";
}

function preparedGuestSelection() {
  return initialization?.selection || initializationAttempt?.selection || "";
}

function guestReadySelectionMatches() {
  const selection = preparedGuestSelection();
  return !selection || state?.manager_selection?.status === "ready" &&
    selection === state.manager_selection.selection;
}

function retireStaleGuestSetup() {
  if (!steamGuestRequested || !initialGuestReady()) return;
  if (state?.manager_selection?.status !== "ready" || guestReadySelectionMatches()) return;
  const task = steamGuestTask();
  if (task.pending || task.guest?.admission === "connected" || task.hint?.phase === "connected") return;
  initializationDismissed = initialization.generation || "";
  initializationError = "The selected manager profile changed. Retry joining with the current profile.";
  initializationAttempt = { role: "guest", vanilla: false };
}

function vanillaGuestReady() {
  return initialGuestReady() && initialization.mode === "vanilla";
}

function gameReportsConnectedGuest(lifecycle) {
  return lifecycle?.source === "game" && lifecycle.role === "guest" &&
    lifecycle.phase === "connected" && lifecycle.admission === "connected";
}

function steamGuestTask() {
  if (hostOwnsSession() && !steamGuestRequested) return { visible: false, pending: false };
  if (steamGuestRequested && vanillaGuestReady()) return { visible: true, pending: false, key: "vanilla" };
  let guest = window.guestSession?.steamGuest?.();
  let hint = state?.steam_launch_hint;
  const preparation = window.steamSetup?.currentPreparation();
  const preparing = ["reviewing", "guestReview", "preparing", "launching"].includes(preparation?.phase);
  const departed = guest?.returnedToMenu === true && guest.generation &&
    guest.phase === "ended" && guest.admission === "disconnected" && !guest.retryPending;
  if (departed) {
    const freshHint = preparing || hint?.pending_launch === true ||
      ["requested", "confirmation", "game_unverified", "expired"].includes(hint?.phase);
    if (freshHint) {
      guest = null;
    } else if (hostOwnsSession()) {
      return { visible: false, pending: false };
    } else if (steamGuestReturnAcknowledged === guest.generation) {
      guest = hint = null;
    } else {
      const controls = state?.game_state === "closed" && !state.game_open;
      return { guest, hint, visible: !controls, pending: false, returnedToMenu: true, controls };
    }
  }
  const connectedUnverified = guest?.phase === "failed" && gameReportsConnectedGuest(state?.lifecycle);
  const key = [guest?.generation, guest?.phase, preparation?.generation, preparation?.phase, hint?.phase, connectedUnverified].join("|");
  const observed = Boolean(guest || preparation || hint?.phase && hint.phase !== "idle");
  const visible = steamGuestRequested || observed && key !== steamGuestDismissed;
  const terminal = guest ? ["failed", "ended"].includes(guest.phase) ||
    ["connected", "disconnected", "declined"].includes(guest.admission)
    : ["connected", "failed", "expired", "ended", "disconnected"].includes(hint?.phase);
  const pending = preparing || (guest ? !connectedUnverified && Boolean(guest.retryPending || !terminal)
    : Boolean(hint?.pending_launch ?? (hint?.phase && hint.phase !== "idle" && !terminal)));
  return { guest, hint, preparation, preparing, key, visible, pending, connectedUnverified };
}

function guestJoining(task) {
  if (!task?.visible || task.connectedUnverified) return false;
  if (task.preparing || task.guest) return task.pending;
  return ["requested", "confirmation", "game_unverified", "bridge_verified", "host_proof", "joining"].includes(task.hint?.phase);
}

function render() {
  void refreshNative();
  const installed = connected();
  const managed = followsManagerSelection();
  const managerPlan = managerSessionPlan();
  const session = window.guestSession?.current();
  const ready = window.guestSession?.ready();
  const active = library?.active;
  const starting = Boolean(requestedUntil);
  const hostingPending = hostLaunchPending();
  const hostOwned = hostOwnsSession();
  const requiredHostPlay = hostOwned && ready && session?.role === "host";
  const guestTask = steamGuestTask();
  const preparingGuest = guestTask.preparing;
  const initializing = initializationPending();
  const updatingVortex = vortexUpdatePending();
  const available = Boolean(state?.csrf && find("connection").classList.contains("online"));
  const setupMutable = closedForSetup() && !busy && !preparingGuest && available;
  drawSessionWorkspace(guestTask);

  setText("installation-status", installed
    ? (installationEdited() ? "Saved installation · " : "") + state.root
    : "Choose a mod manager and the installation you launch.");
  for (const control of find("installation-form").elements) control.disabled = !setupMutable;
  find("discard-installation").hidden = !pendingInstallationDraft();
  find("inspect-setup").disabled = busy || initializing || updatingVortex || !available;
  find("setup-action").disabled = !setupMutable;
  find("retry-provision").disabled = busy || hostingPending || initializing || updatingVortex || !available;
  const profiles = library?.profiles || [];
  const labels = profileOptionLabels(profiles, profile => profile.name, profile => profile.items?.length ?? 0,
    profile => profile.id === active?.id ? " · Active" : "");
  const entries = profiles.map((profile, index) => [profile.id, labels[index]]);
  updateOptions(find("profile"), [["", "Choose a profile"], ...entries], active?.id);
  const pending = pendingProfile();
  find("profile").disabled = !installed || !entries.length || !setupMutable;
  find("activate-profile").disabled = !installed || !pending || !setupMutable;
  find("create-profile").disabled = !installed || !library?.revision || !setupMutable;
  setText("profile-selection-label", managed ? "Saved Player Sync list" : "Active mod profile");
  setText("activate-profile", managed ? "Select for list tools" : "Activate profile");
  setText("profile-status", managed ?
    (active && !pending ? active.name + " is selected for optional list-based tools. Host and Play follow your mod manager." :
      "Optional for advanced list-based tools. Host and Play follow your mod manager.") :
    pending ? "Activate the selected profile to use these settings."
      : active ? active.name + " is active." : installed ? "Create a profile from your deployed mods." : "");
  drawProfileCleanup(setupMutable);

  const play = find("play");
  const provisioning = ["discovering", "checking", "applying"].includes(setup?.provision?.phase);
  const suggestionHold = window.suggestedUpdates?.launchHold() || "";
  const suggestionsPending = Boolean(suggestionHold);
  const suggestionRecovery = hasInitializationView() && initialization.recovery === "review-suggestions";
  const reviewAdvisory = Boolean(window.suggestedUpdates?.viewerAdvisory());
  const suggestionCue = available && !guestTask.visible && !hostOwned && !initializing && !state?.game_open &&
    (suggestionHold === "review" && !suggestionRecovery || reviewAdvisory);
  find("launch-suggestion").hidden = !suggestionCue;
  setText("launch-suggestions-review", reviewAdvisory ? "Optional · Review Interplanetary Inventory Viewer" :
    "Review Suggested Mods and Patches");
  const launchBlocked = !available || suggestionsPending || busy || preparingGuest || guestTask.visible || !installed ||
    starting || hostingPending || initializing || updatingVortex || state?.game_open || state?.game_state === "unknown" ||
    state?.game_state === "checking" || provisioning;
  play.disabled = launchBlocked || (session ? !ready : managed ? managerPlan?.kind !== "manager" : !active || pending);
  play.classList.toggle("primary", !managed);
  find("compare-host").disabled = launchBlocked || Boolean(session) || !active || pending;
  play.textContent = state?.game_open ? "Game running" : hostingPending ? "Preparing to host…" : starting ? "Waiting for Steam…" : "Play";
  find("check-launch").disabled = play.disabled;
  const status = state?.game_state === "unknown" ? "Game status could not be verified. Check Steam and wait for the next scan."
    : state?.game_open ? "Planet Crafter is running."
    : suggestionHold === "checking" ? "Checking for suggested mods and patches."
    : suggestionHold === "deploying" ? "Wait for the update to finish before playing."
    : suggestionHold === "review" ? (suggestionCue ? "" : "Review Suggested Mods and Patches before playing.")
    : hostingPending ? "Follow the host launch progress above."
    : initializing ? "Follow the session setup progress above."
    : updatingVortex ? "Wait for Vortex to finish updating before playing."
    : preparingGuest ? "Receiving your host’s mods before opening Planet Crafter."
    : starting ? "Steam received the launch request."
    : provisioning ? "Checking dependencies before launch."
    : session ? (ready ? "The session files are verified. Select Play to launch." : "Wait for the session files to be ready before launching.")
    : launchResult?.message || (managed ? "" : active ? "Play checks your installed mods before starting." : "Activate a profile to play.");
  setText("launch-status", status);
  find("launch-status").hidden = guestTask.visible || hostOwned && !requiredHostPlay;
  find("launch-status").closest(".launch").dataset.steamGuest = String(guestTask.visible);
  find("launch-status").closest(".launch").dataset.hostOwned = String(hostOwned && !requiredHostPlay);
  find("local-launch-actions").hidden = guestTask.visible || hostOwned && !requiredHostPlay;
  find("local-compare-tools").hidden = guestTask.visible;
  find("session-start-actions").hidden = guestTask.visible || hostOwned;
  const cleanGames = setup?.candidates?.filter(candidate => candidate.game_folder && candidate.uninitialized) || [];
  find("vanilla-option").hidden = guestTask.visible || hostOwned || cleanGames.length !== 1;
  find("play-without-mods").disabled = !setupMutable || provisioning || !initialization || initializationReadFailed;
  const choice = requestedManager();
  const managerOptions = [...new Set([...initializationManagers, choice])]
    .filter(id => id !== savedManager() && Object.hasOwn(sessionManagerNames, id));
  const currentManager = sessionManagerNames[savedManager()] || "selected installation";
  updateOptions(find("session-manager"), [
    ["", connected() ? "Current setup · " + currentManager : "Detect automatically"],
    ...managerOptions.map(id => [id, sessionManagerNames[id]]),
  ]);
  find("session-manager").value = choice;
  find("session-manager-option").hidden = guestTask.visible || hostOwned || managed ||
    (!choice && managerOptions.length < (connected() ? 1 : 2));
  find("session-manager").disabled = !setupMutable || initializationReadFailed || vanillaRequested() || provisioning;
  const firstRun = needsInitialization();
  const automaticRepair = repairDuringSessionStart(managerPlan) || Boolean(vortexDeploymentIntent());
  const repair = automaticRepair || !installationEdited() && combinedVortexSetup(selectedSetup());
  const manageJoin = managerPlan?.kind === "manager" || managerPlan?.kind === "initialize" || repair;
  const canPrepareGuest = setupMutable || Boolean(state?.game_open && managerPlan?.kind === "manager");
  setText("steam-guest-open-label", vanillaRequested() || state?.game_open ? "Join through Steam" : "Join a session");
  find("steam-guest-open").disabled = suggestionsPending || guestTask.visible || guestTask.connectedUnverified ||
    !available || preparingGuest || hostingPending || starting || busy || initializing || updatingVortex || Boolean(session) ||
    (managerPlan?.kind === "blocked" && !repair) ||
    ((firstRun || manageJoin) && (!canPrepareGuest || !initialization || initializationReadFailed || provisioning));
  drawSessionRole(session, true, guestTask);
  drawSteamReadiness();
  drawSteamGuest(guestTask);
  // A previous installation's receipt can outlive several launches. A new
  // player at the menu has no invitation to retry. Keep actual refusals live.
  const failedInvite = guestTask.guest?.phase === "failed" ||
    (!guestTask.guest && ["expired", "failed"].includes(guestTask.hint?.phase));
  drawCompatibility(!failedInvite || guestTask.pending || guestTask.connectedUnverified ||
    guestTask.returnedToMenu || hostWorkflowActive() || Boolean(state?.game_open && state.lifecycle?.role === "host"));

  renderDesktopUpdate();
  drawRuntimeModStatus();
  const workflowReports = find("workflow-reports");
  // Keep the user's selection visible while the monitor saves it.
  if (!busy) workflowReports.checked = Boolean(state?.workflow_reports);
  workflowReports.disabled = busy || !state?.csrf || (!state.workflow_reports_available && !state.workflow_reports);
  const count = name => state?.stats?.find(stat => stat.name === name)?.count || 0;
  const acknowledged = count("Workflow reports acknowledged");
  const inGame = count("In-game reports acknowledged");
  const withDiagnostics = count("Mod diagnostics acknowledged");
  const startup = count("Startup mod diagnostics acknowledged");
  const unconfirmed = count("In-game report sends failed") + count("Startup mod diagnostics sends failed");
  const blocked = count("In-game reports blocked") + count("Mod diagnostics rejected");
  const discarded = count("Startup mod diagnostics discarded");
  const reports = (number, category) => number + " " + category + (number === 1 ? " report" : " reports");
  setText("mod-report-counts", !state?.csrf ? "Waiting for the desktop connection." :
    "Since Player Sync started, the service received " + reports(inGame, "in-game") + " (" +
    withDiagnostics + " with diagnostics) and " + reports(startup, "startup") + "." +
    (unconfirmed ? " Unconfirmed sends · " + unconfirmed + "." : "") +
    (blocked ? " Blocked reports · " + blocked + "." : "") +
    (discarded ? " Discarded startup checks · " + discarded + "." : ""));
  setText("workflow-reports-status", !state?.csrf ? "" :
    !state.workflow_reports_available ? "The official Player Sync service is required." :
    state.workflow_reports ? acknowledged + " reports acknowledged since Player Sync started." : "Sharing is off.");
  const support = state?.remote_support_shortcut;
  const showSupport = Boolean(state?.csrf && (support?.configured || support?.hidden));
  find("support-shortcut").hidden = !showSupport;
  find("support-shortcut-open").hidden = Boolean(support?.hidden);
  find("support-shortcut-hide").hidden = Boolean(support?.hidden);
  find("support-shortcut-reset").hidden = !support?.hidden;
  for (const id of ["support-shortcut-open", "support-shortcut-hide", "support-shortcut-reset"]) {
    find(id).disabled = busy || !showSupport;
  }
  setText("support-shortcut-status", !showSupport ? "" : support.hidden ?
    "Shortcut hidden for this profile. You can still open Remote support from Repairs." :
    "Shown because local research recording and automatic error reporting are configured. You approve each support session.");

  find("vortex-panel").hidden = !installed || state.manager !== "vortex";
  find("read-vortex").disabled = busy;
  canCaptureVortex();
  window.guestSession?.render(Boolean(state?.csrf && installed && !starting &&
    !["checking", "unknown"].includes(state?.game_state)), Boolean(active && !pending),
    suggestionsPending || hostingPending || preparingGuest || guestTask.visible || busy || initializing || updatingVortex, guestTask.visible);
  if (guestTask.visible || guestTask.returnedToMenu || hostOwned && (!session || requiredHostPlay)) find("guest-session-status").hidden = true;
  if (guestJoining(guestTask) && guestTask.guest?.phase !== "reviewing") find("guest-session-details").hidden = true;
  if ((initializationStopped() || managed) && !session) {
    find("guest-session-status").hidden = true;
  } else if (!installed && !session && !guestTask.visible) {
    setText("guest-session-status", "Choose Host a session or Join a session to set up the game.");
  }
  const hostStart = find("guest-session-host");
  hostStart.disabled = suggestionsPending || guestTask.visible || !setupMutable || provisioning ||
    (managerPlan?.kind === "manager" && !automaticRepair ? false :
      managerPlan?.kind === "initialize" || !managerPlan && firstRun || repair ? !initialization || initializationReadFailed :
      managerPlan?.kind === "blocked" || pending || !window.guestSession?.canStart());
  drawHostLaunch();
  drawInitialization(guestTask);
  window.suggestedUpdates?.draw();
  publishDesktopInputState();
}

function drawSessionRole(session, available = true, steamTask) {
  if (available && guestJoining(steamTask)) {
    setText("session-role", "Joining through Steam");
    return;
  }
  const lifecycle = available ? state?.lifecycle : null;
  if (available && steamTask?.returnedToMenu && !gameReportsConnectedGuest(lifecycle)) {
    setText("session-role", steamTask.visible ? "Guest session ended" : "");
    return;
  }
  const initialHost = hasInitializationView() && initialization.role === "host";
  const hosting = hostLaunch?.phase === "hosting" || lifecycle?.source === "game" && lifecycle.role === "host";
  if (available && !hosting && !gameReportsConnectedGuest(lifecycle)) {
    if (hostLaunchPending() || initializationPosting === "host" || initialHost && initializationWorking()) {
      setText("session-role", "Preparing to host");
      return;
    }
    if (hostLaunch?.phase === "ready" || initialHost && initialization.phase === "host-ready") {
      setText("session-role", "Host · Waiting for a world");
      return;
    }
  }
  if (available && hostLaunch?.phase === "hosting" && (!lifecycle?.role || lifecycle.role === "unassigned")) {
    setText("session-role", "Session role · Host");
    return;
  }
  const role = lifecycle?.role || (available && session?.role) || "unassigned";
  const roles = { unassigned: "Unassigned", solo: "Solo", host: "Host", guest: "Guest" };
  const admission = {
    unconfirmed: role === "guest" ? "World entry unconfirmed" : "",
    pending: "Waiting to enter the world",
    connected: "Connected to the world",
    declined: "Entry declined",
  };
  const parts = ["Session role · " + (roles[role] || roles.unassigned)];
  if (!available) parts.push("Status unavailable");
  else if (role === "guest" && admission[lifecycle?.admission]) parts.push(admission[lifecycle.admission]);
  if (lifecycle?.reason && !(role === "unassigned" && initializationStopped()) &&
      !(role === "guest" && lifecycle.admission === "connected")) parts.push(lifecycle.reason);
  if (role === "guest") {
    // Read the settings and world from the same desktop snapshot. The
    // session dialog can still be showing an offer retired by a game join.
    const current = state?.guest_session;
    const settings = current?.role === "guest" && window.guestSession?.hostSettingsText(current);
    // A verified session with no shared settings has no settings label.
    // An unrelated game connection or a retired offer still needs the warning.
    const verifiedEmpty = current?.role === "guest" && current.phase === "running" &&
      current.admission === "connected" && current.hostSettings?.count === 0 &&
      ["matched", "staged"].includes(current.hostSettings.status);
    if (steamTask?.connectedUnverified) {
      parts.push("Session verification failed");
    } else if (settings && (!current.steamInvite || !steamTask?.visible)) {
      parts.push(settings);
    } else if (!settings && !verifiedEmpty && gameReportsConnectedGuest(lifecycle)) {
      parts.push("Host settings unverified. Ask the host to send a fresh Steam invitation.");
    }
  }
  setText("session-role", parts.join(" · "));
}

window.sessionOnboarding = { render };

async function readLibrary() {
  const root = state?.root;
  const manager = state?.manager;
  const writeGeneration = libraryWriteGeneration;
  const selection = managerSelectionKey();
  const key = JSON.stringify([root, manager, selection, writeGeneration]);
  if (libraryRead?.key === key) return libraryRead.promise;
  const promise = (async () => {
    const next = connected() ? await request("/api/modpack-profiles") : null;
    if (writeGeneration !== libraryWriteGeneration || root !== state?.root || manager !== state?.manager ||
        selection !== managerSelectionKey()) return;
    library = next;
    lastLibraryRead = Date.now();
    render();
  })();
  libraryRead = { key, promise };
  try {
    await promise;
  } finally {
    if (libraryRead?.promise === promise) libraryRead = null;
  }
}

async function refresh(forceLibrary = false) {
  if (reading) return;
  reading = true;
  const launchRequest = hostLaunchRequest;
  try {
    const next = await request("/api/state");
    const installationChanged = next.root !== state?.root || next.manager !== state?.manager;
    const selectionChanged = managerSelectionKey(next) !== managerSelectionKey();
    const changed = installationChanged || selectionChanged;
    const launchChanged = next.game_open !== state?.game_open;
    const adoptInstallation = !state || !installationDraftEdited || !installationEdited() ||
      find("manager").value === next.manager && !find("installation").value.trim();
    state = next;
    retireStaleGuestSetup();
    if (changed) void window.suggestedUpdates?.check();
    window.modManager?.stateChanged(changed, launchChanged);
    window.liveRepairs?.stateChanged(changed, launchChanged);
    if (launchRequest === hostLaunchRequest) hostLaunch = state.host_launch || null;
    setText("connection", "Local app connected");
    find("connection").classList.add("online");
    void readAssistant();
    void readProfileInventory();
    void readInitialization();
    if (changed) {
      libraryWriteGeneration++;
      library = vortex = launchResult = setup = null;
      nativeCatalog = nativeRoot = null;
      if (!hostLaunchError) dismissHostLaunchFailure();
      if (installationChanged) steamGuestDismissed = "";
      if (adoptInstallation) {
        installationDraftEdited = explicitManager = false;
        find("manager").value = savedManager();
        find("installation").value = state.root || "";
        if (installationChanged) find("installation-options").open = !state.root;
        setText("discovery-status", "");
      }
      setupCheck = "";
      vortexUpdateReadError = "";
      vortexUpdateRequestError = "";
      vortexRecoveryRole = "";
      verifiedBridgeCheck = null;
      find("setup-handoff").hidden = true;
      find("profile").replaceChildren();
      delete find("profile").dataset.options;
      for (const id of ["profile-to-manage", "profile-backup"]) {
        find(id).replaceChildren();
        delete find(id).dataset.options;
      }
      find("profile-restore-name").value = "";
      profileCleanupFeedback();
      if (profileDraft) {
        find("save-profile").disabled = true;
        profileError("The selected installation or manager profile changed. Close this review and check the new selection.");
      }
      drawSetup();
      drawVortex();
    }
    if (state.game_open || (requestedUntil && Date.now() >= requestedUntil)) {
      if (!state.game_open) launchResult = { message: "Steam launch was not confirmed. Check Steam before retrying." };
      requestedUntil = 0;
    }
    const advancedOpen = !find("advanced-panel").hidden;
    const usesSavedLists = !followsManagerSelection() || advancedOpen || Boolean(window.guestSession?.current());
    if (forceLibrary || usesSavedLists && (changed || (connected() && Date.now() - lastLibraryRead > 5000 && !profileDraft && !busy))) {
      await readLibrary();
    }
    render();
    if (changed && advancedOpen && connected() && state.manager === "vortex") void fetchVortex();
    if (changed && !state.root && !installationEdited()) void discoverInstallations(true);
    const provision = setup?.provision;
    const update = vortexUpdateView();
    const setupInterval = update?.phase === "pending" ? 1500
      : ["discovering", "checking", "applying", "waiting"].includes(provision?.phase) ? 5000 : 15000;
    if (((changed || launchChanged || forceLibrary) && connected()) ||
        ((provision || update || combinedVortexSetup(setup)) && !busy &&
          Date.now() - lastSetupRead >= setupInterval)) void readSetupForSteam();
    if ((state.game_open || readPlay) && !window.guestSession?.current() && !busy) await fetchPlay();
  } catch (error) {
    setText("connection", "Local app unavailable");
    find("connection").classList.remove("online");
    if (!find("assistant-panel").hidden) {
      assistantReadError = "Could not read assistant status. Retrying…";
      drawAssistant();
    }
    if (!find("inventory-panel").hidden) {
      inventoryReadError = "Could not read the profile inventory. Retrying…";
      drawProfileInventory();
    }
    drawSessionRole(null, false);
    find("guest-session-host").disabled = find("host-launch-cancel").disabled = true;
    find("steam-guest-open").disabled = true;
    drawInitialization();
    find("play-without-mods").disabled = true;
    find("session-manager").disabled = true;
    if (!find("steam-guest-task").hidden) setText("steam-guest-next", "Player Sync is reconnecting. Wait for current invitation status.");
    if (!state) setText("launch-status", error.message);
  } finally {
    reading = false;
  }
}

async function readInitialization() {
  if (initializationReading || initializationPosting) return;
  initializationReading = true;
  const revision = initializationRequest;
  const discover = Date.now() - lastManagerDiscovery > 15000;
  try {
    const next = await request(discover ? "/api/initialization?managers=1" : "/api/initialization");
    if (revision !== initializationRequest) return;
    if (discover) {
      initializationManagers = next.managers || [];
      lastManagerDiscovery = Date.now();
    }
    const guestExited = steamGuestRequested && initialGuestReady() && next.phase === "idle";
    const repairAdvanced = initialization?.phase === "repairing" && next.phase !== "repairing";
    initialization = next;
    initializationReadFailed = false;
    if (repairAdvanced && connected()) void readSetupForSteam();
    if (guestExited) {
      const task = steamGuestTask();
      if (!task.pending) {
        steamGuestRequested = false;
        steamGuestDismissed = task.key;
      }
    }
  } catch {
    if (revision !== initializationRequest) return;
    initializationReadFailed = true;
  } finally {
    initializationReading = false;
    render();
  }
}

function drawInitialization(steamTask = steamGuestTask()) {
  const messages = {
    checking: "Checking the Steam installation and mod managers.",
    preparing: "Preparing the game setup.",
    repairing: "Updating Player Sync for the selected profile.",
    launching: "Starting Planet Crafter through Steam.",
    "host-ready": "Open a multiplayer world in Planet Crafter.",
    "guest-ready": "Choose Play Game on your friend’s Steam invitation.",
    blocked: "Player Sync could not prepare the game.",
    cancelled: "Session setup cancelled.",
  };
  const postingMessage = initializationPosting === "cancel" ? "Requesting cancellation…" : "Checking game setup…";
  const hostStatusVisible = initialization?.mode === "managed" && initialization.phase === "host-ready" &&
    ["ready", "hosting"].includes(hostLaunch?.phase);
  const routeRecovery = hasInitializationView() && guestRouteRecovery();
  const showView = hasInitializationView() && !hostStatusVisible && !routeRecovery &&
    !((steamGuestRequested || steamTask.returnedToMenu) && initialGuestReady());
  const suggestionsRecovery = showView && initialization.recovery === "review-suggestions";
  const suggestionHold = window.suggestedUpdates?.launchHold() || "";
  const inspection = sessionVortexInspection();
  const updateLabel = inspection?.revision && vortexActionLabel(inspection.action);
  const availableUpdate = Boolean(updateLabel);
  const bridgeVerified = verifiedBridgeReviewCurrent();
  const updated = vortexSetupVerified(inspection) || bridgeVerified;
  const activeUpdate = vortexUpdatePending() || vortexUpdateReadError || vortexUpdateRequestError ||
    inspection?.vortex_update?.phase === "blocked";
  const nextAction = availableUpdate && !activeUpdate ? inspection.reason : "";
  const updateMessage = inspection && (nextAction || (updated && inspection.vortex_update?.phase !== "settled" ?
    "Vortex dependencies are verified." : vortexUpdateMessage() || inspection.reason ||
      inspection.bridge_update?.message || "Review the Vortex dependencies for this profile."));
  const suggestionMessage = suggestionsRecovery && (suggestionHold === "deploying" ? "Wait for the update to finish." :
    suggestionHold ? initialization.message || "Review Suggested Mods and Patches before starting." :
      "Retry with the current profile when ready.");
  const readyHost = initialization?.phase === "host-ready" && initialization.mode === "managed"
    ? "Open a multiplayer world in Planet Crafter, then choose Invite friends." : "";
  const message = (initializationPosting && postingMessage) || initializationError || suggestionMessage || updateMessage ||
    (initializationReadFailed && (needsInitialization() || initializationWorking()) && "Session setup status unavailable. Retrying…") ||
    (showView && (bridgeVerified ? "The matching Player Sync bridge is verified for this profile." :
        readyHost || initialization.message || messages[initialization.phase]));
  find("initialization").hidden = !message;
  setText("initialization-status", message || "");
  const updateError = inspection && !updated && (vortexUpdateReadError || vortexUpdateRequestError ||
    inspection.vortex_update?.phase === "blocked");
  find("initialization-status").classList.toggle("field-error", Boolean(initializationError || updateError ||
    !inspection && showView && initialization.phase === "blocked" && !bridgeVerified));
  const cancel = find("initialization-cancel");
  const useVortex = find("initialization-use-vortex");
  const updateVortex = find("initialization-update-vortex");
  const review = find("initialization-review");
  const reviewSuggestions = find("initialization-review-suggestions");
  const retry = find("initialization-retry");
  const back = find("initialization-back");
  const role = vortexRecoveryRole || (initializationError ? initializationAttempt?.role : initialization?.role);
  const recoverable = ["guest", "host"].includes(role) && !initializationPending() &&
    Boolean(vortexRecoveryRole || initializationError || showView && initialization.phase === "blocked");
  const deploymentRetry = recoverable ? reviewedDeploymentRetry() : null;
  const recovery = vortexRecoveryRole ? "review-bridge" : initializationError ? "" : initialization?.recovery;
  cancel.hidden = !showView || !initialization.can_cancel || !initialization.generation;
  useVortex.hidden = !recoverable || recovery !== "use-vortex";
  updateVortex.hidden = !availableUpdate || hostWorkflowActive() || initializationPending() ||
    vortexUpdatePending() || Boolean(vortexUpdateReadError);
  if (availableUpdate) updateVortex.textContent = updateLabel;
  review.hidden = !recoverable || recovery === "use-vortex" || routeRecovery || suggestionsRecovery || availableUpdate ||
    vortexUpdatePending() || Boolean(updated);
  review.textContent = recovery === "review-bridge" ? "Review Player Sync bridge" : "Review installation";
  reviewSuggestions.hidden = !recoverable || !suggestionsRecovery || suggestionHold !== "review";
  retry.hidden = !recoverable || recovery === "use-vortex" || routeRecovery ||
    suggestionsRecovery && Boolean(suggestionHold) || Boolean(inspection && !updated);
  retry.textContent = role === "guest" ? "Retry joining" : "Retry hosting";
  retry.classList.toggle("primary", Boolean(updated));
  back.hidden = vortexRecoveryRole !== "host" || vortexUpdatePending();
  back.disabled = busy;
  find("initialization-actions").hidden = [cancel, useVortex, updateVortex, review, reviewSuggestions, retry, back].every(control => control.hidden);
  find("initialization").classList.toggle("prerequisite-card", !updateVortex.hidden);
  const unavailable = busy || initializationReadFailed || !state?.csrf ||
    !find("connection").classList.contains("online");
  cancel.disabled = unavailable;
  updateVortex.disabled = unavailable || !closedForSetup() || Boolean(vortexUpdateReadError || steamTask.preparing);
  const mayRetryInGame = role === "guest" && state?.game_open && managerSessionPlan()?.kind === "manager";
  useVortex.disabled = retry.disabled = unavailable || !closedForSetup() && !mayRetryInGame ||
    Boolean(steamTask.preparing || window.suggestedUpdates?.launchBlocked()) ||
    ["discovering", "checking", "applying"].includes(setup?.provision?.phase);
  retry.disabled ||= deploymentRetry?.eligible === false ||
    managerSessionPlan()?.kind === "blocked" && !deploymentRetry?.intent;
  retry.title = deploymentRetry?.eligible === false
    ? "Check the current Vortex selection, then start again from Host or Join."
    : "";
  review.disabled = unavailable;
  reviewSuggestions.disabled = busy || !state?.csrf || !find("connection").classList.contains("online");
  drawVortexUpdateStatus();
}

async function changeInitialization(action, vanilla = false, manager = requestedManager(), deployIntent = "") {
  if (busy || initializationPosting) return;
  if (action !== "cancel" && window.suggestedUpdates?.launchBlocked()) return;
  if (action === "cancel" && (!initialization?.can_cancel || !initialization.generation)) return;
  const body = action === "cancel" ? { action, generation: initialization.generation }
    : vanilla ? { action, vanilla } : manager ? { action, manager } : { action };
  if (deployIntent) {
    if (deployIntent !== vortexDeploymentIntent() || vanilla || !["host", "guest"].includes(action)) return;
    body.manager = "vortex";
    body.deploy_intent = deployIntent;
  }
  const managerPlan = managerSessionPlan();
  if (["host", "guest"].includes(action) && !vanilla &&
      (body.manager || managerPlan?.kind === "initialize" || followsManagerSelection())) body.source = "manager";
  if (action !== "cancel") {
    const selection = !deployIntent && body.source === "manager" && managerPlan?.kind === "manager" ? managerPlan.selection : "";
    if (selection) body.selection = selection;
    initializationAttempt = { role: action, vanilla, selection, deploy_intent: deployIntent,
      root: state?.root, manager: body.manager || savedManager() };
    verifiedBridgeCheck = null;
  }
  initializationPosting = action;
  initializationError = "";
  initializationDismissed = "";
  initializationRequest++;
  await run(async () => {
    try {
      initialization = await mutate("/api/initialization", body);
      initializationReadFailed = false;
    } catch (error) {
      initializationError = error.message;
    } finally {
      initializationPosting = "";
    }
  });
}

function dismissInitialization() {
  initializationDismissed = initialization?.generation || "";
  initializationError = "";
  initializationAttempt = null;
  vortexRecoveryRole = "";
  verifiedBridgeCheck = null;
}

function drawHostLaunch() {
  const headings = {
    checking: "Checking the active profile and launch options.",
    starting: "Starting Planet Crafter.",
    verifying: "Waiting for the game bridge and loaded mod inventory.",
    unverified: "Planet Crafter opened. The loaded host profile is still unconfirmed.",
    ready: "Open a multiplayer world in Planet Crafter, then choose Invite friends.",
    hosting: "In Planet Crafter, choose Invite friends to send a Steam invitation.",
    failed: "Could not start the host game.",
    cancelled: "Host launch cancelled.",
  };
  const pending = hostLaunchPosting === "start" ? "Requesting host launch…"
    : hostLaunchPosting === "cancel" ? "Requesting cancellation…" : "";
  const staleFailure = ["failed", "cancelled"].includes(hostLaunch?.phase) &&
    hostLaunchDismissed === (hostLaunch.generation || "");
  const suppress = steamGuestTask().visible || Boolean(vortexRecoveryRole);
  const message = !suppress && (pending || hostLaunchError ||
    (!staleFailure && headings[hostLaunch?.phase] &&
      (["ready", "hosting"].includes(hostLaunch.phase) ? headings[hostLaunch.phase] :
        hostLaunch.message || headings[hostLaunch.phase])));
  find("host-launch").hidden = !message;
  setText("host-launch-status", message || "");
  const managers = { manual: /[\\/]Managed[\\/]profiles[\\/]/i.test(state?.root || "") ? "PlayerSync library" : "Manual installation", r2modman: "r2modman", thunderstore: "Thunderstore Mod Manager",
    vortex: "Vortex", modconfmenu: "ModConfMenu" };
  const manager = managers[hostLaunch?.manager || state?.manager];
  find("host-launch-manager").hidden = !manager || followsManagerSelection();
  setText("host-launch-manager", manager ? "Game setup · " + manager : "");
  const key = JSON.stringify(hostLaunch?.plan || null);
  if (key !== hostLaunchPlanKey) {
    hostLaunchPlanKey = key;
    describePlan(find("host-launch-review"), hostLaunch?.plan);
  }
  const cancel = find("host-launch-cancel");
  cancel.hidden = !hostLaunch?.can_cancel || !hostLaunch.generation;
  cancel.disabled = busy || !state?.csrf;
  const repair = find("host-launch-repair");
  repair.hidden = !message || Boolean(pending) || staleFailure || hostLaunch?.phase !== "failed" || !hostLaunch.repair;
}

function dismissHostLaunchFailure() {
  hostLaunchError = "";
  if (["failed", "cancelled"].includes(hostLaunch?.phase)) hostLaunchDismissed = hostLaunch.generation || "";
}

async function changeHostLaunch(action) {
  const control = find(action === "start" ? "guest-session-host" : "host-launch-cancel");
  if (busy || control.hidden || control.disabled) return;
  if (action === "start" && window.suggestedUpdates?.launchBlocked()) return;
  const selected = managerSessionPlan();
  if (action === "start" && (steamGuestTask().visible || !closedForSetup() ||
      (selected ? selected.kind !== "manager" : !library?.active?.id || !library.revision || !window.guestSession?.canStart()))) return;
  if (action === "cancel" && (!hostLaunch?.generation || !hostLaunch.can_cancel)) return;
  const input = action === "start"
    ? selected?.kind === "manager" ? { action, source: "manager", root: selected.root, manager: selected.manager, selection: selected.selection }
      : { action, root: state.root, revision: library.revision, profile: library.active.id }
    : { action, generation: hostLaunch.generation };
  hostLaunchPosting = action;
  await run(async () => {
    hostLaunchError = "";
    if (action === "start") hostLaunchDismissed = null;
    hostLaunchRequest++;
    try {
      hostLaunch = await mutate("/api/host-launch", input);
    } catch (error) {
      hostLaunchError = error.message;
    } finally {
      hostLaunchRequest++;
      hostLaunchPosting = "";
    }
  });
}


let guestPackageRenderKey = "";
let guestPackageSelection;

function drawGuestPackages(guest) {
  const recovery = guest?.phase === "failed" && !guest.retryPending ? guest.packageRecovery : null;
  const panel = find("guest-package-recovery");
  const audit = find("guest-package-audit");
  panel.hidden = !recovery?.rows?.length;
  if (panel.hidden) {
    audit.hidden = true;
    guestPackageRenderKey = "";
    return;
  }
  const checking = ["checking", "waiting"].includes(recovery.phase);
  const mutable = Boolean(state?.csrf) && !busy && connected();
  const available = row => row.archiveSize > 0 && !["verified", "manifest-mismatch"].includes(row.status);
  const canDownload = recovery.rows.some(row => available(row) && !row.localArchiveOnly);
  const start = find("guest-package-start");
  start.hidden = checking || !recovery.rows.some(available);
  start.disabled = !mutable;
  setText("guest-package-start", canDownload ? "Get missing mods" : "Check Downloads");
  const cancel = find("guest-package-cancel");
  cancel.hidden = !checking;
  cancel.disabled = !mutable;
  const phases = {
    idle: canDownload ? "Get the missing mods to prepare this installation for the host."
      : "Check Downloads or choose matching ZIPs for the required packages.",
    checking: canDownload ? "Checking Downloads and authorized Nexus Mods sources."
      : "Checking Downloads for matching ZIPs.",
    waiting: "Save the matching ZIP to Downloads, or choose it here. Player Sync will verify it.",
    cancelled: "Package acquisition cancelled. You can check again.",
    timeout: "The archive check timed out. You can search Downloads again or choose the matching ZIP.",
    review: "Review the remaining packages before accepting another invitation.",
    ready: "Packages verified. Close Planet Crafter if it is still at the main menu, then accept a fresh Steam invitation from the host.",
  };
  setText("guest-package-status", phases[recovery.phase] || phases.idle);
  const key = JSON.stringify([guest.generation, recovery.rows, mutable]);
  if (key === guestPackageRenderKey) return;
  guestPackageRenderKey = key;
  const details = {
    verified: "Verified and ready.",
    manual: "Install the same complete package as the host in this installation.",
    "archive-mismatch": "That ZIP does not match the reviewed package.",
    "manifest-mismatch": "The reviewed ZIP differs from the host package. Verify the host’s files.",
    "archive-rejected": "Player Sync could not save the verified ZIP. Check storage and try again.",
  };
  const reasons = {
    missing: "Missing from this installation.",
    incomplete: "The installed package is incomplete.",
    changed: "The installed files differ from the host’s package.",
  };
  const auditRows = [];
  find("guest-package-list").replaceChildren(...recovery.rows.map(row => {
    const item = create("li", "fields");
    item.append(create("strong", "", [row.name, row.version].filter(Boolean).join(" ")));
    item.append(create("p", "hint", details[row.status] || reasons[row.reason] || "A matching package is required."));
    if (available(row)) {
      if (row.localArchiveOnly) item.append(create("p", "hint", "Requires a matching local ZIP."));
      const actions = create("div", "actions");
      if (row.sourceUrl) {
        const label = row.localArchiveOnly ? "Open " + row.name + " files on Nexus Mods" : "Get " + row.name + " on Nexus Mods";
        actions.append(setupLink(label, row.sourceUrl));
      }
      const choose = button("Choose ZIP", () => {
        guestPackageSelection = { id: row.id, size: row.archiveSize, generation: guest.generation };
        find("guest-package-file").click();
      });
      choose.disabled = !mutable;
      choose.setAttribute("aria-label", "Choose ZIP for " + row.name);
      actions.append(choose);
      item.append(actions);
      const checksum = create("li", "fields");
      checksum.append(create("strong", "", row.name),
        create("span", "hint", `Archive checksum · ${Math.ceil(row.archiveSize / 1024)} KiB`),
        create("code", "guest-package-digest", row.archiveSHA256));
      auditRows.push(checksum);
    }
    return item;
  }));
  find("guest-package-audit-list").replaceChildren(...auditRows);
  audit.hidden = !auditRows.length;
}

function changeGuestPackages(action) {
  const generation = steamGuestTask().guest?.generation;
  if (!generation) return;
  void run(() => mutate("/api/guest-packages", { action, generation }));
}

function uploadGuestPackage(file, selection) {
  if (!file || !selection || steamGuestTask().guest?.generation !== selection.generation) return;
  void run(async () => {
    if (file.size !== selection.size) throw new Error("This ZIP does not match the expected archive size.");
    pendingDesktopWrites++;
    try {
      const response = await fetch("/api/guest-packages/zip", {
        method: "POST",
        cache: "no-store",
        signal: AbortSignal.timeout(30000),
        headers: {
          "Content-Type": "application/zip",
          "X-CSRF-Token": state.csrf,
          "X-Session-Generation": selection.generation,
          "X-Package-ID": selection.id,
        },
        body: file,
      });
      const data = await response.json().catch(() => null);
      if (!response.ok || !data) throw new Error(data?.error || "Player Sync could not check this ZIP.");
    } finally {
      pendingDesktopWrites--;
    }
  });
}

function drawSteamGuest(task) {
  const { guest, hint, preparation, connectedUnverified } = task;
  const phase = hint?.phase;
  const lifecycle = state?.lifecycle;
  const acceptInvitation = state?.game_open ? "At the main menu, choose Play Game in your friend’s Steam invitation." :
    "When Steam setup is ready, choose Play Game in your friend’s Steam invitation.";
  const outcome = guest?.admission || (!guest && lifecycle?.role === "guest" && lifecycle.admission);
  const endedPreparation = preparation?.phase === "guestReady" && preparation.autoJoin && !task.pending &&
    (state?.guest_session?.admission === "disconnected" || state?.game_state === "closed");
  const connectedToWorld = guest ? guest.admission === "connected" && !["ended", "failed"].includes(guest.phase)
    : phase === "connected";
  const connectedOutsideInvite = guest?.phase === "ended" && !guest.admission &&
    gameReportsConnectedGuest(lifecycle);
  const failed = !endedPreparation && !connectedUnverified &&
    ((guest ? guest.phase === "failed" : ["failed", "expired", "disconnected"].includes(phase)) ||
    preparation?.phase === "failed" ||
    ["declined", "disconnected"].includes(outcome));
  find("steam-guest-task").hidden = !task.visible;
  const showSteamSetup = task.visible && steamGuestRequested && !task.pending && connected() && closedForSetup() &&
    !vanillaGuestReady() && (!initializationStopped() || guestRouteRecovery());
  window.steamSetup?.show(showSteamSetup);
  find("steam-readiness").hidden = task.visible || Boolean(task.returnedToMenu);
  find("steam-invitation-help").hidden = task.visible || Boolean(task.returnedToMenu) || hostOwnsSession();
  find("guest-return-status").hidden = !task.controls || Boolean(requestedUntil);
  if (task.returnedToMenu) {
    const open = state?.game_open;
    const atMenu = open && lifecycle?.source === "game" && lifecycle.phase === "menu";
    const rejoin = "Ask your friend for a fresh Steam invitation to rejoin.";
    setText("guest-return-status", "You left the multiplayer world. " + rejoin);
    setText("steam-guest-next", atMenu ? "You’re back at the main menu. " + rejoin :
      open ? "You left the multiplayer world. Return to the main menu to accept a fresh Steam invitation." :
        "You left the multiplayer world. " + rejoin);
    drawGuestPackages(null);
    find("steam-launch-notice").hidden = true;
    find("steam-launch-status").classList.remove("field-error");
    find("steam-launch-recovery").hidden = true;
    find("steam-guest-progress").hidden = true;
    find("steam-guest-setup").hidden = true;
    find("steam-guest-back").hidden = open;
    return;
  }
  const prepared = steamGuestRequested && initialGuestReady() &&
    (vanillaGuestReady() || !guest && (!phase || phase === "idle"));
  const initialReady = prepared && guestReadySelectionMatches();
  const checkingPreparedSelection = prepared && !initialReady;
  const settingUpGuest = steamGuestRequested && (vortexRecoveryRole === "guest" ||
    initializationPosting === "guest" || initializationError || checkingPreparedSelection ||
    hasInitializationView() && initialization.role === "guest" && initialization.phase !== "guest-ready");
  if ((settingUpGuest && !guestRouteRecovery()) || initialReady) {
    drawGuestPackages(null);
    find("steam-guest-back").hidden = initializationPending() || vortexUpdatePending() || task.pending;
    const selection = state?.manager_selection;
    const selectionNeedsReview = checkingPreparedSelection && selection?.status === "unavailable";
    find("steam-guest-setup").hidden = !selectionNeedsReview;
    find("steam-launch-notice").hidden = true;
    find("steam-guest-progress").hidden = true;
    setText("steam-guest-next", initialReady
      ? (vanillaGuestReady() && initialization.message) || acceptInvitation
      : checkingPreparedSelection ? selection?.message || (selection?.status === "deploying" ?
        "Finish deploying the selected manager profile before joining." : "Confirming the selected manager profile before joining.") : "");
    return;
  }
  find("steam-guest-back").hidden = task.pending;
  find("steam-guest-setup").hidden = connected() || Boolean(guest && !failed);
  drawGuestPackages(connectedUnverified ? null : guest);
  let next = "";
  if (connectedUnverified) {
    next = "Planet Crafter is connected to a multiplayer world. Player Sync could not verify this session.";
  } else if (guest?.retryPending) {
    next = "A fresh Steam invitation is waiting." + (state?.game_open ?
      " If the previous guest game is still open, exit it normally so Player Sync can continue." : "");
  } else if (task.preparing) {
    next = preparation.phase === "launching" ? "Opening Planet Crafter and joining your host…" :
      "Getting the host’s mods. Planet Crafter opens when they’re ready.";
  } else if (phase === "confirmation") {
    next = "Choose Continue in Steam’s launch confirmation.";
  } else if (endedPreparation) {
    next = "You left the multiplayer world. Ask your friend for a fresh Steam invitation to rejoin.";
  } else if (failed) {
    next = outcome === "disconnected" ? "The connection to the invited world ended."
      : "This invitation did not confirm entry to the host’s world.";
  } else if (connectedToWorld) {
    next = "Planet Crafter entered the invited host’s world.";
  } else if (connectedOutsideInvite) {
    next = "Planet Crafter is connected to a multiplayer world. The pending Steam invitation ended. You can keep playing.";
  } else if (guest?.phase === "ended") {
    next = guest.message || "This Steam invitation ended.";
  } else if (guest?.phase === "waiting") {
    next = guest.message || "Waiting for the host to reply.";
  } else if (guest?.phase === "reviewing") {
    next = guest.requiresShare
      ? "Review mods in Player Sync and decide whether to share proof of the loaded mods with the host."
      : "Review mods in Player Sync to approve the changes required by the host.";
  } else if (guest?.phase === "syncing") {
    next = guest.message || "Getting the host’s mods and settings.";
  } else if (guest?.phase === "ready") {
    next = "Player Sync is handling this invitation. No need to press Play again.";
  } else if (guest?.phase === "joining" && guest.hostSettings?.status === "temporary") {
    next = "Joining in the current game with the host’s settings.";
  } else if (guest?.phase === "launching") {
    next = "Opening Planet Crafter…";
  } else if (guest?.phase === "joining" || guest?.phase === "running") {
    next = "Joining your friend’s world…";
  } else if (guest) {
    next = "Keep Steam and Player Sync open while the invitation is checked.";
  } else if (preparation?.phase === "guestReady" && preparation.autoJoin && state?.game_open) {
    next = "Planet Crafter entered the invited host’s world.";
  } else if (!connected()) {
    next = "Select the game and mod manager you use before accepting an invitation.";
  } else if (phase === "requested" || phase === "game_unverified") {
    next = "Keep Steam open while Player Sync waits for Planet Crafter to report the invitation.";
  } else {
    next = acceptInvitation;
  }
  setText("steam-guest-next", next);
  const messages = {
    requested: "Steam received the launch request. Waiting for Planet Crafter.",
    confirmation: "Steam is waiting for your launch confirmation.",
    game_unverified: "Waiting for the game bridge to confirm the launch.",
    bridge_verified: "The modded game is ready.",
    host_proof: "Verifying the host for this invitation.",
    joining: "Waiting to enter the host’s world.",
    connected: "",
    failed: "Player Sync could not verify the Steam launch.",
    expired: "The Steam launch request expired.",
  };
  const message = endedPreparation ? "" :
    preparation?.phase === "failed" && phase !== "confirmation" ? preparation.message || "Could not prepare your host’s mods." :
    guest ? ((failed || connectedUnverified) && guest.message)
      : phase !== "connected" && (hint?.message || messages[phase]);
  setText("steam-launch-status", message || "");
  find("steam-launch-status").classList.toggle("field-error", Boolean((failed || connectedUnverified) && message));
  find("steam-launch-status").hidden = !message;
  find("steam-launch-notice").hidden = !message;
  find("steam-launch-recovery").hidden = !failed || Boolean(guest?.retryPending);
  setText("steam-launch-recovery", (state?.game_open ? "Close any temporary guest game normally. " : "") +
    "Ask the host for a fresh invitation from their open world.");
  if (failed && !guest?.retryPending) find("steam-launch-notice").hidden = false;
  if (!find("guest-package-recovery").hidden) find("steam-launch-notice").hidden = true;
  const progress = [];
  const size = bytes => bytes >= 1024 * 1024 ? `${(bytes / (1024 * 1024)).toFixed(1)} MiB` : `${Math.ceil(bytes / 1024)} KiB`;
  const current = state?.guest_session;
  const settings = !failed && !connectedUnverified && guest?.generation && guest.generation === current?.generation &&
    window.guestSession?.hostSettingsText(current);
  if (settings) progress.push(settings);
  if (!connectedOutsideInvite && !connectedUnverified && guest?.cacheBytes > 0) progress.push(`${size(guest.cacheBytes)} available in verified local files`);
  if (!connectedOutsideInvite && !connectedUnverified && guest?.downloadBytes > 0) progress.push(`${size(guest.downloadBytes)} downloaded`);
  setText("steam-guest-progress", progress.join(" · "));
  find("steam-guest-progress").hidden = !progress.length;
}


async function run(action) {
  if (busy) return;
  busy = true;
  showNotice();
  render();
  try {
    await action();
  } catch (error) {
    showNotice(error.message);
  } finally {
    busy = false;
    await refresh();
    render();
  }
}

function setupLink(label, href) {
  const link = create("a", "", label);
  link.href = href;
  link.target = "_blank";
  link.rel = "noopener noreferrer";
  return link;
}

function drawFirstSetup() {
  const clean = setup?.candidates?.filter(item => item.game_folder && item.uninitialized) || [];
  const selected = selectedSetup();
  const missing = selected && !selected.problem && (!selected.bepinex || !selected.modconfmenu || !selected.f7_path);
  const live = ["ready", "inventory", "temporary"].includes(state?.steam_invite_bridge);
  const panel = find("first-setup");
  panel.hidden = live || Boolean(selected?.automatic_repair) || !(missing || (!connected() && clean.length));
  if (panel.hidden) return;
  const folders = selected ? "" : clean.map(item => item.path).join(" · ");
  setText("first-status", folders ? "Steam installation uninitialized for direct mod loading. No BepInEx folder found in " + folders
    : "The selected installation needs setup before Steam synchronization.");
  const prefix = state?.game_open ? "Close Planet Crafter before making changes. " : "";
  if (setup?.provision?.message && setup.provision.phase !== "manager") {
    setText("first-step", setup.provision.message);
    return;
  }
  if (!selected) {
    setText("first-step", prefix + "Choose Host a session or Join through Steam to check the game and installed mod managers.");
    return;
  }
  const step = !setup.bepinex ? "Install BepInEx 5 in the selected profile."
    : !setup.modconfmenu ? "BepInEx found in the selected " + setup.manager + " profile. Add ModConfMenu there, then import Player Sync."
    : "Install the Player Sync mod in the selected profile.";
  setText("first-step", prefix + (selected.reason || step + " Then check dependencies again."));
}

function drawSetup() {
  drawFirstSetup();
  drawProvision();
  const help = find("setup-help");
  help.replaceChildren();
  const action = find("setup-action");
  const inspection = installationEdited() ? null : selectedSetup();
  const bridgeUpdate = inspection?.bridge_update;
  const bridgeStatus = find("bridge-update-status");
  bridgeStatus.hidden = !bridgeUpdate?.message || combinedVortexSetup(inspection) || Boolean(inspection?.vortex_update);
  setText("bridge-update-status", bridgeUpdate?.message || "");
  drawVortexUpdateStatus();
  const automatic = Boolean(setup?.provision && !["idle", "manager"].includes(setup.provision.phase));
  const managedAction = Boolean(vortexActionLabel(inspection?.action));
  const optional = optionalSavedVortexUpdate(inspection);
  action.hidden = !inspection?.action || managedAction && !optional ||
    ["discovering", "checking", "applying", "waiting"].includes(setup?.provision?.phase);
  action.textContent = optional ? "Finish saved list update" :
    inspection?.action === "apply" ? "Install Player Sync mod" : "Prepare import ZIP";
  if (!inspection) {
    if (!automatic && setup?.candidates?.some(item => item.uninitialized)) {
      help.append(setupLink("Get BepInEx", "https://thunderstore.io/c/the-planet-crafter/p/BepInEx/BepInExPack/"));
    }
    setText("setup-status", setupCheck || (installationEdited() ? useInstallationGuidance() : ""));
    return;
  }
  if (!automatic && !setup.bepinex) help.append(setupLink("Get BepInEx", "https://thunderstore.io/c/the-planet-crafter/p/BepInEx/BepInExPack/"));
  if (!automatic && setup.bepinex && !setup.modconfmenu) help.append(setupLink("Get ModConfMenu", "https://www.nexusmods.com/planetcrafter/mods/300"));
  if (!automatic && setup.bepinex && setup.modconfmenu && !setup.available && !setup.f7_path) {
    help.append(setupLink("Get Player Sync mod", "https://github.com/supere989/planetcrafter-player-sync/releases/latest"));
  }
  const details = [setup.bepinex ? "BepInEx found" : "BepInEx unverified",
    setup.modconfmenu ? "ModConfMenu found" : "ModConfMenu unverified",
    setup.installed_version ? "Player Sync mod " + setup.installed_version : "Player Sync mod unverified"];
  if (setup.loader_target && !setup.loader_problem) details.push("Loader format checked for " + setup.loader_target);
  if (setup.vortex_deployment && setup.manager === "modconfmenu") {
    details.push("Vortex deployment detected. Select Vortex and save this installation to use its profile controls");
  }
  const f7Warning = !managedAction || !setup.f7_flags_verified || setup.f7_disabled || setup.f7_pending ||
    setup.f7_ownership === "ambiguous" ? setup.f7_problem : "";
  const reason = setup.problem || setup.loader_problem || (optional ?
    "The installed bridge matches. This updates the saved Player Sync list." : !managedAction ? setup.reason : "") || f7Warning;
  const result = details.join(" · ") + (reason ? ". " + reason : ".");
  setText("setup-status", setupCheck === "checking" ? "Checking dependencies…"
    : setupCheck === "checked" ? "Dependencies checked. " + result : setupCheck || result);
}

function drawVortexUpdateStatus() {
  const inspection = installationEdited() ? null : selectedSetup();
  const status = find("vortex-update-status");
  const previousSuccess = inspection?.vortex_update?.phase === "settled" &&
    !vortexUpdateReadError && !vortexUpdateRequestError;
  const message = inspection?.manager === "vortex" && !(previousSuccess && hostWorkflowActive())
    ? vortexUpdateMessage() : "";
  status.hidden = !message || Boolean(sessionVortexInspection());
  status.classList.toggle("field-error", Boolean(vortexUpdateReadError ||
    vortexUpdateRequestError || inspection?.vortex_update?.phase === "blocked"));
  setText("vortex-update-status", message);
}

function useInstallationGuidance() {
  return find("manager").value && find("installation").value.trim() ?
    "Select Use installation to check dependencies for this folder." :
    "Choose a manager and folder, then select Use installation.";
}

function drawProvision() {
  const provision = setup?.provision;
  find("provision-status").hidden = !provision || ["idle", "manager"].includes(provision.phase);
  find("retry-provision").hidden = !["failed", "blocked", "waiting"].includes(provision?.phase);
  setText("provision-message", provision?.message || "");
  const labels = { bepinex: "BepInEx", modconfmenu: "ModConfMenu", bridge: "Player Sync bridge", playersync: "Player Sync bridge" };
  const list = find("provision-components");
  list.replaceChildren(...(provision?.components || []).map(component => create("li", "", [
    labels[component.id] || component.id,
    component.installed ? "Installed " + component.installed : "",
    component.latest ? "Latest " + component.latest : "",
    component.status,
  ].filter(Boolean).join(" · "))));
}

async function readSetupForSteam() {
  if (readingSetup || !state) return;
  readingSetup = true;
  const { root, manager } = state;
  const previous = setup;
  const selection = managerSelectionKey();
  try {
    const result = await request("/api/setup");
    const scopeCurrent = () => state?.root === root && state.manager === manager && selection === managerSelectionKey() && setup === previous &&
      (!connected() || result.root === root && result.manager === manager);
    if (!scopeCurrent()) return;
    if (result.vortex_update?.phase === "settled" && result.installed_matches &&
        previous?.vortex_update?.phase !== "settled") {
      // The worker can advance the active profile's bridge pin. Load the
      // corresponding profile revision before enabling the Host or Join retry.
      libraryWriteGeneration++;
      await readLibrary();
      if (!scopeCurrent()) return;
    }
    setup = result;
    if (vortexUpdateReadError && setupCheck === vortexUpdateReadError) setupCheck = "checked";
    vortexUpdateReadError = "";
    if (verifiedVortexDeployment(result) || result.vortex_update?.phase &&
        previous?.vortex_update?.phase !== result.vortex_update.phase) {
      vortexUpdateRequestError = "";
    }
    drawSetup();
    render();
  } catch {
    if (state?.root === root && state.manager === manager && vortexUpdatePending()) {
      vortexUpdateReadError = "Could not check update progress. Waiting for Vortex status.";
      drawSetup();
      drawInitialization();
    }
  } finally {
    lastSetupRead = Date.now();
    readingSetup = false;
  }
}

function drawSteamReadiness() {
  drawFirstSetup();
  let message = "";
  const dependencies = selectedSetup();
  if (initializationPending() || initializationStopped() || vortexUpdatePending() ||
      hostWorkflowActive() || sessionVortexInspection()) {
    message = "";
  } else if (!connected()) {
    message = "";
  } else if (state.steam_invite_bridge === "temporary") {
    message = "You are playing in a temporary session.";
  } else if (state.steam_invite_bridge === "inventory") {
    message = "Steam invitation bridge connected. Waiting for the loaded mod inventory.";
  } else if (state.steam_invite_bridge === "ready") {
    if (state.steam_invite_world === "hosting") {
      if (followsManagerSelection()) {
        message = state.manager_loaded_selection ? "In Planet Crafter, choose Invite friends." :
          "Waiting for the running game to confirm its manager profile.";
      } else if (!library?.revision) {
        message = "World online. Waiting for the host profile check.";
      } else if (!library.active?.id) {
        message = "World online. Activate a host profile in Game setup before inviting guests.";
      } else {
        message = "In Planet Crafter, choose Invite friends.";
      }
    } else if (state.steam_invite_world === "other") {
      message = "Steam invitation bridge ready. To host, load a multiplayer world first.";
    } else {
      message = "Host world unverified. Check that the desktop and in-game Player Sync versions match.";
    }
  } else if (installationEdited()) {
    message = "";
  } else if (dependencies?.automatic_repair && !state.game_open) {
    message = dependencies.manager === "vortex"
      ? "Host or Join will check the selected Vortex profile and update its Player Sync bridge. Vortex may restart."
      : "Host or Join will update the Player Sync bridge in the selected profile.";
  } else if (dependencies?.manager === "vortex" && (vortexUpdateReadError || vortexUpdateRequestError)) {
    message = "";
  } else if (dependencies?.loader_problem) {
    message = dependencies.loader_problem;
  } else if (dependencies?.problem) {
    message = dependencies.problem;
  } else if (["discovering", "checking", "applying", "waiting", "blocked", "failed"].includes(dependencies?.provision?.phase)) {
    message = "Review automatic setup before using Steam synchronization.";
  } else if (dependencies && !dependencies.bepinex) {
    message = "BepInEx was not detected. Install it in this setup before using Steam sync.";
  } else if (dependencies && !dependencies.modconfmenu) {
    message = "ModConfMenu was not detected. Install it before using Steam sync.";
  } else if (dependencies?.f7_disabled || dependencies?.f7_pending) {
    message = "Enable the Player Sync mod in ModConfMenu and restart the game modded after any pending import.";
  } else if (dependencies && !dependencies.f7_path) {
    message = "Player Sync mod was not detected. Install the bundled mod before accepting a Steam invitation for sync.";
  } else if (dependencies && (!dependencies.f7_flags_verified || dependencies.f7_ownership === "ambiguous")) {
    message = dependencies.f7_problem || "Player Sync could not verify the bridge or its ModConfMenu settings.";
  } else if (dependencies && !dependencies.installed_matches) {
    message = dependencies.reason || "Install the matching Player Sync bridge before using Steam sync.";
  } else if (dependencies && !dependencies.loader_target) {
    message = "Check the selected profile’s Steam loader before launching.";
  } else if (state.game_open) {
    message = "Steam invitation bridge unverified. Check dependencies, enable Steam invitation sync in ModConfMenu and relaunch modded.";
  } else if (followsManagerSelection()) {
    message = "";
  } else if (dependencies && state.game_state === "closed") {
    message = library?.active?.id && !pendingProfile()
      ? "Dependencies verified. Choose Host a session to check and launch the active profile."
      : "Dependencies verified. Activate a profile before hosting with your mods.";
  } else {
    message = "Check dependencies and launch modded before using Steam invitation sync.";
  }
  setText("steam-readiness", message);
  const refusals = {
    native: "The host game refused a guest before Player Sync compatibility checks. Check both game versions and send a fresh invite from the loaded world.",
    "no-handshake": "A guest did not provide Player Sync compatibility data. Verify the bridge and the guest’s Share mod inventory when joining setting.",
    inventory: "The host could not verify a guest’s compatibility inventory. Check the inventory status on both PCs before retrying.",
    mismatch: "The host refused a guest because the compatibility requirements were not met. Review the guest’s compatibility report.",
    invalid: "The host refused invalid compatibility data. Check the Player Sync versions, then send a fresh invitation.",
  };
  const refusal = refusals[state?.steam_invite_refusal] || "";
  setText("steam-host-refusal", refusal);
  find("steam-host-refusal").hidden = !refusal;
}

async function discoverInstallations(auto = false) {
  await run(async () => {
    if (!auto) setText("discovery-status", "Finding installations…");
    try {
      setup = await request("/api/setup");
    } catch (error) {
      setText("discovery-status", "Could not find installations. " + error.message);
      return;
    }
    const manager = find("manager").value;
    const candidates = (setup.candidates || []).filter(candidate =>
      !manager || candidate.manager === manager || (manager === "modconfmenu" && candidate.manager === "vortex") ||
      candidate.game_folder && candidate.manager === "unknown" &&
        ["vortex", "modconfmenu", "manual"].includes(manager));
    find("installations").replaceChildren(...candidates.map(candidate => new Option(candidate.path)));
    if (!find("installation").value && candidates.length === 1) {
      const only = candidates[0];
      find("installation").value = only.path;
      if (!manager && only.manager !== "unknown") find("manager").value = only.manager;
      if (!manager && only.game_folder && only.uninitialized && setup.provision) find("manager").value = "manual";
      setupCheck = "";
    }
    if (!auto || !state?.root) setText("discovery-status", candidates.length
      ? candidates.length === 1 ? "One installation found. Verify the folder and manager before continuing."
        : "Choose the folder for the profile you launch."
      : "No matching installation detected. Enter the folder manually.");
    drawSetup();
    drawSteamReadiness();
  });
}

async function checkDependencies() {
  if (find("inspect-setup").disabled) return;
  if (!connected() || installationEdited()) {
    setupCheck = useInstallationGuidance();
    find("installation-options").open = true;
    drawSetup();
    return;
  }
  const { root, manager } = state;
  const selection = managerSelectionKey();
  const bridgeReview = hasInitializationView() && initialization.phase === "blocked" &&
    initialization.recovery === "review-bridge";
  const generation = bridgeReview ? initialization.generation : "";
  const attemptedRoot = initialization?.root || initializationAttempt?.root;
  const attemptedManager = initialization?.manager || initializationAttempt?.manager;
  const attemptedSelection = initialization?.selection || initializationAttempt?.selection;
  // A native r2modman or Thunderstore profile has its own BepInEx root.
  // Vortex profiles share a game root, so require the original selection too.
  const sameProfile = attemptedRoot === root && attemptedManager === manager &&
    (manager === "vortex" ? attemptedSelection && attemptedSelection === state.manager_selection?.selection :
      ["r2modman", "thunderstore"].includes(manager));
  verifiedBridgeCheck = null;
  await run(async () => {
    setupCheck = "checking";
    drawSetup();
    try {
      const result = await request("/api/setup");
      if (root !== state?.root || manager !== state.manager || selection !== managerSelectionKey()) return;
      if (result.root !== root || result.manager !== manager) {
        setup = null;
        setupCheck = "The saved installation changed. Select Check dependencies to try again.";
      } else {
        setup = result;
        if (generation && sameProfile && generation === initialization?.generation &&
            verifiedBridgeDependencies(result) && !result.action) {
          verifiedBridgeCheck = { generation, root, manager, selection };
        }
        vortexUpdateReadError = "";
        lastSetupRead = Date.now();
        setupCheck = "checked";
      }
    } catch (error) {
      setupCheck = "Could not check dependencies. " + error.message;
      if (manager === "vortex" && root === state?.root && state.manager === manager) {
        vortexUpdateReadError = setupCheck;
      }
    }
    drawSetup();
  });
}

function showHandoff(result, format) {
  const panel = find("setup-handoff");
  panel.replaceChildren(create("p", "", result.message || "Setup finished."));
  if (result.path) {
    const instructions = {
      vortex: "In Vortex, use Install From File. Disable the older Player Sync entry in this profile, enable the new one, and deploy. Then select Check dependencies here.",
      thunderstore: "Open Settings in the selected mod manager profile and choose Import local mod. Disable the older Player Sync entry and enable the imported copy. Then select Check dependencies here.",
      modconfmenu: "Start modded and choose Import mod in ModConfMenu.",
    };
    const path = create("input");
    path.value = result.path;
    path.readOnly = true;
    path.setAttribute("aria-label", "Verified import ZIP location");
    panel.append(path, create("p", "hint", instructions[format] || "Import the ZIP with your manager, then check dependencies again."));
  }
  panel.hidden = false;
}

async function pack(action, fields = {}) {
  if (!library?.revision) throw new Error("Refresh the profile library before continuing.");
  const root = state.root;
  libraryWriteGeneration++;
  const result = await mutate("/api/modpack-profiles", {
    action, revision: library.revision, root, ...fields,
  });
  libraryWriteGeneration++;
  if (state.root !== root) throw new Error("The installation changed. Check the selected profile and try again.");
  library = result;
  lastLibraryRead = Date.now();
  render();
  return result;
}

function describePlan(area, plan) {
  area.replaceChildren();
  area.hidden = !plan || plan.ready;
  if (area.hidden) return;
  const rows = (plan.entries || []).filter(entry => !["installed", "match", "optional"].includes(entry.status));
  const list = create("ul");
  for (const row of rows) list.append(create("li", "", (row.label || row.id) + " · " + row.status));
  for (const warning of plan.warnings || []) list.append(create("li", "", warning));
  area.append(list);
}

function drawCompatibility(suppressStale) {
  const report = state?.session_compatibility;
  const issue = report?.status === "mismatch" ? report : null;
  const stale = report?.status === "stale" && !suppressStale;
  const key = JSON.stringify([report, stale]);
  if (key === compatibilityKey) return;
  compatibilityKey = key;
  const area = find("compatibility-warning");
  area.replaceChildren();
  area.hidden = !issue && !stale && report?.status !== "invalid";
  if (!issue) {
    if (stale) area.append(create("p", "hint", "An earlier compatibility report is out of date. Retry with a fresh invitation."));
    if (report?.status === "invalid") area.append(create("p", "hint", "Player Sync could not verify the compatibility report. Check the in-game Session compatibility panel."));
    return;
  }
  const list = create("ul");
  const labels = {
    hash: "Different build", version: "Different version", settings: "Different gameplay settings",
    missing: "Required mod missing", extra: "Extra mod", "host-only": "Host-only mod", prohibited: "Disallowed mod",
    "no-handshake": "Compatibility data missing", inventory: "Mod inventory unavailable", invalid: "Compatibility data rejected",
  };
  const guidance = {
    "no-handshake": "Check that Player Sync is loaded and Share mod inventory when joining is enabled on the guest.",
    inventory: "Check Session compatibility on both PCs and wait for both loaded inventories.",
    invalid: "Verify both Player Sync versions and ask for a fresh invitation.",
  };
  for (const item of issue.issues || []) {
    const reason = labels[item.kind] || "Compatibility issue";
    const row = create("li", "", [reason, item.id].filter(Boolean).join(" · "));
    if (guidance[item.kind]) row.append(create("p", "hint", guidance[item.kind]));
    list.append(row);
  }
  area.append(create("strong", "", issue.live ? "Compatibility warning during play" : "Player Sync compatibility refusal"), list,
    create("p", "hint", "Review session compatibility in ModConfMenu for the in-game details."));
}

function drawVortex() {
  const profiles = vortex?.profiles || [];
  const labels = profileOptionLabels(profiles, profile => profile.name);
  updateOptions(find("vortex-profile"), [["", "Choose a Vortex profile"], ...profiles.map(({ id }, i) => [
    id, labels[i] + (id === vortex.deployed_id ? " · deployed" : ""),
  ])], vortex?.deployed_id);
  canCaptureVortex();
  setText("vortex-status", vortex?.problem || (vortex?.fresh ? "Select and deploy the same profile in Vortex to capture its mods."
    : "Open Vortex and refresh to see named profiles."));
}

function canCaptureVortex() {
  const id = find("vortex-profile").value;
  find("capture-vortex").disabled = busy || !closedForSetup() || !library?.revision
    || !id || !vortex?.fresh || !!vortex.problem || id !== vortex.deployed_id || id !== vortex.active_id;
}

async function fetchVortex() {
  const root = state?.root;
  const selection = managerSelectionKey();
  try {
    const next = await request("/api/vortex-profiles");
    if (root !== state?.root || state.manager !== "vortex" || selection !== managerSelectionKey()) return;
    vortex = next;
    drawVortex();
  } catch (error) {
    if (root === state?.root && selection === managerSelectionKey()) setText("vortex-status", error.message);
  }
}

async function verifyVortex(id) {
  const next = await request("/api/vortex-profiles");
  const item = next.profiles?.find(profile => profile.id === id);
  if (!next.fresh || next.problem || next.active_id !== id || next.deployed_id !== id || !item) {
    throw new Error("Vortex did not confirm this deployment. Select the named profile, deploy and try again.");
  }
  return item.name;
}

const profileDialog = find("profile-dialog");
const bridgeProfileID = "playersyncplugin";

function profileError(message = "") {
  setText("profile-error", message);
  find("profile-error").hidden = !message;
}

function drawProfileFlow(draft) {
  const manager = sessionManagerNames[draft.manager] ||
    (draft.manager === "modconfmenu" ? "ModConfMenu" : "Game installation");
  const name = find("profile-name").value.trim();
  setText("profile-flow-source", manager + " on this PC");
  setText("profile-flow-destination", name ? "Player Sync list “" + name + "”" : "New Player Sync list");
}

async function verifiedProfileBridge(root, manager, bridge) {
  if (!bridge) return null;
  const inspection = await request("/api/setup");
  if (inspection.root !== root || inspection.manager !== manager ||
      !inspection.installed_matches || !inspection.f7_path || !inspection.f7_flags_verified ||
      inspection.f7_disabled || inspection.f7_pending || inspection.f7_ownership === "ambiguous" ||
      inspection.problem || !inspection.version || inspection.bundle_sha256 !== bridge.sha256 ||
      inspection.installed_sha256 !== bridge.sha256) return null;
  return { version: inspection.version, sha256: bridge.sha256 };
}

function drawProfileDraft(draft) {
  const { previous, deployed } = draft;
  const updateBridge = find("profile-update-bridge").checked && draft.bridgeUpdate;
  const additions = draft.existing ? draft.items.filter(item => !previous.has(item.id)) : [];
  find("profile-additions").hidden = !additions.length;
  setText("profile-additions-title", modCountText(additions.length) + " to add");
  find("profile-addition-items").replaceChildren(...additions.map(item =>
    create("li", "", (item.label || item.id) + (item.version ? " · " + item.version : ""))));
  const saved = draft.existing ? [...previous.values()] : draft.items;
  setText("profile-inventory-label", draft.existing ? "Already in this profile (" + modCountText(saved.length) + ")" : "Included mods");
  find("profile-items").replaceChildren(...saved.map(item => {
    const installed = deployed.get(item.id);
    const label = updateBridge && item.id === bridgeProfileID ? " · update to " + draft.bridgeUpdate.version
      : !draft.existing ? "" : !installed ? " · kept, currently missing"
      : item.sha256 !== installed.sha256 ? " · kept, installed version differs" : "";
    return create("li", "", (item.label || item.id) + label);
  }));
  if (draft.existing) {
    setText("profile-scan", additions.length ? "" : "No installed mods are missing from this profile.");
  }
  const rename = draft.existing && find("profile-name").value.trim() !== draft.existing.name;
  find("save-profile").disabled = !profileDraftMatches(draft) || !find("profile-name").value.trim() ||
    Boolean(draft.existing && !additions.length && !updateBridge && !rename);
}

function profileDraftMatches(draft) {
  return draft.root === state?.root && draft.manager === state?.manager && draft.selection === managerSelectionKey();
}

async function prepareProfile(existing, vortexID) {
  if (document.querySelector("dialog[open]") || busy || !closedForSetup()) return;
  const wasActive = Boolean(existing && existing.id === library?.active?.id);
  const draft = { root: state.root, manager: state.manager, selection: managerSelectionKey(), existing, vortexID, wasActive };
  profileDraft = draft;
  profileError();
  const target = existing && (find("profile-to-manage").selectedOptions[0]?.textContent || existing.name);
  setText("profile-title", existing ? "Review mods for " + target : "Create profile");
  find("profile-name").value = existing?.name || "";
  drawProfileFlow(draft);
  setText("profile-scan", "Checking installed mods…");
  find("profile-bridge-option").hidden = true;
  find("profile-update-bridge").checked = false;
  find("profile-additions").hidden = true;
  find("profile-inventory").hidden = true;
  find("profile-save-note").hidden = !existing;
  setText("profile-save-note", !existing ? "" : wasActive ?
    "This also makes the updated list active. Installed mods and game saves stay in place." :
    "Your current profile stays active. Select this profile and activate it to use the updated list.");
  setText("save-profile", !existing ? "Save and activate" : wasActive ? "Save and use updated list" : "Save profile changes");
  find("save-profile").disabled = true;
  profileDialog.showModal();
  try {
    if (vortexID) {
      const name = await verifyVortex(vortexID);
      if (profileDraft !== draft || !profileDialog.open || !profileDraftMatches(draft)) return;
      find("profile-name").value = name.trim().slice(0, 80);
      drawProfileFlow(draft);
    }
    const snapshot = await pack("inventory");
    if (profileDraft !== draft || !profileDialog.open || !profileDraftMatches(draft)) return;
    if (snapshot.warnings?.length) throw new Error(snapshot.warnings.join(" "));
    if (!snapshot.items || !existing && !snapshot.items.length) {
      throw new Error("No installed mods were found. Check the installation and deploy the mods first.");
    }
    const previous = draft.previous = new Map((existing?.items || []).map(item => [item.id, item]));
    const deployed = draft.deployed = new Map(snapshot.items.map(item => [item.id, item]));
    const previousBridge = previous.get(bridgeProfileID);
    const verifiedBridge = await verifiedProfileBridge(draft.root, draft.manager, deployed.get(bridgeProfileID)).catch(() => null);
    if (profileDraft !== draft || !profileDialog.open || !profileDraftMatches(draft)) return;
    // Keep all other saved pins and metadata. A bridge update is opt-in.
    draft.items = [...previous.values(), ...snapshot.items.filter(item => !previous.has(item.id)).map(item =>
      item.id === bridgeProfileID && verifiedBridge ? { ...item, version: verifiedBridge.version } : item)];
    if (!previousBridge) draft.newBridge = verifiedBridge;
    if (verifiedBridge && previousBridge &&
        (previousBridge.sha256 !== verifiedBridge.sha256 || previousBridge.version !== verifiedBridge.version)) {
      draft.bridgeUpdate = verifiedBridge;
      let old = previousBridge.version || (previousBridge.sha256 ? previousBridge.sha256.slice(0, 12) : "unversioned");
      let replacement = verifiedBridge.version;
      if (old === replacement && previousBridge.sha256) {
        old += " (" + previousBridge.sha256.slice(0, 12) + ")";
        replacement += " (" + verifiedBridge.sha256.slice(0, 12) + ")";
      }
      setText("profile-bridge-change", `Update Player Sync from ${old} to ${replacement} in this profile`);
      find("profile-bridge-option").hidden = false;
    }
    draft.revision = snapshot.revision;
    setText("profile-scan", modCountText(snapshot.items.length) + " found.");
    drawProfileDraft(draft);
    find("profile-inventory").hidden = false;
    find("profile-inventory").open = false;
  } catch (error) {
    if (profileDraft === draft) {
      setText("profile-scan", "");
      profileError(error.message);
    }
  }
}

function drawPlay() {
  const attempt = playing?.attempt;
  find("steam-match").hidden = !attempt;
  setText("steam-status", playing?.status === "matched"
    ? "Deployed mod files match. Accept a game invitation to try joining." : playing?.message || "");
  const choices = playing?.status === "choose" ? playing.choices || [] : [];
  updateOptions(find("steam-friend"), [["", "Choose a friend"], ...choices.map(peer => [peer.id, peer.name])]);
  find("steam-choice").hidden = !choices.length;
  describePlan(find("steam-plan"), playing?.plan);
}

async function fetchPlay() {
  try {
    playing = await request("/api/play");
    drawPlay();
    if (playing.status === "ended" || (!requestedUntil && playing.status === "idle")) readPlay = false;
  } catch (error) {
    if (readPlay) {
      find("steam-match").hidden = false;
      setText("steam-status", error.message);
    }
  }
}

async function launch(dryRun, comparisonRole = "") {
  const steamTask = steamGuestTask();
  if (steamTask.visible || window.suggestedUpdates?.launchBlocked()) return;
  const control = find(comparisonRole ? "compare-" + comparisonRole : dryRun ? "check-launch" : "play");
  if (control.disabled || control.hidden) return;
  const session = window.guestSession?.current();
  if (session && comparisonRole) return;
  const managed = followsManagerSelection() && !session && !comparisonRole;
  const selected = managerSessionPlan();
  if (managed && selected?.kind !== "manager") return;
  await run(async () => {
    const body = managed ? { source: "manager", root: selected.root, manager: selected.manager, selection: selected.selection, dryRun } : {
      root: state.root, revision: library?.revision || "", guest: (session?.role || comparisonRole) === "guest",
      dryRun, play: Boolean(session || comparisonRole),
      ...(session ? { generation: session.generation } : {}),
    };
    launchResult = await request("/api/launch", body, true);
    if (launchResult.status === "requested") {
      if (steamTask.returnedToMenu) steamGuestReturnAcknowledged = steamTask.guest.generation;
      requestedUntil = Date.now() + 90000;
      readPlay = Boolean(comparisonRole);
    }
    describePlan(find("launch-review"), launchResult.plan);
    if (launchResult.repair) {
      setup = await request("/api/setup");
      drawSetup();
      showWorkspacePanel();
      find("setup-title").scrollIntoView({ block: "nearest" });
    }
  });
}

async function retryProvision(root = "") {
  await mutate("/api/setup", { action: "provision", ...(root ? { root } : {}) });
  setup = await request("/api/setup");
  drawSetup();
}

find("play-without-mods").addEventListener("change", render);
find("session-manager").addEventListener("change", event => {
  dismissHostLaunchFailure();
  if (initializationStopped()) dismissInitialization();
  changeInstallationManager(event.currentTarget.value || savedManager());
  drawSetup();
  render();
});
find("initialization-cancel").addEventListener("click", event => {
  if (event.currentTarget.hidden || event.currentTarget.disabled) return;
  void changeInitialization("cancel");
  find("initialization-status").focus();
});
find("initialization-back").addEventListener("click", event => {
  if (event.currentTarget.hidden || event.currentTarget.disabled) return;
  dismissInitialization();
  drawSetup();
  render();
  find("guest-session-host").focus();
});
function retryInitialization(useVortex = false) {
  if (vortexRecoveryRole) {
    const role = vortexRecoveryRole;
    dismissInitialization();
    startSession(role);
    return;
  }
  const source = initializationError ? initializationAttempt : initialization;
  if (!["guest", "host"].includes(source?.role) || !initializationStopped()) return;
  const deploymentRetry = useVortex ? null : reviewedDeploymentRetry();
  if (deploymentRetry?.eligible === false) return;
  if (useVortex) {
    changeInstallationManager("vortex");
    drawSetup();
  }
  if (source.role === "guest") {
    steamGuestRequested = true;
    steamGuestDismissed = "";
  }
  void changeInitialization(source.role, !useVortex && (source.vanilla || source.mode === "vanilla"),
    useVortex ? "vortex" : requestedManager() || managerSessionPlan()?.manager, deploymentRetry?.intent);
  if (deploymentRetry?.intent) find("initialization-status").focus();
}
for (const [id, useVortex] of [["initialization-retry", false], ["initialization-use-vortex", true]]) {
  find(id).addEventListener("click", event => {
    if (!event.currentTarget.hidden && !event.currentTarget.disabled) retryInitialization(useVortex);
  });
}

function startSession(role) {
  if (busy || initializationPending() || vortexUpdatePending() || window.suggestedUpdates?.launchBlocked() ||
      role === "host" && !closedForSetup()) return;
  const managerPlan = managerSessionPlan();
  const deployIntent = vortexDeploymentIntent();
  const automaticRepair = repairDuringSessionStart(managerPlan) || Boolean(deployIntent);
  const initialize = managerPlan ? managerPlan.kind === "initialize" ||
    role === "guest" && managerPlan.kind === "manager" || automaticRepair : needsInitialization();
  const vanilla = vanillaRequested();
  const inspection = selectedSetup();
  const managerUsesDeployedFiles = managerPlan?.kind === "manager" && verifiedBridgeDependencies(inspection) &&
    (!inspection.action || optionalSavedVortexUpdate(inspection));
  const repair = !automaticRepair && !vanilla && !state?.game_open && !installationEdited() && combinedVortexSetup(inspection) &&
    !vortexSetupVerified(inspection) && !managerUsesDeployedFiles;
  if (managerPlan?.kind === "blocked" && !repair && !automaticRepair) return;
  dismissInitialization();
  dismissHostLaunchFailure();
  const priorReturn = steamGuestTask();
  if (priorReturn.returnedToMenu) steamGuestReturnAcknowledged = priorReturn.guest.generation;
  if (role === "guest" && !vanilla && !state?.game_open && connected() &&
      managerPlan?.kind !== "initialize" && !repair && !automaticRepair) {
    steamGuestRequested = true;
    steamGuestDismissed = "";
    render();
    find("steam-guest-title").focus();
    return;
  }
  if (role === "guest") {
    steamGuestRequested = true;
    steamGuestDismissed = "";
  }
  if (repair) {
    vortexRecoveryRole = role;
    drawSetup();
    render();
    const update = find("initialization-update-vortex");
    (update.hidden || update.disabled ? find("initialization-review") : update).focus();
    return;
  }
  if (initialize) {
    void changeInitialization(role, vanilla, managerPlan?.manager || requestedManager(), deployIntent);
    find("initialization-status").focus();
  } else if (role === "guest") {
    render();
  } else {
    render();
    void changeHostLaunch("start");
  }
  if (role === "guest" && !initialize) find("steam-guest-title").focus();
}
find("guest-session-host").addEventListener("click", () => {
  if (!find("guest-session-host").disabled) startSession("host");
});
find("steam-guest-open").addEventListener("click", () => {
  if (!find("steam-guest-open").disabled) startSession("guest");
});
find("steam-guest-back").addEventListener("click", () => {
  const task = steamGuestTask();
  if (task.pending || initializationPending() || vortexUpdatePending()) return;
  if (task.returnedToMenu) steamGuestReturnAcknowledged = task.guest.generation;
  steamGuestRequested = false;
  steamGuestDismissed = task.key;
  dismissHostLaunchFailure();
  dismissInitialization();
  render();
  find("steam-guest-open").focus();
});
find("guest-package-start").addEventListener("click", () => changeGuestPackages("start"));
find("guest-package-cancel").addEventListener("click", () => changeGuestPackages("cancel"));
find("guest-package-file").addEventListener("change", event => {
  uploadGuestPackage(event.target.files[0], guestPackageSelection);
  guestPackageSelection = null;
  event.target.value = "";
});
find("host-launch-cancel").addEventListener("click", () => void changeHostLaunch("cancel"));
find("host-launch-repair").addEventListener("click", openInstallationSettings);
find("discover-installations").addEventListener("click", () => void discoverInstallations());
find("inspect-setup").addEventListener("click", () => void checkDependencies());
find("retry-provision").addEventListener("click", event => {
  if (!event.currentTarget.hidden && !event.currentTarget.disabled) void run(() => retryProvision());
});
function openInstallationSettings() {
  showWorkspacePanel();
  if (find("game-setup-card").hidden) setAdvancedOptions(true);
  find("installation-options").open = true;
  find("setup-title").scrollIntoView({ block: "start" });
  const action = connected() && !installationEdited() ? "inspect-setup"
    : !find("manager").value ? "manager"
    : find("installation").value.trim() ? "connect-installation" : "discover-installations";
  const control = find(action);
  (control.disabled ? find("setup-title") : control).focus({ preventScroll: true });
}
find("initialization-review").addEventListener("click", event => {
  if (event.currentTarget.hidden || event.currentTarget.disabled) return;
  if (hasInitializationView() && ["review-bridge", "review-deployment"].includes(initialization.recovery) &&
      Object.hasOwn(sessionManagerNames, initialization.manager)) {
    changeInstallationManager(initialization.manager);
    drawSetup();
    render();
  }
  openInstallationSettings();
});
for (const id of ["launch-suggestions-review", "initialization-review-suggestions"]) {
  find(id).addEventListener("click", event => {
    if (!event.currentTarget.disabled && event.currentTarget.getClientRects().length) {
      window.suggestedUpdates?.open(event.currentTarget);
    }
  });
}
find("update-copy").addEventListener("click", async () => {
  const field = find("update-inbox");
  try {
    await navigator.clipboard.writeText(field.value);
    showNotice("Update folder copied.");
  } catch {
    field.focus();
    field.select();
    showNotice("Copy the selected update folder path.");
  }
});
for (const id of ["update-check", "update-toggle"]) {
  find(id).addEventListener("click", () => {
    const action = id === "update-check" ? "check" : state?.desktop_update?.enabled ? "pause" : "resume";
    void run(async () => {
      const desktop_update = await mutate("/api/desktop-update", { action });
      state = { ...state, desktop_update };
    });
  });
}
find("update-apply").addEventListener("click", () => {
  const update = state?.desktop_update;
  if (update?.status !== "ready" || !update.target || update.apply_requested || desktopWorkPending()) return;
  void run(async () => {
    const desktop_update = await mutate("/api/desktop-update", { action: "apply", version: update.target });
    state = { ...state, desktop_update };
  });
});
for (const activity of ["pointerdown", "keydown", "input", "change"]) {
  document.addEventListener(activity, event => {
    if (event.isTrusted) {
      lastDesktopInput = performance.now();
      find("desktop-update-state").dataset.dirty = "true";
      if (activity === "input" || activity === "change") {
        find("desktop-update-state").dataset.applySafe = "false";
      }
    }
  }, true);
}
find("review-setup").addEventListener("click", openInstallationSettings);
find("steam-guest-setup").addEventListener("click", openInstallationSettings);
find("manager-review-setup").addEventListener("click", openInstallationSettings);
find("manager").addEventListener("change", event => {
  dismissHostLaunchFailure();
  if (initializationStopped()) dismissInitialization();
  changeInstallationManager(event.currentTarget.value, true);
  drawSetup();
  render();
  void discoverInstallations();
});
find("installation").addEventListener("input", () => {
  dismissHostLaunchFailure();
  installationDraftEdited = true;
  setupCheck = "";
  find("setup-handoff").hidden = true;
  drawSetup();
  render();
});
find("discard-installation").addEventListener("click", event => {
  if (event.currentTarget.disabled || !pendingInstallationDraft()) return;
  installationDraftEdited = explicitManager = false;
  find("manager").value = savedManager();
  find("installation").value = state?.root || "";
  find("installations").replaceChildren();
  setText("discovery-status", "");
  find("setup-handoff").hidden = true;
  setupCheck = "";
  drawSetup();
  render();
  find("manager").focus({ preventScroll: true });
  if (!state?.root) void discoverInstallations(true);
});
find("installation-form").addEventListener("submit", event => {
  event.preventDefault();
  if (!closedForSetup()) return;
  void run(async () => {
    const root = find("installation").value.trim();
    const manager = find("manager").value;
    if (!root || !manager) throw new Error("Choose the installation folder and mod manager.");
    if (manager === "manual" && setup?.provision &&
        setup.candidates?.some(candidate => candidate.path === root && candidate.game_folder && candidate.uninitialized)) {
      await retryProvision(root);
      return;
    }
    await mutate("/api/settings", { root, manager, server: state.server, public_key: state.public_key || "" });
    find("setup-handoff").hidden = true;
    installationDraftEdited = explicitManager = false;
    find("manager").value = savedManager();
    find("installation").value = state?.root || "";
    setupCheck = "";
    await refresh(true);
  });
});
function performSetup(event) {
  const control = event.currentTarget;
  if (control.hidden || control.disabled || !closedForSetup() || installationEdited() || !selectedSetup()?.action) return;
  void run(async () => {
    const { action, root, manager, revision, format } = setup;
    const selection = managerSelectionKey();
    if (!vortexActionLabel(action)) {
      showHandoff(await mutate("/api/setup", { action, root, manager, revision }), format);
      setup = await request("/api/setup");
      drawSetup();
      return;
    }
    find("setup-handoff").hidden = true;
    vortexUpdateStarting = true;
    vortexUpdateReadError = "";
    vortexUpdateRequestError = "";
    setupCheck = "";
    drawSetup();
    render();
    find("initialization-status").focus();
    try {
      const result = await mutate("/api/setup", { action, root, manager, revision });
      if (root !== state?.root || manager !== state.manager || selection !== managerSelectionKey()) return;
      if (!["pending", "settled", "blocked"].includes(result.vortex_update?.phase)) {
        throw new Error("Player Sync could not confirm that Vortex accepted the update.");
      }
      setup = { ...setup, vortex_update: result.vortex_update };
    } catch (error) {
      if (root !== state?.root || manager !== state.manager || selection !== managerSelectionKey()) return;
      vortexUpdateRequestError = error.message;
    } finally {
      vortexUpdateStarting = false;
      lastSetupRead = 0;
      drawSetup();
      void readSetupForSteam();
    }
  });
}
find("setup-action").addEventListener("click", performSetup);
find("initialization-update-vortex").addEventListener("click", performSetup);
find("profile").addEventListener("change", () => {
  launchResult = null;
  find("launch-review").hidden = true;
  render();
});
find("activate-profile").addEventListener("click", () => {
  if (!closedForSetup() || !selectedProfile()) return;
  void run(async () => {
    const result = await pack("activate", { id: selectedProfile().id });
    launchResult = null;
    describePlan(find("launch-review"), result.plan);
  });
});
find("create-profile").addEventListener("click", () => void prepareProfile());
find("refresh-profile").addEventListener("click", () => void prepareProfile(profileToManage()));
find("advanced-options").addEventListener("click", event => {
  const opening = find("advanced-panel").hidden;
  setAdvancedOptions(opening);
  if (!opening) {
    event.currentTarget.focus({ preventScroll: true });
    event.currentTarget.scrollIntoView({ block: "nearest", inline: "nearest" });
  }
});
find("profile-to-manage").addEventListener("change", () => {
  profileCleanupFeedback();
  render();
});
find("profile-backup").addEventListener("change", () => {
  find("profile-restore-name").value = "";
  profileCleanupFeedback();
  render();
});

find("backup-profile").addEventListener("click", () => {
  const profile = profileToManage();
  if (!profile || find("backup-profile").disabled) return;
  void run(async () => {
    profileCleanupFeedback("Saving profile backup…");
    try {
      const result = await pack("backup", { id: profile.id });
      find("profile-backup").value = result.backup_id;
      profileCleanupFeedback("Backed up " + profile.name + ".");
    } catch (error) {
      profileCleanupFeedback("", error.message);
    }
  }).then(() => find("backup-profile").focus());
});
find("profile-restore-form").addEventListener("submit", event => {
  event.preventDefault();
  const backup = savedProfileBackup();
  if (!backup || find("restore-profile-backup").disabled) return;
  const name = find("profile-restore-name").value.trim();
  void run(async () => {
    profileCleanupFeedback("Restoring profile…");
    try {
      const result = await pack("restore_backup", { id: backup.id, ...(name ? { name } : {}) });
      const restored = result.profiles.find(profile => profile.id === result.restored_profile_id);
      if (!restored) throw new Error("The restored profile could not be identified. Refresh the profile list.");
      find("profile-to-manage").value = restored.id;
      find("profile-restore-name").value = "";
      profileCleanupFeedback("Restored " + restored.name + ". Activate it to use it.", "", restored.id);
    } catch (error) {
      profileCleanupFeedback("", error.message);
    }
  }).then(() => find("profile-to-manage").focus());
});
find("select-restored-profile").addEventListener("click", () => {
  if (find("select-restored-profile").disabled) return;
  const select = find("profile");
  select.value = restoredProfileID;
  select.dispatchEvent(new Event("change"));
  select.focus();
});

const profileCleanupDialog = find("remove-profile-dialog");
function reviewProfileCleanup(action, entry, buttonID) {
  if (!entry || find(buttonID).disabled || profileCleanupDialog.open) return;
  profileCleanupReview = { action, entry, buttonID, root: state.root, revision: library.revision };
  const removing = action === "remove";
  const picker = find(removing ? "profile-to-manage" : "profile-backup");
  const selectionLabel = picker.selectedOptions[0]?.textContent || entry.name;
  const count = removing ? entry.items?.length ?? 0 : entry.item_count;
  setText("remove-profile-title", removing ? "Remove " + selectionLabel + "?" : "Discard the backup of " + selectionLabel + "?");
  setText("remove-profile-description", removing ?
    "This profile contains " + modCountText(count) +
    ". Player Sync saves a backup, then removes the profile entry. Your installed mods and game saves stay in place." :
    "This backup contains " + modCountText(count) + " and will be permanently discarded.");
  const preview = find("remove-profile-preview");
  const items = removing ? entry.items || [] : [];
  const visible = items.slice(0, 3).map(item => create("li", "", item.label || item.id));
  const remaining = items.length - visible.length;
  if (remaining > 0) visible.push(create("li", "", modCountText(remaining) + " more"));
  preview.replaceChildren(...visible);
  preview.hidden = !visible.length;
  setText("remove-profile-confirm", removing ? "Back up and remove" : "Discard backup");
  setText("remove-profile-error", "");
  find("remove-profile-error").hidden = true;
  profileCleanupDialog.showModal();
  find("remove-profile-cancel").focus();
}

find("remove-profile").addEventListener("click", () => reviewProfileCleanup("remove", profileToManage(), "remove-profile"));
find("discard-profile-backup").addEventListener("click", () =>
  reviewProfileCleanup("discard_backup", savedProfileBackup(), "discard-profile-backup"));
find("remove-profile-cancel").addEventListener("click", () => profileCleanupDialog.close());
profileCleanupDialog.addEventListener("cancel", event => {
  if (profileCleanupPosting) event.preventDefault();
});
profileCleanupDialog.addEventListener("close", () => {
  const trigger = profileCleanupReview?.buttonID;
  profileCleanupReview = null;
  if (trigger && !find(trigger).disabled) find(trigger).focus();
  else if (!find("profile-to-manage").disabled) find("profile-to-manage").focus();
  else find("advanced-options").focus();
});
find("remove-profile-confirm").addEventListener("click", () => {
  const review = profileCleanupReview;
  if (!review || find("remove-profile-confirm").disabled || profileCleanupPosting) return;
  void run(async () => {
    profileCleanupPosting = true;
    find("remove-profile-cancel").disabled = true;
    find("remove-profile-error").hidden = true;
    try {
      if (review.root !== state.root || review.revision !== library?.revision) {
        throw new Error("The selected installation or profile list changed. Cancel and review the current list.");
      }
      const result = await pack(review.action, { id: review.entry.id, confirm: true });
      if (review.action === "remove") {
        find("profile-backup").value = result.backup_id;
        profileCleanupFeedback("Removed " + review.entry.name + ". Its backup is saved in Profile backups.");
      } else {
        find("profile-restore-name").value = "";
        profileCleanupFeedback("Discarded the backup of " + review.entry.name + ".");
      }
      profileCleanupDialog.close();
    } catch (error) {
      setText("remove-profile-error", error.message);
      find("remove-profile-error").hidden = false;
    } finally {
      profileCleanupPosting = false;
    }
  }).then(() => {
    if (profileCleanupDialog.open) find("remove-profile-cancel").focus();
    else if (!find("profile-to-manage").disabled) find("profile-to-manage").focus();
    else find("advanced-options").focus();
  });
});
find("read-vortex").addEventListener("click", () => void fetchVortex());
find("vortex-profile").addEventListener("change", canCaptureVortex);
find("capture-vortex").addEventListener("click", () => {
  if (nativeCatalog?.Assigned && find("vortex-profile").value===nativeCatalog.Assigned) {
    find("native-library").open=true;
    find("native-capture").click();
    find("native-library").scrollIntoView({block:"nearest"});
  } else void prepareProfile(undefined, find("vortex-profile").value);
});
for (const id of ["close-profile", "cancel-profile"]) {
  find(id).addEventListener("click", () => { if (!busy) profileDialog.close(); });
}
find("profile-update-bridge").addEventListener("change", () => {
  if (profileDraft?.items) drawProfileDraft(profileDraft);
});
find("profile-name").addEventListener("input", () => {
  if (profileDraft) drawProfileFlow(profileDraft);
  if (!busy && profileDraft?.items) drawProfileDraft(profileDraft);
});
profileDialog.addEventListener("close", () => { profileDraft = null; });
profileDialog.addEventListener("cancel", event => { if (busy) event.preventDefault(); });
find("profile-form").addEventListener("submit", event => {
  event.preventDefault();
  const draft = profileDraft;
  if (!closedForSetup() || !draft?.items || busy || find("save-profile").disabled) return;
  void run(async () => {
    profileError();
    find("save-profile").disabled = true;
    let savedName = "";
    try {
      if (!profileDraftMatches(draft) || draft.revision !== library?.revision) throw new Error("The installation or library changed. Reopen this dialog to scan again.");
      if (draft.vortexID) await verifyVortex(draft.vortexID);
      const name = find("profile-name").value.trim();
      if (!name) throw new Error("Enter a profile name.");
      const priorIDs = new Set((library.profiles || []).map(profile => profile.id));
      const bridgeChoice = find("profile-update-bridge").checked ? draft.bridgeUpdate : draft.newBridge;
      if (bridgeChoice) {
        const verified = await verifiedProfileBridge(draft.root, draft.manager, bridgeChoice);
        if (!verified || verified.version !== bridgeChoice.version ||
            !profileDraftMatches(draft) || draft.revision !== library?.revision || !closedForSetup()) {
          throw new Error("The verified Player Sync bridge or profile changed. Reopen this dialog to review the deployed files.");
        }
      }
      const items = bridgeChoice ? draft.items.map(item =>
        item.id === bridgeProfileID ? { ...item, ...bridgeChoice } : item) : draft.items;
      const saved = await pack("save", {
        name, items, ...(draft.existing ? { id: draft.existing.id, description: draft.existing.description || "" } : {}),
      });
      const selected = draft.existing ? saved.profiles.find(profile => profile.id === draft.existing.id)
        : saved.profiles.find(profile => !priorIDs.has(profile.id));
      if (!selected) throw new Error("Profile saved. Select it in Game setup to activate it.");
      savedName = selected.name;
      profileDialog.close();
      if (draft.existing && !draft.wasActive) {
        profileCleanupFeedback("Updated " + selected.name + "." + (saved.active ?
          " Your current profile is still active." : " Activate this profile to use the updated list."));
        return;
      }
      if (draft.existing && (saved.active?.id !== selected.id || library.revision !== saved.revision)) {
        throw new Error("The active profile changed while saving.");
      }
      find("profile").value = selected.id;
      const activated = await pack("activate", { id: selected.id });
      launchResult = null;
      describePlan(find("launch-review"), activated.plan);
      if (draft.existing) profileCleanupFeedback("Updated " + selected.name + " and made the updated list active.");
    } catch (error) {
      if (profileDialog.open) {
        profileError(error.message);
        drawProfileDraft(draft);
      } else {
        showNotice(savedName ? "Saved " + savedName + ". " + error.message +
          " Select the profile in Game setup to activate it." : error.message);
      }
    } finally {
      find("save-profile").disabled = false;
    }
  });
});
find("compare-host").addEventListener("click", () => void launch(false, "host"));
find("play").addEventListener("click", () => void launch(false));
find("check-launch").addEventListener("click", () => void launch(true));
find("workflow-reports").addEventListener("change", event => {
  const enabled = event.target.checked;
  void run(async () => {
    await mutate("/api/workflow-reports", { enabled });
    state.workflow_reports = enabled;
  });
});
for (const [id, action] of [["support-shortcut-hide", "hide"], ["support-shortcut-reset", "auto"]]) {
  find(id).addEventListener("click", () => {
    const root = state?.root;
    void run(async () => {
      await mutate("/api/remote-support-shortcut", { action, root });
    });
  });
}
find("steam-friend").addEventListener("change", event => {
  const peer = event.target.value;
  if (peer && playing?.status === "choose") void run(async () => {
    playing = await mutate("/api/play/select", { peer, attempt: playing.attempt });
    drawPlay();
  });
});


// Vortex owns mod selection. PlayerSync only selects whole snapshots.
let nativeCatalog, nativeRoot, lastNativeCheck=0, lastDeployment="";
function nativeDetails(){
  const p = nativeCatalog?.Profiles.find(x=>x.Root===find("native-saved").value);
  find("native-use").disabled = !p || p.Root === state?.root;
  find("native-return").disabled = !nativeCatalog?.Vortex || nativeCatalog.Vortex===state?.root;
  find("native-capture").disabled = !nativeCatalog?.Assigned || nativeCatalog.Vortex!==state?.root;
  find("native-detail").textContent = p ? p.Mods.length + " enabled Vortex packages" +
    (p.Root===state.root ? " · Active snapshot" : "") +
    (p.Recovered?.length ? ". Recovered in this copy: " + p.Recovered.join(", ") : "") : "No saved snapshots for this assignment.";
}
function drawNative(data){
  nativeCatalog=data;
  find("native-library").hidden = !data.Vortex && state?.manager !== "vortex";
  const select=find("native-saved");
  select.replaceChildren(...data.Profiles.map(p=>new Option(p.Name,p.Root)));
  select.value=data.Captured || data.Profiles.find(p=>p.Root===state.root)?.Root || data.Profiles[0]?.Root || "";
  find("native-source").textContent=data.Assigned ? "Assigned profile · " + data.Assigned : "Choose a Vortex profile in Game setup.";
  nativeDetails();
}
async function refreshNative(){
  const root=state?.root;
  if (!root) {
    find("native-library").hidden = true;
    nativeCatalog = nativeRoot = null;
    return;
  }
  const managed = followsManagerSelection();
  if (managed && find("advanced-panel").hidden) return;
  const selection = managerSelectionKey();
  const scope = root + "\0" + selection;
  if (nativeRoot === scope && (state.manager !== "vortex" || Date.now() - lastNativeCheck < 12000)) return;
  lastNativeCheck=Date.now();
  nativeRoot=scope;
  try {
    const data=await request("/api/library");
    if(root!==state?.root || selection!==managerSelectionKey())return;
    if (!nativeCatalog || nativeCatalog.Deployment!==data.Deployment || nativeCatalog.Profiles.length!==data.Profiles.length || nativeCatalog.Vortex!==data.Vortex || nativeCatalog.ActiveRoot!==root) {
      data.ActiveRoot=root;drawNative(data);
    }
    if (!managed && data.Deployment && lastDeployment!==data.Deployment && !busy && closedForSetup() && state.manager==="vortex" && data.Profiles.length) {
      lastDeployment=data.Deployment;
      find("native-capture").click();
    }
  } catch(err){find("native-status").textContent=err.message;}
}
function templateAction(task){
  void run(async()=>{
    const status=find("native-status");
    try {
      if(!closedForSetup())throw Error("Close the game and finish any active session first.");
      await task(status);
    } catch(err){status.textContent=err.message;}
  });
}
find("native-saved").onchange=nativeDetails;
find("native-capture").onclick=()=>templateAction(async status=>{
  status.textContent="Checking the assigned deployment and copying packages…";
  const data=await mutate("/api/library",{Root:state.root,Profile:nativeCatalog.Assigned});
  lastDeployment=data.Deployment;
  data.ActiveRoot=state.root;
  drawNative(data);
  status.textContent="Snapshot verified. Unchanged deployments reuse the existing copy.";
});
function selectTemplate(vortex){
  templateAction(async status=>{
    const root=vortex?nativeCatalog.Vortex:find("native-saved").value;
    if(!root)throw Error("Select a snapshot first.");
    await mutate("/api/settings",{root,manager:vortex?"vortex":"manual",server:state.server,public_key:state.public_key || ""});
    await refresh(true);
    nativeDetails();
    status.textContent=vortex?"Vortex deployment selected.":"PlayerSync snapshot selected. Use Host or Play to launch.";
  });
}
find("native-use").onclick=()=>selectTemplate(false);
find("native-return").onclick=()=>selectTemplate(true);

const profileInventoryPath = "/api/profile-inventory";
const inventorySources = {
  saved: "Saved ModPack", managed: "Player Sync snapshot", vortex: "Vortex",
  r2modman: "r2modman", thunderstore: "Thunderstore",
};
const inventoryEvidenceLabels = {
  saved: "Saved file pins", staged: "Staged files", deployed: "Deployed files", manager: "Manager metadata",
};
const inventoryStatusLabels = {
  ready: "File inventory available", unverified: "File evidence unverified", incomplete: "File evidence incomplete",
};
let inventoryView = null;
let inventoryReading = false;
let inventoryPosting = false;
let inventoryRevision = 0;
let inventoryReadError = "";
let inventoryMutationError = "";
let inventoryResultScope = null;
let inventoryDraftKey = "";
let assistantInventoryContext = null;

function selectedInventoryProfiles() {
  const profiles = inventoryView?.profiles || [];
  const profile = profiles.find(({ id }) => id === find("inventory-source").value);
  const other = profiles.find(({ id }) => id === find("inventory-other").value && id !== profile?.id);
  return { profile, other };
}

function inventoryScope(profile, other) {
  return {
    id: profile.id, revision: profile.revision,
    ...(other ? { other_id: other.id, other_revision: other.revision } : {}),
  };
}

function inventoryScopeMatches(scope, profile, other) {
  return scope && profile?.id === scope.id && profile.revision === scope.revision &&
    (!scope.other_id || (other?.id === scope.other_id && other.revision === scope.other_revision));
}

function canPrepareInventoryCopy(profile) {
  return state?.manager === "vortex" && profile?.source === "vortex" && profile.active;
}

function inventoryGameClosed() {
  return state?.game_state === "closed" && closedForSetup() && !busy;
}

function renderInventoryList(id, rows, makeRow, empty = "") {
  const list = find(id);
  const key = JSON.stringify([rows, empty]);
  if (list.dataset.rows === key) return;
  list.dataset.rows = key;
  list.replaceChildren(...(!rows.length && empty ? [create("li", "", empty)] : rows.map(makeRow)));
}

function drawProfileInventory() {
  const view = inventoryView;
  const profiles = view?.profiles || [];
  const labels = profileOptionLabels(profiles, p => p.name + " · " + (inventorySources[p.source] || p.source));
  const options = profiles.map((p, i) => [
    p.id, labels[i] + (p.active ? " · active" : "") + (p.deployed ? " · deployed" : ""),
  ]);
  updateOptions(find("inventory-source"), options, options[0]?.[0]);
  const { profile } = selectedInventoryProfiles();
  updateOptions(find("inventory-other"), [["", "Choose a comparison profile"], ...options.filter(([id]) => id !== profile?.id)]);
  const { other } = selectedInventoryProfiles();
  const working = inventoryPosting || view?.busy;
  const unavailable = !view || Boolean(inventoryReadError);
  const disabled = working || unavailable;
  const canPrepare = canPrepareInventoryCopy(profile);
  const closed = inventoryGameClosed();
  const prepared = !working && inventoryScopeMatches(view?.prepared, profile) ? view.prepared : null;
  find("inventory-refresh").disabled = disabled;
  find("inventory-source").disabled = disabled || !profiles.length;
  find("inventory-selection").hidden = !profile;
  find("inventory-other").disabled = disabled || profiles.length < 2;
  find("inventory-compare").disabled = disabled || !profile || !other;
  find("inventory-validate").disabled = disabled || !profile || (canPrepare && !closed);
  setText("inventory-validate", canPrepare ? "Validate and prepare copy" : "Validate local files");
  setText("inventory-validate-tip", canPrepare && !prepared ?
    (closed ? "Validation can prepare a separate copy from the active Vortex selection." :
      "Close Planet Crafter and finish any active session to prepare an isolated copy.") : "");
  find("inventory-assist").disabled = disabled || !profile;
  const canClone = Boolean(profile?.cloneable && view.library_revision);
  const name = find("inventory-clone-name");
  const draftKey = canClone ? JSON.stringify([profile.id, profile.revision, view.library_revision]) : "";
  if (inventoryDraftKey !== draftKey) {
    inventoryDraftKey = draftKey;
    name.value = "";
    find("inventory-clone-review").open = false;
  }
  find("inventory-clone-review").hidden = !canClone;
  name.disabled = disabled || !canClone;
  find("inventory-clone-save").disabled = name.disabled || !name.value.trim();
  if (profile) {
    const packages = profile.packages || [];
    const managerPackages = packages.filter(item => item.manager_record);
    const disabledPackages = managerPackages.filter(item => item.disabled).length;
    const missingPackages = managerPackages.filter(item => !item.disabled && item.status === "missing").length;
    const enabledPackages = managerPackages.length - disabledPackages - missingPackages;
    const knownFiles = Number.isInteger(profile.file_count) && (profile.file_count > 0 || profile.status === "ready");
    setText("inventory-evidence", [
      inventoryEvidenceLabels[profile.evidence] || "Evidence unavailable",
      inventoryStatusLabels[profile.status] || "Status unavailable",
      knownFiles ? profile.file_count + (profile.file_count === 1 ? " DLL identified" : " DLLs identified") : "DLL count unverified",
      managerPackages.length ? "Manager packages: " + enabledPackages + " enabled, " + disabledPackages + " disabled" : "",
      missingPackages ? missingPackages + (missingPackages === 1 ? " missing selection" : " missing selections") : "",
    ].filter(Boolean).join(" · "));
    setText("inventory-note", profile.note || (profile.status === "ready" ? "" : "Cloning requires verified files."));
    setText("inventory-clone-evidence", "Save DLL pins from " + profile.name +
      " as an inactive ModPack. Use the original packages for configuration and assets.");
    const hashLabel = profile.source === "saved" ? "Pinned SHA-256" :
      profile.source === "vortex" ? "Staged file set SHA-256" : "Local file SHA-256";
    renderInventoryList("inventory-packages", packages, p => {
      const row = create("li");
      const detail = [
        p.version, p.disabled ? "Disabled" : p.status,
        p.source, p.mod_id ? "Mod " + p.mod_id : "", p.file_id ? "File " + p.file_id : "",
      ].filter(Boolean);
      row.append(create("strong", "", p.name || p.id));
      if (detail.length) row.append(create("p", "hint", detail.join(" · ")));
      row.append(p.sha256 ? create("code", "", hashLabel + " " + p.sha256) : create("p", "hint", "Checksum unavailable"));
      return row;
    }, profile.status === "ready" ? "No entries found." : "Package inventory unavailable.");
  }
  const warnings = view?.warnings || [];
  find("inventory-warnings").hidden = warnings.length === 0;
  setText("inventory-warning-title", "Discovery notes · " + warnings.length);
  renderInventoryList("inventory-warning-list", warnings, warning => create("li", "", warning));
  const showResult = !working && inventoryScopeMatches(inventoryResultScope, profile, other) && (view.plan || view.result);
  const plan = showResult ? view.plan : null;
  const resultArea = find("inventory-result-area");
  const result = showResult ? view.result || (plan?.ready ? "File comparison passed." : "Review the file differences.") : "";
  resultArea.hidden = !showResult && !prepared;
  setText("inventory-result", result === prepared?.message || (prepared?.phase === "ready" && !plan) ? "" : result);
  find("inventory-prepared").hidden = !prepared;
  find("inventory-play").disabled = disabled || !prepared?.can_play || !closed;
  const recovered = prepared?.recovered || [];
  const runtimeProof = prepared?.verified && prepared.phase === "running" &&
    Number.isInteger(prepared.loaded) && Number.isInteger(prepared.expected)
    ? prepared.loaded + " of " + prepared.expected + " expected plugins loaded." : "";
  const recoveredSummary = recovered.length > 3 ? recovered.length + " DLLs recovered." :
    recovered.length ? "Recovered " + recovered.join(", ") + "." : "";
  setText("inventory-play-status", prepared ? [runtimeProof || prepared.message, recoveredSummary,
    !closed && ["ready", "closed"].includes(prepared.phase) ?
      "Close Planet Crafter and finish any active session to play this copy." : "",
  ].filter(Boolean).join(" ") : "");
  const planKey = JSON.stringify(plan);
  if (resultArea.dataset.plan !== planKey) {
    resultArea.dataset.plan = planKey;
    describePlan(find("inventory-plan"), plan);
  }
  const status = inventoryMutationError || inventoryReadError || view?.error ||
    (working ? "Checking profile evidence…" : !view ? "Connecting…" : view.phase === "idle" ? "Refresh to discover local profiles." :
      !profiles.length ? "No local profiles were found." : "");
  setText("inventory-status", status);
}

async function readProfileInventory() {
  if (find("inventory-panel").hidden || document.hidden || !state?.csrf ||
      inventoryReading || inventoryPosting) return;
  inventoryReading = true;
  const revision = inventoryRevision;
  try {
    const view = await request(profileInventoryPath, undefined, true);
    if (inventoryRevision !== revision) return;
    inventoryView = view;
    inventoryReadError = "";
  } catch {
    if (inventoryRevision === revision) inventoryReadError = "Could not read the profile inventory. Retrying…";
  } finally {
    inventoryReading = false;
    drawProfileInventory();
  }
}

async function changeProfileInventory(action, context, extra = {}) {
  if (inventoryPosting || inventoryView?.busy) return;
  inventoryRevision++;
  inventoryPosting = true;
  inventoryMutationError = "";
  inventoryResultScope = null;
  drawProfileInventory();
  try {
    inventoryView = await request(profileInventoryPath, { action, ...context, ...extra }, true);
    inventoryReadError = "";
    inventoryResultScope = context;
    if (action === "clone") {
      find("inventory-clone-name").value = "";
      find("inventory-clone-review").open = false;
    }
  } catch (error) {
    inventoryMutationError = error.message;
  } finally {
    inventoryPosting = false;
    drawProfileInventory();
  }
}

for (const id of ["inventory-source", "inventory-other", "inventory-clone-name"]) {
  find(id).addEventListener(id === "inventory-clone-name" ? "input" : "change", () => {
    inventoryMutationError = "";
    drawProfileInventory();
  });
}
find("inventory-refresh").addEventListener("click", () => void changeProfileInventory("refresh"));
for (const action of ["compare", "validate"]) {
  find("inventory-" + action).addEventListener("click", () => {
    if (find("inventory-" + action).disabled) return;
    const { profile, other } = selectedInventoryProfiles();
    if (profile && (action !== "compare" || other)) {
      void changeProfileInventory(action, inventoryScope(profile, action === "compare" ? other : undefined));
    }
  });
}
find("inventory-play").addEventListener("click", () => {
  const { profile } = selectedInventoryProfiles();
  const prepared = inventoryView?.prepared;
  if (!find("inventory-play").disabled && prepared?.can_play && inventoryGameClosed() &&
      inventoryScopeMatches(prepared, profile)) {
    void changeProfileInventory("play", inventoryScope(profile));
  }
});
find("inventory-clone").addEventListener("submit", event => {
  event.preventDefault();
  if (find("inventory-clone-save").disabled) return;
  const name = find("inventory-clone-name").value.trim();
  if (new TextEncoder().encode(name).length > 64) {
    inventoryMutationError = "Shorten the clone name to 64 UTF-8 bytes.";
    drawProfileInventory();
    return;
  }
  const { profile } = selectedInventoryProfiles();
  void changeProfileInventory("clone", inventoryScope(profile), { name, library_revision: inventoryView.library_revision });
});
find("inventory-assist").addEventListener("click", () => {
  const { profile, other } = selectedInventoryProfiles();
  if (!profile) return;
  const labels = [find("inventory-source").selectedOptions[0].textContent];
  if (other) labels.push(find("inventory-other").selectedOptions[0].textContent);
  assistantInventoryContext = {
    scope: inventoryScope(profile, other),
    label: labels.map((label, i) => "source-" + (i + 1) + " · " + label).join(" / "),
  };
  showWorkspacePanel("assistant");
});

let assistantView = null;
let assistantReading = false;
let assistantPosting = false;
let assistantRevision = 0;
let assistantReadError = "";
let assistantMutationError = "";
let assistantMessages = [];
let assistantDraftProposal = "";

function drawAssistant() {
  const view = assistantView;
  const usable = Boolean(view?.available && view.enabled && !assistantReadError);
  const busy = assistantPosting || view?.busy;
  const input = find("assistant-question");
  const enabled = find("assistant-enabled");
  const name = find("assistant-draft-name");
  const messages = view?.messages || [];
  const log = find("assistant-log");
  const check = usable && view.action === "check_dependencies" && Boolean(view.proposal);
  const clone = usable && view.action === "clone_profile" && view.clone;
  const draft = usable && Boolean(view.proposal) && ((view.action === "draft_profile" && view.draft) || clone);
  const draftProposal = draft ? view.proposal : "";
  if (assistantDraftProposal !== draftProposal) {
    assistantDraftProposal = draftProposal;
    name.value = "";
  }
  if (!assistantPosting) enabled.checked = Boolean(view?.enabled);
  enabled.disabled = assistantPosting || Boolean(assistantReadError) || !(view?.available || view?.enabled);
  input.disabled = !usable || assistantPosting;
  find("assistant-send").disabled = !usable || busy || !input.value.trim();
  find("assistant-clear").disabled = assistantPosting || !(messages.length || view?.busy || view?.error);
  find("assistant-check-proposal").hidden = !check;
  find("assistant-apply").disabled = !check || busy;
  find("assistant-draft-proposal").hidden = !draft;
  find("assistant-inventory").hidden = !assistantInventoryContext;
  setText("assistant-inventory-context", assistantInventoryContext?.label || "");
  if (draft) {
    const include = view.draft?.include || [];
    const exclude = view.draft?.exclude || [];
    const cloneCount = clone ? clone.packages + (clone.packages === 1 ? " package" : " packages") : "";
    setText("assistant-draft-title", clone ? "Save an inactive copy of " + clone.name : "Save a separate ModPack with these changes");
    setText("assistant-draft-include", clone ? [clone.manager, cloneCount].filter(Boolean).join(" · ") :
      include.length ? "Include · " + include.join(", ") : "");
    setText("assistant-draft-exclude", exclude.length ? "Exclude · " + exclude.join(", ") : "");
    setText("assistant-draft-save", clone ? "Save inactive clone" : "Save draft");
  }
  name.disabled = !draft || busy;
  find("assistant-draft-save").disabled = name.disabled || !name.value.trim();
  if (messages.length < assistantMessages.length || assistantMessages.some(
    (message, i) => message.role !== messages[i]?.role || message.text !== messages[i]?.text
  )) {
    log.replaceChildren();
    assistantMessages = [];
  }
  if (messages.length > assistantMessages.length) {
    const follow = log.scrollHeight - log.scrollTop <= log.clientHeight + 24;
    for (const { role, text } of messages.slice(assistantMessages.length)) {
      const item = create("article", "assistant-message");
      item.dataset.role = role;
      item.append(create("strong", "", role === "user" ? "You" : "Assistant"), create("p", "", text));
      log.append(item);
    }
    assistantMessages = messages;
    if (follow) log.scrollTop = log.scrollHeight;
  }
  find("assistant-empty").hidden = messages.length > 0;
  const status = assistantMutationError || assistantReadError || view?.error ||
    (busy ? "Working…" : !view ? "Connecting…" : !view.available ? "The AI service has not been set up for this installation." :
      !view.enabled ? "AI is off." : "");
  setText("assistant-status", status);
}

async function readAssistant() {
  if (find("assistant-panel").hidden || document.hidden || !state?.csrf ||
      assistantReading || assistantPosting) return;
  assistantReading = true;
  const revision = assistantRevision;
  try {
    const view = await request("/api/assistant", undefined, true);
    if (assistantRevision !== revision) return;
    assistantView = view;
    assistantReadError = "";
  } catch {
    if (assistantRevision === revision) assistantReadError = "Could not read assistant status. Retrying…";
  } finally {
    assistantReading = false;
    drawAssistant();
  }
}

async function changeAssistant(body) {
  if (assistantPosting) return false;
  assistantRevision++;
  assistantPosting = true;
  assistantMutationError = "";
  drawAssistant();
  try {
    assistantView = await request("/api/assistant", body, true);
    assistantReadError = "";
    return true;
  } catch (error) {
    assistantMutationError = error.message;
    return false;
  } finally {
    assistantPosting = false;
    drawAssistant();
  }
}

function showWorkspacePanel(active = "", restoreFocus = "") {
  for (const name of ["inventory", "assistant"]) {
    find(name + "-panel").hidden = name !== active;
    find(name + "-toggle").setAttribute("aria-expanded", String(name === active));
  }
  if (active) find(active + "-title").focus();
  else if (restoreFocus) find(restoreFocus + "-toggle").focus();
  if (active === "assistant") {
    drawAssistant();
    void readAssistant();
  } else if (active === "inventory") {
    drawProfileInventory();
    void readProfileInventory();
  }
}

for (const name of ["inventory", "assistant"]) {
  find(name + "-toggle").addEventListener("click", () => showWorkspacePanel(find(name + "-panel").hidden ? name : "", name));
  find(name + "-close").addEventListener("click", () => showWorkspacePanel("", name));
  find(name + "-panel").addEventListener("keydown", event => {
    if (event.key === "Escape") showWorkspacePanel("", name);
  });
}
find("assistant-inventory-remove").addEventListener("click", () => {
  assistantInventoryContext = null;
  drawAssistant();
  if (!find("assistant-question").disabled) find("assistant-question").focus();
  else find("assistant-title").focus();
});
find("assistant-question").addEventListener("input", () => {
  assistantMutationError = "";
  drawAssistant();
});
find("assistant-draft-name").addEventListener("input", () => {
  assistantMutationError = "";
  drawAssistant();
});
find("assistant-enabled").addEventListener("change", event => void changeAssistant({ enabled: event.target.checked }));
find("assistant-clear").addEventListener("click", () => void changeAssistant({ clear: true }));
find("assistant-apply").addEventListener("click", () => {
  if (assistantView?.action === "check_dependencies" && assistantView.proposal) {
    void changeAssistant({ apply: "check_dependencies", proposal: assistantView.proposal });
  }
});
find("assistant-draft-proposal").addEventListener("submit", event => {
  event.preventDefault();
  if (find("assistant-draft-save").disabled) return;
  const name = find("assistant-draft-name").value.trim();
  if (new TextEncoder().encode(name).length > 64) {
    assistantMutationError = "Shorten the draft name to 64 UTF-8 bytes.";
    drawAssistant();
    return;
  }
  void changeAssistant({ apply: assistantView.action, proposal: assistantView.proposal, name });
});
find("assistant-form").addEventListener("submit", async event => {
  event.preventDefault();
  if (find("assistant-send").disabled) return;
  const input = find("assistant-question");
  const question = input.value.trim();
  if (new TextEncoder().encode(question).length > 1200) {
    assistantMutationError = "Shorten your message to 1,200 UTF-8 bytes.";
  } else if (await changeAssistant({ question, ...(assistantInventoryContext ? { inventory: assistantInventoryContext.scope } : {}) })) {
    input.value = "";
  }
  drawAssistant();
  if (!find("assistant-panel").hidden) input.focus();
});

void refresh();
setInterval(refresh, 1500);
