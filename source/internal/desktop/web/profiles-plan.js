"use strict";

(() => {
  const roleLabels = {
    required: "Required",
    optional: "Optional",
    "host-only": "Host only",
    excluded: "Excluded",
  };
  const fileStatuses = {
    installed: "Matching build",
    unmapped: "Choose a build",
    missing: "Missing build",
    mismatch: "Different build",
    ambiguous: "Unverified local copy",
    extra: "Outside target",
    "role-diff": "Different role",
    "excluded-present": "Excluded build present",
    excluded: "Excluded",
    "host-only-present": "Host-only build present",
    "host-only": "Skipped for guests",
  };
  const matching = new Set(["installed", "excluded", "host-only"]);
  const needsBuild = new Set(["missing", "mismatch"]);
  const needsReview = entry => !matching.has(entry.status) && entry.status !== "extra" &&
    !(entry.role === "optional" && (entry.status === "missing" || entry.status === "unmapped"));
  const managerSteps = {
    vortex: "Review current entries in Vortex. Import an agreed ZIP with Install From File, then enable and deploy the selected build.",
    r2modman: "Open the r2modman profile you launch. Import an agreed ZIP with Settings → Import local mod, then check the Installed list.",
    thunderstore: "Open the Thunderstore profile you launch. Import an agreed ZIP with Settings → Import local mod, then check the Installed list.",
    modconfmenu: "Review existing copies in ModConfMenu and follow the publisher's instructions. Use direct import only for archives supported by ModConfMenu.",
    manual: "Use the publisher's manual instructions for agreed changes. Close the game before changing files.",
    unknown: "Use the manager that deployed these files. Set the manager in Settings to see links for its package format.",
  };

  function appendBuildDetails(list, label, value, monospace = false) {
    if (!value) return;
    list.append(create("dt", "", label), create("dd", monospace ? "monospace" : "", value));
  }

  function buildRow(entry, savedComparison, openDetails, zip) {
    const row = create("details", "pack-plan-item");
    const summary = create("summary");
    const text = create("span", "pack-plan-build", entry.label || entry.id);
    if (entry.role) text.append(create("small", "", roleLabels[entry.role] || entry.role));
    const label = fileStatuses[entry.status] || "Review needed";
    const optional = entry.role === "optional" && entry.status === "missing";
    const level = matching.has(entry.status) ? " online" : optional || entry.status === "extra" ? "" : " warning";
    summary.append(text, create("span", `badge${level}`, optional ? "Optional build absent" : label));
    row.append(summary);
    row.open = openDetails && !matching.has(entry.status);

    const build = create("dl", "manager-steps");
    const observed = savedComparison ? "Compared" : "Installed";
    if (entry.label && entry.sha256) appendBuildDetails(build, "Target DLL", entry.id);
    appendBuildDetails(build, observed + " ID", entry.installed_id);
    appendBuildDetails(build, entry.status === "extra" ? `${observed} version` : "Target version", entry.version);
    appendBuildDetails(build, "Target SHA-256", entry.sha256, true);
    appendBuildDetails(build, `${observed} SHA-256`, entry.installed_sha256, true);
    appendBuildDetails(build, "Compared role", roleLabels[entry.installed_role]);
    if (build.childElementCount) row.append(build);

    const source = communitySourceLink(entry.source_ref, "View mod page ↗");
    if (source) row.append(source);
    const zipAvailable = !savedComparison && entry.source_ref && zip.canOpen(entry.source_ref) &&
      (entry.status === "unmapped" || needsBuild.has(entry.status));
    if (zipAvailable) row.append(button("Install from ZIP", () => zip.open(entry.source_ref), "primary"));
    if (entry.status === "unmapped") {
      row.append(create("p", "hint", zipAvailable
        ? "Use the ZIP from the mod page, or match an installed DLL in the profile editor."
        : "Choose a build for this mod link before comparing exact copies."));
    } else if (entry.status === "ambiguous") {
      row.append(create("p", "hint", "Review duplicate or unreadable copies in the mod manager."));
    } else if (entry.status === "excluded-present" || entry.status === "host-only-present") {
      row.append(create("p", "hint", savedComparison
        ? "Review the roles in both saved profiles."
        : "Review whether this build can be disabled safely in the selected installation."));
    } else if (needsBuild.has(entry.status)) {
      if (savedComparison) return row;
      const links = create("div", "toolbar pack-plan-links");
      if (verifiedModpackSource(entry)) {
        const release = modpackReleaseLink(entry.release_url, "Review verified release");
        const archive = modpackReleaseLink(entry.manager_url, "Open verified manager ZIP", true);
        if (release) links.append(release);
        if (archive) links.append(archive);
      }
      if (links.childElementCount) {
        row.append(links);
      } else if (!zipAvailable) {
        row.append(create("p", "hint", "Confirm the exact build with the host or mod author. No verified download is available."));
      }
    }
    return row;
  }

  function renderPlan(section, plan, comparedProfile, zip) {
    const entries = plan.entries || [];
    const warnings = plan.warnings || [];
    const summary = create("div", "pack-plan-summary");
    const passed = create("span", `badge${plan.ready ? " online" : " warning"}`,
      plan.ready ? "Comparison checks passed" : "Review differences");
    const differences = entries.filter(needsReview).length;
    summary.append(passed, create("span", "row-meta", differences
      ? `${entries.length} checked · ${differences} to review` : `${entries.length} checked`));
    const results = [summary];

    if (warnings.length) {
      const review = create("section", "pack-plan-warnings");
      review.append(create("h3", "", "Warnings"));
      const list = create("ul");
      for (const warning of warnings) list.append(create("li", "", warning));
      review.append(list);
      results.push(review);
    }

    if (entries.length) {
      const list = create("div", "pack-plan-list");
      list.tabIndex = 0;
      list.setAttribute("role", "region");
      list.setAttribute("aria-label", "Build comparisons");
      const ordered = [...entries].sort((left, right) =>
        Number(needsReview(right)) - Number(needsReview(left)));
      for (const entry of ordered) list.append(buildRow(entry, Boolean(comparedProfile), entries.length <= 8, zip));
      results.push(list);
    } else {
      results.push(create("p", "hint", "There are no builds in this comparison."));
    }

    if (comparedProfile) {
      results.push(create("p", "hint", `Compared with the saved profile “${comparedProfile.name}”. Compare with deployed files to include the latest key binding data.`));
    } else if (!plan.ready) {
      const steps = create("section", "pack-plan-manager");
      const manager = Object.hasOwn(managerSteps, plan.manager) ? plan.manager : "unknown";
      steps.append(create("h3", "", manager === "unknown" ? "Apply agreed changes" : managerFor(manager).name),
        create("p", "hint", managerSteps[manager]),
        create("p", "hint", "Compare again after changing the deployed files. Launch the game modded to check which builds load."));
      results.push(steps);
    }
    section.replaceChildren(...results);
  }

  function open({ profile, kind, library, show, request, onChange, guided, mode: checkMode,
    canOpenZip = () => false, openZip = () => {} }) {
    const zip = { canOpen: canOpenZip, open: openZip };
    const reviewing = kind === "review";
    const choosing = kind === "compare" || reviewing;
    const restoring = kind === "restore";
    const target = restoring ? library.previous : profile;
    const content = show(reviewing ? "Review deployed mods" :
      choosing ? "Compare ModPack profiles" : restoring ? "Restore previous target" : "Activate ModPack profile");
    const review = create("section", "pack-plan");
    content.append(review);
    const dialog = content.closest("dialog");
    const isOpen = () => review.isConnected && (!dialog || dialog.open);

    if (!target) {
      review.append(create("p", "dialog-text", "There is no saved target to review."));
      return;
    }
    review.append(create("p", "dialog-text", target.name
      ? `Target profile “${target.name}”.` : "Target from the previous installation snapshot."));

    const controls = create("div", "pack-plan-controls");
    const destinations = (reviewing ? [] : library.profiles || []).filter((candidate) => candidate.id !== profile?.id)
      .map((candidate) => [candidate.id, candidate.name]);
    if (state?.root) destinations.unshift(["", "Deployed files in this installation"]);
    if (choosing && !destinations.length) {
      review.append(create("p", "hint", "Save another ModPack profile or select an installation in Settings to compare builds."));
      return;
    }
    const compared = options("pack-plan-compared", destinations, destinations[0]?.[0]);
    const mode = options("pack-plan-mode", [["host", "Host"], ["guest", "Guest"]], checkMode || "host");
    const controlsList = [compared, mode];
    if (choosing) {
      if (!reviewing) addField(controls, "Compare against", compared);
      addField(controls, "Check roles for", mode);
      review.append(controls);
    } else {
      review.append(create("p", "dialog-text", restoring
        ? "Restore chooses the previous target for this installation. Use the plan below to make any agreed changes in your mod manager."
        : "Activate chooses this target for the selected installation. Use the plan below to make any agreed changes in your mod manager."));
    }

    const feedback = create("p", "pack-plan-feedback hint");
    feedback.setAttribute("role", "status");
    const failure = create("p", "field-error");
    failure.setAttribute("role", "alert");
    failure.hidden = true;
    const report = create("section", "pack-plan-report");
    report.setAttribute("aria-label", "Comparison results");
    const check = button(choosing && !reviewing ? "Compare builds" : "Check again", () => checkPlan(), choosing ? "primary" : "");
    const apply = choosing ? null : button(restoring ? "Restore target" : guided ? "Use this profile" : "Activate target",
      () => confirmTarget(), "primary");
    const actions = create("div", "toolbar pack-plan-actions");
    actions.append(check);
    if (apply) {
      apply.disabled = true;
      actions.append(apply);
    }
    review.append(feedback, failure, report, actions);
    controlsList.push(check);

    let busy = false;
    let reviewed = false;
    const changeControls = () => {
      for (const control of controlsList) control.disabled = busy;
      if (apply) apply.disabled = busy || !reviewed;
      report.setAttribute("aria-busy", String(busy));
    };
    async function run(message, operation) {
      if (busy || !isOpen()) return;
      busy = true;
      failure.hidden = true;
      feedback.textContent = message;
      changeControls();
      try {
        await operation();
      } catch (error) {
        if (!isOpen()) return;
        failure.textContent = error?.message || "Could not complete the ModPack review.";
        failure.hidden = false;
      } finally {
        if (isOpen()) {
          busy = false;
          feedback.textContent = "";
          changeControls();
        }
      }
    }

    function clearPlan() {
      reviewed = false;
      report.replaceChildren();
      failure.hidden = true;
      changeControls();
    }
    async function checkPlan() {
      clearPlan();
      const other = choosing ? compared.value : "";
      const fields = restoring || reviewing ? { items: target.items || [] } : { id: target.id };
      fields.mode = choosing ? mode.value : "host";
      if (other) fields.other_id = other;
      await run("Checking builds and roles…", async () => {
        const response = await request("compare", fields);
        if (!isOpen()) return;
        if (!response.plan) throw new Error("Player Sync returned no comparison.");
        const saved = other && (library.profiles || []).find((candidate) => candidate.id === other);
        renderPlan(report, response.plan, saved, zip);
        reviewed = true;
      });
    }
    async function confirmTarget() {
      if (!reviewed) return;
      await run(restoring ? "Restoring target…" : "Activating target…", async () => {
        const response = await request(restoring ? "restore" : "activate", restoring ? {} : { id: target.id });
        const downloaded = guided && !restoring && await window.hostSyncUI?.ready(response);
        if (!isOpen()) return;
        if (downloaded) {
          onChange(response, "Profile active. Review the verified downloads before installing.");
          window.hostSyncUI.reviewGuest();
        } else if (guided && response.plan && !response.plan.ready) {
          onChange(response, "Profile active. Review the deployed mods below.", { keepOpen: true });
          renderPlan(report, response.plan, null, zip);
          actions.replaceChildren(button("Back to Overview", () => {
            dialog?.close();
            window.location.hash = "#overview";
          }, "primary"));
          review.prepend(create("p", "notice", "Profile active. Review these differences before starting the game."));
        } else {
          onChange(response, restoring ? "Previous target restored." : "ModPack target activated.");
        }
      });
    }
    if (choosing) {
      compared.addEventListener("change", clearPlan);
      mode.addEventListener("change", clearPlan);
    }
    if (!choosing || reviewing) void checkPlan();
  }

  window.profilePlanUI = { open };
})();
