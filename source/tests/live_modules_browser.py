"""Exercise local module import, review, stale requests, and withdrawal."""
import json
import sys
import time

from playwright.sync_api import expect, sync_playwright


def module(module_id, status, **fields):
    return {
        "id": module_id,
        "target": "example." + module_id,
        "version": "2.1",
        "sha256": "a" * 64,
        "moduleSha256": "b" * 64,
        "entry": "Example.Cleanup",
        "summary": "Release the event subscription when the container closes.",
        "expires": int(time.time()) + 3600,
        "revision": 4,
        "digest": "c" * 64,
        "status": status,
        **fields,
    }


with sync_playwright() as playwright:
    origin = sys.argv[1]
    browser = playwright.chromium.launch()
    page = browser.new_page()
    issued = []
    imports = []
    outside = []
    storage = module("storage-fix", "available", canActivate=True)
    rover = module("rover-fix", "active", activeRevision=2, activeDigest="e" * 64, canWithdraw=True)
    view = {"status": "ready", "controlId": "test-world", "modules": [storage, rover]}

    def route_request(route):
        request = route.request
        if not request.url.startswith(origin + "/"):
            outside.append(request.url)
            return route.abort()
        if request.url == origin + "/api/live-modules":
            return route.fulfill(status=200, json=view)
        if request.url == origin + "/api/live-modules/import":
            assert request.method == "POST"
            assert request.headers["x-csrf-token"]
            assert request.headers["content-type"].startswith("multipart/form-data; boundary=")
            imports.append(request.post_data_buffer)
            return route.fulfill(status=200, json={"ok": True, "imported": True})
        if request.url == origin + "/api/live-modules/operation":
            action = request.post_data_json
            assert request.headers["x-csrf-token"]
            issued.append(action)
            view["operation"] = {
                "repairId": action["id"],
                "moduleDigest": action["digest"],
                "state": "awaiting-f7",
            }
            return route.fulfill(status=202, json=view["operation"])
        return route.continue_()

    page.route("**/*", route_request)
    page.goto(origin)
    page.get_by_role("button", name="Advanced Options", exact=True).click()
    page.get_by_role("button", name="Repairs", exact=True).click()
    page.get_by_role("button", name="Repair modules", exact=True).click()
    panel = page.locator("#live-modules-panel")
    expect(panel.get_by_text("Matches the running mod", exact=True)).to_be_visible()
    activate = panel.get_by_role("button", name="Review activation for storage-fix")
    withdraw = panel.get_by_role("button", name="Review withdrawal for rover-fix")
    expect(panel.get_by_text("Active · Active revision 2", exact=True)).to_be_visible()
    activate.click()
    expect(panel.get_by_text("Activate storage-fix revision 4", exact=True)).to_be_visible()
    cancel = panel.get_by_role("button", name="Cancel", exact=True)
    cancel.click()
    expect(activate).to_be_focused()
    assert not issued

    activate.click()
    storage.update(revision=5, digest="d" * 64)
    send = panel.get_by_role("button", name="Send to game", exact=True)
    expect(send).to_be_disabled(timeout=5000)
    expect(panel.get_by_text("The game or repair changed. Cancel and review the current state.")).to_be_visible()
    assert not issued
    cancel.click()

    panel.get_by_text("Import a signed module", exact=True).click()
    expect(panel.get_by_text("A repair module runs code with the game's permissions.", exact=False)).to_be_visible()
    manifest = panel.get_by_label("Signed manifest (.json)")
    dll = panel.get_by_label("Repair module (.dll)")
    submit = panel.get_by_role("button", name="Verify and import")
    manifest.set_input_files({"name": "repair.json", "mimeType": "application/json", "buffer": json.dumps({}).encode()})
    dll.set_input_files({"name": "large.dll", "mimeType": "application/octet-stream", "buffer": b"x" * (512 * 1024 + 1)})
    submit.click()
    expect(panel.get_by_text("Select a repair DLL no larger than 512 KB.")).to_be_visible()
    assert not imports
    dll.set_input_files({"name": "repair.dll", "mimeType": "application/octet-stream", "buffer": b"fixture"})
    submit.click()
    expect(panel.get_by_text("Signed package recorded.", exact=True)).to_be_visible()
    assert len(imports) == 1 and b'name="manifest";' in imports[0] and b'name="module";' in imports[0]
    assert not issued

    panel.get_by_text("Import a signed module", exact=True).click()
    manifest.set_input_files({"name": "revoke.json", "mimeType": "application/json", "buffer": b"{}"})
    submit.click()
    expect(submit).to_be_hidden()
    assert len(imports) == 2 and b'name="manifest";' in imports[1] and b'name="module";' not in imports[1]
    assert not issued

    activate.click()
    expect(panel.get_by_text("Activate storage-fix revision 5", exact=True)).to_be_visible()
    view["controlId"] = "replacement-world"
    expect(send).to_be_disabled(timeout=5000)
    cancel.click()
    activate.click()
    send.click()
    expect(panel.get_by_text("storage-fix · Confirm the request in ModConfMenu.", exact=True)).to_be_visible()
    assert issued == [{
        "id": "storage-fix",
        "operation": "activate",
        "revision": 5,
        "digest": "d" * 64,
        "controlId": "replacement-world",
        "consent": True,
    }], issued

    withdraw.click()
    expect(panel.get_by_text("Withdraw rover-fix revision 2", exact=True)).to_be_visible()
    send.click()
    expect(panel.get_by_text("rover-fix · Confirm the request in ModConfMenu.", exact=True)).to_be_visible()
    assert len(issued) == 2 and issued[1] == {
        "id": "rover-fix",
        "operation": "withdraw",
        "revision": 2,
        "digest": "e" * 64,
        "controlId": "replacement-world",
        "consent": True,
    }, issued
    assert not outside, outside
    browser.close()
