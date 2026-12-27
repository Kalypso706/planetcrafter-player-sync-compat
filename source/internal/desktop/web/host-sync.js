"use strict";

(() => {
  const trigger = button("Sync to Host", openSync, "primary");
  const bar = create("div", "toolbar");
  bar.append(trigger);
  find("onboarding-play-mode").append(bar);
  const dialog = create("dialog", "pairing-dialog");
  const header = create("header", "dialog-header");
  const title = create("h2");
  title.id = "host-sync-title";
  dialog.setAttribute("aria-labelledby", title.id);
  const close = button("×", () => dialog.close(), "icon-button");
  close.setAttribute("aria-label", "Close");
  header.append(title, close);
  const body = create("div", "fields pairing-body");
  dialog.append(header, body);
  document.body.append(dialog);
  let busy = false;
  let lastFolder = "";
  dialog.addEventListener("cancel", e => { if (busy) e.preventDefault(); });
  function render(role, disabled) {
    bar.hidden = role === "solo";
    trigger.disabled = disabled || busy || find("play-role").disabled;
    trigger.textContent = role === "guest" ? "Sync to Host" : "Prepare host bundle";
  }
  async function ready(response) {
    if (!response.active || !response.revision) return false;
    try {
      const result = await mutate("/api/host-sync", { action:"check-direct", root:state.root,
        revision:response.revision, id:response.active.id });
      return result.Direct;
    } catch { return false; }
  }
  function reviewGuest() {
    const mode = find("play-role");
    mode.value = "guest";
    mode.dispatchEvent(new Event("change"));
    if (mode.value === "guest") void openSync();
  }
  window.hostSyncUI = { render, ready, reviewGuest };
  render(find("play-role").value, true);
  async function openSync() {
    const library = window.modpackProfiles.snapshot();
    if (!library?.active || dialog.open || busy) return;
    const guest = find("play-role").value === "guest";
    const {active, revision} = library;
    const root = state.root;
    title.textContent = guest ? "Sync to Host" : "Prepare host bundle";
    const folder = create("input");
    folder.type = "text";
    folder.placeholder = "Downloads";
    folder.value = lastFolder;
    const label = create("label", "fields", "Bundle folder · optional local or mapped drive path");
    label.append(folder);
    const status = create("p", "dialog-text pack-description");
    status.setAttribute("role", "status");
    const details = create("details", "pairing-mods");
    const action = button("Review", run, "primary");
    const info = create("p", "hint", guest
      ? "Install only trusted code. Sync changes deployed DLLs directly. Close the game and pause mod deployment. A later manager deployment can undo replacements. Backups stay under BepInEx."
      : "Creates a ZIP of required plugin DLLs only. Share only builds you have permission to distribute. The pairing code carries the profile separately.");
    const scope = create("strong", "pairing-profile", active.name + " · " + state.manager);
    const path = create("p", "hint pack-description", root);
    body.replaceChildren(scope, path, label, details, info, status, action);
    dialog.showModal();
    let plan;
    folder.addEventListener("input", () => {
      plan = null;
      details.replaceChildren();
      status.textContent = "";
      action.textContent = "Review";
      action.hidden = false;
    });
    async function run() {
      if (busy) return;
      busy = close.disabled = action.disabled = folder.disabled = true;
      const request = plan ? (guest ? (plan.Direct ? "direct" : "install") : "export") : "preview";
      status.textContent = plan ? "Verifying files…" : "Checking the active profile…";
      try {
        lastFolder = folder.value.trim();
        const result = await mutate("/api/host-sync", {action:request, root, id:active.id,
          revision, folder:lastFolder, review:plan?.Review || ""});
        if (request !== "preview") {
          status.textContent = guest
            ? "All required DLLs verified. Backup folder — " + result.Backup
            : "Bundle ready in " + result.Folder + " — " + result.Bundle + ". Use the same folder on the guest or send this ZIP privately.";
          action.hidden = label.hidden = true;
          return;
        }
        plan = result;
        label.hidden = guest && plan.Direct;
        const rows = guest ? plan.Changes.map(c => (c.Old ? "Replace " : "Install ") + c.Path)
          : active.items.filter(i => i.role === "required").map(i => i.id + ".dll");
        details.open = guest && rows.length > 0;
        details.replaceChildren(create("summary", "", rows.length + (guest ? " changes" : " required DLLs")),
          ...rows.map(text => create("p", "hint pack-description", text)));
        if (guest && !rows.length) {
          status.textContent = "All required DLLs already match.";
          action.hidden = true;
        } else if (!guest && plan.Changes.length) {
          status.textContent = "Host deployment differs from the profile. Compare installed mods first.";
          action.hidden = true;
        } else {
          status.textContent = guest && plan.Direct ? "Verified downloads from your paired host are ready." :
            (guest ? "Use " : "Save ") + plan.Bundle + " in " + plan.Folder;
          action.textContent = guest ? "Back up and apply " + rows.length + " changes" : "Create bundle";
        }
      } catch (e) {
        plan = null;
        status.textContent = e.message;
        action.textContent = "Review again";
      } finally {
        busy = close.disabled = action.disabled = folder.disabled = false;
      }
    }
    await run();
  }
})();
