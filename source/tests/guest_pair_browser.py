"""Two independent desktop clients, no access to the real game or account."""

import sys
from playwright.sync_api import sync_playwright, expect


def session_action(page, body):
    return page.evaluate("""async (body) => {
        const state = await fetch("/api/state").then(response => response.json());
        const response = await fetch("/api/guest-session", {
            method: "POST",
            headers: { "Content-Type": "application/json", "X-CSRF-Token": state.csrf },
            body: JSON.stringify(body)
        });
        if (!response.ok) throw new Error("Test session request failed");
        return response.json();
    }""", body)


with sync_playwright() as playwright:
    browser = playwright.chromium.launch()
    host, guest = browser.new_page(), browser.new_page()
    errors = []
    for page, origin in zip((host, guest), sys.argv[1:], strict=True):
        page.on("pageerror", lambda e: errors.append(type(e).__name__))
        page.set_default_timeout(20000)
        page.goto(origin)
    # The legacy session API still supports existing callers. The ordinary
    # desktop no longer exposes its code entry points.
    expect(host.locator("#guest-session-host-code")).to_have_count(0)
    expect(guest.locator("#guest-session-join")).to_have_count(0)
    invite = session_action(host, {"action": "create"})["code"]
    assert invite.startswith("S2-")
    session_action(guest, {"action": "join", "code": invite})
    guest.get_by_role("button", name="Review mods", exact=True).click()
    approve = guest.get_by_role("button", name="Approve and sync", exact=True)
    expect(approve).to_be_visible(timeout=20000)
    expect(guest.locator("[data-launch] .primary")).to_be_disabled()
    share = guest.get_by_role("checkbox", name="Share loaded mod IDs", exact=False)
    expect(share).to_be_checked()
    expect(approve).to_be_enabled()
    with guest.expect_response(lambda response: response.url.endswith("/api/guest-session") and
                               response.request.method == "POST") as approval:
        approve.click()
    assert approval.value.request.post_data_json["shareManifest"] is True
    for page in (host, guest):
        expect(page.locator("dialog[open]")).to_have_count(0, timeout=20000)
        play = page.locator("[data-launch]").get_by_role("button", name="Play", exact=True)
        expect(play).to_be_enabled(timeout=20000)
        with page.expect_response("**/api/launch") as response:
            play.click()
        payload = response.value.request.post_data_json
        assert payload["guest"] is (page is guest)
        assert payload["play"] is True and payload["dryRun"] is False
        assert payload["generation"]
        assert response.value.json()["status"] == "requested"
    assert not errors, errors
    browser.close()
