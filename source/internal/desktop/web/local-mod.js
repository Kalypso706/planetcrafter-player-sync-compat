"use strict";

(() => {
  const zipLimit = 32 * 1024 * 1024;
  const checksum = /^[a-f0-9]{64}$/;

  function open(profile, { show, request, onChange, back, sourceRef = "" }) {
    const view = show(sourceRef ? "Install mod from ZIP" : "Manage local mod ZIPs");
    const dialog = view.closest("dialog");
    const closeButton = dialog?.querySelector("#pack-close");
    const linked = (profile.items || []).filter(item => item.source_ref);
    const saved = window.modpackProfiles.snapshot();
    const root = state?.root || "";
    const manager = state?.manager || "";
    const backButton = button("Back to profile", back);
    if (!root || !manager || manager === "unknown" || !saved?.revision || !linked.length) {
      view.append(create("p", "hint", "Choose an installation and its mod manager in Settings, then save a profile with a mod link."), backButton);
      return;
    }

    const preferred = linked.find(item => item.source_ref === sourceRef);
    const selection = options("local-zip-source", linked.map(item => [item.source_ref, item.label || item.id]),
      (preferred || linked[0]).source_ref);
    const archive = input("local-zip-file", "", "file");
    archive.accept = ".zip,application/zip";
    const version = input("local-zip-version");
    version.maxLength = 32;
    version.placeholder = "Example 1.2.3";
    const sourceLink = create("div");
    const details = create("section", "pack-fields local-zip-details");
    details.setAttribute("aria-label", "Archive review");
    const feedback = create("p", "hint");
    feedback.setAttribute("role", "status");
    const error = create("p", "field-error");
    error.hidden = true;
    error.setAttribute("role", "alert");
    const actions = create("div", "toolbar");
    const removal = create("div", "pack-fields local-zip-details");
    removal.hidden = true;
    const removalBuild = create("p");
    let review;
    let working = false;
    let installFinished = false;

    const selected = () => linked.find(item => item.source_ref === selection.value);
    const isOpen = () => view.isConnected && dialog?.open;
    function assertSelection() {
      if (root !== state?.root || manager !== state?.manager || window.modpackProfiles.snapshot()?.revision !== saved.revision) {
        throw new Error("The selected installation or profile changed. Close this dialog, refresh ModPack Profiles, and reopen it.");
      }
    }

    function selectedZip() {
      const file = archive.files?.[0];
      if (!file || !/\.zip$/i.test(file.name)) throw new Error("Choose a ZIP downloaded from the mod author.");
      if (file.size > zipLimit) throw new Error("Choose a ZIP no larger than 32 MiB.");
      return file;
    }

    async function send(action, fields = {}) {
      assertSelection();
      if (!state?.csrf) throw new Error("Player Sync is still connecting. Try again in a moment.");
      const form = new FormData();
      const entries = { action, root, manager, revision: saved.revision, profile_id: profile.id,
        source_ref: selection.value, version: version.value.trim(), ...fields };
      for (const [key, value] of Object.entries(entries)) form.append(key, value);
      if (action !== "remove") form.append("file", selectedZip());
      const response = await fetch("/api/local-mod", {
        method: "POST",
        headers: { "X-CSRF-Token": state.csrf },
        body: form,
      });
      const result = await response.json().catch(() => null);
      if (!response.ok || result?.ok !== true) {
        throw new Error(result?.error || `The archive request failed (HTTP ${response.status}).`);
      }
      return result;
    }

    function modWithBuild(build) {
      const link = selected();
      if (!build?.id || !checksum.test(build.sha256)) throw new Error("The review returned no usable DLL.");
      if (profile.items.some(item => item.source_ref !== link.source_ref && item.id === build.id)) {
        throw new Error(`This profile already includes ${build.id}. Remove the duplicate entry before choosing this build.`);
      }
      return {
        ...build,
        version: build.version || "",
        role: link.role,
        label: link.label || "",
        source_ref: link.source_ref,
      };
    }

    async function pin(build, message) {
      const replacement = modWithBuild(build);
      const response = await request("save", {
        id: profile.id,
        name: profile.name,
        description: profile.description,
        items: profile.items.map(item => item.source_ref === replacement.source_ref ? replacement : item),
      });
      onChange(response, message);
    }

    function updateControls() {
      selection.disabled = archive.disabled = version.disabled = backButton.disabled = working;
      reviewButton.hidden = Boolean(review);
      reviewButton.disabled = working || !archive.files?.length;
      pinButton.disabled = working || !review;
      const target = selected();
      const matching = review && (!target.sha256 || (target.sha256 === review.item.sha256 && target.id === review.item.id));
      pinButton.hidden = Boolean(sourceRef && matching);
      installButton.disabled = working || !matching || target.role === "excluded" || installFinished;
      exportButton.disabled = working || !matching || manager === "manual";
      removeButton.disabled = working || !checksum.test(target?.sha256 || review?.item?.sha256 || "");
      removeConfirm.disabled = working;
      removeCancel.disabled = working;
    }

    function run(message, operation) {
      return async () => {
        if (working || !isOpen()) return;
        working = true;
        feedback.textContent = message;
        error.hidden = true;
        if (closeButton) closeButton.disabled = true;
        updateControls();
        try {
          feedback.textContent = await operation() || "";
        } catch (failure) {
          feedback.textContent = "";
          error.textContent = failure.message || "The archive action could not be completed.";
          error.hidden = false;
        } finally {
          working = false;
          if (closeButton) closeButton.disabled = false;
          if (isOpen()) updateControls();
        }
      };
    }

    function showReview(result) {
      const build = result.item;
      if (!checksum.test(result.archive_sha256 || "") || !build?.id || !checksum.test(build.sha256)) {
        throw new Error("The archive review did not return build details.");
      }
      modWithBuild(build);
      const list = create("ul", "local-zip-files");
      for (const file of result.files || []) list.append(create("li", "", file));
      const target = selected();
      const sameBuild = target.sha256 === build.sha256 && target.id === build.id;
      details.replaceChildren(
        create("h3", "", "Reviewed ZIP"),
        create("p", "", `${build.id}.dll · ${build.version || "Version unknown"}`),
        create("p", "hint", "DLL SHA-256"),
        create("code", "local-zip-digest", build.sha256),
        list,
      );
      if (target.role === "excluded") {
        details.append(create("p", "notice", "This mod is excluded from the profile. Change its role before installing."));
      } else if (target.sha256 && !sameBuild) {
        details.append(create("p", "notice", "This ZIP contains a different build. Choose the matching ZIP, or confirm the replacement with the other players and save the new build in the profile."));
      } else if (sameBuild) {
        details.append(create("p", "hint", "The ZIP matches the build saved in this profile."));
      }
      review = result;
    }

    function requireClosedGame() {
      if (state?.game_open || state?.game_state === "unknown") {
        throw new Error("Close Planet Crafter and wait for Player Sync to confirm it has exited.");
      }
    }

    const reviewZip = run("Reviewing ZIP…", async () => {
      review = null;
      installFinished = false;
      details.replaceChildren();
      removal.hidden = true;
      showReview(await send("review"));
      return "Review the DLL and files below before installing.";
    });
    const reviewButton = button("Review ZIP", reviewZip);
    const pinButton = button("Use build in profile", run("Saving reviewed build…", async () => {
      assertSelection();
      await pin(review.item, "Saved the reviewed build in your profile.");
    }));
    const installButton = button("Install & use build", run("Installing reviewed build…", async () => {
      requireClosedGame();
      const expected = modWithBuild(review.item);
      const result = await send("install", { archive_sha256: review.archive_sha256, confirm: "true", pin: "true" });
      installFinished = true;
      if (result.item?.sha256 !== expected.sha256 || result.item?.id !== expected.id ||
          !Array.isArray(result.profiles) || !result.revision) {
        throw new Error("The install response could not confirm the exact build. Refresh ModPack Profiles before retrying.");
      }
      onChange(result, "Installed the ZIP and saved its exact build in your profile.");
    }), "primary");
    const exportButton = button("Export manager ZIP", run("Preparing manager ZIP…", async () => {
      const result = await send("export", { archive_sha256: review.archive_sha256, confirm: "true" });
      if (!result.path) throw new Error("Player Sync did not return an export location.");
      const output = create("div", "pack-fields local-zip-details");
      output.append(create("h3", "", "Manager ZIP saved"),
        create("p", "hint", `Import this ZIP into your active ${managerFor(manager).name} profile and deploy it.`),
        create("code", "local-zip-path", result.path));
      details.querySelector(".local-zip-details")?.remove();
      details.append(output);
    }));
    const removeButton = button("Review removal", () => {
      const target = selected();
      const build = target.sha256 ? target : review.item;
      removalBuild.textContent = `Remove ${build.id}.dll · ${build.version || "Version unknown"}`;
      removal.hidden = false;
      removeConfirm.focus();
    }, "danger");
    const removeConfirm = button("Remove installed copy", run("Removing installed copy…", async () => {
      requireClosedGame();
      const target = selected();
      const build = target.sha256 ? target : review.item;
      await send("remove", { id: build.id, sha256: build.sha256, confirm: "true" });
      removal.hidden = true;
      installFinished = false;
      return "Removed the Player Sync copy. The ModPack target still includes this mod.";
    }), "danger");
    const removeCancel = button("Cancel removal", () => {
      removal.hidden = true;
      removeButton.focus();
    });

    function resetReview() {
      review = null;
      installFinished = false;
      details.replaceChildren();
      removal.hidden = error.hidden = true;
      feedback.textContent = "";
      sourceLink.replaceChildren();
      const link = communitySourceLink(selection.value, "Open mod page");
      if (link) sourceLink.append(link);
      updateControls();
    }

    const removeActions = create("div", "toolbar");
    removeActions.append(removeConfirm, removeCancel);
    removal.append(removalBuild, create("p", "hint", "Player Sync can remove a build it installed. Use your mod manager to remove copies it owns."), removeActions);
    actions.append(reviewButton, pinButton, installButton);
    if (manager !== "manual") actions.append(exportButton);
    actions.append(removeButton, backButton);
    view.append(create("p", "dialog-text", "Use a ZIP you trust from the mod author. Confirm the game and mod versions with the other players. Close the game before installing or removing files."));
    addField(view, "Linked mod", selection);
    view.append(sourceLink);
    addField(view, "Downloaded ZIP (up to 32 MiB)", archive);
    addField(view, "Version (optional, if the ZIP has no version)", version);
    view.append(create("p", "hint", "Import a manager ZIP when your manager owns the installation. Direct installs are limited to supported setups. Removing an installed copy keeps its entry in the ModPack."));
    view.append(feedback, error, details, actions, removal);
    selection.addEventListener("change", () => {
      archive.value = "";
      version.value = "";
      resetReview();
    });
    archive.addEventListener("change", () => {
      resetReview();
      if (archive.files?.length) void reviewZip();
    });
    version.addEventListener("input", resetReview);

    const preventCancelWhileWorking = event => {
      if (working && isOpen()) event.preventDefault();
    };
    dialog?.addEventListener("cancel", preventCancelWhileWorking);
    dialog?.addEventListener("close", () => dialog.removeEventListener("cancel", preventCancelWhileWorking), { once: true });
    resetReview();
    if (preferred) archive.focus();
  }

  window.packZips = { open };
})();
