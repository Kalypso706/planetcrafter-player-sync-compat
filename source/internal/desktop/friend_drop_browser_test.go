package desktop

import (
	"context"
	"net/http/httptest"
	"os"
	"os/exec"
	"testing"
	"time"
)

// Exercise the packaged lean UI and normal CSRF bootstrap. The paired
// transport and mod installation are verified separately.
func TestFriendDropBrowser(t *testing.T) {
	python := os.Getenv("PLAYER_SYNC_BROWSER_PYTHON")
	if python == "" {
		t.Skip("requires Playwright")
	}
	app := newPackExchangeTestApp(t, "")
	server := httptest.NewUnstartedServer(app.Handler())
	app.address = server.Listener.Addr().String()
	server.Start()
	defer server.Close()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, python, "-B", "-c", friendDropBrowserScript, server.URL)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("mod delivery browser trial failed: %v\n%s", err, out)
	}
}

const friendDropBrowserScript = `
import os
import sys
from pathlib import Path

from playwright.sync_api import expect, sync_playwright

origin = sys.argv[1]
shots = os.getenv("PLAYER_SYNC_DROP_SHOTS")
digest = "a" * 64
revision = "b" * 64
actions = []
vault_actions = []
external = []
game_open = True
review = {
    "name": "Example mod", "version": "1.2.3", "digest": digest,
    "files": ["plugins/Example.dll"], "dependencies": ["Example-Dependency-2.0.0"],
}
view = {"phase": "queued", "supportPatch": True, "review": review}
vault = {"status": "saved", "available": True, "enabled": True, "unlocked": True, "supportPatches": False}

with sync_playwright() as playwright:
    browser = playwright.chromium.launch()
    page = browser.new_page(viewport={"width": 1280, "height": 800})

    def route_request(route):
        incoming = route.request
        if not incoming.url.startswith(origin + "/"):
            external.append(incoming.url)
            route.abort()
            return
        endpoint = incoming.url.removeprefix(origin)
        if endpoint == "/api/state":
            response = route.fetch()
            state = response.json()
            state.update(game_open=game_open, game_state="running" if game_open else "closed")
            route.fulfill(response=response, json=state)
            return
        if endpoint == "/api/presence":
            route.fulfill(json={"phase": "waitingSteam", "peers": []})
            return
        if endpoint == "/api/mod-manager":
            route.fulfill(json={"prepared": True, "busy": game_open, "name": "Personal test profile", "revision": revision})
            return
        if endpoint == "/api/suggestions":
            route.fulfill(json={"pending": 0, "rows": []})
            return
        if endpoint == "/api/profile-vault":
            if incoming.method == "POST":
                assert incoming.headers.get("x-csrf-token")
                action = incoming.post_data_json["action"]
                assert action in {"support-patches-on", "support-patches-off"}
                vault_actions.append(action)
                vault.update(supportPatches=action == "support-patches-on")
            route.fulfill(json=vault)
            return
        if endpoint != "/api/friend-drop":
            route.continue_()
            return
        if incoming.method == "POST":
            assert incoming.headers.get("x-csrf-token")
            change = incoming.post_data_json
            actions.append(change)
            if change["action"] == "install":
                assert not game_open, "Installing while game is active"
            else:
                assert change["action"] == "dismiss", "The browser performed a transfer action"
            view.clear()
            view.update(phase="idle")
        route.fulfill(json=view)

    page.route("**/*", route_request)
    page.goto(origin)
    header = page.locator(".masthead")
    expect(header.get_by_role("button", name="Inbox", exact=True)).to_have_count(0)
    expect(header.get_by_role("button", name="Send", exact=True)).to_have_count(0)
    expect(page.locator("[id^='friend-drop-']")).to_have_count(0)
    opener = header.get_by_role("button", name="Suggested Mods and Patches", exact=True)
    opener.click()
    dialog = page.get_by_role("dialog", name="Suggested Mods and Patches")
    expect(dialog.get_by_role("heading", name="Example mod 1.2.3")).to_have_count(0)
    expect(dialog.get_by_role("button", name="Enable sharing")).to_have_count(0)

    view.clear()
    view.update(phase="received", review=review, installAvailable=False)
    expect(dialog.get_by_role("heading", name="Example mod 1.2.3")).to_be_visible(timeout=9000)
    dialog.get_by_text("Package details", exact=True).click()
    expect(dialog.get_by_role("listitem").filter(has_text="plugins/Example.dll")).to_be_visible()
    expect(dialog.get_by_role("button", name="Install", exact=True)).to_be_disabled()
    assert not actions

    game_open = False
    view.update(installAvailable=True)
    expect(dialog.get_by_text("Installs into Personal test profile.")).to_be_visible(timeout=9000)
    if shots:
        dialog.screenshot(path=str(Path(shots) / "suggested-delivered-mod.png"))
    dialog.get_by_role("button", name="Install", exact=True).click()
    expect(dialog.get_by_text("Installation requested. Check Mods for the result.")).to_be_visible()
    assert actions == [{"action": "install", "digest": digest, "revision": revision}]

    view.update(phase="received", review=review, installAvailable=True)
    expect(dialog.get_by_role("heading", name="Example mod 1.2.3")).to_be_visible(timeout=9000)
    dialog.get_by_role("button", name="Dismiss", exact=True).click()
    expect(dialog.get_by_role("heading", name="Example mod 1.2.3")).to_have_count(0)
    assert actions[-1] == {"action": "dismiss"}
    dialog.get_by_role("button", name="Close suggested mods and patches").click()
    expect(opener).to_be_focused()

    page.get_by_role("button", name="Advanced Options", exact=True).click()
    page.locator("#vault-settings-open").click()
    settings = page.get_by_role("dialog", name="Saved mod profiles")
    permission = settings.get_by_label("Allow automatic support patches")
    expect(permission).to_be_visible()
    expect(permission).not_to_be_checked()
    assert not vault_actions
    assert "Requires profile saving and multiplayer mod sharing" in settings.inner_text()
    permission.click()
    expect(permission).to_be_checked()
    permission.click()
    expect(permission).not_to_be_checked()
    assert vault_actions == ["support-patches-on", "support-patches-off"]
    settings.get_by_role("button", name="Close saved mod profiles").click()

    page.set_viewport_size({"width": 410, "height": 750})
    expect(opener).to_be_visible()
    assert page.evaluate("document.documentElement.scrollWidth === innerWidth")
    assert not external, external
    browser.close()
`
