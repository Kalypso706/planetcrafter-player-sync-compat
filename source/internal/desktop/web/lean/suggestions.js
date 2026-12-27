"use strict";

(() => {
  const dialog = find("suggestion-dialog");
  const opener = find("suggestions-open");
  const list = find("suggestion-rows");
  const input = find("suggestion-file");
  let rendered = "";
  let sending = false;
  let deploymentRequested = false;
  let lastOpener = opener;
  let lastCheck = 0;
  let chosenOffer = null;
  let offerScope = "";
  let offerRevision = 0;
  let receivedMod = null;
  let readingReceived = false;
  let receivedRevision = 0;
  let installTarget = null;
  let installTargetKey = "";
  let installTargetMessage = "";

  function canReview() {
    return Boolean(state?.csrf && gameClosed() && !sending &&
      launchHold() !== "deploying");
  }

  function gameClosed() {
    return state?.game_state === "closed" && !state.game_open;
  }

  function launchHold() {
    const view = state?.suggestions;
    if (deploymentRequested || view?.deployment?.status === "deploying") return "deploying";
    if (view && Object.hasOwn(view, "launch_hold")) {
      return ["", "review", "deploying"].includes(view.launch_hold) ? view.launch_hold : "review";
    }
    // Older monitors use total pending suggestions and the initial check.
    return view?.status === "checking" ? "checking" : view?.pending ? "review" : "";
  }

  function viewerAdvisory() {
    const view = state?.suggestions;
    return view?.launch_hold === "" && !launchHold() && (view.rows || []).some(row =>
      row.kind === "mod" && row.id === "interplanetaryinventoryviewer" &&
      row.version === "1.0.0" && row.state === "pending");
  }

  function updateOfferScope() {
    const selection = state?.manager_selection;
    const scope = JSON.stringify([
      state?.root, state?.manager, managerSelectionKey(), selection?.status, selection?.name,
    ]);
    if (scope === offerScope) return;
    offerScope = scope;
    offerRevision++;
    setText("suggestion-feedback", "");
  }

  function offerTarget() {
    if (!connected()) return null;
    const manager = sessionManagerNames[state.manager];
    if (!manager) return { manager: state.manager, name: "the BepInEx installation at " + state.root };
    const selected = state.manager_selection;
    if (selected?.manager !== state.manager || selected.root !== state.root || !selected.name) return null;
    const deployed = selected.status === "ready" && selected.selection;
    const canConfirm = state.manager === "vortex" && selected.status === "deploying";
    if (!deployed && !canConfirm) return null;
    return { manager: state.manager, name: manager + " profile “" + selected.name + "”", canConfirm };
  }

  function draw() {
    updateOfferScope();
    const view = state?.suggestions;
    const pending = (view?.pending || 0) + (receivedMod ? 1 : 0);
    opener.textContent = pending ? "Suggested Mods and Patches (" + pending + ")" : "Suggested Mods and Patches";
    opener.disabled = !state?.csrf;
    if (!dialog.open) return;
    const mutable = canReview();
    const key = JSON.stringify([view, offerScope, mutable, receivedMod, installTarget, installTargetMessage, sending]);
    if (rendered === key) return;
    rendered = key;
    const states = {
      checking: "Checking for suggestions…",
      waiting: "Waiting for the selected profile to be checked.",
      unselected: "Select a BepInEx installation to review suggestions.",
      offline: "The suggestion service is unavailable. Previously received suggestions are shown below.",
      "inventory-error": "Could not verify deployed plugins. Check your mod manager and try again.",
      "scope-error": "Could not read the active profile. Check your selected installation.",
      "decision-error": "Could not read saved suggestion decisions.",
    };
    setText("suggestion-status", view?.deployment?.message || states[view?.status] || (pending || view?.rows?.length
      ? gameClosed() ? "" : "Close Planet Crafter before making changes."
      : "No suggestions for the selected installation."));
    find("suggestion-refresh").disabled = sending || !state?.csrf;
    const focus = document.activeElement?.dataset.suggestionControl;
    const target = offerTarget();
    const rows = (view?.rows || []).map(row => drawRow(row, mutable, target));
    if (receivedMod) rows.push(drawReceivedMod(receivedMod, mutable));
    list.replaceChildren(...rows);
    if (focus) {
      const next = Array.from(list.querySelectorAll("[data-suggestion-control]"))
        .find(node => node.dataset.suggestionControl === focus && !node.disabled);
      (next || find("suggestion-title")).focus();
    }
  }

  function currentInstallKey() {
    return dialog.open && receivedMod && canReview()
      ? JSON.stringify([state.root, state.manager, receivedMod.review.digest])
      : "";
  }

  async function readInstallTarget() {
    const key = currentInstallKey();
    if (!key) {
      installTargetKey = "";
      installTarget = null;
      installTargetMessage = "";
      return;
    }
    if (installTargetKey === key) return;
    installTargetKey = key;
    installTarget = null;
    installTargetMessage = "";
    draw();
    try {
      const profile = await request("/api/mod-manager");
      if (installTargetKey !== key || currentInstallKey() !== key) return;
      installTarget = { key, ...profile };
    } catch (error) {
      if (installTargetKey === key) installTargetMessage = error.message;
    }
    draw();
  }

  async function readReceivedMod() {
    if (!state?.csrf || document.hidden || readingReceived || sending) return;
    readingReceived = true;
    const revision = receivedRevision;
    try {
      const view = await request("/api/friend-drop");
      if (!sending && receivedRevision === revision) {
        receivedMod = view?.phase === "received" && !view.supportPatch && view.review?.digest ? view : null;
      }
    } catch {
      // The package is revalidated before installation. Preserve an existing
      // suggestion when a local status refresh is temporarily unavailable.
    } finally {
      readingReceived = false;
      draw();
      void readInstallTarget();
    }
  }

  function drawReceivedMod(mod, mutable) {
    const { review } = mod;
    const section = create("section", "fields suggestion-row");
    section.append(create("h3", "", [review.name, review.version].filter(Boolean).join(" ")));
    section.append(create("p", "hint", "Optional mod delivered through Player Sync."));
    const details = create("details");
    const priorDetails = list.querySelector("[data-received-digest]");
    details.dataset.receivedDigest = review.digest;
    details.open = priorDetails?.dataset.receivedDigest === review.digest && priorDetails.open;
    details.append(create("summary", "", "Package details"));
    const files = create("ul", "pack-summary");
    for (const filename of review.files || []) files.append(create("li", "", filename));
    details.append(files);
    if (review.dependencies?.length) details.append(create("p", "hint", "Dependencies · " + review.dependencies.join(", ")));
    details.append(create("p", "hint", "Archive SHA-256 · " + review.digest));
    section.append(details);
    const target = installTarget?.key === currentInstallKey() ? installTarget : null;
    if (mod.message) section.append(create("p", "hint", mod.message));
    let installNote = installTargetMessage;
    if (!installNote) {
      if (state?.game_state !== "closed" || state.game_open) installNote = "Close Planet Crafter before installing this mod.";
      else if (!mutable || !mod.installAvailable || target?.busy) installNote = "Finish the current profile operation before installing.";
      else if (!target) installNote = "Checking the install target…";
      else if (target.prepared) installNote = "Installs into " + (target.name || "your managed profile") + ".";
      else installNote = "Prepare an editable profile in Mods to install this package.";
    }
    section.append(create("p", "hint", installNote));
    const actions = create("div", "actions");
    const install = button("Install", () => void changeReceivedMod("install", review.digest, target?.revision), "primary");
    const dismiss = button("Dismiss", () => void changeReceivedMod("dismiss", review.digest));
    install.dataset.suggestionControl = "received-install";
    dismiss.dataset.suggestionControl = "received-dismiss";
    install.disabled = !mutable || !mod.installAvailable || !target?.prepared || !target.revision || target.busy;
    dismiss.disabled = sending;
    actions.append(install, dismiss);
    section.append(actions);
    return section;
  }

  async function changeReceivedMod(action, digest, revision) {
    if (sending || !state?.csrf || receivedMod?.review.digest !== digest) return;
    if (action === "install" && (!canReview() || !receivedMod.installAvailable || !revision)) return;
    sending = true;
    deploymentRequested = action === "install";
    receivedRevision++;
    setText("suggestion-feedback", "");
    render();
    try {
      const next = await mutate("/api/friend-drop", action === "install" ? { action, revision, digest } : { action });
      receivedMod = next?.phase === "received" && !next.supportPatch && next.review?.digest ? next : null;
      if (action === "install" && !receivedMod) setText("suggestion-feedback", "Installation requested. Check Mods for the result.");
    } catch (error) {
      setText("suggestion-feedback", error.message);
    } finally {
      sending = false;
      deploymentRequested = false;
      installTarget = null;
      installTargetKey = "";
      render();
      void readReceivedMod();
    }
  }

  function drawRow(row, mutable, target) {
    const section = create("section", "fields suggestion-row");
    section.append(create("h3", "", row.name + " " + row.version));
    const details = row.kind === "patch" ? row.notes || "Signed repair for this installed build."
      : "Optional personal overlay. Press F5 in Planet Crafter to view stock across planets and shuttles.";
    section.append(create("p", "hint", details));
    const actionsNeedTarget = ["accepted", "deploy", "undo"];
    const revision = offerRevision;
    const actions = create("div", "actions");
    const add = (label, action) => {
      const node = button(label, () => void decision(action, row.key, revision));
      node.dataset.suggestionControl = row.key + "-" + action;
      node.disabled = !mutable || actionsNeedTarget.includes(action) && !target;
      actions.append(node);
    };
    if (row.state === "installed") {
      const status = target && !target.canConfirm ? "Verified in " + target.name + "." :
        "Waiting to confirm the selected installation.";
      section.append(create("p", "", status));
      if (row.undoable && state.manager === "manual") {
        section.append(create("p", "hint", "Undo repair restores the original DLL in this installation."));
        add("Undo repair", "undo");
        section.append(actions);
      }
      return section;
    }
    if (row.state === "skipped") section.append(create("p", "", "You skipped this offer."));
    if (row.state === "later") section.append(create("p", "", "Deferred for 24 hours."));
    if (target) {
      if (row.kind === "mod") {
        const change = target.manager === "vortex" ?
          "Install Viewer adds this mod to " + target.name + " and deploys it through Vortex." :
          "Install Viewer adds a local plugin to " + target.name + ".";
        section.append(create("p", "", change + " It stays installed for future launches."));
        if (target.canConfirm) {
          section.append(create("p", "hint", "Player Sync asks Vortex to confirm this profile’s deployment before installing."));
        }
        if (row.state === "accepted") {
          section.append(create("p", "hint", "Use the original Nexus ZIP in Downloads or choose the file yourself."));
        }
      } else {
        const change = target.manager === "manual" ?
          "Apply signed repair replaces the matching DLL in " + target.name + ". The repair stays applied until undone or superseded." :
          "Use the matching publisher update for " + target.name + ".";
        section.append(create("p", "", change));
      }
    } else {
      section.append(create("p", "", "Select the intended installation or profile in your mod manager and let Player Sync verify it."));
    }
    if (row.state === "pending" || row.state === "accepted") {
      const guide = row.state === "pending" ? "Accept saves your choice. " : "";
      section.append(create("p", "hint", guide +
        "An accepted offer pauses launches from Player Sync until you install the update, skip it or choose Remind me tomorrow."));
    } else {
      section.append(create("p", "hint", "Accept saves your choice."));
    }
    if (row.state !== "accepted") add("Accept", "accepted");
    if (row.state === "accepted" && row.kind === "mod") {
      add("Install Viewer", "deploy");
      actions.append(setupLink("Open Nexus Mods", row.url));
      const choose = button("Install from Nexus ZIP", () => {
        chosenOffer = { key: row.key, revision };
        input.click();
      });
      choose.disabled = !mutable || !target;
      choose.dataset.suggestionControl = row.key + "-zip";
      actions.append(choose);
    }
    if (row.state === "accepted" && row.kind === "patch") {
      if (state.manager === "manual") add("Apply signed repair", "deploy");
      if (row.pull_request) actions.append(setupLink("View upstream pull request", row.pull_request));
    }
    if (row.state !== "skipped") add("Skip", "skipped");
    if (["pending", "accepted"].includes(row.state) && launchHold() !== "deploying") {
      add("Remind me tomorrow", "later");
    }
    section.append(actions);
    return section;
  }

  function offerStillCurrent(revision) {
    updateOfferScope();
    return dialog.open && revision === offerRevision;
  }

  function currentOffer(action, key, revision) {
    return offerStillCurrent(revision) && canReview() &&
      state.suggestions?.rows?.some(row => row.key === key) &&
      (action === "skipped" || action === "later" || Boolean(offerTarget()));
  }

  async function decision(action, key, revision) {
    if (!currentOffer(action, key, revision)) return;
    sending = true;
    deploymentRequested = action === "deploy" || action === "undo";
    setText("suggestion-feedback", "");
    render();
    try {
      const next = await mutate("/api/suggestions", { action, key });
      if (offerStillCurrent(revision)) state = { ...state, suggestions: next };
    } catch (error) {
      if (offerStillCurrent(revision)) setText("suggestion-feedback", error.message);
    } finally {
      sending = false;
      deploymentRequested = false;
      render();
    }
  }

  async function check(force = false) {
    if (!state?.csrf || sending || document.hidden || (!force && Date.now() - lastCheck < 2000)) return;
    updateOfferScope();
    const revision = offerRevision;
    lastCheck = Date.now();
    try {
      await mutate("/api/suggestions", { action: "refresh" });
    } catch (error) {
      if (offerStillCurrent(revision)) setText("suggestion-feedback", error.message);
    }
  }

  async function install(file, offer) {
    if (!file || !offer) return;
    const { key, revision } = offer;
    if (!currentOffer("deploy", key, revision)) {
      if (dialog.open) setText("suggestion-feedback", "Review the current installation and choose the original Nexus ZIP again.");
      return;
    }
    sending = true;
    deploymentRequested = true;
    pendingDesktopWrites++;
    find("desktop-update-state").dataset.dirty = "true";
    setText("suggestion-feedback", "");
    render();
    try {
      const reply = await fetch("/api/suggestions/install", {
        method: "POST", cache: "no-store", signal: AbortSignal.timeout(30000),
        headers: { "Content-Type": "application/zip", "X-CSRF-Token": state.csrf, "X-Suggestion-Key": key },
        body: file,
      });
      const next = await reply.json();
      if (!reply.ok) throw new Error(next.error || "The Viewer could not be installed.");
      if (offerStillCurrent(revision)) state = { ...state, suggestions: next };
    } catch (error) {
      if (offerStillCurrent(revision)) setText("suggestion-feedback", error.message);
    } finally {
      pendingDesktopWrites--;
      sending = false;
      deploymentRequested = false;
      render();
    }
  }

  function clearInstallReview() {
    chosenOffer = null;
    installTarget = null;
    installTargetKey = "";
    installTargetMessage = "";
  }

  function open(trigger = opener) {
    if (!state?.csrf || document.querySelector("dialog[open]")) return;
    offerRevision++;
    clearInstallReview();
    lastOpener = trigger;
    rendered = "";
    setText("suggestion-feedback", "");
    dialog.showModal();
    draw();
    void check(true);
    void readReceivedMod();
    void readInstallTarget();
  }
  opener.addEventListener("click", () => open(opener));
  find("suggestions-close").addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => {
    // A native close event can arrive after the dialog has reopened.
    if (dialog.open) return;
    clearInstallReview();
    if (document.querySelector("dialog[open]")) return;
    const target = !lastOpener.disabled && lastOpener.getClientRects().length ? lastOpener : opener;
    target.focus();
  });
  find("suggestion-refresh").addEventListener("click", () => {
    installTargetKey = "";
    void check(true);
    void readReceivedMod();
  });
  document.addEventListener("visibilitychange", () => void check());
  window.addEventListener("focus", () => void check());
  input.addEventListener("change", () => {
    const file = input.files[0];
    input.value = "";
    const offer = chosenOffer;
    chosenOffer = null;
    void install(file, offer);
  });
  window.suggestedUpdates = {
    draw, check, open, launchHold, viewerAdvisory,
    launchBlocked: () => Boolean(launchHold()),
  };
  void readReceivedMod();
  setInterval(() => void readReceivedMod(), 3500);
})();
