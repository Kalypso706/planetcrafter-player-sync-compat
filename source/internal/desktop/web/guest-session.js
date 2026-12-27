"use strict";

(() => {
  const endpoint = "/api/guest-session";
  const codeHost = find("guest-session-host-code");
  const join = find("guest-session-join");
  const host = codeHost || (join ? find("guest-session-host") : null);
  const details = find("guest-session-details");
  const end = find("guest-session-end");
  const hint = find("guest-session-status");
  const localOptions = find("local-play-options");
  const dialog = create("dialog", "pairing-dialog guest-session-dialog");
  dialog.setAttribute("aria-labelledby", "guest-session-title");
  const header = create("header", "dialog-header");
  const title = create("h2");
  title.id = "guest-session-title";
  const close = button("×", () => dialog.close(), "icon-button");
  close.setAttribute("aria-label", "Close session dialog");
  header.append(title, close);
  const body = create("div", "fields pairing-body");
  const error = create("p", "field-error");
  error.setAttribute("role", "alert");
  error.hidden = true;
  dialog.append(header, body, error);
  document.body.append(dialog);

  const livePhases = new Set(["preparing", "waiting", "reviewing", "syncing", "ready", "launching", "running",
    "steamWaiting", "steamConfirm", "joining"]);
  const guestMessages = {
    joining: "Waiting for Planet Crafter to connect…",
    preparing: "Preparing your invitation…",
    waiting: "Waiting for the host…",
    reviewing: "Select Review mods to continue.",
    syncing: "Preparing the mods for this invitation…",
    ready: "Select Play to start Planet Crafter.",
    launching: "Starting Planet Crafter…",
    running: "Check Planet Crafter for your connection to the host’s world.",
    failed: "Could not join. Ask the host for a fresh invitation.",
    ended: "Session ended.",
  };
  const selectedUI = new Set();
  let shareManifest;
  let snapshot;
  let actionPending = false;
  let reading = false;
  let steamGuestMode = false;
  let readFailed = false;
  let readEpoch = 0;
  let dialogKind = "";
  let dialogKey = "";
  let connected = false;
  let activeProfile = false;
  let launchBusy = false;
  let lastFocus;

  function current() {
    return livePhases.has(snapshot?.phase) ? snapshot : null;
  }

  function ready() {
    return !readFailed && !actionPending && !snapshot?.parentGeneration && !snapshot?.steamInvite &&
      snapshot?.phase === "ready" && ["host", "guest"].includes(snapshot.role) && typeof snapshot.generation === "string" &&
      Boolean(snapshot.generation) && snapshot.readyUntil > Date.now() / 1000;
  }

  function canStart() {
    return connected && !state?.game_open && !actionPending && !readFailed && Boolean(snapshot) && !current() && !launchBusy;
  }

  function steamGuest() {
    return !readFailed && snapshot?.role === "guest" && snapshot.steamInvite ? snapshot : null;
  }

  function formatBytes(bytes) {
    if (bytes >= 1024 * 1024) return `${(bytes / (1024 * 1024)).toFixed(1)} MiB`;
    return `${Math.ceil(bytes / 1024)} KiB`;
  }

  function hostSettingsText(session) {
    const settings = session?.hostSettings;
    if (session?.role !== "guest" || !livePhases.has(session.phase) ||
        !Number.isInteger(settings?.count) || settings.count <= 0) return "";
    const mods = `${settings.count} ${settings.count === 1 ? "mod" : "mods"}`;
    if (settings.status === "offered") return `The host is sharing settings for ${mods}.`;
    if (settings.status === "matched") return `Your settings match the host for ${mods}.`;
    if (settings.status === "temporary") return `Using host settings for ${mods} this session.`;
    if (settings.status === "staged") return `Host settings are ready for ${mods}.`;
    return "";
  }

  function hostStatus(s) {
    switch (s.phase) {
      case "steamWaiting": return "Your world is ready for guests.";
      case "steamConfirm": return "Select Review friend to decide whether to share mods.";
      case "preparing": return "Preparing your invitation…";
      case "waiting": return s.steamInvite ? "Waiting for your friend to accept." : "Share your session code with your friend.";
      case "syncing": return "Waiting for your friend to get ready.";
      case "ready": return ready() ? "Select Play to start Planet Crafter." : "Waiting for your invitation to finish…";
      case "launching": return "Starting Planet Crafter…";
      case "running": return s.steamInvite ? "Invitation ready. Check your world in Planet Crafter to see who joined."
        : "Planet Crafter is open. Check the game to continue.";
      case "failed": return "Could not prepare this invitation. Check Game setup before trying again.";
      case "ended": return "Invitation ended.";
      default: return "Checking invitation status…";
    }
  }

  function statusText() {
    if (readFailed) return "Could not read session status. Retrying…";
    if (!snapshot?.phase || snapshot.phase === "idle") {
      if (!connected) return "Connect a game installation to host or join.";
      if (!join || codeHost) return "Choose Host a session or Join a session.";
      if (activeProfile) return "Start the game to host, or join a friend’s session.";
      return "Join with a session code, or activate a profile to host.";
    }
    if (snapshot.role === "host") return hostStatus(snapshot);
    if (snapshot.phase === "ready") {
      if (snapshot.steamInvite) return "Player Sync is handling this invitation. No need to press Play again.";
      return ready() ? guestMessages.ready : "Waiting for current session status…";
    }
    if (snapshot.role !== "guest") return "Checking session status…";
    if (livePhases.has(snapshot.phase) && snapshot.admission === "connected") return "Connected to the host in Planet Crafter.";
    if (["failed", "ended"].includes(snapshot.phase) && snapshot.message) return snapshot.message;
    return guestMessages[snapshot.phase] || "Checking session status…";
  }

  function setError(message = "") {
    error.textContent = message;
    error.hidden = !message;
  }

  function render(nextConnected = connected, nextActive = activeProfile, nextLaunchBusy = launchBusy, nextSteamGuestMode = steamGuestMode) {
    connected = nextConnected;
    activeProfile = nextActive;
    launchBusy = nextLaunchBusy;
    steamGuestMode = nextSteamGuestMode;
    const live = current();
    if (host) host.disabled = !canStart() || !activeProfile;
    if (join) join.disabled = !canStart();
    if (localOptions) localOptions.hidden = Boolean(live);
    details.hidden = !live;
    end.hidden = !live;
    end.disabled = actionPending || readFailed || live?.phase === "launching" || (live?.phase === "running" && !live.parentGeneration) ||
      (Boolean(state?.game_open) && !live?.steamInvite);
    end.textContent = live?.parentGeneration ? "End Steam invitations" : "End session";
    details.textContent = live?.role === "host" && live.phase === "steamConfirm" ? "Review friend" :
      live?.role === "guest" && live.phase === "reviewing" ? "Review mods" : "Session details";
    details.className = live?.role === "guest" && live.phase === "reviewing" ? "primary" : "";
    const message = statusText();
    const shownInSteamPanel = snapshot?.steamInvite && snapshot.role === "guest" &&
      ["waiting", "ended"].includes(snapshot.phase);
    hint.hidden = steamGuestMode && (!snapshot?.phase || snapshot.phase === "idle" || shownInSteamPanel);
    if (hint.textContent !== message) hint.textContent = message;
    renderDialog();
  }

  function updateViews() {
    window.sessionOnboarding?.render();
    window.syncLauncher?.render();
  }

  function open(kind, heading) {
    if (dialog.open || document.querySelector("dialog[open]")) return false;
    lastFocus = document.activeElement;
    dialogKind = kind;
    dialogKey = "";
    title.textContent = heading;
    setError();
    dialog.showModal();
    return true;
  }

  dialog.addEventListener("close", () => {
    if (dialog.open) return;
    dialogKind = dialogKey = "";
    body.replaceChildren();
    if (ready()) document.querySelector("[data-launch] .primary")?.focus();
    else if (lastFocus?.isConnected) lastFocus.focus();
  });

  async function perform(action, input = {}) {
    if (actionPending) return;
    actionPending = true;
    readEpoch++;
    setError();
    render();
    updateViews();
    try {
      const next = await mutate(endpoint, { action, ...input });
      receive(next);
      return true;
    } catch (failure) {
      const message = failure.message || "Could not change the session.";
      setError(message);
      if (!dialog.open) showNotice(message);
      return false;
    } finally {
      actionPending = false;
      render();
      updateViews();
      void poll();
    }
  }

  function appendModList(entries) {
    if (!entries?.length) return;
    const mods = create("details", "pairing-mods");
    mods.open = true;
    mods.append(create("summary", "", `${entries.length} required ${entries.length === 1 ? "file" : "files"}`));
    const list = create("ul", "pack-summary");
    for (const file of entries) {
      const row = create("li");
      row.append(create("strong", "", file.name || file.id));
      if (file.size > 0) row.append(create("span", "hint", formatBytes(file.size)));
      list.append(row);
    }
    mods.append(list);
    body.append(mods);
  }

  function appendInvite() {
    const invite = snapshot;
    const code = create("input", "pairing-code");
    code.readOnly = true;
    code.value = invite.code;
    code.setAttribute("aria-label", "Temporary session code");
    const copy = button("Copy session code", async () => {
      if (readFailed || snapshot?.role !== "host" || snapshot.phase !== "waiting" ||
          snapshot.generation !== invite.generation || snapshot.code !== invite.code ||
          snapshot.expires <= Date.now() / 1000) return;
      try {
        await navigator.clipboard.writeText(code.value);
        copy.textContent = "Copied";
      } catch {
        code.select();
        copy.textContent = "Select and copy the code";
      }
    });
    body.append(create("p", "hint", "Share this code privately with your guest. Keep Player Sync open while they join."),
      code, copy);
  }

  function appendApproval() {
    const reviewed = snapshot;
    const stillReviewing = () => !readFailed && !actionPending && Boolean(reviewed.generation) &&
      snapshot?.role === "guest" && snapshot.phase === "reviewing" &&
      snapshot.generation === reviewed.generation && snapshot.steamInvite === reviewed.steamInvite;
    body.append(create("p", "hint", "Planet Crafter may load the host’s mods and settings for this session. Approve only mods from a host you trust."));
    if (snapshot.steamInvite) body.append(create("p", "hint",
      "Keep Planet Crafter at the main menu while joining."));
    if (snapshot.requiresShare) body.append(create("p", "",
      "This host requires proof of loaded mods to join."));
    if (snapshot.ui?.length) {
      const choices = create("fieldset", "session-ui-choices");
      choices.append(create("legend", "", "Compatible personal UI mods"));
      for (const addon of snapshot.ui) {
        const label = create("label", "session-ui-choice");
        const input = create("input");
        input.type = "checkbox";
        input.checked = selectedUI.has(addon.id);
        input.disabled = actionPending;
        input.addEventListener("change", () => {
          if (!stillReviewing()) return;
          if (input.checked) selectedUI.add(addon.id);
          else selectedUI.delete(addon.id);
        });
        label.append(input, create("span", "", addon.name || addon.id));
        choices.append(label);
      }
      body.append(choices);
    }
    const consent = create("label", "session-ui-choice");
    const share = create("input");
    share.type = "checkbox";
    share.checked = shareManifest === true;
    share.disabled = actionPending || readFailed;
    share.addEventListener("change", () => {
      if (!stillReviewing()) return;
      shareManifest = share.checked;
      approval.disabled = actionPending || readFailed || reviewed.requiresShare && !shareManifest;
    });
    consent.append(share, create("span", "",
      "Share loaded mod IDs, versions, file checksums and relevant settings checksums with this host for this session"));
    body.append(consent);
    const approval = button(reviewed.steamInvite ? "Approve and join" : "Approve and sync", () => {
      if (!stillReviewing()) return;
      if (snapshot.requiresShare && !shareManifest) return;
      void perform("approve", {
        generation: reviewed.generation,
        uiIDs: (reviewed.ui || []).filter(addon => selectedUI.has(addon.id)).map(addon => addon.id),
        ...(shareManifest ? { shareManifest: true } : {}),
      });
    }, "primary");
    approval.disabled = actionPending || readFailed || reviewed.requiresShare && !shareManifest;
    body.append(approval);
  }

  function appendPeers(s) {
    if (!s.peers?.length) return;
    const list = create("ul", "pack-summary");
    for (const peer of s.peers) {
      const row = create("li");
      row.append(create("strong", "", peer.peer ? "Steam friend " + peer.peer : "Steam friend"),
        create("p", "hint", hostStatus({ phase: peer.phase, steamInvite: true })));
      const controls = create("div", "actions");
      const samePeer = () => !readFailed && !actionPending && Boolean(peer.generation) &&
        snapshot?.role === "host" && snapshot.steamInvite && snapshot.parentGeneration === s.parentGeneration &&
        snapshot.peers?.some(other => other.generation === peer.generation && other.phase === peer.phase);
      if (peer.phase === "steamConfirm") {
        row.append(create("p", "hint", "Approving can send required mod files and settings to this friend for this invitation."));
        const allow = button("Share mods with this friend", () => {
          if (samePeer()) void perform("approve", { generation: peer.generation });
        });
        allow.disabled = actionPending || readFailed;
        controls.append(allow);
      }
      if (livePhases.has(peer.phase) && peer.phase !== "running") {
        const cancel = button(peer.phase === "steamConfirm" ? "Decline" : "Cancel request", () => {
          if (samePeer()) void perform("end", { generation: peer.generation });
        });
        cancel.disabled = actionPending || readFailed;
        controls.append(cancel);
      }
      row.append(controls);
      list.append(row);
    }
    body.append(list);
  }

  function renderDialog() {
    if (!dialog.open || dialogKind !== "details") return;
    const s = snapshot;
    const reviewGuest = !readFailed && s?.role === "guest" && s.phase === "reviewing";
    const viewText = statusText();
    const peers = !readFailed && s?.role === "host" && s.steamInvite && s.parentGeneration;
    const key = JSON.stringify([s?.role, s?.phase, s?.generation, viewText, s?.expires, Boolean(s?.code),
      s?.parentGeneration, peers && s.peers?.map(({ generation, phase, peer }) => [generation, phase, peer]),
      reviewGuest && [s.required, s.hostSettings, s.ui, s.requiresShare],
      actionPending, readFailed]);
    if (dialogKey === key) return;
    dialogKey = key;
    body.replaceChildren(create("p", "row-meta", viewText));
    if (host && !readFailed && !s?.steamInvite && s?.phase === "waiting" && s.role === "host" && s.code && s.expires > Date.now() / 1000) appendInvite();
    if (peers) appendPeers(s);
    else if (!readFailed && s?.steamInvite && s.phase === "steamConfirm" && s.role === "host") {
      body.append(create("p", "hint", "Approving can send required mod files and settings to this friend for this invitation."));
      const allow = button("Share mods with this friend", () => {
        if (!allow.disabled && !readFailed && !actionPending && snapshot?.role === "host" &&
            snapshot.steamInvite && snapshot.phase === "steamConfirm" &&
            snapshot.generation === s.generation) void perform("approve", { generation: s.generation });
      });
      allow.disabled = actionPending || readFailed || !s.generation;
      body.append(allow);
    }
    if (reviewGuest) {
      const settings = hostSettingsText(s);
      if (settings) body.append(create("p", "hint", settings));
      appendModList(s.required);
      appendApproval();
    }
  }

  function receive(next) {
    const roleChanged = Boolean(snapshot?.role && snapshot.role !== next.role);
    if (snapshot?.generation !== next.generation || roleChanged) {
      selectedUI.clear();
      shareManifest = undefined;
    }
    if (shareManifest === undefined && next.generation && next.role === "guest" && next.phase === "reviewing") {
      shareManifest = next.sharingDefault === true && (!next.steamInvite || next.requiresShare === true);
    }
    const wasReady = snapshot?.phase === "ready";
    if (dialogKind === "join" && ["guest", "host"].includes(next.role) && livePhases.has(next.phase)) {
      dialogKind = "details";
      title.textContent = next.role === "guest" ? "Joining session" : "Session details";
    } else if (dialogKind === "details" && roleChanged) {
      title.textContent = "Session details";
    }
    snapshot = next;
    if (!wasReady && snapshot.phase === "ready" && dialog.open && dialogKind === "details") dialog.close();
    render();
    updateViews();
  }

  async function poll() {
    if (reading || actionPending || !state?.csrf) return;
    reading = true;
    const epoch = readEpoch;
    try {
      const response = await fetch(endpoint, { cache: "no-store", signal: AbortSignal.timeout(4000) });
      if (!response.ok) throw new Error("Session status unavailable");
      const next = await response.json();
      if (epoch !== readEpoch) return;
      readFailed = false;
      receive(next);
    } catch {
      if (epoch !== readEpoch) return;
      readFailed = true;
      render();
      updateViews();
    } finally {
      reading = false;
    }
  }

  host?.addEventListener("click", () => {
    if (host.disabled || !open("details", codeHost ? "Host with a code" : "Host a session")) return;
    void perform("create");
  });
  join?.addEventListener("click", () => {
    if (join.disabled || !open("join", "Join a session")) return;
    const form = create("form", "pairing-entry");
    const label = create("label", "", "Temporary session code");
    const code = create("input", "pairing-code");
    code.placeholder = "S2-…";
    code.required = true;
    code.maxLength = 80;
    code.autocomplete = "off";
    code.spellcheck = false;
    label.append(code);
    const submit = button("Review session", null, "primary");
    submit.type = "submit";
    form.append(label, submit);
    form.addEventListener("submit", async event => {
      event.preventDefault();
      if (actionPending) return;
      const value = code.value.trim().toUpperCase();
      if (!value.startsWith("S2-")) {
        setError("Use Player Sync 1.0.0 on both computers and request a new S2- code.");
        return;
      }
      submit.disabled = code.disabled = true;
      const accepted = await perform("join", { code: value });
      if (accepted) code.value = "";
      submit.disabled = code.disabled = false;
    });
    body.replaceChildren(form);
    code.focus();
  });
  details.addEventListener("click", () => {
    if (open("details", "Session details")) renderDialog();
  });
  end.addEventListener("click", () => {
    if (!end.disabled && current()) void perform("end", { generation: snapshot.parentGeneration || snapshot.generation });
  });

  window.guestSession = { current, ready, canStart, render, steamGuest, hostSettingsText };
  setInterval(poll, 1500);
  void poll();
})();
