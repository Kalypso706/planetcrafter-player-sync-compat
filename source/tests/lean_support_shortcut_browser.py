"""Confirm Diagnostics opens the support panel without starting a connection."""

import sys

from playwright.sync_api import expect, sync_playwright


ORIGIN, = sys.argv[1:]

with sync_playwright() as runner:
    browser = runner.chromium.launch()
    page = browser.new_page(viewport={"width": 1260, "height": 800})
    blocked = []
    local_peer_reads = []

    def check_request(route):
        req = route.request
        if not req.url.startswith(ORIGIN + "/") or (
            req.url == ORIGIN + "/api/repair-peer" and req.method != "GET"
        ):
            blocked.append(req.method)
            return route.abort()
        if req.url == ORIGIN + "/api/repair-peer":
            local_peer_reads.append(req.method)
        return route.continue_()

    page.route("**/*", check_request)
    page.goto(ORIGIN)
    advanced = page.get_by_role("button", name="Advanced Options", exact=True)
    advanced.click()
    diagnostics = page.get_by_text("Diagnostics", exact=True)
    diagnostics.click()
    shortcut = page.get_by_role("button", name="Open Remote support", exact=True)
    expect(shortcut).to_be_visible()
    assert not local_peer_reads, "Opening Diagnostics alone should only read the normal desktop state"
    shortcut.click()
    dialog = page.locator("#live-repairs")
    expect(dialog.get_by_role("heading", name="Remote support", exact=True)).to_be_visible()
    expect(dialog.get_by_role("button", name="Create host code")).to_be_disabled()
    expect(dialog.get_by_text("To receive help, open a hosted game and wait for Player Sync to verify it.")).to_be_visible()
    page.locator("#repairs-close").click()
    expect(shortcut).to_be_focused()

    page.get_by_role("button", name="Hide shortcut").click()
    expect(shortcut).to_be_hidden()
    page.reload()
    advanced.click()
    diagnostics.click()
    expect(shortcut).to_be_hidden()
    page.get_by_role("button", name="Use automatic setting").click()
    expect(shortcut).to_be_visible()
    assert local_peer_reads and not blocked
    browser.close()
