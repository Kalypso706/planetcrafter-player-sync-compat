"use strict";

(() => {
  const dialog = find("live-repairs");
  const opener = find("repairs-toggle");
  const supportShortcut = find("support-shortcut-open");
  const close = find("repairs-close");
  const panels = Array.from(dialog.querySelectorAll("[data-repair-panel]"));
  const livePath = "/api/live-repairs";
  const peerPath = "/api/repair-peer";
  const roles = { host: "Host", guest: "Guest", solo: "Solo", menu: "Game menu", unassigned: "Unassigned" };
  const rowStates = {
    eligible: ["Eligible", ""],
    armed: ["Armed", "ready"],
    intervened: ["Intervened", "ready"],
    blocked: ["Blocked", "attention"],
    failed: ["Failed", "attention"],
    withdrawn: ["Paused", ""],
  };
  const reasons = {
    "matched": "Reviewed versions and checksums match.",
    "active": "",
    "handled": "",
    "preference-off": "Disabled in the game’s F7 settings.",
    "role-mismatch": "Designed for a different session role.",
    "unknown-kit": "The bridge needs verified build information.",
    "build-mismatch": "The required mod versions or checksums differ.",
    "game-mismatch": "The reviewed repair requires a different game build.",
    "missing-mod": "A required mod is missing or disabled.",
    "conflict": "Another repair conflicts with this one.",
    "probe-failed": "The loaded game or mod failed the compatibility check.",
    "hook-failed": "The bridge could not change the running method.",
    "verification-lost": "Build verification expired or changed.",
    "session-ended": "The game session ended.",
    "operator-disabled": "Paused for this session.",
    "condition-inactive": "Waiting for the in-game condition this repair handles.",
    "recurred": "The error recurred and still needs investigation.",
    "revoked": "Withdrawn from the current repair catalog.",
  };
  const fingerprints = {
    "inventory-callback-empty": "Empty inventory callback queue",
    "architect-ghost-destroyed": "Destroyed ARCHITECT preview",
    "inventory-prefetch-destroyed": "Inventory refresh during player exit",
    "manual-mining-key-conflict": "Manual mining key conflict",
    "font-missing-color": "Unsupported menu font shader property",
    "storage-display-refresh": "Storage display refresh error",
    "drone-cargo-destroyed": "Drone cargo item destroyed before unloading",
    "inventory-grid-empty": "Empty inventory grid error",
    unknown: "Unmapped errors",
  };
  const repairMenu = "F7 → PlanetCrafter Player Sync → View collision guards";
  const operationMessages = {
    "awaiting-game": "Request sent. Waiting for the game to receive it.",
    "awaiting-f7": "Confirm the pending repair in " + repairMenu + ".",
    applied: "The bridge confirmed the repair change.",
    rejected: "The repair change was declined in game.",
    expired: "In-game confirmation expired. Review current status before trying again.",
    blocked: "The game's repair requirements changed. Review the current status.",
    revoked: "The pending repair request was cancelled.",
    unconfirmed: "F7 approval was received. The game did not confirm the repair change. Check your current repair status in " +
      repairMenu + " before retrying.",
  };
  const closedMessages = {
    revoked: "The connection ended.",
    expired: "The support connection expired.",
    "host-changed": "The host game changed or its verification expired.",
    "invite-unavailable": "The support code is unavailable or expired.",
    "invalid-data": "The connection received data it could not verify.",
    unavailable: "The support service is unavailable.",
    disconnected: "The support connection was interrupted.",
  };
  const peerResults = {
    shared: "The host approved these build details",
    applied: "The host’s game applied the change",
    declined: "The host declined the request",
    expired: "The request expired",
    stale: "The host session changed",
    unavailable: "The host could not complete the request",
    failed: "The host’s game could not apply the change",
    revoked: "The host cancelled the pending change",
    unconfirmed: "The host’s game did not confirm the repair change",
  };
  const actions = { inspect: "Inspect", withdraw: "Pause", restore: "Resume" };
  const localActions = { withdraw: actions.withdraw, activate: actions.restore };
  const peerConnectionPhases = ["offering", "connecting", "verify", "paired", "suspended", "resuming"];
  const dates = new Intl.DateTimeFormat(undefined, { dateStyle: "short", timeStyle: "short" });
  const times = new Intl.DateTimeFormat(undefined, { timeStyle: "short" });
  const untrustedList = value => Array.isArray(value) ? value : [];
  const list = find("repair-current-list");
  const peerResultNote = create("p", "hint");
  peerResultNote.setAttribute("role", "status");
  find("repair-peer-result-title").after(peerResultNote);
  const stateRows = new Map();
  let panel = "repair-game-panel";
  let returnFocus = opener;
  let previewRole = "host";
  let live = null;
  let peer = null;
  let peerChangeUnconfirmed = false;
  let readingLive = false;
  let readingPeer = false;
  let livePosting = false;
  let peerPosting = false;
  let liveReadFailed = false;
  let peerReadFailed = false;
  let liveEpoch = 0;
  let peerEpoch = 0;
  let localReview = null;
  let operationPosted = null;
  let displayedPeerReview = null;
  let historyKey = "";
  let optionsKey = "";
  let resultKey = "";

  function titleFor(id, fallback = "") {
    return untrustedList(live?.catalog).find(row => row.id === id)?.title || fallback || "Reviewed repair";
  }

  function timestamp(value, format = dates) {
    const instant = new Date(typeof value === "number" ? value * 1000 : value);
    return Number.isNaN(instant.getTime()) ? "" : format.format(instant);
  }

  function countText(count, noun, many = noun + "s") {
    return Number.isSafeInteger(count) && count > 0 ? count + " " + (count === 1 ? noun : many) : "";
  }

  function incidentSummary(snapshot) {
    const observations = untrustedList(snapshot?.incidents).map(incident => {
      const label = fingerprints[incident.fingerprint];
      return label && countText(incident.count, label.toLowerCase(), label.toLowerCase());
    }).filter(Boolean);
    if (snapshot?.dropped) observations.push(countText(snapshot.dropped, "dropped observation"));
    return observations.join(" · ");
  }

  function setVisible(id, show) {
    find(id).hidden = !show;
  }

  function badge(node, next) {
    const [label, tone] = rowStates[next] || ["Status unavailable", ""];
    if (node.textContent !== label) node.textContent = label;
    if (node.dataset.tone !== tone) node.dataset.tone = tone;
  }

  function rowStructure() {
    const item = create("li", "repair-row");
    const detail = create("div", "repair-row-detail");
    const heading = create("div", "repair-row-heading");
    const title = create("strong");
    const status = create("span", "repair-state");
    const note = create("p", "hint");
    const stats = create("p", "hint repair-stats");
    heading.append(title, status);
    detail.append(heading, note, stats);
    item.append(detail);
    return { item, title, status, note, stats };
  }

  function updateRow(elements, row, preview = false) {
    const errorCount = countText(row.errors, "error to review", "errors to review");
    const title = titleFor(row.id, row.title);
    if (elements.title.textContent !== title) elements.title.textContent = title;
    badge(elements.status, row.state);
    const note = reasons[row.reason] || "";
    if (elements.note.textContent !== note) elements.note.textContent = note;
    const stats = preview ? "" : [
      countText(row.checks, "check"), countText(row.interventions, "intervention"), errorCount,
    ].filter(Boolean).join(" · ");
    if (elements.stats.textContent !== stats) elements.stats.textContent = stats;
  }

  function shownOperation() {
    const received = live?.repair_operation;
    if (received && (!operationPosted || received.id === operationPosted.value.id)) return received;
    if (operationPosted && Date.now() < operationPosted.until) return operationPosted.value;
    return received;
  }

  function hasOperation() {
    return ["awaiting-game", "awaiting-f7"].includes(shownOperation()?.state);
  }

  function rowAction(row) {
    if (liveReadFailed || !live?.verified || !live.bridgeReady || !live.controlId || livePosting || hasOperation()) return "";
    if (row.canWithdraw && ["armed", "intervened"].includes(row.state)) return "withdraw";
    if (row.canRestore && row.state === "withdrawn") return "activate";
    return "";
  }

  function currentRows(rows) {
    const displayed = new Set();
    for (const row of rows) {
      displayed.add(row.id);
      let elements = stateRows.get(row.id);
      if (!elements) {
        elements = rowStructure();
        elements.change = button("", () => reviewOperation(row.id));
        elements.item.append(elements.change);
        stateRows.set(row.id, elements);
        list.append(elements.item);
      }
      updateRow(elements, row);
      const action = rowAction(row);
      elements.change.hidden = !action;
      elements.change.disabled = !action || Boolean(localReview);
      if (action) {
        const description = localActions[action];
        elements.change.textContent = description;
        elements.change.setAttribute("aria-label", description + " " + titleFor(row.id, row.title));
      }
    }
    for (const [id, elements] of stateRows) {
      if (!displayed.has(id)) {
        elements.item.remove();
        stateRows.delete(id);
      }
    }
  }

  function activeReviewRow() {
    if (!localReview || !live || live.controlId !== localReview.controlId || live.generation !== localReview.generation ||
        live.catalogSha256 !== localReview.catalogSha256) return null;
    const current = untrustedList(live.current).find(row => row.id === localReview.id);
    return current?.revision === localReview.revision && rowAction(current) === localReview.operation ? current : null;
  }

  function reviewOperation(id) {
    const row = untrustedList(live?.current).find(candidate => candidate.id === id);
    if (!row || localReview) return;
    const operation = rowAction(row);
    if (!operation) return;
    localReview = {
      id, revision: row.revision, operation, controlId: live.controlId,
      generation: live.generation, catalogSha256: live.catalogSha256,
    };
    renderGame();
    find("repair-local-cancel").focus();
  }

  function dismissReview() {
    const id = localReview?.id;
    localReview = null;
    renderGame();
    const button = stateRows.get(id)?.change;
    (button && !button.hidden ? button : find("repair-game-title")).focus();
  }

  async function sendOperation() {
    const row = activeReviewRow();
    if (!row || !Number.isSafeInteger(live.receiptSequence) || live.receiptSequence < 1) return;
    const body = {
      operation: localReview.operation, repairId: row.id, revision: row.revision, consent: true,
      receiptSequence: live.receiptSequence, generation: live.generation,
      catalogSha256: live.catalogSha256, controlId: live.controlId,
    };
    const epoch = ++liveEpoch;
    localReview = null;
    livePosting = true;
    setFeedback("");
    renderGame();
    try {
      const value = await request(livePath + "/operation", body);
      if (epoch !== liveEpoch) return;
      operationPosted = { value, until: Date.now() + 15000 };
      if (dialog.open) find("repair-game-title").focus({ preventScroll: true });
    } catch {
      setFeedback("Player Sync could not confirm the request. Refresh and check " + repairMenu + " before retrying.");
    } finally {
      livePosting = false;
      renderGame();
      void readLive();
    }
  }

  function renderGame() {
    const role = roles[live?.role];
    const sectionState = {
      waiting: "Waiting for the bridge to verify the running game.",
      active: live?.verified ? "Player Sync reports the repairs available in the running game." :
        "Waiting for the bridge to verify the installed mod builds.",
      stale: "The last bridge check expired. Wait for a current game check.",
      unsupported: "Live repair requires a current Player Sync bridge.",
      failed: "Live repair status is unavailable. Check the game’s F7 panel.",
    };
    const context = live?.role === "menu" ? role : role && role + " session";
    setText("repair-session", !liveReadFailed && live?.verified
      ? [context, live.catalogRevision && "Catalog " + live.catalogRevision].filter(Boolean).join(" · ")
      : "Review game status and support requests");
    setText("repair-game-note", liveReadFailed ? "Could not read the current bridge status. Retrying…" :
      sectionState[live?.status] || "Checking the Player Sync bridge…");
    if (!liveReadFailed && live?.status === "active" && live.verified && live.current?.length === 0) {
      setText("repair-game-note", "No reviewed repairs are available for the current mod builds.");
    }
    setText("repair-incident-note", !liveReadFailed && live?.status === "active" ? incidentSummary(live) : "");
    if (localReview && !activeReviewRow()) {
      localReview = null;
      setFeedback("The game or repair state changed. Review the current status.");
      if (dialog.open && find("repair-local-review").contains(document.activeElement)) find("repair-game-title").focus();
    }
    setVisible("repair-local-review", Boolean(localReview));
    if (localReview) {
      const row = activeReviewRow();
      setText("repair-local-review-title", localActions[localReview.operation] + " " +
        titleFor(row.id, row.title) + "?");
    }
    const operation = shownOperation();
    const message = livePosting ? "Sending repair request to the game…" : operationMessages[operation?.state];
    setText("repair-local-operation", message || "");
    setVisible("repair-local-operation", Boolean(message));
    currentRows(liveReadFailed ? [] : untrustedList(live?.current));
  }

  function renderHistory() {
    const entries = untrustedList(live?.history).slice(0, 10);
    const messages = {
      starting: "Opening the repair history…",
      ready: entries.length ? "Stored on this computer. Snapshot summaries show accumulated activity. Intermediate snapshots can be skipped during normal collection." :
        "Repair activity will appear here after a game session.",
      busy: "Repair history is busy. The game can keep running while Player Sync retries.",
      unavailable: "Repair history is unavailable. Live status can still be checked in This game.",
    };
    setText("repair-history-note", liveReadFailed ? "Could not read repair history. Retrying…" :
      messages[live?.database] || "Checking repair history…");
    const totals = !liveReadFailed && live?.totals;
    const unresolved = totals?.unresolved ? Object.entries(totals.unresolved).reduce((total, [name, number]) =>
      total + (Object.hasOwn(fingerprints, name) && Number.isSafeInteger(number) && number > 0 ? number : 0), 0) : 0;
    const counts = totals ? [
      countText(totals.journaled - (totals.summaries ?? 0), "decision record"),
      countText(totals.summaries, "snapshot summary", "snapshot summaries"),
      countText(unresolved, "unresolved error"),
      countText(totals.ruleFailures, "failed repair"),
      countText(totals.dropped, "dropped observation"),
      countText(totals.sequenceGaps, "intermediate snapshot skipped", "intermediate snapshots skipped"),
    ].filter(Boolean) : [];
    setText("repair-history-counts", counts.length ? "All sessions · " + counts.join(" · ") : "");
    const signature = JSON.stringify(entries);
    if (signature === historyKey) return;
    historyKey = signature;
    const nodes = entries.map(entry => {
      const item = create("li", "repair-history-entry");
      const header = create("strong", "", entry.summary === true ? "Snapshot summary" : "Decision record");
      const time = create("time", "", timestamp(entry.at));
      if (typeof entry.at === "string" && time.textContent) time.dateTime = entry.at;
      if (time.textContent) header.append(" · ", time);
      if (roles[entry.role]) header.append(" · " + roles[entry.role]);
      item.append(header);
      const observations = [
        incidentSummary(entry),
        countText(entry.gap, "intermediate snapshot skipped", "intermediate snapshots skipped"),
      ].filter(Boolean).join(" · ");
      if (observations) item.append(create("p", "hint", observations));
      const changes = untrustedList(entry.decisions);
      if (changes.length) {
        const rows = create("ul", "repair-list");
        for (const row of changes) {
          const elements = rowStructure();
          updateRow(elements, row);
          rows.append(elements.item);
        }
        item.append(rows);
      }
      return item;
    });
    find("repair-history-list").replaceChildren(...nodes);
  }

  function fresh(expiresAt) {
    return Number.isSafeInteger(expiresAt) && Date.now() < expiresAt * 1000;
  }

  function localToken(token) {
    return typeof token === "string" && /^[a-f0-9]{32}$/.test(token);
  }

  function activePeer() {
    return Boolean(peer && peerConnectionPhases.includes(peer.phase) &&
      fresh(peer.expiresAt) && localToken(peer.session));
  }

  function peerSuspended(phase) {
    return phase === "suspended" || phase === "resuming";
  }

  function readyPeer() {
    return activePeer() && peer.phase === "paired" && Number.isSafeInteger(peer.epoch) && peer.epoch > 0;
  }

  function pendingPeerRequest() {
    return readyPeer() && peer.request && fresh(peer.request.expiresAt)
      ? peer.request : null;
  }

  function setPeer(next) {
    const suspended = peerSuspended(next?.phase);
    const outcome = next?.result?.outcome;
    if (next?.phase === "closed" || suspended) {
      const prior = peer?.request;
      const pendingChange = isRepairChange(prior?.op) &&
        (peer.role === "helper" || prior.state === "awaiting-game");
      peerChangeUnconfirmed = outcome !== "revoked" && Boolean(peerChangeUnconfirmed ||
        pendingChange || peer?.result?.outcome === "unconfirmed" || outcome === "unconfirmed");
    } else {
      peerChangeUnconfirmed = false;
    }
    if (suspended) {
      // Keep the local session token for ending the pairing. Clear review and sharing data.
      const { role, phase, session, epoch, expiresAt } = next;
      next = { available: false, role, phase, session, epoch, expiresAt,
        result: outcome === "revoked" || outcome === "unconfirmed" ? { outcome } : null };
      find("repair-peer-input").value = "";
      if (!peerSuspended(peer?.phase) && panel === "repair-peer-panel") setFeedback("");
    }
    peer = next;
  }

  function isRepairChange(operation) {
    return operation === "withdraw" || operation === "restore";
  }

  function checkF7() {
    return (peer?.role === "host" ? "Check your current repair status in " :
      "Ask the host to check their current repair status in ") + repairMenu + " before retrying.";
  }

  function refreshPeerOptions() {
    const select = find("repair-peer-repair");
    const rows = untrustedList(live?.catalog);
    const signature = JSON.stringify(rows);
    if (signature === optionsKey) return;
    optionsKey = signature;
    const previous = select.value;
    select.replaceChildren(...rows.map(row => new Option(row.title, row.id)));
    if (rows.some(row => row.id === previous)) select.value = previous;
  }

  function currentPeerResult(active) {
    const result = active && readyPeer() ? peer.result : null;
    const known = result && peerResults[result.outcome];
    const timelyResultUncertain = result?.outcome === "expired" && peer.role === "helper" && isRepairChange(result.op);
    const detail = result?.outcome === "unconfirmed"
      ? "The host approved the change in F7. " + checkF7()
      : timelyResultUncertain ? checkF7() : "";
    const signature = JSON.stringify([known ? result : null, detail]);
    setVisible("repair-peer-result", Boolean(known));
    if (resultKey === signature) return;
    resultKey = signature;
    const decisions = find("repair-peer-result-decisions");
    const builds = find("repair-peer-result-builds");
    setText("repair-peer-result-title", known || "");
    peerResultNote.textContent = detail;
    decisions.replaceChildren();
    builds.replaceChildren();
    if (!known || result.outcome !== "shared" || result.scope !== "reviewed-repairs") return;
    for (const row of untrustedList(result.decisions)) {
      const elements = rowStructure();
      updateRow(elements, row);
      decisions.append(elements.item);
    }
    for (const build of untrustedList(result.builds)) {
      if (!/^[a-f0-9]{64}$/.test(build.sha256)) continue;
      const item = create("li", "repair-card");
      item.append(create("strong", "", [build.guid, build.version].filter(Boolean).join(" · ")),
        create("code", "hint", "SHA-256 " + build.sha256));
      builds.append(item);
    }
  }

  function renderPeer() {
    const active = activePeer();
    const suspended = active && peerSuspended(peer.phase);
    const pending = pendingPeerRequest();
    const needsDecision = pending?.state === "waiting" && peer.role === "host" && localToken(pending.proof);
    const peerVisible = dialog.open && panel === "repair-peer-panel";
    const priorFocus = suspended && peerVisible ? document.activeElement : null;
    const code = peerVisible && active && !peerReadFailed && peer.phase === "offering" ? peer.code || "" : "";
    const phrase = peerVisible && active && !peerReadFailed && peer.phase === "verify" &&
      localToken(peer.proof) ? peer.phrase || "" : "";
    const canAsk = peerVisible && readyPeer() && !peerReadFailed && peer.role === "helper" && !peer.request;
    const starting = Boolean(peer && !active && !peerSuspended(peer.phase) && !peerReadFailed);
    const revoke = find("repair-peer-revoke");
    const requestButton = find("repair-peer-send");
    const activeText = {
      offering: code ? "Waiting for your helper to use the code." : "Preparing your one-time host code…",
      connecting: "Connecting to the host…",
      verify: phrase ? "Verify who you are connecting to." : "Waiting for both people to verify the phrase.",
      paired: !readyPeer() ? "Waiting for a verified host state." :
        peer.role === "host" ? "Connected. You approve each request." : "Connected. The host decides whether to approve each request.",
      suspended: "Remote support is paused while Player Sync rechecks the host’s world. New requests need fresh approval.",
      resuming: "Remote support is paused while Player Sync verifies the connection with both players.",
    };
    const suspendedNote = suspended && (peerChangeUnconfirmed
      ? "The previous repair change was unconfirmed. " + checkF7()
      : peer.result?.outcome === "revoked" ? "The previous request was cancelled." : "");
    const idleText = peer?.available ? "Create a host code or use a code from another player." :
      "To receive help, open a hosted game and wait for Player Sync to verify it.";
    const status = peerReadFailed ? (suspended ? "Remote support is paused. Player Sync is reconnecting…" :
      "Could not read remote support status. Retrying…") : active
      ? [activeText[peer.phase], suspendedNote, "Expires at " + timestamp(peer.expiresAt, times) + "."].filter(Boolean).join(" ")
      : peer?.phase === "closed" ? [
        closedMessages[peer.reason],
        peerChangeUnconfirmed && "The last repair change was unconfirmed. " + checkF7(),
        idleText,
      ].filter(Boolean).join(" ")
      : peer?.expiresAt && !fresh(peer.expiresAt) ? "The support connection expired."
      : peer ? idleText : "Checking connection availability…";
    setText("repair-peer-status", status);
    setVisible("repair-peer-start", starting);
    setVisible("repair-peer-revoke", active);
    revoke.disabled = peerPosting;
    find("repair-peer-host").disabled = peerPosting || !peer?.available;
    find("repair-peer-input").disabled = peerPosting;
    find("repair-peer-connect").disabled = peerPosting;
    const codeInput = find("repair-peer-code");
    if (codeInput.value !== code) codeInput.value = code;
    setVisible("repair-peer-offer", Boolean(code));
    find("repair-peer-copy").disabled = !code || peerPosting;
    setText("repair-peer-phrase", phrase);
    setVisible("repair-peer-verify", Boolean(phrase));
    find("repair-peer-confirm").disabled = !phrase || peerPosting;
    refreshPeerOptions();
    setVisible("repair-peer-request-form", Boolean(canAsk));
    requestButton.disabled = !canAsk || !find("repair-peer-repair").value || peerPosting;
    setVisible("repair-peer-review", Boolean(needsDecision && !peerReadFailed));
    const priorReview = displayedPeerReview;
    displayedPeerReview = needsDecision && !peerReadFailed && peerVisible
      ? { request: pending.id, proof: pending.proof, session: peer.session, epoch: peer.epoch } : null;
    if (needsDecision) {
      setText("repair-peer-review-title", (actions[pending.op] || "Review") + " " + titleFor(pending.repair) + "?");
      setText("repair-peer-scope", pending.op === "inspect"
        ? "Share the verified mod identifiers, versions, SHA-256 checksums and repair activity for this repair."
        : "Send the requested change to your current game. Confirm in " + repairMenu + " to apply it for this session.");
      setText("repair-peer-approve", pending.op === "inspect" ? "Approve and share" : "Approve and send to game");
      if (displayedPeerReview && priorReview?.proof !== displayedPeerReview.proof &&
          find("repair-peer-review").contains(document.activeElement)) find("repair-peer-review-title").focus();
    }
    find("repair-peer-approve").disabled = find("repair-peer-decline").disabled = !needsDecision || peerPosting;
    const waiting = pending && (!needsDecision || peerReadFailed);
    const waitMessages = {
      "awaiting-game": peer?.role === "host" ? "Confirm the change in " + repairMenu + "." :
        "Waiting for the host to confirm in game.",
      "awaiting-result": "Waiting for the host’s game to confirm the result.",
    };
    const note = waitMessages[pending?.state] || "Waiting for the host’s decision.";
    setText("repair-peer-wait", waiting ? note : "");
    setVisible("repair-peer-wait", Boolean(waiting));
    currentPeerResult(peerVisible && active && !peerReadFailed);
    setText("repair-support-tab", suspended ? "Remote support · Paused" : needsDecision ? "Remote support •" : "Remote support");
    setText("repairs-toggle", needsDecision ? "Repairs •" : "Repairs");
    const support = find("repair-support-tab");
    if (needsDecision) {
      opener.setAttribute("aria-label", "Repairs, support request waiting");
      support.setAttribute("aria-label", "Remote support, request waiting");
    } else {
      opener.removeAttribute("aria-label");
      support.removeAttribute("aria-label");
    }
    if (priorFocus?.closest("[hidden]") && find("repair-peer-panel").contains(priorFocus)) {
      find("repair-peer-title").focus({ preventScroll: true });
    }
  }

  function setFeedback(message) {
    setText("repair-feedback", message);
  }

  async function peerAction(body) {
    if (peerPosting) return;
    const starting = body.action === "host" || body.action === "helper";
    if (starting && activePeer()) return;
    if (!starting) {
      if (!activePeer() || body.session && body.session !== peer.session) return;
      if (peerSuspended(peer.phase) && body.action !== "revoke") return;
      if (Object.hasOwn(actions, body.action) || body.action === "approve" || body.action === "decline") {
        if (!readyPeer() || body.epoch !== peer.epoch) return;
      }
      body = { ...body, session: peer.session };
    }
    const previous = document.activeElement;
    const epoch = ++peerEpoch;
    peerPosting = true;
    if (body.action === "revoke" && peer) {
      peer = { ...peer, code: "", phrase: "", proof: "",
        result: peer.result?.outcome === "unconfirmed" ? peer.result : null };
    }
    setFeedback("");
    renderPeer();
    try {
      const response = await request(peerPath, body);
      if (epoch !== peerEpoch) return;
      setPeer(response);
      peerReadFailed = false;
    } catch {
      if (epoch === peerEpoch) {
        setFeedback(body.action === "helper"
          ? "Could not use this code. Check that it matches the host’s current code."
          : "Could not complete the support request. Refresh and check the current connection.");
      }
    } finally {
      peerPosting = false;
      renderPeer();
      if (dialog.open && panel === "repair-peer-panel" && previous &&
          (previous.closest("[hidden]") || previous.disabled)) {
        find("repair-peer-title").focus({ preventScroll: true });
      }
      void readPeer();
    }
  }

  async function readLive() {
    if (!dialog.open || document.hidden || !state?.csrf || readingLive || livePosting) return;
    const epoch = liveEpoch;
    readingLive = true;
    try {
      const next = await request(livePath);
      if (epoch !== liveEpoch || !dialog.open) return;
      liveReadFailed = false;
      live = next;
      if (live.repair_operation?.id === operationPosted?.value.id) operationPosted = null;
    } catch {
      if (epoch === liveEpoch) liveReadFailed = true;
    } finally {
      readingLive = false;
      if (dialog.open) {
        renderGame();
        if (panel === "repair-history-panel") renderHistory();
        if (panel === "repair-peer-panel") renderPeer();
      }
    }
  }

  async function readPeer() {
    if ((!dialog.open && !activePeer()) || document.hidden || !state?.csrf || readingPeer || peerPosting) return;
    const epoch = peerEpoch;
    readingPeer = true;
    try {
      const next = await request(peerPath);
      if (epoch !== peerEpoch) return;
      peerReadFailed = false;
      setPeer(next);
    } catch {
      if (epoch === peerEpoch) peerReadFailed = true;
    } finally {
      readingPeer = false;
      renderPeer();
    }
  }

  function setPanel(next, focus = false) {
    if (panel === "repair-game-panel" && next !== panel) localReview = null;
    panel = next;
    for (const tab of panels) {
      const selected = tab.dataset.repairPanel === panel;
      find(tab.dataset.repairPanel).hidden = !selected;
      tab.setAttribute("aria-pressed", String(selected));
    }
    if (focus) find(panel).querySelector("h3").focus();
    setFeedback("");
    renderGame();
    renderPeer();
    if (panel === "repair-history-panel") renderHistory();
  }

  function tick() {
    if (peer && peerConnectionPhases.includes(peer.phase) && !fresh(peer.expiresAt)) {
      // Drop any expired offer or previously approved data from memory and the DOM.
      setPeer({ available: peer.available, role: peer.role, phase: "closed", reason: "expired" });
      if (panel === "repair-peer-panel") setFeedback("");
      renderPeer();
    }
    void readLive();
    void readPeer();
  }

  function openRepairs(next, from) {
    if (dialog.open) return;
    returnFocus = from;
    dialog.showModal();
    setPanel(next, from === supportShortcut);
    if (from === opener) find("repairs-title").focus();
    tick();
  }
  opener.addEventListener("click", () => {
    openRepairs(pendingPeerRequest()?.state === "waiting" && peer.role === "host" ? "repair-peer-panel" : "repair-game-panel", opener);
  });
  supportShortcut.addEventListener("click", async () => {
    const root = state?.root;
    try {
      await mutate("/api/remote-support-shortcut", { action: "open", root });
      if (root === state?.root && !supportShortcut.hidden) openRepairs("repair-peer-panel", supportShortcut);
    } catch (error) {
      showNotice(error.message);
    }
  });
  close.addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => {
    liveEpoch++;
    live = null;
    localReview = null;
    find("repair-peer-input").value = "";
    renderPeer();
    if (returnFocus.closest("[hidden]")) opener.focus();
    else returnFocus.focus();
  });
  for (const tab of panels) tab.addEventListener("click", () => setPanel(tab.dataset.repairPanel, true));
  find("repairs-refresh").addEventListener("click", tick);
  find("repair-local-confirm").addEventListener("click", () => void sendOperation());
  find("repair-local-cancel").addEventListener("click", dismissReview);
  find("repair-peer-host").addEventListener("click", () => {
    if (!activePeer() && !peerReadFailed && peer?.available) void peerAction({ action: "host" });
  });
  find("repair-peer-helper").addEventListener("submit", event => {
    event.preventDefault();
    const input = find("repair-peer-input");
    const code = input.value.trim();
    if (!code || peerReadFailed || activePeer() || !peer) return;
    input.value = "";
    void peerAction({ action: "helper", code });
  });
  find("repair-peer-copy").addEventListener("click", async () => {
    const input = find("repair-peer-code");
    const code = input.value;
    if (!code || !activePeer() || peer.phase !== "offering" || peerReadFailed) return;
    const stillVisible = () => activePeer() && peer.phase === "offering" && input.value === code;
    try {
      await navigator.clipboard.writeText(code);
      if (stillVisible()) setFeedback("Code copied. Share it privately with your helper.");
    } catch {
      if (!stillVisible()) return;
      input.focus();
      input.select();
      setFeedback("Copy the selected code to share it with your helper.");
    }
  });
  find("repair-peer-confirm").addEventListener("click", () => {
    if (activePeer() && !peerReadFailed && peer.phase === "verify" && localToken(peer.proof) && peer.phrase) {
      void peerAction({ action: "verify", proof: peer.proof });
    }
  });
  find("repair-peer-request-form").addEventListener("submit", event => {
    event.preventDefault();
    if (!readyPeer() || peerReadFailed || peer.role !== "helper" || peer.request) return;
    const selected = find("repair-peer-repair").value;
    const row = untrustedList(live?.catalog).find(entry => entry.id === selected);
    const action = find("repair-peer-action").value;
    if (row && Object.hasOwn(actions, action)) void peerAction({ action, repair: row.id, revision: row.revision, epoch: peer.epoch });
  });
  find("repair-peer-repair").addEventListener("change", renderPeer);
  function answerPeer(action) {
    const pending = pendingPeerRequest();
    if (displayedPeerReview && pending?.state === "waiting" && peer.role === "host" && !peerReadFailed) {
      void peerAction({ action, ...displayedPeerReview });
    }
  }
  find("repair-peer-approve").addEventListener("click", () => answerPeer("approve"));
  find("repair-peer-decline").addEventListener("click", () => answerPeer("decline"));
  find("repair-peer-revoke").addEventListener("click", () => {
    if (activePeer()) void peerAction({ action: "revoke" });
  });
  document.addEventListener("visibilitychange", tick);
  setInterval(tick, 1500);

  function renderPreview(container, view) {
    const root = create("div", "repair-preview");
    const options = create("select");
    const label = create("label", "", "Launch role");
    const names = ["host", "guest", "solo"];
    options.append(...names.map(role => new Option(roles[role], role)));
    options.value = previewRole;
    label.append(options);
    const note = create("p", "hint");
    const rows = create("ul", "repair-list");
    rows.setAttribute("aria-label", "Prelaunch repair eligibility");
    const update = () => {
      previewRole = options.value;
      const expected = untrustedList(view?.plans?.[previewRole]);
      note.textContent = expected.length && view.plansVerified
        ? "The bridge checks loaded builds and F7 settings when the game starts."
        : expected.length
          ? "Some build information is missing. The bridge checks the loaded mods when the game starts."
          : "No repair preview is available for this profile and launch role.";
      rows.replaceChildren(...expected.map(row => {
        const elements = rowStructure();
        updateRow(elements, row, true);
        return elements.item;
      }));
    };
    options.addEventListener("change", update);
    update();
    root.append(label, note, rows);
    container.append(root);
  }

  window.liveRepairs = {
    renderPreview,
    stateChanged(installationChanged, gameChanged) {
      if (!installationChanged && !gameChanged) return;
      liveEpoch++;
      peerEpoch++;
      live = null;
      localReview = null;
      operationPosted = null;
      if (dialog.open) renderGame();
      if (peer?.role === "host") {
        peerReadFailed = true;
        renderPeer();
      }
      tick();
    },
  };
})();
