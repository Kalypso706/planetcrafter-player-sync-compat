"use strict";

(() => {
  const setupEndpoint = "/api/steam-launch-options";
  const setupStatus = {
    checking: "Checking Steam setup…",
    waiting: "Keep Player Sync open. In Steam, choose Steam → Exit. Reopen Steam when Player Sync finishes updating the setup.",
    ready: "Steam setup is ready.",
    custom: "Steam has custom launch options. Player Sync left them in place. Manual setup is in Advanced Options.",
    disabled: "Automatic Steam setup is off. You can enable it in Advanced Options.",
    unavailable: "Automatic Steam setup is unavailable. Check that Steam and the full Player Sync desktop package are installed.",
    error: "Could not finish Steam setup. Review Steam launch setup in Advanced Options."
  };
  let visible = false;
  let readingOptions = false;
  let writingOptions = false;
  let optionsRevision = 0;
  let setup = { state: "checking" };
  let actionError = "";
  let preparation = null;
  let readingPreparation = false;

  function setupVisible() {
    return visible || !find("advanced-panel").hidden && find("steam-launch-options-advanced").open;
  }

  function renderOptions() {
    const status = setup.state === "unavailable" && setup.available
      ? "Automatic Steam setup is unavailable. Manual setup is in Advanced Options."
      : setupStatus[setup.state];
    const message = writingOptions ? "Updating Steam setup…" : actionError ||
      (setup.state === "error" && setup.message) || status;
    setText("steam-launch-options-status", message);
    setText("steam-launch-options-advanced-status",
      !writingOptions && !actionError && setup.state !== "waiting" && setup.message || message);
    const enable = find("steam-launch-options-enable");
    const undo = find("steam-launch-options-restore");
    enable.hidden = !setup.can_enable;
    undo.hidden = !setup.can_restore;
    enable.disabled = undo.disabled = writingOptions;
    const options = setup.available && typeof setup.options === "string" ? setup.options : "";
    find("steam-launch-options-value").hidden =
      !options || !["custom", "disabled", "unavailable", "error"].includes(setup.state);
    const input = find("steam-launch-options-text");
    if (input.value !== options) {
      input.value = options;
      setText("steam-launch-options-copy-status", "");
    }
  }

  async function readOptions(force = false) {
    if (readingOptions || writingOptions || !force && !setupVisible()) return;
    readingOptions = true;
    const revision = optionsRevision;
    try {
      const next = await request(setupEndpoint);
      if (revision !== optionsRevision) return;
      setup = { ...next, state: Object.hasOwn(setupStatus, next.state) ? next.state : "unavailable" };
    } catch {
      if (revision === optionsRevision) setup = { state: "error", message: "Could not read Steam setup. Player Sync will retry." };
    } finally {
      readingOptions = false;
      if (revision !== optionsRevision && !writingOptions) void readOptions(true);
      renderOptions();
    }
  }

  async function changeSetup(action) {
    if (writingOptions || !(action === "restore" ? setup.can_restore : setup.can_enable)) return;
    writingOptions = true;
    optionsRevision++;
    actionError = "";
    renderOptions();
    try {
      await mutate(setupEndpoint, { action });
    } catch (error) {
      actionError = error.message || "Could not change Steam setup.";
    } finally {
      writingOptions = false;
      await readOptions(true);
      renderOptions();
    }
  }

  function show(next) {
    if (visible === next) return;
    visible = next;
    find("steam-launch-options").hidden = !visible;
    if (visible) {
      renderOptions();
      void readOptions();
    }
  }

  find("steam-launch-options-advanced").addEventListener("toggle", () => {
    if (setupVisible()) {
      renderOptions();
      void readOptions();
    }
  });
  find("steam-launch-options-enable").addEventListener("click", () => void changeSetup("enable"));
  find("steam-launch-options-restore").addEventListener("click", () => void changeSetup("restore"));
  find("steam-launch-options-copy").addEventListener("click", async () => {
    if (!setupVisible() || find("steam-launch-options-value").hidden) return;
    const input = find("steam-launch-options-text");
    try {
      await navigator.clipboard.writeText(input.value);
      setText("steam-launch-options-copy-status", "Copied Steam Launch Options.");
    } catch {
      input.focus();
      input.select();
      setText("steam-launch-options-copy-status", "Copy the selected text into Steam Launch Options.");
    }
  });

  async function readPreparation() {
    if (readingPreparation || !state?.csrf) return;
    readingPreparation = true;
    try {
      const view = await request("/api/preflight");
      const next = view.role === "guest" && view.generation ?
        { phase: view.phase, generation: view.generation, autoJoin: view.autoJoin, message: view.message } : null;
      if (JSON.stringify(preparation) === JSON.stringify(next)) return;
      preparation = next;
      window.sessionOnboarding?.render();
    } catch {
      // Steam's own launch status remains available while the monitor reconnects.
    } finally {
      readingPreparation = false;
    }
  }

  window.steamSetup = { show, currentPreparation: () => preparation };
  void readPreparation();
  setInterval(() => Promise.all([readPreparation(), readOptions()]), 1500);
})();
