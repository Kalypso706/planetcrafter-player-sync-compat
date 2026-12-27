"""Exercise the embedded Mod Manager against local, deterministic responses."""

import hashlib
import io
import json
import os
import sys
from email import policy
from email.parser import BytesParser
from pathlib import Path
from zipfile import ZipFile

from playwright.sync_api import expect, sync_playwright


def package(package_id, name, enabled=True, protected=False):
    return {
        "id": package_id, "name": name, "version": "1.0.0",
        "files": [name + ".dll"], "enabled": enabled, "protected": protected,
        "reason": "Required for Player Sync" if protected else "",
    }


def setting(setting_id, mod, key, value, kind, category="setting", **details):
    return {
        "id": setting_id, "mod": mod, "section": "Options", "key": key,
        "value": value, "kind": kind, "category": category, **details,
    }


class Manager:
    def __init__(self, csrf):
        self.csrf = csrf
        self.gets = 0
        self.posts = []
        self.reject_next_edit = False
        self.revision = 1
        self.view = {
            "name": "WinLab editable profile", "prepared": False, "busy": False,
            "can_play": False, "message": "Prepare a profile to manage mods.",
            "packages": [], "settings": [], "warnings": [],
        }
        stream = io.BytesIO()
        with ZipFile(stream, "w") as archive:
            archive.writestr("FixtureMod.dll", b"browser fixture DLL")
        self.zip = stream.getvalue()
        self.digest = hashlib.sha256(self.zip).hexdigest()

    def respond(self, route, **overlay):
        route.fulfill(json={**self.view, "revision": str(self.revision), **overlay})

    def handle(self, route):
        if route.request.method == "GET":
            self.gets += 1
            return self.respond(route)
        assert route.request.method == "POST", route.request.method
        assert route.request.headers.get("x-csrf-token") == self.csrf
        content_type = route.request.headers["content-type"]
        if content_type.startswith("multipart/form-data"):
            wire = b"Content-Type: " + content_type.encode("ascii") + b"\r\n\r\n"
            message = BytesParser(policy=policy.default).parsebytes(wire + route.request.post_data_buffer)
            fields = {
                part.get_param("name", header="content-disposition"): part.get_payload(decode=True)
                for part in message.iter_parts()
            }
            assert fields.pop("file") == self.zip
            body = {key: value.decode("utf-8") for key, value in fields.items()}
        else:
            body = route.request.post_data_json
        assert body["revision"] == str(self.revision), body
        action = body["action"]
        self.posts.append(body)
        assert not self.view["busy"], body
        packages = self.view["packages"]
        if action == "review":
            return self.respond(route, review={
                "name": "FixtureMod", "digest": self.digest, "files": ["FixtureMod.dll"],
            })
        if action == "prepare":
            self.view.update(
                prepared=True, can_play=True, message="Editable profile ready",
                packages=[
                    package("bridge", "Player Sync", protected=True),
                    package("scan", "Resource Scan"),
                    package("mining", "AutoMine"),
                    package("stacking", "Inventory Stacking"),
                    package("containers", "Craft From Containers"),
                    package("storage", "Storage Customization"),
                    package("vehicle", "Better Vehicle Handling", enabled=False),
                    package("store", "Quick Store"),
                ],
                settings=[
                    setting("range", "Resource Scan", "MaxRange", "100", "number", min="1", max="300"),
                    setting("scan-choice", "Resource Scan", "ScanChoice", "Choice 0", "choice",
                            options=[f"Choice {index}" for index in range(339)]),
                    *[
                        setting(f"extra-{index}", "Resource Scan", f"Option{index}", "true", "bool")
                        for index in range(40)
                    ],
                    setting("scan-key", "Resource Scan", "ScanKey", "V", "text", "binding",
                            status="conflict", reason="Also used by AutoMine"),
                    setting("mine-key", "AutoMine", "AutoMineKey", "V", "text", "binding",
                            status="conflict", reason="Also used by Resource Scan"),
                    setting("fixed-key", "Game", "Inventory", "Tab", "text", "binding", read_only=True),
                    setting("guard", "Player Sync", "PreferInventoryStackingCraft", "true", "bool", "guard"),
                ],
            )
        elif action == "install":
            assert body["digest"] == self.digest
            packages.append(package("installed", "FixtureMod"))
        elif action in ("enable", "disable", "remove"):
            target = next(row for row in packages if row["id"] == body["id"])
            assert not target["protected"], body
            if action == "remove":
                packages.remove(target)
            else:
                target["enabled"] = action == "enable"
        elif action == "set":
            if self.reject_next_edit:
                self.reject_next_edit = False
                return route.fulfill(status=409, json={"error": "The profile changed. Refresh and try again."})
            row = next(row for row in self.view["settings"] if row["id"] == body["id"])
            assert not row.get("read_only")
            row["value"] = body["value"]
            if row["id"] == "scan-key" and row["value"] != "V":
                for binding in self.view["settings"]:
                    if binding["id"] in ("scan-key", "mine-key"):
                        binding.update(status="", reason="")
        elif action == "play":
            self.view.update(busy=True, can_play=False, message="Game running. Change settings with F7.")
        else:
            raise AssertionError(f"Unexpected action: {body}")
        self.revision += 1
        return self.respond(route)


origin, = sys.argv[1:]
manager = Manager(sys.stdin.read())
with sync_playwright() as runner:
    browser = runner.chromium.launch()
    page = browser.new_page(viewport={"width": 1260, "height": 800})
    page.set_default_timeout(5000)
    faults = []
    page.on("pageerror", lambda error: faults.append(str(error)))

    def route_request(route):
        url = route.request.url
        if not url.startswith(origin + "/"):
            faults.append("external request")
            return route.abort()
        endpoint = url.split("?", 1)[0]
        if endpoint == origin + "/api/state":
            response = route.fetch()
            state = response.json()
            state["game_open"] = manager.view["busy"]
            state["game_state"] = "running" if state["game_open"] else "closed"
            return route.fulfill(response=response, json=state)
        if endpoint == origin + "/api/mod-manager":
            try:
                return manager.handle(route)
            except (AssertionError, KeyError, TypeError) as exc:
                faults.append(str(exc))
                return route.fulfill(status=400, json={"error": "Unexpected browser request"})
        return route.continue_()

    page.route("**/*", route_request)
    page.goto(origin)
    dialog = page.get_by_role("dialog", name="Mod Manager")
    open_manager = page.get_by_role("button", name="Mods", exact=True)
    open_manager.click()
    expect(dialog).to_be_visible()
    expect(dialog.locator("#mod-manager-profile")).to_contain_text("WinLab editable profile")
    dialog.locator("#mod-manager-prepare").click()
    expect(dialog.get_by_text("Resource Scan", exact=True)).to_be_visible()

    def check_window_fit():
        box = dialog.bounding_box()
        assert box is not None, "Mod Manager should be visible"
        assert box["x"] >= 0 and box["y"] >= 0, box
        assert box["x"] + box["width"] <= 1261 and box["y"] + box["height"] <= 801, box
        expect(dialog.locator("#mod-manager-refresh")).to_be_in_viewport()
        expect(dialog.locator("#mod-manager-close")).to_be_in_viewport()
        assert dialog.evaluate("(el) => el.scrollWidth - el.clientWidth") <= 1

    def package_row(package_id):
        return dialog.locator(f"[data-package-id='{package_id}']")

    def setting_row(setting_id):
        return dialog.locator(f"[data-setting-id='{setting_id}']")

    def tab(name):
        dialog.locator(f"[data-mm-tab='{name}']").click()

    def save_screenshot(name):
        directory = os.environ.get("PLAYER_SYNC_MOD_MANAGER_SCREENSHOT_DIR")
        if directory:
            with (Path(directory) / name).open("xb") as screenshot:
                screenshot.write(page.screenshot(animations="disabled"))

    check_window_fit()
    save_screenshot("mod-manager-packages.png")
    bridge = package_row("bridge")
    expect(bridge).to_be_visible()
    assert not any(
        button.is_enabled()
        for label in ("Enable", "Disable", "Remove")
        for button in bridge.get_by_role("button", name=label, exact=True).all()
    )
    scan = package_row("scan")
    search = dialog.get_by_role("searchbox", name="Filter mods or settings")
    search.fill("Resource Scan")
    expect(scan).to_be_visible()
    expect(bridge).to_have_count(0)
    search.clear()
    expect(bridge).to_be_visible()
    scan.get_by_role("button", name="Disable", exact=True).click()
    scan.get_by_role("button", name="Enable", exact=True).click()
    expect(scan.get_by_role("button", name="Disable", exact=True)).to_be_enabled()

    chooser = dialog.locator("#mod-manager-choose-zip")
    review = dialog.locator("#mod-manager-review")
    for decision in ("cancel", "confirm"):
        with page.expect_file_chooser() as selection:
            chooser.click()
        selection.value.set_files({
            "name": "fixture.zip", "mimeType": "application/zip", "buffer": manager.zip,
        })
        expect(review).to_contain_text("FixtureMod")
        expect(review).to_contain_text(manager.digest)
        assert manager.posts[-1]["action"] == "review"
        expect(package_row("installed")).to_have_count(0)
        check_window_fit()
        review.locator(f"#mm-review-{decision}").click()
    upload = package_row("installed")
    expect(upload).to_be_visible()
    upload.get_by_role("button", name="Remove", exact=True).click()
    expect(review).to_contain_text("FixtureMod")
    assert manager.posts[-1]["action"] == "install"
    review.locator("#mm-review-confirm").click()
    expect(upload).to_have_count(0)

    tab("settings")
    settings = dialog.locator("[data-setting-id]")
    pager = dialog.locator("#mod-manager-page-count")
    next_page = dialog.locator("#mod-manager-more")
    previous_page = dialog.locator("#mod-manager-previous")
    expect(settings).to_have_count(20)
    expect(pager).to_have_text("1–20 of 42")
    expect(previous_page).to_be_disabled()
    next_page.click()
    expect(settings).to_have_count(20)
    expect(pager).to_have_text("21–40 of 42")
    expect(setting_row("range")).to_have_count(0)
    next_page.click()
    expect(settings).to_have_count(2)
    expect(pager).to_have_text("41–42 of 42")
    expect(next_page).to_be_disabled()
    expect(setting_row("extra-39")).to_be_visible()
    previous_page.click()
    expect(pager).to_have_text("21–40 of 42")
    search.fill("Option39")
    expect(settings).to_have_count(1)
    expect(setting_row("extra-39")).to_be_visible()
    expect(pager).to_be_hidden()
    search.clear()
    expect(pager).to_have_text("1–20 of 42")
    check_window_fit()

    choice_row = setting_row("scan-choice")
    choice = choice_row.get_by_label("ScanChoice", exact=True)
    expect(choice).to_have_value("Choice 0")
    expect(choice.locator("option")).to_have_count(1)
    choice.focus()
    expect(choice.locator("option")).to_have_count(339)
    choice.select_option("Choice 338")
    choice_row.get_by_role("button", name="Save", exact=True).click()
    expect(choice).to_have_value("Choice 338")

    range_row = setting_row("range")
    range_input = range_row.get_by_label("MaxRange", exact=True)
    range_input.fill("999")
    expect(range_row.get_by_role("button", name="Save", exact=True)).to_be_disabled()
    range_input.fill("80")
    range_row.get_by_role("button", name="Save", exact=True).click()
    expect(range_input).to_have_value("80")
    manager.reject_next_edit = True
    range_input.fill("81")
    range_row.get_by_role("button", name="Save", exact=True).click()
    expect(dialog.get_by_role("alert")).to_contain_text("The profile changed")
    dialog.locator("#mod-manager-refresh").click()
    expect(range_input).to_have_value("80")
    expect(range_input).to_be_enabled()

    tab("bindings")
    binding = setting_row("scan-key")
    expect(binding).to_contain_text("Also used by AutoMine")
    fixed = setting_row("fixed-key").get_by_label("Inventory", exact=True)
    expect(fixed).to_have_value("Tab")
    expect(fixed).to_be_disabled()
    save_screenshot("mod-manager-bindings.png")
    dialog.locator("#mm-review-only").check()
    expect(setting_row("fixed-key")).to_have_count(0)
    binding.get_by_label("ScanKey", exact=True).fill("F8")
    binding.get_by_role("button", name="Save", exact=True).click()
    expect(binding).to_have_count(0)
    dialog.locator("#mm-review-only").uncheck()
    expect(binding.get_by_label("ScanKey", exact=True)).to_have_value("F8")
    check_window_fit()

    tab("guards")
    guard = setting_row("guard")
    guard_input = guard.get_by_label("PreferInventoryStackingCraft", exact=True)
    guard_input.select_option("false")
    guard.get_by_role("button", name="Save", exact=True).click()
    expect(dialog.locator("#mod-manager-play")).to_be_enabled()
    dialog.locator("#mod-manager-play").click()
    expect(dialog.locator("#mod-manager-status")).to_contain_text("Use F7")
    assert not guard_input.is_enabled()
    tab("packages")
    disable = scan.get_by_role("button", name="Disable", exact=True)
    assert disable.count() == 0 or not disable.is_enabled()
    page.wait_for_function("() => state?.game_open === true")

    manager.view.update(busy=False, can_play=True, message="Game exited")
    next(setting for setting in manager.view["settings"] if setting["id"] == "range")["value"] = "120"
    manager.revision += 1
    tab("settings")
    expect(range_input).to_have_value("120")
    check_window_fit()
    page.keyboard.press("Escape")
    expect(dialog).to_be_hidden()
    expect(open_manager).to_be_focused()

    expected_actions = ["prepare", "disable", "enable", "review", "review", "install",
                        "remove", "set", "set", "set", "set", "set", "play"]
    assert [post["action"] for post in manager.posts] == expected_actions, json.dumps(manager.posts)
    assert [(post["id"], post["value"]) for post in manager.posts if post["action"] == "set"] == [
        ("scan-choice", "Choice 338"), ("range", "80"), ("range", "81"),
        ("scan-key", "F8"), ("guard", "false"),
    ]
    assert manager.gets >= 3, manager.gets
    assert not faults, faults
    browser.close()
