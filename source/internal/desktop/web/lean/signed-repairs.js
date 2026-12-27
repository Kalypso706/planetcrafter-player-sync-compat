"use strict";

(() => {
  const dialog = find("live-repairs");
  const panel = find("signed-repairs-panel");
  const base = "/api/live-recipes";
  const limit = 4096;
  const states = {
    "registry-unavailable": "The signed repair registry could not be verified.",
    checking: "Checking the signed repair registry.",
    "bridge-unavailable": "Connect to a running game with the current Player Sync bridge to review an activation.",
    "revocation-pending": "The signed repair was revoked. Waiting for the game to confirm that it stopped.",
    active: "The running bridge confirms a signed repair is active.",
    revoked: "Player Sync has recorded a signed revocation.",
    expired: "The signed offer has expired.",
    empty: "Import a signed package or place it in the watched folder.",
    "target-mismatch": "The offer requires a different HUD Metrics build from the one currently verified.",
    available: "The signed offer matches the running build.",
  };
  const outcomes = {
    "awaiting-game": "Waiting for the running game.",
    "awaiting-f7": "Confirm the request in ModConfMenu.",
    applied: "The running game confirmed the change.",
    blocked: "The running game could not verify the change.",
    rejected: "The request was declined.",
    expired: "The request expired. Review it again if needed.",
    revoked: "The running game or signed offer changed during review.",
    unconfirmed: "The game did not confirm the outcome.",
  };
  let current = null;
  let review = null;
  let reading = false;
  let sending = false;
  let message = "";

  function offerRequest(operation) {
    if (operation === "activate" && current?.canActivate && current.offer) {
      return {
        operation, revision: current.offer.revision, digest: current.offer.digest, controlId: current.controlId,
      };
    }
    if (operation === "withdraw" && current?.canWithdraw) {
      return {
        operation, revision: current.activeRevision, digest: current.activeDigest, controlId: current.controlId,
      };
    }
    return null;
  }

  function reviewMatches() {
    if (!review) return false;
    const latest = offerRequest(review.operation);
    return Boolean(latest && latest.revision === review.revision && latest.digest === review.digest &&
      latest.controlId === review.controlId);
  }

  function render() {
    const offer = current?.offer;
    const operation = current?.operation;
    const status = states[current?.status] || "Checking the signed repair registry.";
    const active = current?.activeRevision ? " Active revision " + current.activeRevision + "." : "";
    const revoked = current?.revokedThrough ? " Revoked through revision " + current.revokedThrough + "." : "";
    setText("signed-repairs-status", status + active + revoked);
    const inbox = find("signed-repairs-inbox");
    setText("signed-repairs-offer-title", offer?.title || "");
    setText("signed-repairs-offer-details", offer ? [
      "Revision " + offer.revision, "HUD Metrics version " + offer.version,
      "Expires " + new Date(offer.expires * 1000).toLocaleString(),
    ].join(" · ") : "");
    setText("signed-repairs-offer-hash", offer ? "SHA-256 " + offer.sha256 : "");
    find("signed-repairs-offer").hidden = !offer;
    if (inbox.value !== (current?.inbox || "")) inbox.value = current?.inbox || "";
    find("signed-repairs-copy").disabled = !inbox.value;
    find("signed-repairs-import").disabled = sending || current?.status === "registry-unavailable";
    find("signed-repairs-activate").hidden = !current?.canActivate;
    find("signed-repairs-withdraw").hidden = !current?.canWithdraw;
    find("signed-repairs-review").hidden = !review;
    setText("signed-repairs-review-title", review ?
      (review.operation === "activate" ? "Activate" : "Withdraw") + " signed repair revision " + review.revision : "");
    find("signed-repairs-confirm").disabled = sending || !reviewMatches();
    const outdated = review && !reviewMatches() && !sending;
    setText("signed-repairs-feedback", message || (outdated ? "The game or offer changed. Cancel and review the current state." :
      outcomes[operation?.state] || ""));
  }

  async function refresh(force = false) {
    if (reading || !force && (!dialog.open || panel.hidden)) return;
    reading = true;
    try {
      current = await request(base);
    } catch (error) {
      message = error.message;
      current = null;
    } finally {
      reading = false;
      render();
    }
  }

  find("signed-repairs-tab").addEventListener("click", () => {
    message = "";
    void refresh(true);
  });
  dialog.addEventListener("close", () => {
    review = null;
    message = "";
  });
  find("signed-repairs-copy").addEventListener("click", async () => {
    const input = find("signed-repairs-inbox");
    try {
      await navigator.clipboard.writeText(input.value);
      message = "Repair folder path copied.";
    } catch {
      input.focus();
      input.select();
      message = "Copy the selected repair folder path.";
    }
    render();
  });
  find("signed-repairs-import").addEventListener("click", () => find("signed-repairs-file").click());
  find("signed-repairs-file").addEventListener("change", async event => {
    const input = event.currentTarget;
    const file = input.files[0];
    input.value = "";
    if (!file || sending) return;
    if (file.size === 0 || file.size > limit) {
      message = "Select a signed repair JSON file no larger than 4 KB.";
      render();
      return;
    }
    sending = true;
    review = null;
    message = "Checking the package signature.";
    render();
    try {
      const response = await fetch(base + "/import", {
        method: "POST", cache: "no-store", signal: AbortSignal.timeout(10000),
        headers: { "Content-Type": "application/json", "X-CSRF-Token": state?.csrf || "" },
        body: await file.arrayBuffer(),
      });
      const result = await response.json();
      if (!response.ok || !result.ok) throw new Error(result.error || "Player Sync could not import the signed package.");
      message = result.imported ? "Signed package recorded." : "This signed package was already recorded.";
    } catch (error) {
      message = error.message;
    } finally {
      sending = false;
      void refresh(true);
      render();
    }
  });
  for (const operation of ["activate", "withdraw"]) {
    find("signed-repairs-" + operation).addEventListener("click", () => {
      review = offerRequest(operation);
      message = "";
      render();
      if (review) find("signed-repairs-cancel").focus();
    });
  }
  find("signed-repairs-cancel").addEventListener("click", () => {
    const operation = review?.operation;
    review = null;
    message = "";
    render();
    const previous = operation && find("signed-repairs-" + operation);
    if (previous && !previous.hidden) previous.focus();
  });
  find("signed-repairs-confirm").addEventListener("click", async () => {
    if (sending || !reviewMatches()) return;
    sending = true;
    message = "";
    render();
    try {
      const operation = await mutate(base + "/operation", { ...review, consent: true });
      review = null;
      current = { ...current, canActivate: false, canWithdraw: false, operation };
    } catch (error) {
      message = error.message;
    } finally {
      sending = false;
      void refresh(true);
      render();
    }
  });

  setInterval(() => void refresh(), 1500);
})();
