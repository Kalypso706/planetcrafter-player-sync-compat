"""Local GUI check for review and approval of a staged signed repair."""
import sys

from playwright.sync_api import expect, sync_playwright


with sync_playwright() as playwright:
    origin = sys.argv[1]
    browser = playwright.chromium.launch()
    page = browser.new_page()
    requests = []
    external = []

    def record(route):
        request = route.request
        if not request.url.startswith(origin + "/"):
            external.append(request.url)
            return route.abort()
        if request.url.endswith("/api/live-recipes/operation"):
            requests.append(request.post_data_json)
        return route.continue_()

    page.route("**/*", record)
    page.goto(origin)
    page.get_by_role("button", name="Advanced Options", exact=True).click()
    page.get_by_role("button", name="Repairs", exact=True).click()
    page.get_by_role("button", name="Signed repairs", exact=True).click()
    expect(page.get_by_text("The signed offer matches the running build.")).to_be_visible()
    expect(page.get_by_text("HUD Metrics power readout guard", exact=True)).to_be_visible()
    assert not requests
    activate = page.get_by_role("button", name="Review activation", exact=True)
    activate.click()
    expect(page.get_by_text("Activate signed repair revision 4", exact=True)).to_be_visible()
    assert not requests
    panel = page.locator("#signed-repairs-panel")
    panel.get_by_role("button", name="Cancel", exact=True).click()
    expect(activate).to_be_focused()
    assert not requests
    activate.click()
    panel.get_by_role("button", name="Send to game", exact=True).click()
    expect(panel.get_by_text("Waiting for the running game.", exact=True)).to_be_visible()
    assert len(requests) == 1 and requests[0]["consent"] and requests[0]["revision"] == 4, requests
    assert not external, external
    browser.close()
