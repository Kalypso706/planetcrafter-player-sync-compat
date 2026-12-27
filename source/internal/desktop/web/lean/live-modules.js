"use strict";

(() => {
  const base = "/api/live-modules";
  const dialog = find("live-repairs");
  const panel = find("live-modules-panel");
  const form = find("live-modules-form");
  const manifest = find("live-modules-manifest");
  const dll = find("live-modules-dll");
  const list = find("live-modules-list");
  const states = {
    checking: "Checking the repair modules…",
    unavailable: "The repair module registry is unavailable.",
    "bridge-unavailable": "Start the game with a Player Sync bridge that supports repair modules to review activation.",
    ready: "",
  };
  const rowStates = {
    available: "Matches the running mod",
    active: "Active",
    expired: "Offer expired",
    revoked: "Revoked",
    "revocation-pending": "Waiting for game to acknowledge revocation",
    "target-mismatch": "Requires a different build of this mod",
    "target-owned": "Another active repair uses this target",
    "target-unverified": "The active repair targets could not be verified",
    limit: "Active repair limit reached. Withdraw a module to continue.",
    "bridge-unavailable": "Waiting for a compatible game bridge",
    "not-staged": "Module file unavailable",
  };
  const outcomes = {
    "awaiting-game": "Waiting for the running game.",
    "awaiting-f7": "Confirm the request in ModConfMenu.",
    applied: "The running game confirmed the change.",
    blocked: "The game could not verify the change. Check the repair status before retrying.",
    rejected: "The request was declined.",
    expired: "The request expired.",
    revoked: "The game or repair changed during review.",
    unconfirmed: "The game did not confirm the outcome.",
  };
  const manifestLimit = 8192;
  const moduleLimit = 512 * 1024;
  let view = null;
  let review = null;
  let reading = false;
  let submitting = false;
  let epoch = 0;
  let error = "";
  let message = "";
  let rowSignature = "";

  function operationFor(id, operation) {
    const row = view?.modules?.find(module => module.id === id);
    if (!row || !view.controlId) return null;
    const activate = operation === "activate";
    const allowed = activate ? row.canActivate : row.canWithdraw;
    const revision = activate ? row.revision : row.activeRevision;
    const digest = activate ? row.digest : row.activeDigest;
    if (!allowed || !revision || !digest) return null;
    return { id, operation, revision, digest, controlId: view.controlId };
  }

  function stillCurrent() {
    const latest = review && operationFor(review.request.id, review.request.operation);
    return Boolean(latest && latest.revision === review.request.revision &&
      latest.digest === review.request.digest && latest.controlId === review.request.controlId);
  }

  function startReview(row, operation) {
    const request = operationFor(row.id, operation);
    if (!request || submitting) return;
    review = {
      request,
      target: operation === "activate" ? row.target + " · Version " + row.version : "",
    };
    message = "";
    render();
    find("live-modules-cancel").focus();
  }

  function revisionStatus(row) {
    const parts = [Object.hasOwn(rowStates, row.status) ? rowStates[row.status] : ""];
    if (row.activeRevision) parts.push("Active revision " + row.activeRevision);
    if (row.revokedThrough) parts.push("Revoked through revision " + row.revokedThrough);
    return parts.filter(Boolean).join(" · ");
  }

  function buildDetails(row) {
    const details = create("details", "repair-module-build");
    details.dataset.moduleId = row.id;
    details.append(create("summary", null, "Build details"));
    const fields = create("dl");
    for (const [label, value] of [
      ["Target SHA-256", row.sha256],
      ["Module SHA-256", row.moduleSha256],
      ["Package digest", row.digest],
      ["Entry point", row.entry],
    ]) {
      if (!value) continue;
      fields.append(create("dt", null, label), create("dd", null, value));
    }
    details.append(fields);
    return details;
  }

  function renderRows(rows) {
    const signature = JSON.stringify(rows);
    if (signature !== rowSignature) {
      rowSignature = signature;
      const expanded = new Set(Array.from(list.querySelectorAll("details[open]"), el => el.dataset.moduleId));
      const focused = list.contains(document.activeElement) ? document.activeElement : null;
      const replacement = rows.map(row => {
        const item = create("li", "repair-row");
        item.dataset.moduleId = row.id;
        const header = create("div", "repair-row-heading");
        header.append(create("h4", null, row.id));
        const stateLabel = create("span", "repair-state", revisionStatus(row));
        if (row.activeRevision || row.canActivate) stateLabel.dataset.tone = "ready";
        if (row.status === "revocation-pending") stateLabel.dataset.tone = "attention";
        header.append(stateLabel);
        item.append(header);
        if (row.target) {
          const target = row.target + " · Version " + row.version + " · Revision " + row.revision;
          item.append(create("p", "hint", target));
        }
        if (row.summary) item.append(create("p", null, row.summary));
        if (row.expires && row.status !== "revoked") {
          item.append(create("p", "hint", "Offer expires " + new Date(row.expires * 1000).toLocaleString()));
        }
        if (row.sha256 || row.moduleSha256 || row.digest || row.entry) {
          const details = buildDetails(row);
          details.open = expanded.has(row.id);
          item.append(details);
        }
        const actions = create("div", "repair-actions");
        for (const [op, label, allowed] of [
          ["activate", row.activeRevision ? "Review replacement" : "Review activation", row.canActivate],
          ["withdraw", "Review withdrawal", row.canWithdraw],
        ]) {
          if (!allowed) continue;
          const action = button(label, () => startReview(row, op));
          action.dataset.moduleOperation = op;
          action.setAttribute("aria-label", label + " for " + row.id);
          actions.append(action);
        }
        if (actions.childElementCount) item.append(actions);
        return item;
      });
      list.replaceChildren(...replacement);
      if (focused) {
        const row = replacement.find(item => item.dataset.moduleId === focused.closest("li")?.dataset.moduleId);
        const action = Array.from(row?.querySelectorAll("button") || []).find(
          node => node.dataset.moduleOperation === focused.dataset.moduleOperation);
        const nextFocus = focused.tagName === "SUMMARY" ? row?.querySelector("summary") : action;
        (nextFocus || find("live-modules-title")).focus({ preventScroll: true });
      }
    }
    for (const button of list.querySelectorAll("button")) button.disabled = submitting;
  }

  function render() {
    const rows = view?.modules || [];
    const status = states[view?.status] ?? (view ? "" : states.checking);
    setText("live-modules-status", error || status || (rows.length ? "" : "No repair modules have been imported."));
    find("live-modules-import-submit").disabled = submitting || !state?.csrf;
    manifest.disabled = dll.disabled = submitting;
    find("live-modules-review").hidden = !review;
    setText("live-modules-review-title", review ?
      (review.request.operation === "activate" ? "Activate" : "Withdraw") + " " +
      review.request.id + " revision " + review.request.revision : "");
    setText("live-modules-review-target", review?.target ? "Target mod " + review.target : "");
    setText("live-modules-review-digest", review ? "Package digest " + review.request.digest : "");
    find("live-modules-send").disabled = submitting || !stillCurrent();
    find("live-modules-cancel").disabled = submitting;
    const stale = review && !submitting && !stillCurrent();
    const outcome = outcomes[view?.operation?.state];
    const feedback = stale ? "The game or repair changed. Cancel and review the current state." :
      message || (outcome ? view.operation.repairId + " · " + outcome : "");
    setText("live-modules-feedback", feedback);
    find("live-modules-feedback").hidden = !feedback;
    renderRows(rows);
  }

  async function refresh() {
    if (reading || submitting || !dialog.open || panel.hidden) return;
    reading = true;
    const version = epoch;
    try {
      const result = await request(base);
      if (version !== epoch) return;
      error = "";
      view = result;
    } catch (failure) {
      if (version !== epoch) return;
      error = failure.message;
      view = null;
    } finally {
      reading = false;
      render();
    }
  }

  form.addEventListener("submit", async event => {
    event.preventDefault();
    if (submitting || !state?.csrf) return;
    const signed = manifest.files[0];
    const module = dll.files[0];
    if (!signed || !signed.size || signed.size > manifestLimit) {
      message = "Select a signed JSON manifest no larger than 8 KB.";
      render();
      return;
    }
    if (module && (!module.size || module.size > moduleLimit)) {
      message = "Select a repair DLL no larger than 512 KB.";
      render();
      return;
    }
    const data = new FormData();
    data.append("manifest", signed);
    if (module) data.append("module", module);
    const version = ++epoch;
    pendingDesktopWrites++;
    find("desktop-update-state").dataset.dirty = "true";
    find("desktop-update-state").dataset.applySafe = "false";
    submitting = true;
    review = null;
    message = "Verifying the signed package.";
    render();
    try {
      const response = await fetch(base + "/import", {
        method: "POST", cache: "no-store", signal: AbortSignal.timeout(30000),
        headers: { "X-CSRF-Token": state.csrf },
        body: data,
      });
      const result = await response.json().catch(() => null);
      if (!response.ok || !result?.ok) throw new Error(result?.error || "Player Sync could not import the package.");
      if (version !== epoch) return;
      form.reset();
      find("live-modules-import").open = false;
      find("live-modules-import").querySelector("summary").focus();
      message = result.imported ? "Signed package recorded." : "This package was already recorded.";
    } catch (failure) {
      if (version === epoch) message = failure.message;
    } finally {
      pendingDesktopWrites--;
      submitting = false;
      void refresh();
      render();
    }
  });

  find("live-modules-cancel").addEventListener("click", () => {
    const previous = review;
    if (!previous) return;
    review = null;
    message = "";
    render();
    const row = Array.from(list.children).find(node => node.dataset.moduleId === previous.request.id);
    const action = Array.from(row?.querySelectorAll("button") || []).find(
      node => node.dataset.moduleOperation === previous.request.operation);
    (action || find("live-modules-title")).focus();
  });

  find("live-modules-send").addEventListener("click", async () => {
    if (submitting || !stillCurrent()) return;
    const version = ++epoch;
    submitting = true;
    message = "";
    render();
    try {
      const operation = await mutate(base + "/operation", { ...review.request, consent: true });
      if (version !== epoch) return;
      review = null;
      view = {
        ...view,
        operation,
        modules: (view?.modules || []).map(row => ({ ...row, canActivate: false, canWithdraw: false })),
      };
      find("live-modules-title").focus({ preventScroll: true });
    } catch (failure) {
      if (version === epoch) message = failure.message;
    } finally {
      submitting = false;
      void refresh();
      render();
    }
  });

  dialog.addEventListener("close", () => {
    epoch++;
    review = view = null;
    error = message = "";
    form.reset();
    render();
  });
  for (const tab of dialog.querySelectorAll("[data-repair-panel]")) {
    tab.addEventListener("click", () => {
      review = null;
      message = "";
      render();
      void refresh();
    });
  }
  setInterval(() => void refresh(), 1500);
})();
