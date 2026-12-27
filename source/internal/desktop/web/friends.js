"use strict";

(() => {
  const endpoint = "/api/friends";
  const controls = find("friend-controls");
  const diagnostics = find("friend-diagnostics");
  const diagnosticsContent = find("friend-diagnostics-content");
  const attachments = find("friend-attachments");
  const shareDialog = find("friend-share-dialog");
  const shareBody = find("friend-share-body");
  let data;
  let selectedPeer = "";
  let busy = false;
  let reading = false;
  let readProblem = false;
  let generation = 0;
  let root;
  let lastRead = 0;
  let controlsKey;
  let diagnosticsKey;
  let dialogInvite;
  let dialogSequence = 0;

  function message(id, value = "") {
    const node = find(id);
    if (node.textContent !== value) node.textContent = value;
    node.hidden = !value;
  }

  function prompt() {
    return data?.prompt?.expires * 1000 > Date.now() ? data.prompt : null;
  }

  function setCountdown(activePrompt) {
    const clock = find("friend-countdown");
    if (!clock || !activePrompt) return;
    const remaining = Math.max(0, Math.ceil(activePrompt.expires - Date.now() / 1000));
    const seconds = String(remaining % 60).padStart(2, "0");
    const value = `Expires in ${Math.floor(remaining / 60)}:${seconds}`;
    if (clock.textContent !== value) clock.textContent = value;
  }

  function describe(friendsData, session) {
    if (!root) return ["Choose a profile", "Select your BepInEx folder in Settings."];
    if (session?.active && !friendsData.online) {
      return ["Steam disconnected", session.relay_ready
        ? "The encrypted crash relay is available for up to ten minutes from approval."
        : "Waiting for a connection. Check ModConfMenu on both computers."];
    }
    if (session?.active) return ["Connected", `Private support session with ${session.name || "your Steam friend"}.`];
    if (session?.outgoing) return ["Waiting for approval", "Your friend can accept in ModConfMenu or on this page."];
    if (session) return ["Request received", "Review what you would share before accepting."];
    if (!friendsData) return ["Unavailable", "Waiting for the local Player Sync monitor."];
    if (!friendsData.enabled && state?.game_open) {
      return ["Sharing off", "Open ModConfMenu → PlanetCrafter Player Sync → Steam Friends support on both computers and enable sharing."];
    }
    if (!friendsData.online) {
      return ["Offline", "Start Planet Crafter through Steam with the Player Sync mod. In ModConfMenu, open Steam Friends support and enable sharing on both computers."];
    }
    return ["Ready", "Choose a Steam friend. Both players need the game and Player Sync open, even if Steam hides their game activity."];
  }

  function permissions(offer = { live: true, relay: true }) {
    const group = create("fieldset", "friend-options");
    group.append(create("legend", "", "Optional sharing"));
    const live = checkbox("friend-live", "Send new redacted errors during the session");
    const relay = checkbox("friend-relay", "Allow encrypted HTTPS crash recovery");
    if (offer.live) group.append(live);
    if (offer.relay) {
      group.append(relay, create("p", "row-meta", "If both players approve, a disconnect or normal game exit can send an encrypted diagnostic snapshot through playersync.active-iq.com during the first 10 minutes. End the session before quitting to prevent this."));
    }
    group.hidden = !offer.live && !offer.relay;
    return { group, values: () => ({
      live: Boolean(offer.live && live.firstElementChild.checked),
      relay: Boolean(offer.relay && relay.firstElementChild.checked),
    }) };
  }

  function command(label, handler, className) {
    const control = button(label, handler, className);
    control.disabled = busy;
    return control;
  }

  async function perform(action, fields, feedback) {
    if (busy) return false;
    busy = true;
    generation++;
    const startingRoot = root;
    readProblem = false;
    message("friend-error");
    message("friend-notice");
    render();
    try {
      const response = await mutate(endpoint + "/actions", { action, ...fields });
      if (startingRoot !== state?.root) return false;
      data = response;
      lastRead = Date.now();
      if (feedback) message("friend-notice", feedback);
      return true;
    } catch (error) {
      message("friend-error", error.message || "Could not complete the Steam Friends action.");
      lastRead = 0;
      return false;
    } finally {
      busy = false;
      render();
    }
  }

  function renderPicker() {
    const roster = data?.friends || [];
    if (!data?.enabled || !data.online || !roster.length) {
      controls.replaceChildren(...(data?.enabled && data.online
        ? [create("p", "friend-consent", "Steam has not returned any confirmed friends. Check your Steam account and Friends connection.")] : []));
      return;
    }
    if (!roster.some(peer => peer.id === selectedPeer)) selectedPeer = "";
    const label = create("label", "friend-picker", "Steam friend");
    const peer = options("friend-peer", [["", "Choose a friend"], ...roster.map(friend =>
      [friend.id, (friend.name || "Steam friend") + (friend.playing ? " · Playing Planet Crafter" : " · Game unconfirmed")])], selectedPeer);
    peer.disabled = busy;
    label.append(peer);
    const consent = permissions();
    consent.group.disabled = busy;
    const send = command("Request support session", () => {
      if (!peer.value) return;
      void perform("request", { peer: peer.value, ...consent.values() });
    }, "primary");
    send.disabled ||= !peer.value;
    peer.addEventListener("change", () => {
      selectedPeer = peer.value;
      send.disabled = !peer.value || busy;
    });
    const actions = create("div", "toolbar");
    actions.append(send);
    controls.replaceChildren(label,
      create("p", "friend-consent", "If your friend accepts, both players will share installed mod names, versions, checksums and recent redacted error summaries."),
      consent.group, actions);
  }

  function renderSession(session) {
    const time = create("p", "row-meta friend-countdown");
    time.id = "friend-countdown";
    const actions = create("div", "toolbar");
    const end = command(session.active ? "End session" : "Cancel request",
      () => void perform("end", { invite: session.invite }), "danger");
    if (!session.active && !session.outgoing) {
      const consent = permissions(session);
      consent.group.disabled = busy;
      actions.append(command("Accept support session", () => {
        void perform("accept", { invite: session.invite, ...consent.values() });
      }, "primary"), command("Decline", () => void perform("decline", { invite: session.invite })));
      controls.replaceChildren(
        create("p", "friend-consent", `${session.name || "A Steam friend"} wants to compare installed mods and recent redacted error summaries.`),
        consent.group, time, actions);
      return;
    }
    if (!session.active) {
      actions.append(end);
      controls.replaceChildren(time, actions);
      return;
    }
    const live = session.live ? "Live errors on" : "Live errors off";
    const relay = session.relay_ready ? "Crash relay ready" : session.relay ? "Crash relay pending" : "Crash relay off";
    const badges = create("div", "toolbar");
    badges.append(create("span", "badge", live), create("span", "badge", relay));
    const request = command("Request diagnostics", () => void perform("request-diagnostics",
      { invite: session.invite }, "Diagnostic request queued."));
    const send = command("Send diagnostics", () => void perform("refresh", { invite: session.invite },
      "Redacted snapshot queued."));
    const share = command("Share a ModPack", () => void reviewPack(session));
    for (const control of [request, send, share]) control.disabled ||= !data.online;
    const repair = command("Review a repair request", () => {
      if (!editor.open && !setupDialog.open) editReport({ kind: "repair" }, true);
    });
    actions.append(request, send, share, repair, end);
    const elements = [badges, time];
    if (data.requested_diagnostics) {
      elements.push(create("p", "notice", "Your friend requested a fresh snapshot. Choose Send diagnostics to share it."));
    }
    if (data.pack) {
      const receive = create("div", "toolbar");
      receive.append(create("p", "", "Your friend shared a ModPack code."), command("Review received ModPack", () => {
        if (prompt()?.invite !== session.invite || !data.pack) return;
        void window.modpackProfiles?.importCode(data.pack);
      }, "primary"));
      elements.push(receive);
    }
    controls.replaceChildren(...elements, actions);
  }

  function detailList(label, values, makeItem) {
    const detail = create("details");
    const list = create("ul", "friend-list");
    for (const value of values) list.append(makeItem(value));
    detail.append(create("summary", "", `${label} (${values.length})`), list);
    return detail;
  }

  function errorSummary(error, origin = "") {
    const line = create("li");
    const at = new Date(error.at * 1000);
    const time = Number.isFinite(at.getTime()) ? ` · ${at.toLocaleTimeString()}` : "";
    line.append(create("strong", "", origin + (error.mod || "Unknown mod") + time),
      create("p", "friend-summary", error.summary));
    return line;
  }

  function renderDiagnostics(session) {
    diagnostics.hidden = !session?.active;
    const remote = session?.active ? data.remote : null;
    const comparison = session?.active ? data.comparison : null;
    const key = JSON.stringify([session?.active, remote, comparison]);
    if (key === diagnosticsKey) return;
    diagnosticsKey = key;
    if (!remote) {
      diagnosticsContent.replaceChildren(...(session?.active
        ? [create("p", "friend-consent", "Waiting for the friend’s diagnostic snapshot.")] : []));
      return;
    }
    const elements = [];
    if (comparison) {
      const { matching, missing = [], extra = [], different = [], correlated = [], incomplete } = comparison;
      elements.push(create("p", "", `${matching || 0} matching · ${missing.length} friend only · ${extra.length} local only · ${different.length} different builds`));
      if (incomplete) elements.push(create("p", "row-meta", "The inventory is incomplete. Review the results before changing mods."));
      for (const [label, values] of [["Friend only", missing], ["Local only", extra], ["Different builds", different]]) {
        if (values.length) elements.push(detailList(label, values, id => create("li", "", id)));
      }
      if (correlated.length) {
        const correlatedList = detailList("Possible related errors", correlated, pair => {
          const line = create("li");
          const sides = create("ul", "friend-list");
          sides.append(errorSummary(pair.local, "Local · "), errorSummary(pair.remote, "Friend · "));
          line.append(sides);
          return line;
        });
        elements.push(correlatedList);
      }
    }
    if (remote.mods?.length) {
      elements.push(detailList("Friend’s installed mods", remote.mods, mod => create("li", "", mod.version ? `${mod.id} · ${mod.version}` : mod.id)));
    }
    if (remote.errors?.length) {
      const errors = detailList("Recent redacted errors", remote.errors, errorSummary);
      errors.open = true;
      elements.push(errors);
    } else {
      elements.push(create("p", "row-meta", "The latest snapshot contains no recent errors."));
    }
    diagnosticsContent.replaceChildren(...elements);
  }

  async function reviewPack(session) {
    if (!data?.online || shareDialog.open || !window.modpackProfiles) return;
    const sequence = ++dialogSequence;
    const reviewedRoot = root;
    dialogInvite = session.invite;
    shareBody.replaceChildren(create("p", "dialog-text", "Reading your saved profiles…"));
    shareDialog.showModal();
    await window.modpackProfiles.load();
    if (sequence !== dialogSequence || !shareDialog.open || prompt()?.invite !== session.invite) return;
    const library = window.modpackProfiles.snapshot();
    const eligible = (library?.profiles || []).filter(profile => profile.items?.length);
    if (!eligible.length) {
      const link = create("a", "button", "Open ModPack Profiles");
      link.href = "#profiles";
      link.addEventListener("click", () => shareDialog.close());
      shareBody.replaceChildren(create("p", "dialog-text", "Create or import a profile with at least one mod before sharing."), link);
      return;
    }
    const selector = options("friend-pack", eligible.map(profile => [profile.id, profile.name]));
    const listing = create("div", "friend-review-scroll");
    const error = create("p", "field-error");
    error.hidden = true;
    error.setAttribute("role", "alert");
    const confirm = button("Send ModPack", async () => {
      if (root !== reviewedRoot || prompt()?.invite !== session.invite || !data?.online) return;
      confirm.disabled = selector.disabled = true;
      if (await perform("share-pack", { invite: session.invite, profile_id: selector.value, revision: library.revision }, "ModPack code queued.")) {
        shareDialog.close();
      } else {
        error.textContent = find("friend-error").textContent;
        error.hidden = false;
      }
      confirm.disabled = selector.disabled = false;
    }, "primary");
    function preview() {
      const selected = eligible.find(profile => profile.id === selector.value);
      const details = detailList("ModPack entries to share", selected.items, item => {
        const fields = [item.label || item.id, item.version, item.role, item.source_ref, item.sha256].filter(Boolean);
        return create("li", "", fields.join(" · "));
      });
      details.open = true;
      listing.replaceChildren(details);
    }
    shareBody.replaceChildren(
      create("p", "dialog-text", `Send ${session.name || "your Steam friend"} the selected mod IDs, versions, checksums, roles and source links. Your local profile name and paths stay private.`));
    addField(shareBody, "Profile to share", selector);
    const actions = create("div", "actions");
    actions.append(button("Cancel", () => shareDialog.close()), confirm);
    shareBody.append(listing, error, actions);
    selector.addEventListener("change", preview);
    preview();
  }

  function render() {
    const session = prompt();
    const [status, detail] = describe(data, session);
    const badge = find("friend-status");
    if (badge.textContent !== status) badge.textContent = status;
    badge.classList.toggle("online", Boolean((session?.active && data.online) || status === "Ready"));
    message("friend-status-detail", detail);
    const link = find("overview-friends");
    const summary = session && !session.outgoing && !session.active ? "Steam Friends · Request waiting" : "Steam Friends";
    if (link.textContent !== summary) link.textContent = summary;
    const view = JSON.stringify([root, busy, data?.enabled, data?.online, session, session ? null : data?.friends,
      data?.requested_diagnostics, Boolean(data?.pack)]);
    if (view !== controlsKey) {
      controlsKey = view;
      if (session) renderSession(session);
      else renderPicker();
    }
    if (shareDialog.open && (!session?.active || session.invite !== dialogInvite || !data.online)) shareDialog.close();
    setCountdown(session);
    renderDiagnostics(session);
    const attachmentView = currentView === "friends" && session?.active ? data : null;
    attachments.hidden = !attachmentView;
    window.friendExtras?.render(attachmentView);
  }

  async function reload() {
    if (reading || busy || !root) return;
    reading = true;
    const started = generation;
    try {
      const response = await fetch(endpoint, { cache: "no-store", signal: AbortSignal.timeout(5000) });
      if (!response.ok) throw new Error("Could not read Steam Friends status from the local app.");
      const view = await response.json();
      if (generation !== started) return;
      data = view;
      lastRead = Date.now();
      if (readProblem) message("friend-error");
      readProblem = false;
      message("friend-notice", view.note || "");
    } catch (error) {
      if (generation !== started) return;
      data = null;
      readProblem = true;
      message("friend-notice");
      message("friend-error", error.message);
    } finally {
      reading = false;
      render();
    }
  }

  function update() {
    if (root !== state?.root) {
      root = state?.root;
      generation++;
      selectedPeer = "";
      data = null;
      lastRead = 0;
      readProblem = false;
      message("friend-notice");
      message("friend-error");
    }
    if (currentView === "friends" || currentView === "overview") {
      if (Date.now() - lastRead >= 1500) void reload();
    }
    render();
  }

  find("friend-share-close").addEventListener("click", () => shareDialog.close());
  shareDialog.addEventListener("close", () => {
    dialogInvite = "";
    dialogSequence++;
    shareBody.replaceChildren();
  });
  window.steamFriends = { update, reload };
  update();
})();
