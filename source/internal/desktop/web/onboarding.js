"use strict";

(() => {
  const manager = find("onboarding-manager");
  const installation = find("onboarding-installation");
  const use = find("onboarding-use");
  const profiles = find("onboarding-profile");
  const activate = find("onboarding-activate");
  const createProfile = find("onboarding-create");
  const pairCreate = find("onboarding-pair-create");
  const pairJoin = find("onboarding-pair-join");
  const share = find("overview-share");
  const compare = find("overview-compare");
  const scanAgain = find("onboarding-rescan");
  const keep = find("onboarding-keep");
  const launchControls = find("onboarding-launch-controls");
  const playMode = find("onboarding-play-mode");
  const dependency = find("onboarding-dependency");
  let dependencyKey;
  let request = 0;
  let searching = false;
  let saving = false;
  let selectingManager = false;
  let selectionScope = "";
  let managerMessage = "";
  let matches = [];
  let installationKey;
  let profileKey;
  let profileScope;

  function installationScope() {
    return JSON.stringify([state?.root, state?.manager]);
  }

  function replaceOptions(control, entries, selected) {
    control.replaceChildren(...entries.map(([value, label]) => new Option(label, value)));
    control.value = entries.some(([value]) => value === selected) ? selected : "";
  }

  function folderLabel(path) {
    const displayPath = path.replace(/[\\/]BepInEx$/i, "");
    return basename(displayPath) || displayPath;
  }

  function canSelectInstallation(candidate) {
    return Boolean(candidate?.bepinex || (manager.value === "vortex" &&
      candidate?.manager === "vortex" && /[\\/]BepInEx$/i.test(candidate.path)));
  }

  function markStep(id, current, complete = false) {
    const step = find(id);
    step.classList.toggle("complete", complete);
    if (current) step.setAttribute("aria-current", "step");
    else step.removeAttribute("aria-current");
  }

  function renderDependency(connected, candidate) {
    const inspection = setup && setup.root === state.root && setup.manager === state.manager ? setup : null;
    const missingLoader = (candidate && !candidate.bepinex) || (connected && inspection?.bepinex === false);
    let note = "";
    let link;
    if (window.guestSession?.current()?.role === "guest") {
      // The guest check reports dependencies for the temporary installation.
      note = "";
    } else if (connected && inspection?.problem) {
      note = inspection.problem;
    } else if (missingLoader) {
      note = manager.value === "vortex" ? "Enable BepInEx 5. In Vortex Extensions, install the included Vortex Profiles ZIP and restart Vortex. Select Deploy Mods, then search again."
        : "Install BepInEx 5 in this installation, then search again.";
      link = ["Get BepInEx", "https://thunderstore.io/c/the-planet-crafter/p/BepInEx/BepInExPack/"];
    } else if (connected && inspection?.bepinex && !inspection.modconfmenu) {
      note = "ModConfMenu.dll was not found. Enable or install ModConfMenu, then deploy and recheck setup.";
      link = ["Get ModConfMenu", "https://www.nexusmods.com/planetcrafter/mods/300"];
    } else if (connected && inspection?.available && !inspection.installed_matches) {
      note = "Open Full-Auto setup to prepare the Player Sync bridge.";
    } else if (connected && setup?.edition === "standard" && !state.f7?.f7_path) {
      note = "Install the Player Sync bridge for this profile if you have not already.";
      link = ["Player Sync downloads", "https://github.com/supere989/planetcrafter-player-sync/releases/latest"];
    }
    const key = JSON.stringify([note, link]);
    if (dependencyKey === key) return;
    dependencyKey = key;
    dependency.hidden = !note;
    dependency.textContent = note;
    if (!link) return;
    const action = create("a", "", link[0]);
    action.href = link[1];
    action.target = "_blank";
    action.rel = "noopener noreferrer";
    dependency.append(" ", action);
  }

  function render() {
    if (!state) return;
    if (selectingManager && !saving && selectionScope !== installationScope()) resetSelection();
    manager.disabled = saving;
    if (!selectingManager) manager.value = state.root ? state.manager || "unknown" : "";
    const connected = Boolean(state.root && state.manager !== "unknown" && !selectingManager);
    const candidate = matches.find(item => item.path === installation.value) ||
      (matches.length === 1 ? matches[0] : null);
    const chooseInstallation = selectingManager && (matches.length > 1 || matches.some(canSelectInstallation));
    find("onboarding-installations").hidden = !chooseInstallation;
    scanAgain.hidden = !selectingManager && !state.root;
    scanAgain.disabled = searching || saving || !manager.value || manager.value === "unknown";
    keep.hidden = !selectingManager || !state.root;
    keep.disabled = saving;
    installation.disabled = saving || searching;
    use.disabled = !canSelectInstallation(candidate) || saving || searching;
    setText("onboarding-manager-status", managerMessage ||
      (connected ? `${managerFor(state.manager).name} · ${folderLabel(state.root)}`
        : "Choose the manager you use for Planet Crafter."));
    renderDependency(connected, candidate);
    window.vortexProfiles?.render(connected && state.manager === "vortex" && currentView === "overview");

    const library = window.modpackProfiles?.snapshot();
    const active = connected ? library?.active : null;
    const visibleProfiles = connected ? library?.profiles || [] : [];
    const savedActive = visibleProfiles.find(profile => profile.id === active?.id);
    const entries = visibleProfiles.map(profile => [profile.id, profile.name]);
    if (!savedActive) entries.unshift(["", "Choose saved profile"]);
    const nextScope = JSON.stringify([installationScope(), active?.id]);
    const nextKey = JSON.stringify(entries);
    if (profileKey !== nextKey || profileScope !== nextScope) {
      const keepSelection = profileScope === nextScope && visibleProfiles.some(profile => profile.id === profiles.value);
      replaceOptions(profiles, entries, keepSelection ? profiles.value : active?.id || "");
      profileKey = nextKey;
      profileScope = nextScope;
    }
    const selected = visibleProfiles.find(profile => profile.id === profiles.value) || savedActive;
    if (selected && profiles.value !== selected.id) profiles.value = selected.id;
    const pendingActivation = Boolean(selected && JSON.stringify(selected) !== JSON.stringify(active));
    profiles.disabled = !visibleProfiles.length;
    activate.disabled = !pendingActivation;
    createProfile.disabled = !connected || !library;
    const session = window.guestSession?.current();
    setText("onboarding-profile-status", session?.role === "guest" ? "Using the host’s required mods for this session."
      : pendingActivation
      ? (selected.id === active?.id ? "Review activation to use the saved changes." : "Review activation to switch profiles.")
      : active ? `${active.name} is active.`
      : !connected ? "Choose a game installation first."
      : library ? "Use your installed mods or choose a saved ModPack." : "Loading saved profiles…");

    pairCreate.disabled = pendingActivation || !(window.playerPair && (active || window.playerPair.hasInvite?.()));
    pairJoin.disabled = !connected || !window.playerPair;
    share.disabled = !active || pendingActivation;
    compare.disabled = !connected || !library;
    find("overview-friends").hidden = !state.game_open;
    find("overview-check").hidden = !state.game_open && state.session_compatibility?.status !== "mismatch";
    window.guestSession?.render(connected, Boolean(active) && !pendingActivation);
    launchControls.disabled = !connected || (!session && pendingActivation);
    playMode.disabled = !connected || !active || pendingActivation || Boolean(session);
    markStep("onboarding-manager-step", !connected, connected);
    markStep("onboarding-profile-step", connected && !session && (!active || pendingActivation), Boolean(active && !pendingActivation));
    const canLaunchSession = window.guestSession?.ready();
    markStep("onboarding-sync-step", Boolean(!state.game_open && (session ? !canLaunchSession : active && !pendingActivation)));
    markStep("onboarding-launch-step", Boolean(canLaunchSession && !state.game_open), Boolean(state.game_open));
  }

  function setMatches(next) {
    matches = next;
    const entries = [["", "Choose detected installation"], ...matches.map(candidate => [
      candidate.path, candidate.path + (candidate.bepinex ? "" : " · BepInEx unverified"),
    ])];
    const key = JSON.stringify(entries);
    if (key === installationKey) return;
    installationKey = key;
    const previous = installation.value;
    replaceOptions(installation, entries, matches.length === 1 ? matches[0].path : previous);
  }

  function resetSelection() {
    ++request;
    searching = selectingManager = false;
    managerMessage = "";
    setMatches([]);
  }

  async function saveInstallation(path, selected) {
    if (!state || !path || saving || operating) return;
    saving = true;
    operating = true;
    managerMessage = "Connecting installation…";
    render();
    try {
      await mutate("/api/settings", { root: path, manager: selected, server: state.server, public_key: state.public_key || "" });
      managerMessage = "";
      selectingManager = false;
      setMatches([]);
      setupChecked = false;
    } catch (failure) {
      managerMessage = failure.message || "Could not connect this installation.";
    } finally {
      operating = false;
      saving = false;
      await refresh();
      render();
    }
  }

  async function scan() {
    const selected = manager.value;
    const sequence = ++request;
    const savedRoot = state?.root || "";
    const scope = selectionScope = installationScope();
    selectingManager = Boolean(selected && selected !== "unknown");
    if (!selectingManager) {
      searching = false;
      managerMessage = "";
      setMatches([]);
      render();
      return;
    }
    searching = true;
    managerMessage = "Searching for game installations…";
    setMatches([]);
    render();
    try {
      const found = await readSetup();
      if (request !== sequence || manager.value !== selected || installationScope() !== scope) return;
      const candidates = candidatesForManager(found.candidates, selected);
      setMatches(candidates);
      const only = candidates.length === 1 ? candidates[0] : null;
      if (canSelectInstallation(only) && (!savedRoot || (only.path === savedRoot && state.manager === selected))) {
        if (savedRoot) {
          selectingManager = false;
          managerMessage = "";
          setMatches([]);
        } else {
          await saveInstallation(only.path, selected);
        }
      } else {
        managerMessage = only?.bepinex ? "Review the detected installation before switching."
          : only ? "Game installation found."
          : candidates.length ? "Choose the installation you launch."
          : "No matching installation found. Check your manager or use Advanced settings.";
      }
    } catch (failure) {
      if (request === sequence) managerMessage = failure.message || "Could not search for installations.";
    } finally {
      if (request === sequence) {
        searching = false;
        render();
      }
    }
  }

  manager.addEventListener("change", () => void scan());
  scanAgain.addEventListener("click", () => void scan());
  keep.addEventListener("click", () => {
    resetSelection();
    render();
  });
  installation.addEventListener("change", render);
  use.addEventListener("click", () => {
    const selected = matches.find(candidate => candidate.path === installation.value);
    if (canSelectInstallation(selected)) void saveInstallation(selected.path, manager.value);
  });
  profiles.addEventListener("change", render);
  activate.addEventListener("click", () => void window.modpackProfiles?.activate(profiles.value));
  createProfile.addEventListener("click", () => void window.modpackProfiles?.createFromInstalled());
  pairCreate.addEventListener("click", () => void window.playerPair?.create());
  pairJoin.addEventListener("click", () => void window.playerPair?.join());
  share.addEventListener("click", () => void window.modpackProfiles?.share());
  compare.addEventListener("click", () => void window.modpackProfiles?.importCode("", { guided: true }));
  document.addEventListener("profiles-updated", render);
  document.addEventListener("pairing-updated", render);
  window.sessionOnboarding = { render };
  render();
})();
