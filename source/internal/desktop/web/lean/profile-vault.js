"use strict";

(() => {
  const endpoint = "/api/profile-vault";
  const dialog = find("profile-vault-dialog");
  const select = find("vault-profile-select");
  const search = find("vault-search");
  const list = find("vault-mods");
  const pageSize = 20;
  const messages = {
    disabled: "Automatic profile saving is off.",
    locked: "Waiting for secure storage. If this continues, reopen Player Sync through its desktop launcher.",
    "waiting-for-profile": "Select a mod profile so Player Sync can save its state.",
    syncing: "Saving the current profile…",
    saved: "Profile saved on the server.",
    unavailable: "Saved profiles are unavailable. Player Sync will try again.",
    invalid: "Player Sync could not verify the current profile. Check the selected installation.",
    capacity: "The profile could not be saved because storage is full.",
    deleting: "Waiting for the server to confirm deletion…",
    deleted: "The server copy was deleted.",
    "delete-failed": "Deletion has not been confirmed. Try again when the server is available.",
    paused: "Profile saving is paused while a different service is selected.",
  };
  const reasonNames = {
    unknown: "Unknown",
    player: "Disabled by player",
    preference: "Player preference",
    error: "After an error",
    automatic: "Automatic rule",
  };
  const managerNames = {
    r2modman: "r2modman",
    thunderstore: "Thunderstore",
    vortex: "Vortex",
    modconfmenu: "ModConfMenu",
    manual: "Manual installation",
    managed: "Player Sync Managed",
    guest: "Co-op guest",
    temporary: "Temporary play",
  };
  const openMods = new Set();
  const reasonDrafts = new Map();
  let opener = null;
  let view = null;
  let epoch = 0;
  let reading = false;
  let readFailed = false;
  let posting = false;
  let page = 0;
  let signature = "";

  function statusTime(value) {
    const date = new Date(value);
    return Number.isFinite(value) && value > 0 && Number.isFinite(date.getTime()) ? date.toLocaleString() : "";
  }

  function feedback(message = "") {
    setText("vault-feedback", message);
    find("vault-feedback").hidden = !message;
  }

  function canMarkReasons() {
    return Boolean(view?.enabled && view.unlocked && view.available && !view.deletePending && !posting);
  }

  function observedState(mod) {
    const installed = ["Installation unknown", "Not installed", "Installed"][mod.installed] || "Installation unknown";
    const manager = ["Manager state unknown", "Disabled by manager", "Enabled by manager"][mod.managerEnabled] || "Manager state unknown";
    const loaded = ["Load state unknown", "Not loaded", "Loaded"][mod.loaded] || "Load state unknown";
    const active = ["Activity unknown", "Inactive in game", "Active in game"][mod.active] || "Activity unknown";
    const enabled = ["In-game switch unknown", "In-game switch off", "In-game switch on"][mod.enabled] || "In-game switch unknown";
    return [installed, manager, loaded, active, enabled].join(" · ");
  }

  function configuration(label, settings) {
    const details = create("details");
    details.append(create("summary", "", label));
    if (!settings?.length) {
      details.append(create("p", "hint", "No supported setting values recorded."));
      return details;
    }
    const values = create("dl", "vault-mod-settings");
    for (const setting of settings) {
      values.append(create("dt", "", [setting.section, setting.key].filter(Boolean).join(" / ")),
        create("dd", "", setting.value));
    }
    details.append(values);
    return details;
  }

  function disableReason(profile, mod, key) {
    const form = create("form", "vault-reason");
    const label = create("label", "", "Why this mod was disabled");
    const reason = create("select");
    const draft = reasonDrafts.get(key);
    for (const id of ["unknown", "player", "preference", "error"]) {
      const option = create("option", "", reasonNames[id]);
      option.value = id;
      reason.append(option);
    }
    if (mod.reason === "automatic") {
      const option = create("option", "", reasonNames.automatic);
      option.value = "automatic";
      option.disabled = true;
      reason.append(option);
    }
    reason.value = draft || (Object.hasOwn(reasonNames, mod.reason) ? mod.reason : "unknown");
    label.append(reason);
    const submit = create("button", "", "Save reason");
    submit.type = "submit";
    submit.disabled = !canMarkReasons() || reason.value === "automatic";
    reason.disabled = !canMarkReasons();
    reason.addEventListener("change", () => {
      reasonDrafts.set(key, reason.value);
      submit.disabled = !canMarkReasons() || reason.value === "automatic";
    });
    form.addEventListener("submit", async event => {
      event.preventDefault();
      if (!canMarkReasons() || reason.value === "automatic") return;
      const requested = { action: "reason", profileId: profile.id, modId: mod.id, reason: reason.value };
      if (await submitAction(requested)) reasonDrafts.delete(key);
    });
    form.append(label, submit);
    return form;
  }

  function modBody(profile, mod, key) {
    const body = create("div", "vault-mod-body");
    body.append(create("p", "hint", observedState(mod)));
    if (mod.sha256) body.append(create("p", "hint", "Build SHA-256 · " + mod.sha256));
    if (mod.reason && mod.reason !== "unknown") {
      const origin = mod.reasonSource === "manual" ? " · Player recorded"
        : mod.reasonSource === "explicit-guard" ? " · Game reported" : "";
      body.append(create("p", "hint", (reasonNames[mod.reason] || reasonNames.unknown) + origin));
    }
    const observed = statusTime(mod.observedAt);
    if (observed) body.append(create("p", "hint", "Observed " + observed));
    body.append(configuration("Saved settings", mod.settings));
    if (mod.lastUsed) {
      const lastUsed = statusTime(mod.lastUsed.at);
      const build = mod.lastUsed.version ? "Version " + mod.lastUsed.version : "";
      const gameState = ["Activity unknown", "Inactive", "Active"][mod.lastUsed.active] || "Activity unknown";
      const switchState = ["Switch unknown", "Switch off", "Switch on"][mod.lastUsed.enabled] || "Switch unknown";
      body.append(create("p", "hint", [lastUsed && "Last used " + lastUsed, build, gameState, switchState].filter(Boolean).join(" · ")));
      if (mod.lastUsed.sha256 && mod.lastUsed.sha256 !== mod.sha256) {
        body.append(create("p", "hint", "Last used build SHA-256 · " + mod.lastUsed.sha256));
      }
      body.append(configuration("Settings last observed in game", mod.lastUsed.settings));
    } else if (statusTime(mod.lastUsedAt)) {
      body.append(create("p", "hint", "Last used " + statusTime(mod.lastUsedAt)));
    }
    const disabled = mod.managerEnabled === 1 || mod.enabled === 1 || mod.active === 1;
    if (disabled) body.append(disableReason(profile, mod, key));
    return body;
  }

  function modRow(profile, mod) {
    const key = profile.id + "/" + mod.id;
    const row = create("li");
    row.dataset.vaultModKey = key;
    const details = create("details");
    const title = create("summary", "", [mod.id, mod.version].filter(Boolean).join(" · "));
    details.append(title);
    const stateLine = create("p", "hint vault-mod-states", observedState(mod));
    details.open = openMods.has(key);
    if (details.open) details.append(modBody(profile, mod, key));
    details.addEventListener("toggle", () => {
      if (details.open) {
        openMods.add(key);
        if (details.lastElementChild === title) details.append(modBody(profile, mod, key));
      } else {
        openMods.delete(key);
      }
    });
    function stateVisibility() {
      stateLine.hidden = details.open;
    }
    details.addEventListener("toggle", stateVisibility);
    stateVisibility();
    row.append(details, stateLine);
    return row;
  }

  function drawProfile() {
    const profiles = view?.profiles || [];
    find("vault-profile").hidden = !profiles.length;
    if (!profiles.length) {
      select.replaceChildren();
      delete select.dataset.options;
      list.replaceChildren();
      signature = "";
      return;
    }
    const prior = select.value;
    const options = profiles.map((profile, index) => [
      profile.id,
      (managerNames[profile.manager] || "Mod manager") + " profile " + (index + 1),
    ]);
    updateOptions(select, options, prior || options[0][0]);
    const profile = profiles.find(row => row.id === select.value) || profiles[0];
    if (prior && prior !== profile.id) page = 0;
    const lastPlayed = statusTime(profile.lastPlayedAt);
    const latest = statusTime(profile.observedAt);
    setText("vault-profile-detail", [lastPlayed ? "Last played " + lastPlayed : "No game use recorded",
      latest && "Last observed " + latest].filter(Boolean).join(" · "));
    const query = search.value.trim().toLowerCase();
    const mods = profile.mods.filter(mod => [mod.id, mod.version].some(value => value?.toLowerCase().includes(query)));
    page = Math.min(page, Math.max(0, Math.ceil(mods.length / pageSize) - 1));
    const index = page * pageSize;
    const rows = mods.slice(index, index + pageSize);
    const nextSignature = JSON.stringify([profile.id, rows, canMarkReasons()]);
    if (signature !== nextSignature) {
      const focus = document.activeElement;
      const focusedKey = focus?.closest("[data-vault-mod-key]")?.dataset.vaultModKey;
      const expandedSettings = new Map();
      for (const row of list.children) {
        const labels = Array.from(row.querySelectorAll(".vault-mod-body details[open] > summary"), node => node.textContent);
        if (labels.length) expandedSettings.set(row.dataset.vaultModKey, new Set(labels));
      }
      list.replaceChildren(...(rows.length ? rows.map(mod => modRow(profile, mod)) :
        [create("li", "hint", query ? "No matching mods." : "No mods saved for this profile.")]));
      for (const row of list.children) {
        const labels = expandedSettings.get(row.dataset.vaultModKey);
        if (!labels) continue;
        for (const detail of row.querySelectorAll(".vault-mod-body details")) {
          detail.open = labels.has(detail.firstElementChild.textContent);
        }
      }
      if (focusedKey) {
        const row = Array.from(list.children).find(item => item.dataset.vaultModKey === focusedKey);
        (row?.querySelector(focus.localName + ":not(:disabled)") || row?.querySelector("summary") || search).focus({ preventScroll: true });
      }
      signature = nextSignature;
    }
    setText("vault-page-count", mods.length ? (index + 1) + "–" + (index + rows.length) + " of " + mods.length + " mods" : "");
    find("vault-previous").disabled = page === 0;
    find("vault-next").disabled = index + rows.length >= mods.length;
  }

  function hideDeleteReview() {
    find("vault-delete-review").hidden = true;
    find("vault-delete").setAttribute("aria-expanded", "false");
  }

  function draw() {
    const statusMessage = readFailed ? "Could not read saved profiles. Player Sync will try again."
      : view?.status === "disabled" && !view.available
      ? "Select the official Player Sync service to save profiles."
      : Object.hasOwn(messages, view?.status) ? messages[view.status]
      : view ? "Checking the selected installation…" : "Checking saved profiles…";
    const lastSaved = statusTime(view?.updatedAt);
    setText("vault-status", lastSaved && view.status === "saved" ? "Last saved " + lastSaved + "." : statusMessage);
    const reference = /^[a-f0-9]{64}$/.test(view?.reference || "") ? view.reference : "";
    find("vault-reference").hidden = !reference;
    const referenceValue = find("vault-reference-value");
    if (referenceValue.value !== reference) referenceValue.value = reference;
    const enable = find("vault-enable");
    enable.hidden = view?.enabled || !view?.available || Boolean(view.deletePending);
    enable.disabled = posting;
    const refresh = find("vault-refresh");
    refresh.hidden = !view?.enabled;
    refresh.disabled = posting || Boolean(view?.busy) || !view?.unlocked || !view?.available;
    const disable = find("vault-disable");
    disable.hidden = !view?.enabled;
    disable.disabled = posting;
    const remove = find("vault-delete");
    remove.hidden = !view?.available || view?.status === "deleted";
    remove.disabled = posting || view?.status === "deleting";
    if (remove.hidden) hideDeleteReview();
    find("vault-delete-confirm").disabled = remove.disabled;
    setText("vault-delete", view?.deletePending ? "Retry server deletion" : "Delete server copy");
    const support = find("vault-support-patches-allowed");
    find("vault-support-patches").hidden = typeof view?.supportPatches !== "boolean";
    support.checked = Boolean(view?.supportPatches);
    support.disabled = posting || (!support.checked && (!view?.available || !view.enabled || view.deletePending));
    drawProfile();
  }

  async function poll() {
    if (!dialog.open || reading || posting) return;
    reading = true;
    const current = epoch;
    try {
      const next = await request(endpoint);
      if (dialog.open && epoch === current) {
        view = next;
        readFailed = false;
      }
    } catch {
      if (dialog.open && epoch === current) {
        view = null;
        readFailed = true;
      }
    } finally {
      reading = false;
      if (dialog.open && epoch === current) draw();
    }
  }

  async function submitAction(form) {
    if (posting || !dialog.open) return false;
    posting = true;
    const current = ++epoch;
    feedback();
    draw();
    try {
      const next = await request(endpoint, form);
      if (dialog.open && epoch === current) {
        view = next;
        readFailed = false;
        if (form.action === "disable") feedback("Automatic saving stopped. The server copy can still be deleted.");
        if (form.action === "reason") feedback("Disable reason queued for saving.");
      }
      return true;
    } catch (problem) {
      if (dialog.open && epoch === current) feedback(problem.message);
      return false;
    } finally {
      posting = false;
      if (dialog.open && epoch === current) draw();
      else if (dialog.open) void poll();
    }
  }

  for (const id of ["vault-settings-open", "vault-mods-open"]) {
    find(id).addEventListener("click", event => {
      if (dialog.open) return;
      opener = event.currentTarget;
      dialog.showModal();
      find("profile-vault-title").focus();
      void poll();
    });
  }
  find("vault-close").addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => {
    epoch++;
    view = null;
    readFailed = false;
    reasonDrafts.clear();
    openMods.clear();
    page = 0;
    search.value = "";
    hideDeleteReview();
    feedback();
    draw();
    opener?.focus();
  });
  for (const action of ["enable", "refresh", "disable"]) {
    find("vault-" + action).addEventListener("click", () => void submitAction({ action }));
  }
  find("vault-support-patches-allowed").addEventListener("change", event => {
    void submitAction({ action: event.currentTarget.checked ? "support-patches-on" : "support-patches-off" });
  });
  find("vault-delete").addEventListener("click", () => {
    find("vault-delete-review").hidden = false;
    find("vault-delete").setAttribute("aria-expanded", "true");
    find("vault-delete-cancel").focus();
  });
  find("vault-delete-cancel").addEventListener("click", () => {
    hideDeleteReview();
    find("vault-delete").focus();
  });
  find("vault-delete-confirm").addEventListener("click", () => {
    hideDeleteReview();
    void submitAction({ action: "delete" });
  });
  find("vault-reference-copy").addEventListener("click", async () => {
    const field = find("vault-reference-value");
    if (!field.value) return;
    try {
      await navigator.clipboard.writeText(field.value);
      feedback("Support reference copied.");
    } catch {
      field.focus();
      field.select();
      feedback("Copy the selected support reference.");
    }
  });
  select.addEventListener("change", () => { page = 0; drawProfile(); });
  search.addEventListener("input", () => { page = 0; drawProfile(); });
  find("vault-previous").addEventListener("click", () => { page--; drawProfile(); });
  find("vault-next").addEventListener("click", () => { page++; drawProfile(); });
  setInterval(poll, 4000);
})();
