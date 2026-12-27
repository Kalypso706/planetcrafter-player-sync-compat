"use strict";

(() => {
  const endpoint = "/api/presence";
  const states = {
    idle: "Available",
    preparing: "Preparing",
    ready: "Ready",
    hosting: "Hosting",
    playing: "Playing"
  };
  let reading = false;
  let lastRoster = "";

  function render(view) {
    const online = view.phase === "online";
    const peers = online && Array.isArray(view.peers) ? view.peers.filter(peer =>
      typeof peer?.steamId === "string" && /^[0-9]{17}$/.test(peer.steamId)) : [];
    const roster = peers.map(({ steamId, name, state }) => [
      name || steamId, Object.hasOwn(states, state) ? states[state] : "Online"
    ]);
    const key = JSON.stringify(roster);
    if (key !== lastRoster) {
      lastRoster = key;
      const list = find("presence-friends");
      list.replaceChildren(...roster.map(([name, activity]) => create("li", "", `${name} · ${activity}`)));
      list.hidden = !roster.length;
    }
    setText("presence-status", view.message || "Checking Steam…");
    const hint = online && roster.length ? "Availability is estimated from Steam contacts. Send game invitations through Steam."
      : online && view.friendsAvailable ? "No matching contacts are visible in Player Sync."
      : "";
    setText("presence-hint", hint);
    find("presence-hint").hidden = !hint;
  }

  async function refresh() {
    if (reading || !state?.csrf) return;
    reading = true;
    try {
      render(await request(endpoint));
    } catch {
      render({ phase: "unavailable", message: "Steam Friends status is unavailable. Retrying…" });
    } finally {
      reading = false;
    }
  }

  void refresh();
  setInterval(refresh, 1500);
})();
