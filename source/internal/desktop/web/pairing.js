"use strict";

(() => {
  const endpoint = "/api/pack-exchange";
  const directEndpoint = "/api/direct-pair";
  const profileLibrary = () => window.modpackProfiles;
  const inviteFormat = /^[A-Z2-7]{4}(?:-[A-Z2-7]{4}){4}$/;
  const dialog = create("dialog", "pairing-dialog");
  dialog.id = "pairing-dialog";
  dialog.setAttribute("aria-labelledby", "pairing-title");
  const title = create("h2");
  title.id = "pairing-title";
  const header = create("header", "dialog-header");
  const closeButton = button("×", () => close(), "icon-button");
  closeButton.setAttribute("aria-label", "Close pairing");
  header.append(title, closeButton);
  const body = create("div", "fields pairing-body");
  dialog.append(header, body);
  document.body.append(dialog);

  let invitation;
  let expiryTimer;
  let countdown;
  let view;

  function hasInvite() {
    return Boolean(invitation && invitation.expires * 1000 > Date.now());
  }

  function updateInvitation(value) {
    clearTimeout(expiryTimer);
    invitation = value;
    if (invitation) {
      expiryTimer = setTimeout(() => {
        updateInvitation(undefined);
        const openView = view;
        if (dialog.open && openView?.mode === "share" && !openView.busy) {
          renderSender(openView, "The pairing code expired. Create another to try again.");
        }
      }, Math.max(0, invitation.expires * 1000 - Date.now()));
    }
    document.dispatchEvent(new Event("pairing-updated"));
  }

  function clearBody() {
    clearInterval(countdown);
    body.replaceChildren();
  }

  function close({ handoff = false } = {}) {
    if (!view || view.busy) return;
    const previousFocus = view.previousFocus;
    view = undefined;
    clearBody();
    if (dialog.open) dialog.close();
    if (!handoff && previousFocus?.isConnected) previousFocus.focus();
  }

  dialog.addEventListener("cancel", (event) => {
    event.preventDefault();
    close();
  });

  function open(mode, heading, previousFocus = document.activeElement) {
    if (view || document.querySelector("dialog[open]")) return null;
    title.textContent = heading;
    view = { mode, previousFocus, busy: false };
    return view;
  }

  function errorField(message = "") {
    const error = create("p", "field-error", message);
    error.setAttribute("role", "alert");
    error.hidden = !message;
    return error;
  }

  function showError(error, failure, fallback) {
    error.textContent = failure?.message || fallback;
    error.hidden = false;
  }

  function run(ctx, error, action, fallback) {
    return async () => {
      if (view !== ctx || ctx.busy) return;
      const controls = [...body.querySelectorAll("input:not(:disabled), button:not(:disabled)")];
      ctx.busy = true;
      dialog.setAttribute("aria-busy", "true");
      closeButton.disabled = true;
      for (const control of controls) control.disabled = true;
      error.hidden = true;
      try {
        await action();
      } catch (failure) {
        showError(error, failure, fallback);
      } finally {
        ctx.busy = false;
        dialog.removeAttribute("aria-busy");
        closeButton.disabled = false;
        for (const control of controls) control.disabled = false;
      }
    };
  }

  function activeProfile() {
    const library = profileLibrary()?.snapshot();
    const active = library?.active;
    if (!state?.root || !active?.id || !library.revision || !active.items?.length) return null;
    return { root: state.root, manager: state.manager, revision: library.revision, active };
  }

  function captureIsCurrent(captured) {
    const current = activeProfile();
    return current?.root === captured.root && current.manager === captured.manager &&
      current.revision === captured.revision && current.active.id === captured.active.id;
  }

  function reviewItems(items) {
    const details = create("details", "pairing-mods");
    details.append(create("summary", "", `Review ${items.length} ${items.length === 1 ? "mod" : "mods"}`));
    const list = create("ul", "pack-summary");
    for (const item of items) {
      const row = create("li");
      row.append(create("strong", "", item.label || item.id));
      if (item.version) row.append(create("span", "hint", item.version));
      if (item.role) row.append(create("span", "badge", item.role.replace("-", " ")));
      const source = communitySourceLink(item.source_ref, "Mod page");
      if (source) row.append(source);
      list.append(row);
    }
    details.append(list);
    return details;
  }

  function renderSender(ctx, message = "") {
    clearBody();
    if (hasInvite()) {
      renderInvite(ctx, invitation);
      return;
    }
    const captured = activeProfile();
    if (!captured) {
      body.append(errorField("Create and activate a profile with at least one mod to share it."));
      return;
    }
    const error = errorField();
    const status = create("p", "hint", message);
    status.setAttribute("role", "status");
    status.hidden = !message;
    const send = direct => run(ctx, error, async () => {
      if (!captureIsCurrent(captured)) {
        throw new Error("The active profile changed. Reopen pairing to review the new profile.");
      }
      const response = await mutate(direct ? directEndpoint : endpoint, {
        action: "create", root: captured.root, revision: captured.revision, id: captured.active.id,
      });
      if (typeof response.invite !== "string" || !inviteFormat.test(direct ? response.invite.slice(2) : response.invite) ||
          !Number.isSafeInteger(response.expires) || response.expires * 1000 <= Date.now()) {
        throw new Error("The service did not return a valid pairing code. Try again.");
      }
      updateInvitation({ code: response.invite, expires: response.expires, name: captured.active.name, direct });
      renderSender(ctx);
      find("pairing-created-code")?.focus();
    }, "Could not create a pairing code.");
    const createCode = button("Create profile-only code", send(false));
    const directCode = button("Create direct pairing code", send(true), "primary");
    body.append(create("strong", "pairing-profile", captured.active.name),
      create("p", "dialog-text", "Share mod names, versions, checksums, roles and source links. Your profile name stays on this computer."),
      reviewItems(captured.active.items), status, error,
      create("p", "hint", "Direct pairing lets one code holder download required DLLs. Share only permitted builds with a trusted guest. Both peers see network addresses. Uses Google STUN for connectivity. Keep Player Sync open."),
      directCode, createCode);
  }

  function renderInvite(ctx, invite) {
    const label = create("label", "", "One-time pairing code");
    label.htmlFor = "pairing-created-code";
    const code = create("input", "pairing-code");
    code.id = label.htmlFor;
    code.value = invite.code;
    code.readOnly = true;
    code.spellcheck = false;
    const expiry = create("p", "hint");
    const updateCountdown = () => {
      const seconds = Math.max(0, Math.ceil((invite.expires * 1000 - Date.now()) / 1000));
      const time = `${Math.floor(seconds / 60)}:${String(seconds % 60).padStart(2, "0")}`;
      expiry.textContent = `Expires in ${time}`;
    };
    updateCountdown();
    const transfer = create("p", "hint", invite.direct ? "Waiting for guest…" : "");
    transfer.setAttribute("role","status");
    let polling = false;
    countdown = setInterval(async () => {
      updateCountdown();
      if (!invite.direct || polling) return;
      polling = true;
      try {
        const result = await mutate(directEndpoint, {action:"status", invite:invite.code});
        if (view !== ctx || invitation !== invite || !transfer.isConnected) return;
        transfer.textContent = result.Message;
        if (result.Done && !ctx.busy) {
          updateInvitation(undefined);
          renderSender(ctx, result.Message);
        }
      } catch (e) { transfer.textContent = e.message; }
      finally { polling = false; }
    }, 1000);
    const copyStatus = create("p", "hint");
    copyStatus.setAttribute("role", "status");
    const error = errorField();
    const actions = create("div", "toolbar");
    actions.append(button("Copy code", async () => {
      if (!hasInvite()) return;
      try {
        await navigator.clipboard.writeText(invite.code);
        copyStatus.textContent = "Code copied.";
      } catch {
        code.select();
        copyStatus.textContent = "Code selected. Copy it with your keyboard.";
      }
    }, "primary"), button("Cancel code", run(ctx, error, async () => {
      await mutate(invite.direct ? directEndpoint : endpoint, { action: "cancel", invite: invite.code });
      updateInvitation(undefined);
      renderSender(ctx, "Pairing code cancelled.");
    }, "Could not cancel the code.")));
    body.append(create("strong", "pairing-profile", invite.name), label, code, expiry, transfer,
      create("p", "dialog-text", "Send this privately. Anyone with the code can redeem it once. Ask your friend to choose Enter pairing code."),
      error, actions, copyStatus);
  }

  function createInvite() {
    const ctx = open("share", "Create pairing code");
    if (!ctx) return false;
    renderSender(ctx);
    dialog.showModal();
    return true;
  }

  function showReceived(code, previousFocus, message) {
    const ctx = open("receive", "Review received profile", previousFocus);
    if (!ctx) return;
    body.append(errorField(message), button("Review received profile", () => void reviewReceived(ctx, code), "primary"));
    dialog.showModal();
  }

  async function reviewReceived(ctx, code) {
    const previousFocus = ctx.previousFocus;
    close({ handoff: true });
    try {
      if (await profileLibrary()?.importCode(code, { guided: true })) return;
    } catch {
      // Keep the redeemed profile available for another review attempt.
    }
    showReceived(code, previousFocus, "The profile review could not open. Try again.");
  }

  function join() {
    if (!state?.root) return false;
    const ctx = open("receive", "Enter pairing code");
    if (!ctx) return false;
    const form = create("form", "pairing-entry");
    const label = create("label", "", "Friend’s pairing code");
    const code = create("input", "pairing-code");
    code.type = "text";
    code.id = "pairing-entered-code";
    code.maxLength = 64;
    code.required = true;
    code.spellcheck = false;
    code.autocomplete = "off";
    code.setAttribute("autocapitalize", "characters");
    code.placeholder = "XXXX-XXXX-XXXX-XXXX-XXXX";
    label.htmlFor = code.id;
    const error = errorField();
    const submit = button("Redeem and review", null, "primary");
    const progress = create("p", "hint");
    progress.setAttribute("role","status");
    const directInput = () => /^D[A-Z2-7]{20}$/i.test(code.value.replace(/[ \t-]/g, ""));
    code.addEventListener("input", () => {
      submit.textContent = directInput() ? "Download from host and review" : "Redeem and review";
    });
    submit.type = "submit";
    const claim = run(ctx, error, async () => {
      const entered = code.value.replace(/[ \t-]/g, "");
      if (directInput()) {
        const invite = entered.slice(1).toUpperCase();
        progress.textContent = "Contacting the pairing service…";
        await mutate(directEndpoint, {action:"claim", invite, root:state.root});
        let stopped = false;
        const stop = button("Cancel download", async () => {
          stopped = true;
          stop.disabled = true;
          progress.textContent = "Download canceled. No files installed.";
          await mutate(directEndpoint, {action:"cancel",invite}).catch(() => {});
        });
        form.append(stop);
        code.value = "";
        submit.textContent = "Redeem and review";
        try {
          while (view === ctx && !stopped) {
          await new Promise(resolve => setTimeout(resolve, 800));
          if (stopped) return;
          const result = await mutate(directEndpoint, {action:"status",invite});
          if (stopped) return;
          progress.textContent = result.Message;
          if (result.Failed) throw new Error(result.Message);
          if (result.Done && result.Code) {
            ctx.received = result.Code;
            showNotice(result.Message);
            return;
          }
          }
        } finally { stop.remove(); }
        return;
      }
      if (!/^[A-Za-z2-7]{20}$/.test(entered)) {
        throw new Error("Enter the 20 letters and numbers from your friend’s code.");
      }
      const result = await mutate(endpoint, { action: "claim", invite: entered.toUpperCase() });
      if (typeof result.code !== "string" || !result.code) throw new Error("No profile was returned.");
      code.value = "";
      ctx.received = result.code;
    }, "Could not redeem the code.");
    form.addEventListener("submit", async (event) => {
      event.preventDefault();
      await claim();
      if (view === ctx && ctx.received) await reviewReceived(ctx, ctx.received);
    });
    form.append(label, code,
      create("p", "hint", "A D- code downloads missing or different required DLLs directly into memory. Only pair with a trusted host. Both peers see network addresses and use Google STUN. After activation, select Guest → Sync to Host to approve installation within 30 minutes."), progress,
      error, submit);
    body.append(form);
    dialog.showModal();
    code.focus();
    return true;
  }

  window.playerPair = { create: createInvite, join, hasInvite };
  document.dispatchEvent(new Event("pairing-updated"));
})();
