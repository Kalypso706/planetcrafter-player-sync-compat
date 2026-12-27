"""Exercise real launch recovery for an explicitly selected manual installation."""

import sys
from playwright.sync_api import sync_playwright, expect

with sync_playwright() as playwright:
    browser = playwright.chromium.launch()
    page = browser.new_page(viewport={"width": 1184, "height": 798})
    errors = []
    page.on("pageerror", lambda error: errors.append(type(error).__name__))
    page.set_default_timeout(10000)
    page.goto(sys.argv[1])
    panel = page.locator("[data-launch]")
    expect(page.locator("#play-role")).to_have_count(0)
    expect(page.locator("#session-role")).to_contain_text("Unassigned")
    panel.get_by_role("button", name="Play", exact=True).click()
    expect(panel).to_contain_text("ModConfMenu.dll")
    expect(page.locator("#setup-help").get_by_role("link", name="Get ModConfMenu")).to_have_attribute(
        "href", "https://www.nexusmods.com/planetcrafter/mods/300")
    panel.get_by_role("button", name="Check launch", exact=True).click()
    expect(panel).to_contain_text("passed preflight")
    assert not errors, errors
    browser.close()
