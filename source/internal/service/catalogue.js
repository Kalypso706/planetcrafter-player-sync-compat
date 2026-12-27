"use strict";

const connection = document.querySelector("#connection");
const repairs = document.querySelector("#repairs");
const addons = document.querySelector("#addons");

function item(tag, text, container, className) {
  const node = document.createElement(tag);
  node.textContent = text;
  if (className) node.className = className;
  container.append(node);
  return node;
}

let requestPending = false;
let reloadRequested = false;
async function loadJSON(path) {
  const result = await fetch(path, { signal: AbortSignal.timeout(15000) });
  if (!result.ok) throw new Error("Catalogue unavailable");
  return result.json();
}

function serviceLink(card, label, address, expectedHost) {
  if (!address) return;
  try {
    const url = new URL(address);
    if (url.protocol !== "https:" || !expectedHost.includes(url.hostname) || url.username || url.password || url.port) return;
    const container = item("p", "", card);
    item("a", label, container).href = url.href;
  } catch {
    return;
  }
}

function renderAddons(list) {
  addons.replaceChildren();
  if (!list.length) item("p", "No add-ons have been published yet.", addons, "card");
  for (const row of list.slice().reverse()) {
    const addon = row.addon;
    const card = item("article", "", addons, "card");
    item("p", row.status === "active" ? "Available · signature verified" : "Withdrawn", card, "state");
    item("h3", addon.name + " · " + addon.version, card);
    item("p", addon.notes, card);
    item("p", row.reason, card);
    serviceLink(card, "Upstream pull request", addon.pr, ["github.com"]);
    if (row.status !== "active") continue;
    serviceLink(card, "Vortex hosting listing", addon.vortex_listing, ["nexusmods.com", "www.nexusmods.com"]);
    serviceLink(card, "Thunderstore listing", addon.thunderstore_listing, ["thunderstore.io"]);
    serviceLink(card, "Vortex ZIP · manual import", addon.vortex_url, ["github.com"]);
    item("p", "SHA-256 " + addon.vortex_sha256, card, "digest");
    serviceLink(card, "Thunderstore ZIP · manual import", addon.thunderstore_url, ["github.com"]);
    item("p", "SHA-256 " + addon.thunderstore_sha256, card, "digest");
    if (addon.id === "player-sync") {
      const f7 = item("section", "", card, "import-method");
      item("h4", "Import from ModConfMenu in-game", f7);
      serviceLink(f7, "Download ZIP for F7 import", addon.vortex_url, ["github.com"]);
      item("p", "This single-DLL download uses the Vortex filename. Open F7 → Import mod and select the ZIP. Cancel any unexpected overwrite. If Vortex, r2modman or Thunderstore manages your copy, install and update it through that manager.", f7);
      item("p", "ModConfMenu may load a new enabled DLL automatically. If it offers Load new mods, select it. After an update, restart the game.", f7);
    }
  }
}

async function refreshCatalogue() {
  if (requestPending) {
    reloadRequested = true;
    return;
  }
  requestPending = true;
  try {
    const [addonList, list] = await Promise.all([loadJSON("/api/addons"), loadJSON("/api/patches")]);
    renderAddons(addonList);
    repairs.replaceChildren();
    if (!list.length) item("p", "No manual repairs have been published yet.", repairs, "card");
    for (const row of list.slice().reverse()) {
      const card = item("article", "", repairs, "card");
      item("p", row.status === "active" ? "Available" : "Withdrawn", card, "state");
      item("h3", row.patch.mod + " · " + row.patch.version, card);
      item("p", row.patch.notes, card);
      item("p", row.reason, card);
      if (/^https:\/\/github\.com\/[A-Za-z0-9-]+\/[A-Za-z0-9_.-]+\/pull\/[0-9]+$/.test(row.patch.pr)) {
        item("a", "Upstream pull request", card).href = row.patch.pr;
      }
      if (row.merged_at) item("p", "Merged " + new Date(row.merged_at).toLocaleDateString(), card);
    }
    const count = addonList.filter(row => row.status === "active").length;
    connection.textContent = count + (count === 1 ? " verified add-on available" : " verified add-ons available");
  } catch {
    connection.textContent = "Could not refresh the catalogue. Retrying.";
  } finally {
    requestPending = false;
    if (reloadRequested) {
      reloadRequested = false;
      refreshCatalogue();
    }
  }
}

const updates = new EventSource("/api/events");
updates.addEventListener("catalogue", refreshCatalogue);
updates.onerror = () => { connection.textContent = "Live connection interrupted. Reconnecting."; };
refreshCatalogue();
setInterval(refreshCatalogue, 60000);
