"use strict";

(() => {
  let current;
  let renderedKey = "";
  const kinds = {
    log: "Report log excerpt",
    screenshot: "Report screenshot",
    settings: "Saved gameplay settings",
  };

  function evidence(attachment) {
    const content = create("div", "row-body");
    content.append(create("strong", "", kinds[attachment?.kind] || "Diagnostic attachment"));
    if (attachment?.mod) content.append(create("p", "row-meta", attachment.mod));
    if (attachment?.text) {
      const text = create("p", "log-message", attachment.text);
      content.append(text);
    }
    if (attachment?.kind === "screenshot" && /^[A-Za-z0-9+/]{1,46424}={0,2}$/.test(attachment.png || "")) {
      const screenshot = create("img", "screenshot");
      screenshot.alt = "Screenshot selected for the support session";
      screenshot.src = "data:image/png;base64," + attachment.png;
      content.append(screenshot);
    }
    return content;
  }

  function selectAttachment() {
    const session = current?.prompt;
    if (editor.open || !session?.active || !current.online || !state?.root) return;
    const root = state.root;
    const invite = session.invite;
    const form = openEditor("Share a diagnostic attachment");
    const valid = () => root === state?.root && current?.online && current.prompt?.active &&
      current.prompt.invite === invite;
    editorCheck = () => !valid();
    editorStaleMessage = "The Steam Friends session has ended or changed. Reopen diagnostics in the active session.";
    const drafts = (state.drafts || []).filter(draft => draft.log || draft.screenshot);
    const kindChoices = Object.entries(kinds).filter(([kind]) => kind === "settings" ||
      drafts.some(draft => draft[kind]));
    const kind = options("attachment-kind", kindChoices);
    const draft = options("attachment-draft", []);
    const draftField = create("div", "fields");
    addField(form, "Attachment", kind);
    addField(draftField, "Report draft", draft);
    form.append(draftField);
    form.append(create("p", "hint",
      "Review the text or image before sending. Screenshots may contain chat, player names or invite codes."));
    const preview = create("section");
    preview.setAttribute("aria-live", "polite");
    const feedback = create("p", "field-error");
    feedback.setAttribute("role", "alert");
    feedback.hidden = true;
    const review = checkbox("attachment-consent", "I reviewed this attachment and want to send it to this friend.", true);
    const consent = review.querySelector("input");
    const prepare = button("Preview attachment", prepareAttachment);
    review.hidden = true;
    consent.disabled = true;
    let reviewed = null;
    let loading = false;
    let submit;

    function clearPreview() {
      reviewed = null;
      consent.checked = false;
      consent.disabled = true;
      review.hidden = true;
      preview.replaceChildren();
      feedback.hidden = true;
      if (submit) submit.disabled = true;
    }

    function selectDrafts() {
      clearPreview();
      draft.replaceChildren();
      draftField.hidden = kind.value === "settings";
      draft.disabled = draftField.hidden;
      for (const item of drafts.filter(entry => entry[kind.value])) {
        const label = item.summary || item.mod || "Report draft";
        const option = create("option", "", label.replace(/\s+/g, " ").slice(0, 100));
        option.value = item.id;
        draft.append(option);
      }
    }

    async function prepareAttachment() {
      if (loading || !valid()) return;
      clearPreview();
      loading = true;
      prepare.disabled = kind.disabled = draft.disabled = true;
      const selection = { invite, draft_id: kind.value === "settings" ? "" : draft.value, attachment_kind: kind.value };
      try {
        const result = await mutate("/api/friends/actions", { action: "preview-attachment", ...selection });
        if (!editor.open || !editorBody.contains(form) || !valid()) return;
        if (!result.attachment || !/^[0-9a-f]{64}$/.test(result.digest || "")) {
          throw new Error("Player Sync did not return a valid attachment preview.");
        }
        reviewed = { ...selection, digest: result.digest };
        preview.replaceChildren(evidence(result.attachment));
        review.hidden = false;
        consent.disabled = false;
        submit.disabled = false;
      } catch (failure) {
        feedback.textContent = failure.message || "Could not preview this attachment.";
        feedback.hidden = false;
      } finally {
        loading = false;
        prepare.disabled = kind.disabled = false;
        draft.disabled = draftField.hidden;
      }
    }

    kind.addEventListener("change", selectDrafts);
    draft.addEventListener("change", clearPreview);
    form.append(prepare, feedback, preview, review);
    selectDrafts();
    finishEditor(form, "Send attachment", async (values) => {
      if (!valid() || !reviewed || !values.has("attachment-consent")) {
        throw new Error("Preview the attachment and confirm sharing in the active session.");
      }
      await mutate("/api/friends/actions", { action: "share-attachment", ...reviewed });
      void window.steamFriends?.reload();
      return "Attachment queued to send over Steam.";
    });
    submit = form.querySelector("button[type=submit]");
    submit.disabled = true;
  }

  function render(data) {
    current = data;
    const panel = find("friend-attachments");
    if (!panel) return;
    const active = Boolean(data?.prompt?.active);
    panel.hidden = !active;
    const key = JSON.stringify([data?.prompt?.invite, data?.online, data?.attachment]);
    if (renderedKey === key) return;
    renderedKey = key;
    panel.replaceChildren();
    if (!active) return;
    const share = button("Share an attachment", selectAttachment);
    share.disabled = !data.online;
    panel.append(share);
    if (data.attachment) {
      const received = create("details");
      received.append(create("summary", "", "Latest attachment from friend"), evidence(data.attachment));
      panel.append(received);
    }
  }

  window.friendExtras = { render };
})();
