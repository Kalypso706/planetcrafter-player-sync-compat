"""Two isolated desktop windows against the Go test's local relay."""

import sys
from playwright.sync_api import sync_playwright, expect

with sync_playwright() as playwright:
    browser = playwright.chromium.launch()
    player, helper = browser.new_page(), browser.new_page()
    errors = []
    for page, origin in zip((player, helper), sys.argv[1:], strict=True):
        page.set_default_timeout(15000)
        page.on("pageerror", lambda error: errors.append(type(error).__name__))
        page.goto(origin + "/#support")
        page.wait_for_function("typeof state !== 'undefined' && !!state?.csrf")
    player.click("#support-start")
    player.wait_for_selector("#support-invite")
    invite = player.input_value("#support-invite")
    assert invite.startswith("PSHELP-")
    helper.fill("#support-code", invite)
    helper.click("#support-join-button")
    player.wait_for_selector("#support-confirm")
    helper.wait_for_selector("#support-phrase")
    phrase = player.inner_text("#support-phrase")
    assert phrase and phrase == helper.inner_text("#support-phrase")
    assert not helper.is_visible("#support-send")
    player.click("#support-confirm")
    helper.select_option("#support-step", "manager")
    helper.click("#support-send")
    player.click("#support-decline")
    expect(helper.locator("#support-outcome")).to_contain_text("declined", timeout=15000)
    helper.select_option("#support-step", "activate")
    helper.click("#support-send")
    player.click("#support-review")
    player.wait_for_url("**/#overview")
    expect(helper.locator("#support-outcome")).to_contain_text("opened", timeout=15000)
    player.click("#support-end")
    expect(player.locator("#support-bar")).to_be_hidden()
    expect(helper.locator("#support-bar")).to_be_hidden(timeout=15000)
    assert not errors, errors
    browser.close()
