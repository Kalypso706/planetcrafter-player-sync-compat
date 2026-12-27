"use strict";

(() => {
  const endpoint = "/api/support";
  const steps = {
    manager: ["Choose your mod manager", "Select the manager you use for Planet Crafter and confirm its installation.", "overview", "onboarding-manager"],
    profiles: ["Create or select a ModPack profile", "Choose a saved profile or create one from the mods your manager deployed.", "overview", "onboarding-profile"],
    activate: ["Review profile activation", "Select the profile you intend to use and choose Review activation.", "overview", "onboarding-profile"],
    import: ["Review a friend’s ModPack", "Open the import form to preview a code or file you received privately.", "overview", "overview-compare"],
    guest: ["Choose Guest", "Set Playing as to Guest if your friend is hosting.", "overview", "play-role"],
    host: ["Choose Host", "Set Playing as to Host if you are hosting.", "overview", "play-role"],
    compare: ["Compare installed mods", "Review how your deployed mods compare with the active profile.", "overview", "play-role"],
    bridge: ["Review Player Sync bridge setup", "Review the in-game bridge and dependencies for your mod manager.", "overview", "setup-overview"],
    updates: ["Check the desktop launcher", "Review the app version and automatic update status.", "overview", "desktop-update-title"],
  };
  const endMessages = {
    closed: "Support session ended.",
    expired: "Support session expired. Create another invite to continue.",
    unavailable: "Could not reach the support service. Try again.",
    "invite-unavailable": "The support invite expired or was already used. Ask for a new invite.",
    "invalid-data": "Could not verify the support session. Start with a new invite.",
    disconnected: "The other device disconnected. Create a new invite to reconnect.",
  };
  const activePhases = new Set(["starting", "waiting", "confirm", "active"]);
  const outcomes = {
    reviewed: "The player opened the step. They can make changes on their device.",
    declined: "The player declined the suggestion.",
    expired: "The suggestion expired before review.",
  };
  let session;
  let invite = "";
  let failure = "";
  let busy = "";
  let generation = 0;
  let settlingEnd = false;
  let renderedPeer;
  let renderedStep;
  const endButtons = [find("support-end")];
  for (const header of document.querySelectorAll("dialog .dialog-header")) {
    const end = button("End support", endSession, "danger support-dialog-end");
    header.insertBefore(end, header.lastElementChild);
    endButtons.push(end);
  }

  function textFor(dictionary, value) {
    return Object.hasOwn(dictionary, value) ? dictionary[value] : "";
  }

  function proposal() {
    const next = session?.proposal;
    return Number.isSafeInteger(next?.id) && textFor(steps, next.step) ? next : null;
  }

  function statusText() {
    switch (session?.phase) {
      case "starting": return "Connecting to the support service…";
      case "waiting": return session.role === "helper" ? "Waiting for the player to confirm you." : "Waiting for your helper to join.";
      case "confirm": return "Compare the confirmation phrase with your helper before sharing.";
      case "active": return session.role === "helper" ? "Connected to the player." : "Sharing setup status with your helper.";
      case "ended": return textFor(endMessages, session.reason) || "Support session ended.";
      case "idle": return "Get help with setup or join as a helper.";
      default: return "Connecting to Player Sync…";
    }
  }

  function renderPeer(peer) {
    const enabled = (value, yes, no) => value === true ? yes : value === false ? no : "Waiting for status";
    const version = typeof peer?.version === "string" && /^\d{1,3}\.\d{1,3}\.\d{1,3}$/.test(peer.version)
      ? peer.version : "Waiting for status";
    const count = (value) => Number.isSafeInteger(value) && value >= 0 ? value : "Waiting for status";
    const entries = [
      ["Player Sync version", version],
      ["Automatic updates", enabled(peer?.updates, "Available", "Launcher required")],
      ["Mod manager", peer ? managerFor(peer.manager).name : "Waiting for status"],
      ["Saved profiles", count(peer?.profileCount)],
      ["Profile active", enabled(peer?.activeProfile, "Yes", "No")],
      ["Player Sync bridge", enabled(peer?.bridgeReady, "Ready", "Setup needed")],
      ["Planet Crafter", enabled(peer?.gameRunning, "Running", "Closed")],
    ];
    if (peer?.playRole === "host" || peer?.playRole === "guest") {
      entries.push(["Playing as", peer.playRole === "host" ? "Host" : "Guest"]);
    }
    if (Number.isSafeInteger(peer?.compatibilityIssues)) {
      entries.push(["Compatibility differences", count(peer.compatibilityIssues)]);
    }
    const key = JSON.stringify(entries);
    if (key === renderedPeer) return;
    renderedPeer = key;
    find("support-peer").replaceChildren(...entries.flatMap(([label, value]) => [
      create("dt", "", label), create("dd", "", value),
    ]));
  }

  function render() {
    const phase = session?.phase;
    const ongoing = activePhases.has(phase);
    const helping = session?.role === "helper";
    const suggested = proposal();
    const reviewing = phase === "active" && !helping && Boolean(suggested);
    const sharesInvite = phase === "waiting" && !helping && Boolean(invite);
    const checkPhrase = (phase === "confirm" || (phase === "waiting" && helping)) && session?.phrase;

    setText("support-status", statusText());
    setText("support-bar-status", failure || (reviewing ? "Your helper suggested a step." : statusText()));
    setText("support-error", failure);
    find("support-error").hidden = !failure;
    find("support-bar").hidden = !ongoing;
    find("support-review-link").hidden = !reviewing;
    for (const end of endButtons) {
      end.hidden = !ongoing;
      end.disabled = settlingEnd;
    }

    const expiry = ongoing && Number.isSafeInteger(session.expires) && session.expires > 0
      ? new Date(session.expires * 1000).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" }) : "";
    setText("support-expiry", expiry ? "Ends at " + expiry : "");
    find("support-expiry").hidden = !expiry;

    find("support-entry").hidden = !["idle", "ended"].includes(phase);
    find("support-start").disabled = Boolean(busy) || !state?.csrf;
    find("support-join-button").disabled = Boolean(busy) || !state?.csrf;
    find("support-invitation").hidden = !sharesInvite;
    const inviteInput = find("support-invite");
    if (inviteInput.value !== (sharesInvite ? invite : "")) inviteInput.value = sharesInvite ? invite : "";
    find("support-check").hidden = !checkPhrase;
    setText("support-phrase", checkPhrase || "");
    setText("support-phrase-help", helping
      ? "Read this phrase to the player privately. Wait for them to confirm it on their device."
      : "Ask your helper to read their phrase to you. Confirm only if it matches.");
    find("support-confirm").hidden = helping;
    find("support-confirm").disabled = Boolean(busy);

    find("support-player").hidden = !reviewing;
    setText("support-proposal-title", reviewing ? steps[suggested.step][0] : "");
    setText("support-proposal-help", reviewing ? steps[suggested.step][1] : "");
    find("support-review").disabled = Boolean(busy);
    find("support-decline").disabled = Boolean(busy);

    find("support-helper").hidden = phase !== "active" || !helping;
    if (phase === "active" && helping) {
      renderPeer(session.peer);
      if (!renderedStep) {
        find("support-step").replaceChildren(...Object.entries(steps).map(([step, [label]]) => new Option(label, step)));
        renderedStep = true;
      }
    } else if (renderedPeer) {
      renderedPeer = undefined;
      find("support-peer").replaceChildren();
    }
    find("support-send").disabled = Boolean(suggested) || Boolean(busy) || !session?.peer;
    setText("support-outcome", suggested ? "Waiting for the player to review." : textFor(outcomes, session?.result?.outcome));
  }

  function accept(next) {
    session = next;
    if (!(session.role === "player" && ["starting", "waiting"].includes(session.phase))) invite = "";
    render();
  }

  async function poll() {
    const ticket = generation;
    try {
      if (!busy && !settlingEnd) {
        const response = await fetch(endpoint, { cache: "no-store", signal: AbortSignal.timeout(5000) });
        if (!response.ok) throw new Error("Cannot read support status.");
        const next = await response.json();
        if (generation === ticket) accept(next);
      }
    } catch {
      if (generation === ticket && !session) {
        setText("support-status", "Cannot reach Player Sync support. Checking again shortly.");
      }
    } finally {
      setTimeout(poll, activePhases.has(session?.phase) || currentView === "support" ? 1000 : 5000);
    }
  }

  async function submit(action, args = {}) {
    if (busy || settlingEnd) return null;
    const ticket = ++generation;
    busy = action;
    failure = "";
    render();
    try {
      const next = await mutate(endpoint, { action, ...args });
      if (generation !== ticket) return null;
      if (action === "start") {
        invite = typeof next.code === "string" ? next.code : "";
        setText("support-copy-status", "");
      }
      accept(next);
      return next;
    } catch (error) {
      if (generation === ticket) failure = error.message || "The support request could not be completed.";
      return null;
    } finally {
      if (generation === ticket) busy = "";
      render();
    }
  }

  async function endSession() {
    if (!activePhases.has(session?.phase) || settlingEnd) return;
    ++generation;
    settlingEnd = true;
    failure = "";
    render();
    try {
      const next = await mutate(endpoint, { action: "end" });
      invite = "";
      accept(next);
      showNotice("Support session ended.");
    } catch {
      failure = "Could not end the session. Choose End support to retry.";
      showNotice(failure);
    } finally {
      settlingEnd = false;
      busy = "";
      render();
    }
  }

  function focusStep(view, id) {
    window.location.hash = "#" + view;
    changeView();
    let target = find(id);
    if (target.matches(":disabled") || target.hidden) {
      if (id === "onboarding-profile") target = find("onboarding-create");
      else if (id === "setup-overview") target = find("onboarding-dependency");
      if (target.matches(":disabled") || target.hidden) target = find("content");
    }
    if (!target.matches("button, select, input, a")) target.tabIndex = -1;
    target.focus();
  }

  async function review() {
    const suggestion = proposal();
    if (session?.phase !== "active" || session?.role !== "player" || !suggestion || document.querySelector("dialog[open]")) return;
    const next = await submit("review", { id: suggestion.id });
    if (!next || next.reviewStep !== suggestion.step || session.phase !== "active") return;
    if (document.querySelector("dialog[open]")) {
      showNotice("Return to Overview after closing this dialog to continue the suggested step.");
      return;
    }
    const [title, detail, view, id] = steps[suggestion.step];
    focusStep(view, id);
    if (suggestion.step === "activate" && !find("onboarding-activate").matches(":disabled")) {
      const selected = find("onboarding-profile").value;
      if (selected && window.modpackProfiles?.activate(selected)) return;
    }
    if (suggestion.step === "import" && await window.modpackProfiles?.importCode("", { guided: true })) return;
    if (suggestion.step === "compare" && window.modpackProfiles?.compareActive(find("play-role").value === "guest" ? "guest" : "host")) return;
    if (suggestion.step === "bridge") {
      if (!find("setup-overview").hidden) {
        openSetup();
        return;
      }
      showNotice("Install the Player Sync bridge in your current mod manager profile. See the instructions below Select manager.");
    } else if (["guest", "host", "compare"].includes(suggestion.step) && find("play-role").matches(":disabled") && !state?.game_open) {
      showNotice(`Activate a ModPack profile first. ${detail}`);
    } else {
      showNotice(`${title}. ${detail}`);
    }
  }

  find("support-start").addEventListener("click", () => void submit("start"));
  find("support-join").addEventListener("submit", (event) => {
    event.preventDefault();
    const code = find("support-code");
    const value = code.value.trim();
    if (!value || busy || settlingEnd) return;
    code.value = "";
    void submit("join", { code: value });
  });
  find("support-copy").addEventListener("click", async () => {
    const value = invite;
    if (!value || find("support-invitation").hidden) return;
    try {
      await navigator.clipboard.writeText(value);
      if (invite === value) setText("support-copy-status", "Invite copied.");
    } catch {
      if (invite === value) {
        find("support-invite").select();
        setText("support-copy-status", "Invite selected. Copy it with your keyboard.");
      }
    }
  });
  find("support-confirm").addEventListener("click", () => {
    const phrase = find("support-phrase").textContent;
    if (session?.phase === "confirm" && session.role === "player" && phrase) void submit("confirm", { phrase });
  });
  find("support-review").addEventListener("click", () => void review());
  find("support-decline").addEventListener("click", () => {
    const next = proposal();
    if (session?.phase === "active" && session?.role === "player" && next) void submit("decline", { id: next.id });
  });
  find("support-suggest").addEventListener("submit", (event) => {
    event.preventDefault();
    const step = find("support-step").value;
    if (textFor(steps, step)) void submit("suggest", { step });
  });
  find("support-end").addEventListener("click", endSession);
  void poll();
})();
