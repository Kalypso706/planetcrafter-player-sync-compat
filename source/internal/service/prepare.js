"use strict";

const invite = window.location.hash;
if (/^#[0-9a-f]{64}[A-Za-z0-9_-]{43}$/.test(invite)) {
  const link = window.location.origin + "/prepare" + invite;
  history.replaceState(null, "", "/prepare");
  const status = document.getElementById("status");
  const button = document.getElementById("copy-invite");
  status.textContent = "Copy the link, then select Use a preparation link in PlayerSync.";
  button.hidden = false;
  button.addEventListener("click", async () => {
    try {
      await navigator.clipboard.writeText(link);
      status.textContent = "Link copied. Paste it into Use a preparation link in PlayerSync.";
    } catch {
      const field = document.getElementById("invite");
      document.getElementById("manual-copy").hidden = false;
      field.value = link;
      field.focus();
      field.select();
      status.textContent = "Copy the selected link and paste it into PlayerSync.";
    }
  });
}
