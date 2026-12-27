"use strict";

(() => {
  const endpoint = "/api/modpack-profiles";
  const dialog = find("pack-dialog");
  const body = find("pack-dialog-body");
  const roles = [
    ["required", "Required"],
    ["optional", "Optional"],
    ["host-only", "Host-only"],
    ["excluded", "Excluded"],
  ];
  const roleLabels = Object.fromEntries(roles);
  const categories = [
    ["storage", "Inventory & storage", /inventory|storage|quickstore|quickstash|craftfromcontainers|vault/],
    ["build", "Building", /build|placement|corridor|staircase|launchclearance/],
    ["resources", "Resources & automation", /automine|extractor|meteor|machineoutput|recycle/],
    ["travel", "Travel & equipment", /rover|teleport|equipment|armlength/],
    ["tools", "Interface & tools", /hud|beacon|finder|scan|modconfmenu|playersync|versioncheck/],
  ];
  const categoryFor = id => categories.find(([, , pattern]) => pattern.test(id))?.[0] || "other";
  const itemLimit = 256;
  const architectSource = "https://www.nexusmods.com/planetcrafter/mods/197";
  const hasBuild = item => /^[a-f0-9]{64}$/.test(item.sha256 || "");
  const itemTitle = item => item.label || item.id;
  const itemVersion = item => item.source_ref && !hasBuild(item)
    ? "Choose a ZIP or match an installed DLL" : item.version || "Version unknown";
  const sourceProject = ref => ref?.replace(/^(https:\/\/github\.com\/[^/]+\/[^/]+)\/releases(?:\/tag\/[^/]+)?$/, "$1").toLowerCase();
  let library;
  let loadedScope;
  let loadSequence = 0;
  let loading = false;
  let pendingLoad;
  let busy = false;
  let dialogScope;
  let revision;
  let focusBeforeDialog;

  function scope() {
    return JSON.stringify([state?.root || "", state?.manager || "unknown"]);
  }

  function setMessage(node, message) {
    node.textContent = message || "";
    node.hidden = !message;
  }

  function show(title) {
    setText("pack-title", title);
    const view = create("section", "pack-fields");
    body.replaceChildren(view);
    dialog.scrollTop = 0;
    return view;
  }

  function open(title) {
    if (!library || loading || dialog.open || editor.open || setupDialog.open) return null;
    dialogScope = scope();
    revision = library.revision;
    focusBeforeDialog = document.activeElement;
    const view = show(title);
    dialog.showModal();
    return view;
  }

  function field(container, label, control) {
    const node = create("label", "", label);
    control.id = `pack-${control.name}`;
    node.htmlFor = control.id;
    container.append(node, control);
  }

  function warningList(warnings = []) {
    const list = create("ul", "notice pack-warnings");
    list.hidden = warnings.length === 0;
    for (const warning of warnings) list.append(create("li", "", warning));
    return list;
  }

  function errorBox() {
    const error = create("p", "field-error");
    error.hidden = true;
    error.setAttribute("role", "alert");
    return error;
  }

  function handle(error, action) {
    return async (event) => {
      event?.preventDefault();
      setMessage(error, "");
      try {
        await action();
      } catch (failure) {
        setMessage(error, failure.message || "Player Sync could not finish this request.");
      }
    };
  }

  async function request(action, fields = {}) {
    if (scope() !== dialogScope) throw new Error("The selected installation changed. Reopen this dialog to continue.");
    if (busy) throw new Error("A ModPack request is already running.");
    busy = true;
    const controls = [...dialog.querySelectorAll("button:not(:disabled), input:not(:disabled), select:not(:disabled), textarea:not(:disabled)")];
    controls.forEach((control) => { control.disabled = true; });
    try {
      const response = await mutate(endpoint, { action, revision, root: state?.root || "", ...fields });
      if (scope() !== dialogScope || !dialog.open) {
        throw new Error("The selected installation changed. Reopen this dialog to continue.");
      }
      revision = response.revision || revision;
      return response;
    } finally {
      controls.forEach((control) => { control.disabled = false; });
      busy = false;
    }
  }

  function profilesUpdated() {
    renderPage();
    window.syncLauncher?.update(library);
    document.dispatchEvent(new Event("profiles-updated"));
  }

  function onChange(response, message, { keepOpen = false } = {}) {
    if (scope() === dialogScope && response.profiles) {
      library = response;
      profilesUpdated();
    }
    if (!keepOpen) dialog.close();
    if (message) showNotice(message);
  }

  function renderPage() {
    const profiles = library?.profiles || [];
    const active = library?.active;
    const previous = library?.previous;
    find("pack-new").disabled = !library || loading;
    find("pack-import").disabled = !library || loading;
    find("pack-refresh").disabled = loading;
    const restore = find("pack-restore");
    restore.hidden = !previous || !state?.root;
    restore.disabled = loading;
    const installation = find("pack-installation");
    if (state?.root) {
      installation.textContent = managerFor(state.manager).name;
      installation.title = state.root;
    } else {
      const link = create("a", "", "Select an installation in Settings →");
      link.href = "#settings";
      installation.replaceChildren(link);
      installation.removeAttribute("title");
    }
    setText("pack-active", active ? `Active profile · ${active.name}` : "No active profile recorded.");
    setText("pack-count", loading ? "Loading profiles…" : `${profiles.length} saved`);
    const rows = profiles.map((profile) => {
      const details = create("div");
      details.append(create("h3", "", profile.name));
      if (profile.description) details.append(create("p", "row-meta pack-description", profile.description));
      details.append(create("p", "row-meta", `${(profile.items || []).length} mods`));
      const manage = button("Manage", () => manageProfile(profile));
      manage.setAttribute("aria-label", `Manage ${profile.name}`);
      return row(details, manage);
    });
    const message = library ? ["No saved ModPack profiles", "Create a profile or import a code or file."] :
      [loading ? "Loading profiles" : "Profiles unavailable", loading ? "Checking the local library." : "Try Refresh to reload the local library."];
    find("pack-library").replaceChildren(...(rows.length ? rows : [empty(...message)]));
  }

  function load() {
    const requested = scope();
    if (loading && loadedScope === requested) return pendingLoad;
    const sequence = ++loadSequence;
    loadedScope = requested;
    library = null;
    loading = true;
    setMessage(find("pack-page-error"), "");
    profilesUpdated();
    pendingLoad = (async () => {
      try {
        const response = await fetch(endpoint, { cache: "no-store", signal: AbortSignal.timeout(8000) });
        if (!response.ok) throw new Error("Could not load ModPack profiles. Try Refresh.");
        const snapshot = await response.json();
        if (!snapshot.ok || typeof snapshot.revision !== "string") throw new Error("The local profile library returned an incomplete response.");
        if (sequence === loadSequence) library = snapshot;
      } catch (failure) {
        if (sequence === loadSequence) setMessage(find("pack-page-error"), failure.message);
      } finally {
        if (sequence === loadSequence) {
          loading = false;
          profilesUpdated();
        }
      }
    })();
    return pendingLoad;
  }

  function render() {
    if (state && loadedScope !== scope()) void load();
  }

  function manageProfile(profile) {
    const view = dialog.open ? show(profile.name) : open(profile.name);
    if (!view) return;
    const tools = create("div", "toolbar");
    const edit = button("Edit profile", () => editProfile(profile), "primary");
    const clone = button("Clone", () => editProfile({
      name: [...`${profile.name} copy`].slice(0, 80).join(""),
      description: profile.description,
      items: profile.items,
    }));
    const compare = button("Compare or check mods", () => plan(profile, "compare"));
    const activate = button("Plan activation", () => plan(profile, "activate"));
    activate.disabled = !state?.root;
    tools.append(edit, clone, compare, activate, button("Export code or file", () => exportProfile(profile)),
      button("Delete profile", () => deleteProfile(profile), "danger"));
    if (window.packZips && profile.items?.some(item => item.source_ref)) {
      tools.append(button("Manage local ZIPs", () => openLocalZip(profile)));
    }
    if (profile.description) view.append(create("p", "dialog-text pack-description", profile.description));
    view.append(tools, itemSummary(profile.items || []));
  }

  function openLocalZip(profile, sourceRef = "", back = () => manageProfile(profile)) {
    window.packZips.open(profile, { show, request, onChange, back, sourceRef });
  }

  function plan(profile, kind, guided = false, mode = "host") {
    const linkedProfile = (library?.profiles || []).find(item => item.id === profile?.id);
    window.profilePlanUI.open({
      profile, kind, library, show, request, onChange, guided, mode,
      canOpenZip: sourceRef => Boolean(window.packZips && state?.root &&
        linkedProfile?.items.some(item => item.source_ref === sourceRef)),
      openZip: sourceRef => openLocalZip(linkedProfile, sourceRef, () => plan(profile, kind, guided, mode)),
    });
  }

  function activate(id) {
    const profile = library?.profiles.find((entry) => entry.id === id);
    if (!state?.root || !profile || !open("Review profile activation")) return false;
    plan(profile, "activate", true);
    return true;
  }

  function share(id) {
    const profile = id ? library?.profiles.find((entry) => entry.id === id) : library?.active;
    if (!profile || !open("Share ModPack")) return false;
    exportProfile(profile, true, id ? { id } : { items: profile.items || [] });
    return true;
  }

  function compareActive(mode) {
    const profile = library?.active;
    if (!state?.root || !profile || !open("Review active profile")) return false;
    plan(profile, "review", true, mode);
    return true;
  }

  function itemSummary(items) {
    const list = create("ul", "pack-summary");
    for (const item of items) {
      const li = create("li");
      const title = create("strong", "", itemTitle(item));
      li.append(title, create("span", "hint", itemVersion(item)),
        create("span", "badge", roleLabels[item.role] || item.role));
      const source = communitySourceLink(item.source_ref, "Mod page");
      if (source) li.append(source);
      list.append(li);
    }
    return items.length ? list : create("p", "dialog-text", "This profile has no mods.");
  }

  function editProfile(profile = {}, inventory = [], warnings = [], guided = false) {
    const view = show(profile.id ? "Edit ModPack profile" : "New ModPack profile");
    const form = create("form", "pack-fields");
    const name = input("name", profile.name || "");
    name.required = true;
    name.maxLength = 80;
    const description = textarea("description", profile.description || "", 2, 512);
    field(form, "Private profile name", name);
    field(form, "Private description", description);
    const inventoryHost = create("section", "pack-fields pack-inventory");
    const inventoryTitle = create("h3", "", "Mods in this profile");
    const filters = create("div", "toolbar");
    const search = input("inventory-search", "", "search");
    search.placeholder = "Search mods, versions or links";
    search.setAttribute("aria-label", "Search mods");
    const category = options("inventory-category", [
      ["", "All categories"], ["selected", "Selected"], ["linked", "Added by link"], ["known", "Known version"],
      ["unknown", "Unknown version"], ...roles,
      ...categories.map(([key, label]) => [key, label]), ["other", "Other"],
    ], "");
    category.setAttribute("aria-label", "Filter by category");
    filters.append(search, category);
    const available = new Map((profile.items || []).map((item) => [item.id, item]));
    const selected = new Map((profile.items || []).map((item) => [item.id, item]));
    for (const item of inventory) available.set(item.id, item);
    const matchPanel = create("section", "pack-fields pack-source");
    matchPanel.hidden = true;
    const rows = create("div", "pack-inventory-list");
    const count = create("p", "row-meta");
    count.setAttribute("role", "status");
    const error = errorBox();
    let inventoryWarnings = warnings;
    let warningsNode = warningList(inventoryWarnings);

    function filtered() {
      const query = search.value.trim().toLowerCase();
      return [...available.values()].filter((item) => {
        const chosen = selected.get(item.id);
        const shown = chosen || item;
        if (query && !`${shown.id} ${shown.label || ""} ${shown.version || ""} ${shown.source_ref || ""}`.toLowerCase().includes(query)) return false;
        switch (category.value) {
          case "": return true;
          case "selected": return Boolean(chosen);
          case "linked": return Boolean(shown.source_ref);
          case "known": return Boolean(shown.version);
          case "unknown": return !shown.version;
          default: return roleLabels[category.value] ? chosen?.role === category.value : categoryFor(item.id) === category.value;
        }
      }).sort((left, right) => itemTitle(selected.get(left.id) || left).localeCompare(itemTitle(selected.get(right.id) || right)));
    }

    function forgetSourceItem(item) {
      selected.delete(item.id);
      if (available.get(item.id)?.source_ref) available.delete(item.id);
    }

    function closeMatchPanel() {
      matchPanel.hidden = true;
      matchPanel.replaceChildren();
    }

    function selectItem(item) {
      selected.set(item.id, item);
      if (!hasBuild(item) || !available.has(item.id)) available.set(item.id, item);
      search.value = "";
      category.value = "";
      closeMatchPanel();
      paint();
      (rows.querySelector(`[data-pack-toggle="${CSS.escape(item.id)}"]`) || search).focus();
    }

    async function snapshotInstalled() {
      const response = await request("inventory");
      for (const item of response.items || []) available.set(item.id, item);
      inventoryWarnings = response.warnings || [];
      const replacement = warningList(inventoryWarnings);
      warningsNode.replaceWith(replacement);
      warningsNode = replacement;
      return response.items || [];
    }

    async function chooseBuild(item) {
      closeMatchPanel();
      const fresh = await snapshotInstalled();
      paint();
      const builds = new Map(fresh.filter(hasBuild).map(installed => [installed.id, installed]));
      const pick = options("source-dll", [["", "Choose an installed DLL"], ...[...builds.values()].map(installed =>
        [installed.id, `${installed.id}.dll · ${installed.version || installed.sha256.slice(0, 12)}`])], "");
      const details = create("p", "hint");
      const matchError = errorBox();
      const choose = button("Use this DLL", handle(matchError, async () => {
        if (scope() !== dialogScope) throw new Error("The installation changed. Reopen this dialog and scan again.");
        const installed = builds.get(pick.value);
        const source = selected.get(item.id);
        if (!installed || !source?.source_ref) throw new Error("Select an installed DLL and a source to match.");
        const existing = selected.get(installed.id);
        if (existing?.source_ref && existing.source_ref !== source.source_ref) {
          throw new Error("This DLL already has a different source in the profile.");
        }
        forgetSourceItem(source);
        selectItem({ ...installed, role: source.role, source_ref: source.source_ref, label: source.label });
      }), "primary");
      const updateChoice = () => {
        const existing = selected.get(pick.value);
        const combine = existing && existing.id !== item.id;
        const conflict = existing?.source_ref && existing.source_ref !== item.source_ref;
        choose.disabled = !builds.has(pick.value) || !selected.get(item.id) || Boolean(conflict);
        choose.textContent = combine && !conflict ? "Match and combine entries" : "Use this DLL";
        setMessage(details, conflict ? "This DLL already has a different source in the profile."
          : combine ? "Combining will keep the linked mod’s role and the scanned DLL’s checksum." : "");
      };
      matchPanel.append(create("h3", "", `Match ${itemTitle(item)} to an installed DLL`));
      if (builds.size) {
        field(matchPanel, "Installed DLL", pick);
        matchPanel.append(details);
      } else {
        matchPanel.append(create("p", "hint", "No readable DLLs were found. Deploy the mod and scan again."));
      }
      const controls = create("div", "toolbar");
      controls.append(button("Cancel matching", () => {
        closeMatchPanel();
        search.focus();
      }));
      if (builds.size) controls.append(choose);
      matchPanel.append(controls, matchError);
      pick.addEventListener("change", updateChoice);
      updateChoice();
      matchPanel.hidden = false;
      (builds.size ? pick : controls.firstElementChild).focus();
    }

    async function sourceItem(sourceRef, label) {
      const response = await request("source", { source_ref: sourceRef, label });
      const item = response.items?.[0];
      if (!item?.source_ref || !item.id.startsWith("@")) throw new Error("Player Sync could not read the mod source.");
      return item;
    }

    function draftProfile() {
      const draft = {
        id: profile.id, name: name.value.trim(), description: description.value.trim(),
        items: [...selected.values()],
      };
      if (!draft.name) throw new Error("Enter a profile name.");
      if (/\p{Cc}/u.test(draft.name) || /\p{Cc}/u.test(draft.description.replaceAll("\n", "").replaceAll("\t", ""))) {
        throw new Error("Remove control characters from the name or description.");
      }
      if (draft.items.some(item => !Object.hasOwn(roleLabels, item.role) ||
          (!hasBuild(item) && !(item.source_ref && item.id.startsWith("@") && !item.sha256)))) {
        throw new Error("Review the role and build information for each selected mod.");
      }
      return draft;
    }

    async function saveAndOpenZip(sourceRef) {
      const existingIDs = new Set((library?.profiles || []).map(item => item.id));
      const response = await request("save", draftProfile());
      const saved = (response.profiles || []).filter(item =>
        item.items.some(mod => mod.source_ref === sourceRef) &&
        (profile.id ? item.id === profile.id : !existingIDs.has(item.id)));
      onChange(response, "ModPack profile saved.", { keepOpen: true });
      if (saved.length !== 1) throw new Error("Open the saved profile to finish installing the mod.");
      openLocalZip(saved[0], sourceRef);
    }

    function addByLinkPanel() {
      const panel = create("details", "pack-source");
      panel.append(create("summary", "", "Add mod by link"));
      const fields = create("div", "pack-fields");
      const sourceLabel = input("source-label");
      sourceLabel.maxLength = 80;
      const source = input("source-url");
      source.inputMode = "url";
      source.spellcheck = false;
      source.maxLength = 512;
      source.placeholder = "https://www.nexusmods.com/planetcrafter/mods/197";
      field(fields, "Mod name", sourceLabel);
      field(fields, "Nexus Mods, Thunderstore or GitHub page", source);
      const controls = create("div", "toolbar");
      const sourceError = errorBox();
      async function addLink(allowExisting) {
        const url = source.value.trim();
        if (!url) throw new Error("Enter a mod page URL.");
        const linked = await sourceItem(url, sourceLabel.value.trim());
        const existing = [...selected.values()].find(item =>
          item.id === linked.id || sourceProject(item.source_ref) === sourceProject(linked.source_ref));
        if (existing && !allowExisting) {
          throw new Error("This source is already in the profile.");
        }
        if (existing) return existing;
        if (selected.size >= itemLimit) throw new Error(`A profile can contain up to ${itemLimit} mods.`);
        selectItem(linked);
        return linked;
      }
      const add = button("Add to profile", handle(sourceError, async () => {
        await addLink(false);
        source.value = "";
        sourceLabel.value = "";
        panel.open = false;
      }));
      const install = button("Save and install from ZIP", handle(sourceError, async () => {
        draftProfile();
        const linked = await addLink(true);
        await saveAndOpenZip(linked.source_ref);
      }), "primary");
      install.disabled = !state?.root || !state?.manager || state.manager === "unknown" || !window.packZips;
      const addOnEnter = (event) => {
        if (event.key === "Enter" && !event.isComposing) {
          event.preventDefault();
          add.click();
        }
      };
      sourceLabel.addEventListener("keydown", addOnEnter);
      source.addEventListener("keydown", addOnEnter);
      controls.append(install, add, button("Use ARCHITECT link", () => {
        source.value = architectSource;
        sourceLabel.value = "ARCHITECT";
        add.focus();
      }));
      fields.append(controls, sourceError);
      panel.append(fields);
      return panel;
    }

    function paint() {
      const visible = filtered();
      const children = visible.map((item) => {
        const chosen = selected.get(item.id);
        const line = create("div", "pack-inventory-row");
        const shown = chosen || item;
        const toggle = checkbox("inventory-dll", itemTitle(shown));
        const box = toggle.querySelector("input");
        box.checked = Boolean(chosen);
        const version = create("p", "row-meta", itemVersion(shown));
        const role = options("inventory-role", roles, shown.role || "required");
        role.setAttribute("aria-label", `Role for ${itemTitle(shown)}`);
        role.disabled = !chosen;
        box.addEventListener("change", () => {
          if (box.checked && selected.size >= itemLimit) {
            box.checked = false;
            setMessage(error, `A profile can contain up to ${itemLimit} mods.`);
            return;
          }
          if (box.checked) selected.set(item.id, { ...item, role: role.value });
          else selected.delete(item.id);
          setMessage(error, "");
          const id = item.id;
          paint();
          (rows.querySelector(`[data-pack-toggle="${CSS.escape(id)}"]`) || search).focus();
        });
        box.dataset.packToggle = item.id;
        role.addEventListener("change", () => {
          selected.set(item.id, { ...chosen, role: role.value });
          if (roleLabels[category.value]) {
            paint();
            search.focus();
          }
        });
        const label = create("div");
        label.append(toggle, version);
        line.append(label, role);
        if (chosen?.source_ref) {
          const tools = create("div", "toolbar pack-source-actions");
          const link = communitySourceLink(chosen.source_ref, "Mod page");
          if (link) tools.append(link);
          const match = button("Match installed DLL", handle(error, () => chooseBuild(chosen)));
          match.disabled = !state?.root;
          const install = button("Save and install from ZIP", handle(error, () => saveAndOpenZip(chosen.source_ref)));
          install.disabled = !state?.root || !state?.manager || state.manager === "unknown" || !window.packZips;
          tools.append(install);
          tools.append(match);
          if (hasBuild(chosen)) {
            tools.append(button("Keep link only", handle(error, async () => {
              const linked = await sourceItem(chosen.source_ref, chosen.label);
              forgetSourceItem(chosen);
              selectItem({ ...linked, role: chosen.role });
            })));
          }
          tools.append(button("Remove from pack", () => {
            forgetSourceItem(chosen);
            closeMatchPanel();
            setMessage(error, "");
            paint();
            search.focus();
          }));
          line.append(tools);
        } else if (chosen && chosen.sha256 !== item.sha256) {
          line.append(button("Use installed build", () => {
            selected.set(item.id, { ...item, role: chosen.role });
            paint();
            (rows.querySelector(`[data-pack-toggle="${CSS.escape(item.id)}"]`) || search).focus();
          }));
        }
        return line;
      });
      rows.replaceChildren(...(children.length ? children : [create("p", "dialog-text",
        available.size ? "No mods match these filters." : "Load installed DLLs or add a mod by link.")]));
      count.textContent = `${selected.size} selected · ${visible.length} shown`;
    }

    const selections = create("div", "toolbar");
    const readInventory = button("Load installed DLLs", handle(error, async () => {
      await snapshotInstalled();
      paint();
    }));
    readInventory.disabled = !state?.root;
    selections.append(readInventory, button("Select all shown", () => {
      const visible = filtered();
      if (visible.filter((item) => !selected.has(item.id)).length + selected.size > itemLimit) {
        setMessage(error, `A profile can contain up to ${itemLimit} mods. Narrow the filters and try again.`);
        return;
      }
      for (const item of visible) {
        if (!selected.has(item.id)) selected.set(item.id, { ...item, role: item.role || "required" });
      }
      setMessage(error, "");
      paint();
    }), button("Clear selection", () => {
      selected.clear();
      setMessage(error, "");
      paint();
    }));
    inventoryHost.append(inventoryTitle, create("p", "hint", "Required and optional apply to guests. Host-only marks mods intended for the host. Excluded marks mods to leave disabled."),
      selections, addByLinkPanel(), matchPanel, filters, count, warningsNode, rows);
    search.addEventListener("input", paint);
    category.addEventListener("change", paint);
    paint();
    const actions = create("div", "actions");
    const review = button("Review profile", null, "primary");
    review.type = "submit";
    actions.append(review);
    form.append(inventoryHost, error, actions);
    form.addEventListener("submit", handle(error, async () => {
      const draft = draftProfile();
      const notes = new Set(inventoryWarnings);
      if (state.root && draft.items.length) {
        const { plan } = await request("compare", { items: draft.items, mode: "host" });
        if (!plan.ready) notes.add("The deployed files differ from this target. Compare the profile after saving to review changes.");
        for (const note of plan.warnings || []) notes.add(note);
      } else if (draft.items.length) {
        notes.add("Select a game installation to check dependencies, feature overlaps and shortcuts.");
      }
      const installed = [...available.values()];
      if (guided) guidedProfile(draft, [...notes], installed);
      else reviewProfile(draft, installed, [...notes]);
    }));
    view.append(form);
  }

  function reviewProfile(draft, inventory, warnings) {
    const view = show("Review profile before saving");
    const error = errorBox();
    const actions = create("div", "actions");
    actions.append(button("Back to edit", () => editProfile(draft, inventory)),
      button("Save profile", handle(error, async () => {
        const response = await request("save", draft);
        onChange(response, "ModPack profile saved.");
      }), "primary"));
    view.append(create("h3", "", draft.name));
    if (draft.description) view.append(create("p", "dialog-text pack-description", draft.description));
    view.append(create("p", "hint", "Your profile name and description stay in this app. Share codes include mods, roles and any mod links you added."),
      itemSummary(draft.items), warningList(warnings), error, actions);
  }

  function guidedProfile(profile, warnings, inventory = []) {
    const view = show("Name and review your profile");
    const form = create("form", "pack-fields");
    const name = input("name", profile.name || "");
    name.required = true;
    name.maxLength = 80;
    field(form, "Private profile name", name);
    const mods = create("details");
    mods.append(create("summary", "", `Review ${profile.items.length} mods and their roles`), itemSummary(profile.items));
    const error = errorBox();
    const edit = button("Edit mods and roles", () =>
      editProfile({ ...profile, name: name.value.trim() }, inventory, warnings, true));
    const save = button("Save and review activation", null, "primary");
    save.type = "submit";
    const actions = create("div", "toolbar");
    actions.append(edit, save);
    form.append(mods, warningList(warnings), error, actions);
    form.addEventListener("submit", handle(error, async () => {
      const privateName = name.value.trim();
      if (!privateName) throw new Error("Enter a profile name.");
      if (/\p{Cc}/u.test(privateName)) throw new Error("Remove control characters from the profile name.");
      const savedIDs = new Set((library.profiles || []).map((entry) => entry.id));
      const response = await request("save", { name: privateName, description: profile.description, items: profile.items });
      const saved = response.profiles?.filter((entry) => !savedIDs.has(entry.id)) || [];
      onChange(response, "ModPack profile saved.", { keepOpen: true });
      if (saved.length !== 1) {
        onChange(response, "Select the saved profile to review its activation.");
        return;
      }
      plan(saved[0], "activate", true);
    }));
    view.append(form);
    name.focus();
  }

  async function createFromInstalled({ verifyVortexProfile } = {}) {
    if (!state?.root) return false;
    if (!library || loadedScope !== scope()) await load();
    const view = open("Create profile from installed mods");
    if (!view) return false;
    const status = create("p", "hint");
    status.setAttribute("role", "status");
    const error = errorBox();
    const scan = handle(error, async () => {
      status.textContent = "Reading deployed mods…";
      try {
        const name = verifyVortexProfile ? await verifyVortexProfile() : undefined;
        if (!view.isConnected || !dialog.open) return;
        const response = await request("inventory");
        const items = response.items || [];
        if (verifyVortexProfile) {
          if ((response.warnings || []).length > 0) {
            throw new Error("Some deployed mods could not be verified. Review the Vortex deployment before creating a profile. " +
              response.warnings.join(" "));
          }
          if (!items.length) throw new Error("No deployed mods were found. Deploy Mods in Vortex and try again.");
          if (await verifyVortexProfile() !== name) throw new Error("The Vortex profile name changed. Scan again to use the new name.");
          if (!view.isConnected || !dialog.open || scope() !== dialogScope) return;
        }
        guidedProfile({ name, items }, response.warnings || [], items);
      } finally {
        status.textContent = "";
      }
    });
    const retry = button("Scan installed mods", scan);
    view.append(status, error, retry);
    await scan();
    return true;
  }

  async function importCode(prefill = "", { guided = false } = {}) {
    if (!guided && currentView !== "profiles") window.location.hash = "#profiles";
    if (!library || loadedScope !== scope()) await load();
    const view = open(guided ? "Review a friend's ModPack" : "Import code or ModPack file");
    if (!view) return false;
    const error = errorBox();
    async function previewCode(value) {
      if (!value) throw new Error("Paste a code or choose a ModPack file.");
      const response = await request("import", { code: value });
      const imported = { items: response.items || [] };
      const warnings = response.warnings || [];
      if (guided) guidedProfile(imported, warnings);
      else editProfile(imported, [], warnings);
    }
    if (guided && prefill) {
      const status = create("p", "hint");
      status.setAttribute("role", "status");
      const review = handle(error, async () => {
        status.textContent = "Reading your friend's ModPack…";
        try {
          await previewCode(prefill.trim());
        } finally {
          status.textContent = "";
        }
      });
      view.append(status, error, button("Retry ModPack review", review));
      await review();
      return true;
    }
    const form = create("form", "pack-fields");
    const preview = create("div");
    form.append(create("p", "dialog-text", "Review the mods and source links, then give the imported profile a private name."));
    const code = appendModpackInput(form, preview, field);
    code.value = prefill;
    const submit = button("Preview import", null, "primary");
    submit.type = "submit";
    form.append(error, submit);
    form.addEventListener("submit", handle(error, () => previewCode(code.value.trim())));
    view.append(form, preview);
    return true;
  }

  function exportProfile(profile, guided = false, selection = { id: profile.id }) {
    const view = show(`${guided ? "Share" : "Export"} ${profile.name}`);
    const error = errorBox();
    const output = create("div", "pack-fields");
    const actions = create("div", "toolbar");
    actions.append(button("Generate code", handle(error, async () => {
      const response = await request("export", selection);
      if (!response.code) throw new Error("No share code was returned.");
      const code = textarea("exported-code", response.code, 4, modpackCodeLimit);
      code.readOnly = true;
      code.className = "monospace modpack-code";
      output.replaceChildren();
      field(output, "Code to share", code);
      const copy = button("Copy code", async () => {
        code.select();
        try {
          await navigator.clipboard.writeText(code.value);
          copy.textContent = "Copied";
        } catch {
          copy.textContent = "Code selected";
        }
      });
      output.append(copy);
    }), "primary"), button("Save ModPack file", handle(error, async () => {
      const response = await request("file", selection);
      if (!response.path) throw new Error("No saved file path was returned.");
      const file = exportPathField("pack-exported-file", response.path, "Saved ModPack file");
      output.replaceChildren(file.label, file.field);
    })));
    if (guided) view.append(create("p", "dialog-text", "Send the code or file through your usual private chat. Your friend can open it under Sync with Friend."));
    view.append(create("p", "dialog-text", "Exports include mod links, DLL details and roles. The profile name and description stay here."),
      actions, error, output);
  }

  function deleteProfile(profile) {
    const view = show(`Delete ${profile.name}?`);
    const error = errorBox();
    const actions = create("div", "actions");
    actions.append(button("Cancel", () => dialog.close()), button("Delete profile", handle(error, async () => {
      const response = await request("delete", { id: profile.id });
      onChange(response, "ModPack profile deleted.");
    }), "danger"));
    view.append(create("p", "dialog-text", "This removes the saved profile from your library. Your installed DLLs and activation snapshots stay in place."), error, actions);
  }

  find("pack-refresh").addEventListener("click", load);
  find("pack-close").addEventListener("click", () => dialog.close());
  find("pack-new").addEventListener("click", () => {
    if (open("New ModPack profile")) editProfile();
  });
  find("pack-import").addEventListener("click", () => { void importCode(); });
  find("pack-restore").addEventListener("click", () => {
    if (library?.previous && open("Restore previous profile")) plan(library.previous, "restore");
  });
  dialog.addEventListener("cancel", (event) => {
    if (busy) event.preventDefault();
  });
  dialog.addEventListener("close", () => {
    body.replaceChildren();
    if (focusBeforeDialog?.isConnected) focusBeforeDialog.focus();
  });
  window.modpackProfiles = { render, load, createFromInstalled, activate, share, compareActive, importCode, snapshot: () => library };
  if (currentView === "profiles") render();
})();
