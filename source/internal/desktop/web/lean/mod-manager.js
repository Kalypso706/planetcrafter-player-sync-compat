"use strict";

(() => {
  const endpoint = "/api/mod-manager";
  const dialog = find("mod-manager");
  const opener = find("mod-manager-toggle");
  const title = find("mod-manager-title");
  const sectionTitle = find("mm-section-title");
  const editor = dialog.querySelector(".mm-editor");
  const search = find("mod-manager-search");
  const list = find("mod-manager-items");
  const pages = find("mod-manager-pages");
  const earlier = find("mod-manager-previous");
  const later = find("mod-manager-more");
  const tabs = Array.from(dialog.querySelectorAll("[data-mm-tab]"));
  const zip = find("mod-manager-zip");
  const choose = find("mod-manager-choose-zip");
  const reviewPanel = find("mod-manager-review");
  const reviewConfirm = find("mm-review-confirm");
  const reviewCancel = find("mm-review-cancel");
  const reviewOnly = find("mm-review-only");
  const prepare = find("mod-manager-prepare");
  const play = find("mod-manager-play");
  const refreshButton = find("mod-manager-refresh");
  const panes = {
    packages: { title: "Packages", filter: "Filter packages" },
    settings: { title: "Configuration", filter: "Filter configuration", category: "setting" },
    bindings: { title: "Key bindings", filter: "Filter key bindings", category: "binding" },
    guards: { title: "Conflict guards", filter: "Filter conflict guards", category: "guard" },
    repairs: { title: "Repair preview" },
  };
  const actionProgress = {
    prepare: "Preparing editable profile…",
    review: "Inspecting ZIP contents…",
    install: "Installing reviewed package…",
    remove: "Removing package from this profile…",
    enable: "Enabling package…",
    disable: "Disabling package…",
    set: "Saving setting…",
    play: "Verifying profile and starting Steam…",
  };
  let pane = "packages";
  let view = null;
  let review = null;
  let pending = "";
  let error = "";
  let readAgain = false;
  let currentPage = 0;
  let filterFrame = 0;
  const pageSize = 20;
  const searchIndex = new WeakMap();

  const packRows = () => view?.packages || [];
  const settingRows = () => view?.settings || [];
  const needsReview = row => ["review", "conflict"].includes(row.status);
  const locked = () => Boolean(view?.busy || state?.game_open);
  const ready = () => Boolean(state?.csrf && view?.revision && !pending && !locked());
  const editable = () => ready() && Boolean(view?.prepared && !review);
  const editableDuringReview = () => ready() && Boolean(view?.prepared);

  function match(row, query) {
    if (!query) return true;
    let indexed = searchIndex.get(row);
    if (!indexed) {
      const values = pane === "packages"
        ? [row.name, row.version, ...(row.files || [])]
        : [row.mod, row.section, row.key, row.value, row.description, row.reason];
      indexed = values.filter(Boolean).map(value => String(value).toLowerCase());
      searchIndex.set(row, indexed);
    }
    return indexed.some(value => value.includes(query));
  }

  function badge(label, tone) {
    const node = create("span", "mm-state", label);
    if (tone) node.dataset.tone = tone;
    return node;
  }

  function scopeNote() {
    if (pending) return pending;
    if (locked()) return "Use F7 in Planet Crafter. Close the game and finish active sessions to edit here.";
    return view?.message || (view?.prepared
      ? "F7 uses this profile's settings. Refresh after playing to see in-game changes."
      : view?.revision ? "Prepare a copy to change mods and settings." : "Select a game installation to get started.");
  }

  function showFeedback() {
    setText("mod-manager-status", scopeNote());
    setText("mod-manager-error", error);
    find("mod-manager-error").hidden = !error;
    editor.setAttribute("aria-busy", String(Boolean(pending)));
  }

  function setPane(next) {
    if (pane !== next) {
      search.value = "";
      currentPage = 0;
    }
    pane = next;
    editor.scrollTop = 0;
    render();
  }

  function requestRemoval(row) {
    if (!editable()) return;
    review = { action: "remove", row, revision: view.revision };
    error = "";
    render();
    reviewCancel.focus();
  }

  function packageRow(row) {
    const item = create("article", "mm-row");
    item.dataset.packageId = row.id;
    const detail = create("div");
    const heading = create("div", "mm-row-heading");
    heading.append(create("strong", "", row.name));
    if (row.version) heading.append(create("span", "mm-version", row.version));
    heading.append(badge(row.enabled ? "Enabled" : "Disabled", row.enabled ? "ready" : ""));
    if (row.protected) heading.append(badge("Required", ""));
    detail.append(heading);
    if (row.files?.length) detail.append(create("p", "mm-subtitle", row.files.join(", ")));
    if (row.reason) detail.append(create("p", "mm-subtitle", row.reason));
    item.append(detail);
    if (view.prepared && !row.protected) {
      const actions = create("div", "mm-actions");
      const toggleAction = row.enabled ? "disable" : "enable";
      const toggle = button(row.enabled ? "Disable" : "Enable", () => void change(toggleAction, { id: row.id }));
      const remove = button("Remove", () => requestRemoval(row), "mm-quiet mm-danger");
      toggle.disabled = remove.disabled = !editable();
      actions.append(toggle, remove);
      item.append(actions);
    }
    return item;
  }

  function valueInput(row) {
    const dropdown = row.kind === "bool" || row.kind === "choice";
    const input = create(dropdown ? "select" : "input");
    input.setAttribute("aria-label", row.key);
    if (dropdown) {
      const values = row.kind === "bool" ? ["true", "false"] : row.options || [];
      const option = value => new Option(
        row.kind === "bool" && value === "true" ? "On" : row.kind === "bool" && value === "false" ? "Off" : value,
        value
      );
      const populate = () => {
        const all = values.includes(row.value) ? values : [row.value, ...values];
        input.replaceChildren(...all.map(option));
        input.value = row.value;
      };
      if (values.length <= 16) {
        populate();
      } else {
        // The current choice remains readable while long key lists stay out
        // of the document until the control receives focus or is opened.
        input.append(option(row.value));
        const expand = () => {
          input.removeEventListener("focus", expand);
          input.removeEventListener("pointerdown", expand);
          populate();
        };
        input.addEventListener("focus", expand);
        input.addEventListener("pointerdown", expand);
      }
    } else if (row.kind === "number") {
      input.type = "number";
      input.step = "any";
      input.required = true;
      if (row.min) input.min = row.min;
      if (row.max) input.max = row.max;
    } else {
      input.type = "text";
      input.autocomplete = "off";
      input.spellcheck = false;
    }
    input.value = row.value;
    input.disabled = !editable() || Boolean(row.read_only);
    return input;
  }

  function settingRow(row) {
    const item = create("article", "mm-row");
    item.dataset.settingId = row.id;
    const detail = create("div");
    const heading = create("div", "mm-row-heading");
    heading.append(create("strong", "", row.key));
    if (row.status && row.status !== "clear") {
      const label = { conflict: "Conflict", review: "Needs review", guarded: "Guard configured" }[row.status] || row.status;
      heading.append(badge(label, row.status === "guarded" ? "ready" : "warning"));
    }
    detail.append(heading);
    if (row.section && pane === "settings") detail.append(create("p", "mm-subtitle", row.section));
    if (row.description) detail.append(create("p", "mm-subtitle", row.description));
    if (row.reason) detail.append(create("p", "mm-subtitle", row.reason));
    if (pane === "bindings" && row.status === "guarded") {
      detail.append(button("Review guard settings", () => {
        setPane("guards");
        sectionTitle.focus();
      }, "mm-link"));
    }
    item.append(detail);
    const form = create("form", "mm-value");
    const input = valueInput(row);
    const save = create("button", "", "Save");
    save.type = "submit";
    const updateSave = () => {
      save.disabled = input.disabled || input.value === row.value || !input.validity.valid;
    };
    input.addEventListener("input", updateSave);
    input.addEventListener("change", updateSave);
    form.addEventListener("submit", event => {
      event.preventDefault();
      if (!save.disabled && editable()) void change("set", { id: row.id, value: input.value });
    });
    updateSave();
    form.append(input, save);
    item.append(form);
    return item;
  }

  function renderRows() {
    cancelAnimationFrame(filterFrame);
    filterFrame = 0;
    list.replaceChildren();
    pages.hidden = true;
    if (!view) return;
    for (const warning of view.warnings || []) list.append(create("p", "mm-warning", warning));
    if (pane === "repairs") {
      window.liveRepairs.renderPreview(list, view.liveRepairs);
      return;
    }
    const query = search.value.trim().toLowerCase();
    const packages = pane === "packages";
    const reviewingBindings = pane === "bindings" && reviewOnly.checked;
    const rows = packages ? packRows().filter(row => match(row, query)) : settingRows().filter(row =>
      row.category === panes[pane].category && (!reviewingBindings || needsReview(row)) && match(row, query)
    );
    if (!rows.length) {
      let message = "Prepare an editable profile to view settings.";
      if (query || reviewingBindings) message = "No entries match this filter.";
      else if (packages) message = view.prepared ? "This profile has no editable packages." :
        "Prepare an editable profile to see installed packages.";
      else if (view.prepared) message = "Some mods write their configuration on first launch.";
      list.append(create("p", "mm-subtitle", message));
      return;
    }
    const pageCount = Math.ceil(rows.length / pageSize);
    currentPage = Math.min(currentPage, pageCount - 1);
    const first = currentPage * pageSize;
    const end = Math.min(first + pageSize, rows.length);
    let group = null;
    for (const row of rows.slice(first, end)) {
      if (packages) {
        list.append(packageRow(row));
        continue;
      }
      const mod = row.mod || "Player Sync";
      if (group !== mod) {
        list.append(create("h4", "mm-group-title", mod));
        group = mod;
      }
      list.append(settingRow(row));
    }
    setText("mod-manager-page-count", (first + 1) + "–" + end + " of " + rows.length);
    pages.hidden = pageCount < 2;
    earlier.disabled = currentPage === 0;
    later.disabled = currentPage >= pageCount - 1;
  }

  function scheduleFilter() {
    currentPage = 0;
    if (!filterFrame) filterFrame = requestAnimationFrame(renderRows);
  }

  function changePage(direction) {
    currentPage += direction;
    renderRows();
    const first = list.querySelector(".mm-row");
    if (first) {
      first.tabIndex = -1;
      first.focus();
    }
  }

  function renderReview() {
    reviewPanel.hidden = !review;
    if (!review) return;
    const removing = review.action === "remove";
    setText("mm-review-title", removing ? "Remove " + review.row.name + "?" : "Review " + review.archive.name);
    const files = find("mm-review-files");
    files.replaceChildren();
    if (removing) {
      setText("mm-review-summary", "This removes the package from the editable profile.");
    } else {
      const archive = review.archive;
      setText("mm-review-summary", [archive.version && "Version " + archive.version,
        "ZIP SHA-256 " + archive.digest, ...(archive.dependencies || []).map(dep => "Requires " + dep),
        ...(archive.excluded_local_settings || []).map(file => "Excludes personal settings file " + file)].filter(Boolean).join(" · "));
      for (const file of archive.files || []) files.append(create("li", "", file));
    }
    files.hidden = !files.childElementCount;
    setText("mm-review-confirm", removing ? "Remove" : "Install");
    reviewConfirm.disabled = !editableDuringReview();
    reviewCancel.disabled = Boolean(pending);
  }

  function render() {
    setText("mod-manager-profile", view?.name || "");
    setText("mm-section-title", panes[pane].title);
    const packages = packRows();
    const conflicts = settingRows().filter(row => row.category === "binding" && needsReview(row)).length;
    const summary = {
      packages: packages.length ? packages.filter(row => row.enabled).length + " enabled · " +
        packages.filter(row => !row.enabled).length + " disabled" : "",
      settings: view?.prepared ? "Changes are saved in the same configuration F7 reads." : "",
      bindings: conflicts ? conflicts + " need review. Change a binding to resolve an overlap." :
        view?.prepared ? "Configured keys and shortcuts" : "",
      guards: view?.prepared ? "Settings for supported interactions between mods." : "",
      repairs: "See which repairs may run for the selected profile. Open Repairs for current game status.",
    };
    setText("mm-summary", summary[pane]);
    for (const tab of tabs) tab.setAttribute("aria-pressed", String(tab.dataset.mmTab === pane));
    search.placeholder = panes[pane].filter || "";
    find("mm-tools").hidden = !view || pane === "repairs";
    find("mm-needs-review").hidden = pane !== "bindings";
    choose.hidden = pane !== "packages" || !view?.prepared;
    choose.disabled = !editable();
    prepare.hidden = !view?.revision || Boolean(view.prepared);
    prepare.disabled = !ready();
    play.hidden = !view?.prepared;
    play.disabled = !view?.can_play || !editable();
    refreshButton.disabled = Boolean(pending || review);
    renderReview();
    renderRows();
    showFeedback();
  }

  async function managerRequest(body) {
    const options = { cache: "no-store", signal: AbortSignal.timeout(body ? 120000 : 10000) };
    if (body) {
      if (!state?.csrf) throw new Error("Player Sync is connecting. Try again in a moment.");
      options.method = "POST";
      options.headers = { "X-CSRF-Token": state.csrf };
      if (body instanceof FormData) {
        options.body = body;
      } else {
        options.headers["Content-Type"] = "application/json";
        options.body = JSON.stringify(body);
      }
    }
    const response = await fetch(endpoint, options);
    const result = await response.json().catch(() => null);
    if (!response.ok || !result || result.error) {
      throw new Error(result?.error || result?.message || "Player Sync could not complete the Mod Manager request.");
    }
    return result;
  }

  async function loadManager() {
    if (pending) {
      readAgain = true;
      return;
    }
    pending = "Reading mod profile…";
    error = "";
    review = null;
    render();
    try {
      view = await managerRequest();
    } catch (problem) {
      view = null;
      error = problem.message;
    } finally {
      pending = "";
      render();
      if (readAgain && dialog.open) {
        readAgain = false;
        void loadManager();
      }
    }
  }

  async function change(action, args = {}, file = null) {
    const previousFocus = document.activeElement;
    const previousRow = previousFocus?.closest("[data-package-id], [data-setting-id]");
    const canPrepare = action === "prepare" && ready();
    const canConfirm = review?.action === action && editableDuringReview() && review.revision === view.revision;
    if (!canPrepare && !canConfirm && !editable()) return;
    const payload = { action, revision: view.revision, ...args };
    let body = payload;
    if (file) {
      body = new FormData();
      for (const [key, value] of Object.entries(payload)) body.append(key, value);
      body.append("file", file);
    }
    pending = actionProgress[action] || "Working…";
    error = "";
    render();
    try {
      const updated = await managerRequest(body);
      view = updated;
      review = action === "review" && updated.review
        ? { action: "install", archive: updated.review, file, revision: updated.revision } : null;
      if (action === "review" && !review) error = "The ZIP was not ready to install. Refresh and review the package again.";
    } catch (problem) {
      error = problem.message;
      review = null;
    } finally {
      pending = "";
      render();
      if (dialog.open) {
        if (review) {
          reviewConfirm.focus();
        } else if (previousRow) {
          const replacement = Array.from(list.children).find(row => (
            previousRow.dataset.packageId && row.dataset.packageId === previousRow.dataset.packageId ||
            previousRow.dataset.settingId && row.dataset.settingId === previousRow.dataset.settingId
          ));
          (replacement?.querySelector(":is(input, select, button):enabled") || search).focus({ preventScroll: true });
        } else if (!previousFocus?.isConnected || previousFocus.disabled || previousFocus.hidden) {
          (action === "prepare" && !play.disabled && !play.hidden ? play : refreshButton).focus();
        }
        if (readAgain) {
          readAgain = false;
          void loadManager();
        }
      }
    }
  }

  opener.addEventListener("click", () => {
    dialog.showModal();
    title.focus();
    readAgain = false;
    void loadManager();
  });
  find("mod-manager-close").addEventListener("click", () => dialog.close());
  dialog.addEventListener("close", () => {
    review = null;
    zip.value = "";
    opener.focus();
  });
  for (const tab of tabs) {
    tab.addEventListener("click", () => setPane(tab.dataset.mmTab));
  }
  search.addEventListener("input", scheduleFilter);
  reviewOnly.addEventListener("change", scheduleFilter);
  earlier.addEventListener("click", () => changePage(-1));
  later.addEventListener("click", () => changePage(1));
  choose.addEventListener("click", () => zip.click());
  zip.addEventListener("change", () => {
    const file = zip.files?.[0];
    zip.value = "";
    if (!file || !editable()) return;
    if (!file.size || file.size > 32 * 1024 * 1024 || !/\.zip$/i.test(file.name)) {
      error = "Choose a mod ZIP up to 32 MiB.";
      showFeedback();
      return;
    }
    void change("review", {}, file);
  });
  reviewCancel.addEventListener("click", () => {
    review = null;
    render();
    (choose.hidden ? search : choose).focus();
  });
  reviewConfirm.addEventListener("click", () => {
    if (review?.action === "install") void change("install", { digest: review.archive.digest }, review.file);
    else if (review?.action === "remove") void change("remove", { id: review.row.id });
  });
  refreshButton.addEventListener("click", () => void loadManager());
  prepare.addEventListener("click", () => void change("prepare"));
  play.addEventListener("click", () => void change("play"));
  window.modManager = {
    stateChanged(installationChanged, gameChanged) {
      if (installationChanged) currentPage = 0;
      if (dialog.open && (installationChanged || gameChanged)) void loadManager();
    },
  };
})();
