"""Verify profile saving consent, snapshots, reason editing and deletion in the desktop."""
import sys
import time

from playwright.sync_api import expect, sync_playwright


with sync_playwright() as playwright:
    origin = sys.argv[1]
    browser = playwright.chromium.launch()
    page = browser.new_page()
    actions = []
    external = []
    seen = int(time.time() * 1000)
    example = {
        "id": "example.storage",
        "version": "2.1.0",
        "installed": 2,
        "managerEnabled": 2,
        "loaded": 2,
        "active": 1,
        "enabled": 1,
        "observedAt": seen,
        "reason": "unknown",
        "reasonSource": "unknown",
        "settings": [{"section": "General", "key": "Enabled", "type": "bool", "value": "false"}],
        "lastUsed": {
            "at": seen - 10000, "version": "2.1.0", "active": 2, "enabled": 2,
            "settings": [{"section": "General", "key": "Enabled", "type": "bool", "value": "true"}],
        },
    }
    profile = {
        "id": "a" * 64,
        "manager": "vortex",
        "observedAt": seen,
        "lastPlayedAt": seen,
        "mods": [example],
    }
    view = {"available": True, "enabled": False, "unlocked": False, "status": "disabled", "profiles": []}

    def request(route):
        incoming = route.request
        if not incoming.url.startswith(origin + "/"):
            external.append(incoming.url)
            return route.abort()
        if incoming.url != origin + "/api/profile-vault":
            return route.continue_()
        if incoming.method == "POST":
            assert incoming.headers["x-csrf-token"]
            change = incoming.post_data_json
            actions.append(change)
            if change["action"] == "enable":
                view.update(enabled=True, status="locked")
            elif change["action"] == "disable":
                view.update(enabled=False, status="disabled", profiles=[])
            elif change["action"] == "delete":
                view.update(enabled=False, status="deleted", profiles=[], reference="")
            elif change["action"] == "refresh":
                view.update(status="saved", profiles=[profile])
            elif change["action"] == "reason":
                example.update(reason=change["reason"], reasonSource="manual")
            else:
                raise AssertionError(change)
        return route.fulfill(status=200, json=view)

    page.route("**/*", request)
    page.goto(origin)
    page.get_by_role("button", name="Advanced Options", exact=True).click()
    settings = page.locator("#vault-settings-open")
    settings.click()
    dialog = page.get_by_role("dialog", name="Saved mod profiles")
    expect(dialog.get_by_text("authorized Player Sync support staff can read", exact=False)).to_be_visible()
    expect(dialog.get_by_text("after 180 days", exact=False)).to_be_visible()
    assert not actions

    dialog.get_by_role("button", name="Enable profile saving").click()
    expect(dialog.get_by_text("Waiting for secure storage.", exact=False)).to_be_visible()
    assert actions == [{"action": "enable"}]
    view.update(unlocked=True, status="saved", profiles=[profile], reference="b" * 64)
    expect(dialog.get_by_label("Support reference")).to_have_value("b" * 64, timeout=7500)
    expect(dialog.get_by_label("Saved profile", exact=True)).to_have_value(profile["id"])
    expect(dialog.get_by_role("option", name="Vortex profile 1")).not_to_have_text(profile["id"])
    row = dialog.get_by_role("listitem").filter(has_text=example["id"])
    expect(row.get_by_text("Inactive in game", exact=False)).to_be_visible()
    row.get_by_text("example.storage · 2.1.0", exact=True).click()
    row.get_by_text("Saved settings", exact=True).click()
    row.get_by_text("Settings last observed in game", exact=True).click()
    expect(row.get_by_text("false", exact=True)).to_be_visible()
    expect(row.get_by_text("true", exact=True)).to_be_visible()
    row.get_by_label("Why this mod was disabled").select_option("preference")
    row.get_by_role("button", name="Save reason").click()
    expect(dialog.get_by_text("Disable reason queued for saving.", exact=True)).to_be_visible()
    expect(row.get_by_text("Player preference · Player recorded", exact=True)).to_be_visible()
    assert actions[-1] == {"action": "reason", "profileId": profile["id"], "modId": example["id"], "reason": "preference"}

    dialog.get_by_label("Filter mods").fill("nonexistent")
    expect(dialog.get_by_text("No matching mods.", exact=True)).to_be_visible()
    dialog.get_by_label("Filter mods").fill("")
    dialog.get_by_role("button", name="Save current profile").click()
    expect(dialog.get_by_role("button", name="Save current profile")).to_be_enabled()
    assert actions[-1] == {"action": "refresh"}
    dialog.get_by_role("button", name="Close saved mod profiles").click()
    expect(settings).to_be_focused()
    expect(page.locator("#vault-reference-value")).to_have_value("")
    expect(page.locator("#vault-mods li")).to_have_count(0)

    page.get_by_role("button", name="Mods", exact=True).click()
    mods = page.get_by_role("dialog", name="Mod Manager")
    mods.get_by_role("button", name="Saved mod profiles").click()
    expect(dialog.get_by_label("Saved profile", exact=True)).to_have_value(profile["id"])
    dialog.get_by_role("button", name="Stop saving").click()
    expect(dialog.get_by_text("Automatic profile saving is off.")).to_be_visible()
    expect(dialog.get_by_label("Support reference")).to_have_value("b" * 64)
    assert actions[-1] == {"action": "disable"}

    dialog.get_by_role("button", name="Delete server copy").click()
    dialog.get_by_role("button", name="Cancel", exact=True).click()
    assert actions[-1] == {"action": "disable"}
    dialog.get_by_role("button", name="Delete server copy").click()
    dialog.get_by_role("button", name="Delete saved profiles").click()
    expect(dialog.get_by_text("The server copy was deleted.", exact=True)).to_be_visible()
    expect(dialog.get_by_label("Support reference")).to_have_value("")
    assert actions[-1] == {"action": "delete"}
    dialog.get_by_role("button", name="Close saved mod profiles").click()
    expect(mods.get_by_role("button", name="Saved mod profiles")).to_be_focused()
    assert len(actions) == 5, actions
    assert not external, external
    browser.close()
