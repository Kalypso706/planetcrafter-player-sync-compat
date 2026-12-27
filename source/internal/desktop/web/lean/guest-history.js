"use strict";

(() => {
  const history = find("guest-history");
  const status = find("guest-history-status");
  const entries = find("guest-history-entries");
  const refresh = find("guest-history-refresh");
  if (!history || !status || !entries || !refresh) return;

  const timeFormat = new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" });
  const sources = new Set(["Steam friend", "Session code"]);
  const results = new Map([
    ["Preparing", "Preparing"],
    ["Ready", "Prepared"],
    ["Joined", "Joined"],
    ["Ended", "Ended"],
    ["Failed", "Failed"],
  ]);
  let visible = false;
  let pending = null;

  function count(value) {
    return Number.isInteger(value) && value >= 0 && value <= 512;
  }

  function checkedSessions(view) {
    if (!Array.isArray(view?.sessions) || view.sessions.length > 10) throw new Error("Invalid session history");
    const sessions = view.sessions.map(entry => {
      const start = typeof entry?.started_at === "string" && entry.started_at.length <= 40
        ? Date.parse(entry.started_at) : NaN;
      if (!Number.isFinite(start) || !sources.has(entry.source) || !results.has(entry.result) ||
          !count(entry.mods) || !count(entry.cached_files) || !count(entry.total_files) ||
          entry.cached_files > entry.total_files) {
        throw new Error("Invalid session history");
      }
      return { entry, start };
    });
    return sessions.sort((a, b) => b.start - a.start);
  }

  function renderSession({ entry, start }) {
    const row = create("li");
    const date = create("time", "row-meta", timeFormat.format(start));
    date.dateTime = new Date(start).toISOString();
    const modSummary = entry.mods === 1 ? "1 mod" : entry.mods + " mods";
    const cacheSummary = entry.total_files
      ? entry.cached_files + " of " + entry.total_files + " files verified in cache"
      : "No reusable files recorded";
    row.append(
      create("strong", "", entry.source + " · " + results.get(entry.result)),
      create("br"),
      date,
      create("p", "hint", modSummary + " · " + cacheSummary)
    );
    return row;
  }

  function isVisible() {
    if (document.hidden || !history.isConnected) return false;
    for (let node = history; node; node = node.parentElement) {
      if (node.hidden || (node.tagName === "DETAILS" && !node.open)) return false;
    }
    return true;
  }

  async function read() {
    if (!isVisible() || pending) return;
    const controller = new AbortController();
    pending = controller;
    refresh.setAttribute("aria-disabled", "true");
    entries.hidden = true;
    entries.replaceChildren();
    status.textContent = "Checking guest sessions and cached files…";
    try {
      const response = await fetch("/api/guest-session/history", {
        cache: "no-store",
        mode: "same-origin",
        redirect: "error",
        signal: AbortSignal.any([controller.signal, AbortSignal.timeout(10000)]),
      });
      if (pending !== controller || !isVisible()) return;
      if (response.status === 429) {
        status.textContent = "Cached files are being checked. Try refreshing in a moment.";
        return;
      }
      if (!response.ok) throw new Error("Guest history unavailable");
      const sessions = checkedSessions(await response.json());
      if (pending !== controller || !isVisible()) return;
      entries.replaceChildren(...sessions.map(renderSession));
      entries.hidden = sessions.length === 0;
      status.textContent = sessions.length
        ? "Player Sync checks the host’s requirements each time you join."
        : "No guest sessions recorded yet.";
    } catch {
      if (pending === controller && isVisible()) {
        status.textContent = "Guest session history is unavailable. Try refreshing.";
      }
    } finally {
      if (pending === controller) {
        pending = null;
        refresh.removeAttribute("aria-disabled");
      }
    }
  }

  function conceal() {
    visible = false;
    pending?.abort();
    pending = null;
    entries.hidden = true;
    entries.replaceChildren();
    status.textContent = "";
    refresh.removeAttribute("aria-disabled");
  }

  function updateVisibility() {
    const next = isVisible();
    if (next === visible) return;
    if (!next) {
      conceal();
      return;
    }
    visible = true;
    void read();
  }

  // Observe the disclosure and its ancestors. Regular status polling leaves
  // their visibility alone, so only opening the section or Refresh reads history.
  const visibility = new MutationObserver(updateVisibility);
  for (let node = history; node; node = node.parentElement) {
    visibility.observe(node, { attributes: true, attributeFilter: ["hidden", "open"] });
  }
  refresh.addEventListener("click", () => void read());
  document.addEventListener("visibilitychange", updateVisibility);
  window.addEventListener("pagehide", conceal);
  window.addEventListener("pageshow", updateVisibility);
  updateVisibility();
})();
