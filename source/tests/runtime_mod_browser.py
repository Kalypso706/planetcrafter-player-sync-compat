"""Exercise local runtime mod status without using a game or shared reports."""

import sys
from playwright.sync_api import expect, sync_playwright


with sync_playwright() as playwright:
    origin = sys.argv[1]
    browser = playwright.chromium.launch()
    page = browser.new_page()
    outbound = []

    def block_sharing(route):
        request = route.request
        if not request.url.startswith(origin + "/") or (
            request.method != "GET" and any("report" in segment or "game-error" in segment
                                           for segment in request.url.split("/"))
        ):
            outbound.append(request.method)
            return route.abort()
        return route.continue_()

    page.route("**/*", block_sharing)
    page.goto(origin)
    page.get_by_role("button", name="Advanced Options", exact=True).click()
    page.get_by_text("Diagnostics", exact=True).click()
    expect(page.locator("#runtime-mod-status")).to_have_text("Reported by the running game.")
    expect(page.locator("#workflow-reports")).not_to_be_checked()
    page.locator("#runtime-mod-details summary").click()
    expect(page.locator("#runtime-mod-rows")).to_contain_text("Inventory Stacking · Active · Setting off")
    expect(page.locator("#runtime-mod-changes")).to_contain_text("Setting turned off")
    page.locator("#runtime-last-error summary").click()
    expect(page.locator("#runtime-last-error-rows")).to_contain_text("Inventory Stacking · Active · Setting on")
    assert not outbound, outbound
    browser.close()
