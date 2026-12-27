"use strict";

(() => {
  const panel = find("vortex-profiles");
  const select = find("vortex-profile");
  const copy = find("vortex-profile-copy");
  const refresh = find("vortex-profile-refresh");
  const status = find("vortex-profile-status");
  const help = find("vortex-profile-help");
  let scope;
  let snapshot;
  let pending = false;
  let copying = false;
  let optionKey;
  let nextCheck = 0;
  let message = "";

  const selectedRoot = () => state?.manager === "vortex" ? state.root : "";

  async function readProfiles() {
    const response = await fetch("/api/vortex-profiles", {
      cache: "no-store",
      signal: AbortSignal.timeout(5000),
    });
    if (!response.ok) throw new Error("Could not connect to the local Vortex profile list.");
    return response.json();
  }

  function draw() {
    const entries = [["", "Choose a Vortex profile"], ...(snapshot?.profiles || []).map(({ id, name }) => {
      const detail = snapshot.fresh && id === snapshot.deployed_id ? " · deployed"
        : snapshot.fresh && id === snapshot.active_id ? " · active" : "";
      return [id, name + detail];
    })];
    const key = JSON.stringify(entries);
    if (optionKey !== key) {
      const chosen = select.value;
      select.replaceChildren(...entries.map(([id, name]) => new Option(name, id)));
      select.value = entries.some(([id]) => id && id === chosen)
        ? chosen : snapshot?.deployed_id || snapshot?.active_id || "";
      optionKey = key;
    }
    const canCopy = Boolean(snapshot?.fresh && select.value &&
      select.value === snapshot.active_id && select.value === snapshot.deployed_id && !snapshot.problem);
    select.disabled = entries.length <= 1 || copying;
    copy.disabled = !canCopy || copying;
    refresh.disabled = pending || copying;
    help.hidden = Boolean(snapshot?.fresh && entries.length > 1);
    const note = message || snapshot?.problem || (pending && !snapshot ? "Reading Vortex profiles…"
      : !snapshot?.fresh ? "Open Vortex to refresh its profile list."
      : entries.length <= 1 ? "Create a Planet Crafter profile in Vortex."
      : !canCopy ? "Select the profile in Vortex and deploy its mods to use it here."
      : "Create a Player Sync profile from the deployed mods.");
    if (status.textContent !== note) status.textContent = note;
  }

  async function load(current) {
    if (pending || scope !== current || current.root !== selectedRoot()) return;
    pending = true;
    message = "";
    draw();
    try {
      const result = await readProfiles();
      if (scope === current && current.root === selectedRoot()) snapshot = result;
    } catch {
      if (scope === current && current.root === selectedRoot()) {
        snapshot = undefined;
        message = "Could not read Vortex profiles. Open Vortex and select Refresh.";
      }
    } finally {
      if (scope === current) {
        nextCheck = Date.now() + 5000;
        pending = false;
        draw();
      }
    }
  }

  function render(connected) {
    const root = connected ? selectedRoot() : "";
    panel.hidden = !root;
    if (root !== (scope?.root || "")) {
      scope = root ? { root } : undefined;
      snapshot = undefined;
      pending = false;
      nextCheck = 0;
      message = "";
      optionKey = undefined;
      select.value = "";
    }
    if (!scope) return;
    draw();
    if (!copying && Date.now() >= nextCheck) void load(scope);
  }

  select.addEventListener("change", draw);
  refresh.addEventListener("click", () => { if (scope) void load(scope); });
  copy.addEventListener("click", async () => {
    if (copy.disabled || copying || !scope) return;
    const current = scope;
    const id = select.value;
    copying = true;
    draw();
    try {
      await window.modpackProfiles?.createFromInstalled({
        verifyVortexProfile: async () => {
          const latest = await readProfiles();
          const selected = latest.profiles?.find((profile) => profile.id === id);
          if (scope !== current || selectedRoot() !== current.root ||
              !latest.fresh || latest.problem || latest.active_id !== id || latest.deployed_id !== id || !selected) {
            throw new Error("The selected Vortex profile could not be confirmed. Select it in Vortex, deploy its mods and scan again.");
          }
          return selected.name.trim().slice(0, 80).replace(/[\uD800-\uDBFF]$/, "").trim();
        },
      });
    } finally {
      copying = false;
      if (scope) {
        draw();
        void load(scope);
      }
    }
  });
  window.vortexProfiles = { render };
})();
