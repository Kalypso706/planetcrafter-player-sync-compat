"use strict";

(() => {
  let busy = false;
  let pendingUntil = 0;
  let requestedAt = 0;
  let launchWasPlay = false;
  let role = "host";
  let status = "";
  let warning = false;
  let reviewNeeded = false;
  let scope = "";
  let playing = null;
  let readingPlay = false;
  let selectingFriend = false;
  let readAfter = 0;
  let playError = "";
  let readGeneration = 0;
  let choicesKey = "";
  let planKey = "";
  const container = document.querySelector("[data-launch]");
  const target = create("p", "row-meta");
  const start = button("Play", () => launch(false), "primary");
  const check = button("Check setup", () => launch(true));
  const actions = create("div", "launch-repair");
  actions.hidden = true;
  const message = create("div", "launch-message");
  message.setAttribute("role", "status");
  const review = button("Review installed mods", () =>
    window.modpackProfiles?.compareActive(role === "guest" ? "guest" : "host"));
  review.hidden = true;
  container.append(target, check, start, message, actions, review);

  function offerRepair(kind) {
    actions.replaceChildren();
    actions.hidden = !kind;
    check.textContent = kind ? "Recheck setup" : "Check setup";
    if (!kind) return;
    const guide = state.manager === "vortex"
      ? "In Vortex, select the intended profile and choose Deploy Mods. Then recheck setup here."
      : "Check the selected installation, then recheck setup here.";
    if (kind !== "disabled" && kind !== "pending") actions.append(create("p", "hint", guide));
    function link(label, url) {
      const action = create("a", "button", label + " ↗");
      action.href = url;
      action.target = "_blank";
      action.rel = "noopener noreferrer";
      actions.append(action);
    }
    if (kind === "menu") link("Get ModConfMenu", "https://www.nexusmods.com/planetcrafter/mods/300");
    if (kind === "loader") link("Get BepInEx", "https://thunderstore.io/c/the-planet-crafter/p/BepInEx/BepInExPack/");
    if (kind === "bridge" && setup?.edition !== "full-auto") {
      link("Get Player Sync bridge", "https://github.com/supere989/planetcrafter-player-sync/releases/latest");
    }
    if (setup?.edition === "full-auto") actions.append(button("Open Full-Auto setup", () => openSetup()));
    actions.append(button("Review mod library", () => { window.location.hash = "mods"; }));
    actions.append(button("AI Support", () => { window.location.hash = "support"; }));
  }
  const mode = find("play-role");
  const choice = find("play-friend");
  const differenceLabels = {
    missing: "Missing build",
    mismatch: "Different build",
    extra: "Extra mod",
    ambiguous: "Unverified build",
    unmapped: "Unknown build",
    "role-diff": "Different role",
    "excluded-present": "Excluded mod installed",
    "host-only-present": "Host-only mod installed",
  };

  mode.addEventListener("change", () => {
    role = mode.value;
    offerRepair("");
    status = "";
    reviewNeeded = false;
    render();
  });
  choice.addEventListener("change", () => void selectFriend());

  function renderPlay() {
    const match = find("play-match");
    const hasAttempt = playing?.attempt && playing.status !== "idle";
    match.hidden = !hasAttempt && !playError;
    const peer = playing?.peer_name;
    const note = hasAttempt ? playing.message || "" : "";
    setText("play-status", playError || (peer ? `${note} (${peer})` : note));
    const candidates = playing?.status === "choose" ? playing.choices || [] : [];
    const key = JSON.stringify([playing?.attempt, candidates]);
    if (key !== choicesKey) {
      const selected = choice.value;
      choice.replaceChildren(new Option("Choose a Steam friend", ""),
        ...candidates.map(peer => new Option(peer.name || "Steam friend", peer.id)));
      choice.value = candidates.some(peer => peer.id === selected) ? selected : "";
      choicesKey = key;
    }
    find("play-choice").hidden = candidates.length === 0;
    choice.disabled = selectingFriend;

    const plan = hasAttempt ? playing.plan : null;
    const nextPlan = JSON.stringify([playing?.attempt, plan]);
    if (planKey !== nextPlan) {
      const differences = plan?.entries?.filter(entry => Object.hasOwn(differenceLabels, entry.status)) || [];
      const warnings = plan?.warnings || [];
      const review = find("play-review");
      review.hidden = !differences.length && !warnings.length;
      review.open = false;
      find("play-differences").replaceChildren(
        ...differences.map(entry => create("li", "", formatDifference(entry))),
        ...warnings.map(warning => create("li", "", warning)),
      );
      planKey = nextPlan;
    }
  }

  function formatDifference(entry) {
    const name = entry.label || entry.id;
    const reason = differenceLabels[entry.status];
    return entry.version ? `${name} · ${reason} (${entry.version})` : `${name} · ${reason}`;
  }

  async function readPlay() {
    if (window.guestSession?.current()) return;
    if (busy || readingPlay || selectingFriend || Date.now() < readAfter || !state?.root) return;
    if (playing?.status === "ended") return;
    if (!state.game_open && !launchWasPlay && !playing?.attempt) return;
    readingPlay = true;
    readAfter = Date.now() + 1500;
    const generation = readGeneration;
    try {
      const response = await fetch("/api/play", { cache: "no-store", signal: AbortSignal.timeout(3000) });
      if (!response.ok) throw new Error("Play status is temporarily unavailable.");
      const reply = await response.json();
      if (readGeneration !== generation || selectingFriend) return;
      playing = reply;
      playError = "";
      if (reply.status === "matched" || reply.status === "review") readAfter = Date.now() + 4000;
      if (!state.game_open && !pendingUntil && reply.status === "idle") launchWasPlay = false;
    } catch {
      if (readGeneration !== generation) return;
      if (launchWasPlay || playing?.attempt) playError = "Could not read Steam matching status. Retrying…";
      playing = null;
    } finally {
      readingPlay = false;
      renderPlay();
    }
  }

  async function selectFriend() {
    const attempt = playing?.attempt;
    const peer = choice.value;
    if (selectingFriend || !attempt || playing.status !== "choose" || !peer
      || !playing.choices?.some(candidate => candidate.id === peer)) return;
    const generation = ++readGeneration;
    selectingFriend = true;
    playError = "";
    renderPlay();
    try {
      const result = await mutate("/api/play/select", { peer, attempt });
      if (readGeneration === generation) playing = result;
    } catch (failure) {
      if (readGeneration === generation) {
        playError = failure.message || "Could not select this friend.";
        choice.value = "";
        readAfter = Date.now() + 3000;
      }
    } finally {
      selectingFriend = false;
      renderPlay();
    }
  }

  function render() {
    if (!state) return;
    const library = window.modpackProfiles?.snapshot();
    const active = library?.active;
    const session = window.guestSession?.current();
    const sessionReady = window.guestSession?.ready();
    const key = session ? JSON.stringify([state.root, state.manager, session.generation])
      : JSON.stringify([state.root, state.manager, active?.id, library?.revision]);
    if (scope !== key) {
      scope = key;
      offerRepair("");
      readGeneration++;
      requestedAt = pendingUntil = 0;
      status = "";
      warning = false;
      reviewNeeded = false;
      launchWasPlay = false;
      playing = null;
      playError = "";
      readAfter = 0;
      role = "host";
    }
    const waiting = Date.now() < pendingUntil && !state.game_open;
    if (state.game_open && requestedAt) {
      pendingUntil = 0;
      const loaded = state.f7?.f7_loaded && ["0.4.0", "0.5.0", "0.5.1", "0.5.2"].includes(state.f7.f7_log_version)
        && state.bindings?.status === "ready" && state.bindings.generated >= requestedAt;
      status = loaded ? "Player Sync " + state.f7.f7_log_version + " is running."
        : "Game detected. Waiting for the Player Sync bridge to report in.";
    } else if (requestedAt && !pendingUntil) {
      requestedAt = 0;
      status = "";
    } else if (pendingUntil && !waiting) {
      requestedAt = 0;
      pendingUntil = 0;
      warning = true;
      status = "No game process detected yet. Check Steam and your mod manager before trying again.";
    }
    const sessionTarget = sessionReady ? "Play starts the verified session." : "Play becomes available when the session is verified.";
    target.textContent = !state.root ? "Connect a game installation first."
      : session ? sessionTarget
      : !active ? "Activate a ModPack profile before playing."
      : "Play checks installed mods against “" + active.name + "”.";
    start.disabled = busy || waiting || Boolean(state.game_open) || !state.root || (session ? !sessionReady : !active);
    check.hidden = Boolean(session);
    check.disabled = start.disabled;
    mode.disabled = start.disabled || Boolean(session);
    mode.value = session?.role || (playing?.attempt && playing.status !== "ended" && start.disabled
      ? (playing.guest ? "guest" : "host") : role);
    const busyLabel = session ? "Starting…" : "Checking mods…";
    start.textContent = state.game_open ? "Game running" : busy ? busyLabel
      : waiting ? "Waiting for Steam…" : "Play";
    window.hostSyncUI?.render(mode.value, mode.disabled || !active);
    setText("sync-hint", role === "solo" ? "Play checks your profile and starts the game for solo play."
      : "Choose opposite roles and both press Play. Player Sync compares installed mod IDs, versions and checksums with your Steam friend.");
    if (message.textContent !== status) message.textContent = status;
    message.hidden = !status;
    message.classList.toggle("warning", warning);
    review.hidden = !reviewNeeded || !active;
    review.disabled = busy;
    renderPlay();
    void readPlay();
  }

  async function launch(dryRun) {
    const library = window.modpackProfiles?.snapshot();
    const session = window.guestSession?.current();
    if (start.matches(":disabled") || busy || pendingUntil || !state?.root || state.game_open) return;
    if (session ? dryRun || !window.guestSession.ready() : !library?.active) return;
    const selected = scope;
    const started = Math.floor(Date.now() / 1000);
    const guest = (session?.role || role) === "guest";
    const play = Boolean(session) || role !== "solo";
    readGeneration++;
    busy = true;
    offerRepair("");
    warning = false;
    reviewNeeded = false;
    status = "";
    render();
    try {
      const response = await fetch("/api/launch", {
        method: "POST",
        headers: { "Content-Type": "application/json", "X-CSRF-Token": state.csrf },
        body: JSON.stringify({
          root: state.root, revision: library?.revision || "", guest, dryRun, play,
          ...(session ? { generation: session.generation } : {}),
        }),
      });
      const result = await response.json();
      if (scope !== selected) return;
      if (result.status === "requested") {
        requestedAt = started;
        pendingUntil = Date.now() + 90000;
        launchWasPlay = play && !session;
        playing = null;
        playError = "";
        readAfter = 0;
      }
      warning = !response.ok || !["ready", "requested", "running"].includes(result.status);
      status = result.status === "ready" ? "Setup checks passed. Select Play to start the game."
        : result.message || result.error || "Launch could not be confirmed. Check Steam.";
      if (dryRun || result.repair) await refreshSetup();
      if (scope !== selected) return;
      offerRepair(result.repair);
      reviewNeeded = Boolean(result.plan && !result.plan.ready);
    } catch {
      warning = true;
      status = "No launch confirmation. Check Steam and the local monitor before retrying.";
    } finally {
      busy = false;
      render();
    }
  }
  window.syncLauncher = { render, update: render };
  render();
})();
