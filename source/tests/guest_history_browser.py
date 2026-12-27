"""Exercise the actual desktop's Advanced Options history with simulated guest records."""

import sys

from playwright.sync_api import Error, expect, sync_playwright

origin = sys.argv[1]
history_endpoint = origin + "/api/guest-session/history"

prepared = {
    "started_at": "2026-10-18T06:01:00Z",
    "updated_at": "2026-10-18T06:03:45Z",
    "source": "Session code",
    "result": "Ready",
    "mods": 1,
    "cached_files": 0,
    "total_files": 0,
    "code": "private-session-code",
}
joined = {
    "started_at": "2026-10-18T07:45:00Z",
    "updated_at": "2026-10-18T07:51:00Z",
    "source": "Steam friend",
    "result": "Joined",
    "mods": 3,
    "cached_files": 2,
    "total_files": 2,
    "peer_id": "private-peer-id",
    "identifiers": ["/private/file.dll"],
}

with sync_playwright() as runner:
    browser = runner.chromium.launch()
    page = browser.new_page(viewport={"width": 1184, "height": 798})
    page.clock.install()
    page.set_default_timeout(5000)
    role = "unassigned"
    mode = "empty"
    faults = []
    reads = []
    held = []

    page.on("pageerror", lambda error: faults.append(type(error).__name__))

    def route_app(route):
        request = route.request
        if not request.url.startswith(origin + "/"):
            faults.append("unexpected external request")
            route.abort()
            return
        if request.url == history_endpoint:
            reads.append(request.method)
            if request.method != "GET":
                route.abort()
                return
            if mode == "held":
                held.append(route)
                return
            if mode == "busy":
                route.fulfill(status=429, json={"error": "/private/cache"})
                return
            if mode == "invalid":
                route.fulfill(json={"sessions": [{**joined, "source": "<b>private-name</b>"}]})
                return
            sessions = {
                "empty": [],
                "full": [prepared, joined],
                "pruned": [{**joined, "cached_files": 1}],
            }
            route.fulfill(json={"sessions": sessions[mode]})
            return
        if request.url == origin + "/api/state":
            response = route.fetch()
            view = response.json()
            view.update(
                lifecycle={"role": role, "phase": "hosting" if role == "host" else "idle"},
                game_open=role == "host",
                game_state="running" if role == "host" else "closed",
            )
            route.fulfill(response=response, json=view)
            return
        route.continue_()

    page.route("**/*", route_app)
    page.goto(origin)
    expect(page.locator("#connection")).to_have_class("connection online")
    advanced = page.get_by_role("button", name="Advanced Options", exact=True)
    history = page.locator("#guest-history")
    summary = history.locator("summary")
    status = history.locator("#guest-history-status")
    entries = history.locator("#guest-history-entries")
    refresh = page.get_by_role("button", name="Refresh history", exact=True)
    expect(advanced).to_have_attribute("aria-expanded", "false")
    expect(history).to_be_hidden()
    page.clock.fast_forward(4500)
    assert not reads

    advanced.press("Enter")
    expect(summary).to_be_visible()
    assert history.get_attribute("open") is None
    page.clock.fast_forward(4500)
    assert not reads
    summary.press("Enter")
    expect(status).to_have_text("No guest sessions recorded yet.")
    expect(entries).to_be_hidden()
    assert reads == ["GET"]

    mode = "full"
    refresh.press("Enter")
    expect(entries.locator("li")).to_have_count(2)
    expect(entries.locator("li").nth(0)).to_contain_text("Steam friend · Joined")
    expect(entries.locator("li").nth(0)).to_contain_text("3 mods · 2 of 2 files verified in cache")
    expect(entries.locator("li").nth(0).locator("time")).to_have_attribute("datetime", "2026-10-18T07:45:00.000Z")
    expect(entries.locator("li").nth(1)).to_contain_text("Session code · Prepared")
    expect(entries.locator("li").nth(1)).to_contain_text("1 mod · No reusable files recorded")
    for private in ("private-peer-id", "private-session-code", "/private/file.dll"):
        assert private not in entries.inner_html()
    expect(refresh).to_be_focused()
    page.clock.fast_forward(4500)
    assert reads == ["GET", "GET"]

    mode = "held"
    with page.expect_request(history_endpoint):
        refresh.click()
    expect(refresh).to_have_attribute("aria-disabled", "true")
    refresh.dispatch_event("click")
    expect(status).to_contain_text("Checking guest sessions")
    # Hide the section while the server response for the old state is pending.
    role = "host"
    page.clock.fast_forward(1500)
    expect(history).to_be_hidden()
    expect(entries.locator("li")).to_have_count(0)
    assert len(held) == 1 and len(reads) == 3, reads
    try:
        held.pop().fulfill(json={"sessions": [prepared]})
    except Error:
        # Chromium can discard the request as soon as the signal is aborted.
        pass
    page.clock.fast_forward(4500)
    assert len(reads) == 3

    mode = "pruned"
    role = "unassigned"
    page.clock.fast_forward(1500)
    expect(entries.locator("li")).to_have_count(1)
    expect(entries).to_contain_text("1 of 2 files verified in cache")
    expect(entries).not_to_contain_text("Session code")
    assert len(reads) == 4

    mode = "busy"
    refresh.click()
    expect(status).to_have_text("Cached files are being checked. Try refreshing in a moment.")
    expect(entries).to_be_hidden()
    mode = "invalid"
    refresh.click()
    expect(status).to_have_text("Guest session history is unavailable. Try refreshing.")
    expect(entries).to_be_hidden()
    assert "private-name" not in history.inner_html()
    assert "/private/cache" not in history.inner_html()

    advanced.press("Enter")
    expect(history).to_be_hidden()
    assert len(reads) == 6 and all(method == "GET" for method in reads), reads
    assert not faults, faults
    browser.close()
