"""Exercise Player Sync's profile cleanup UI against a disposable monitor."""

import os
import re
import sys
from pathlib import Path

from playwright.sync_api import expect, sync_playwright


origin, = sys.argv[1:]
evidence_dir = os.getenv("PLAYER_SYNC_PROFILE_CLEANUP_SCREENSHOTS")
shared_suffix = "-1234567890123456789012345678901234567890"
spare_id = "pack-spare-a" + shared_suffix
duplicate_id = "pack-spare-b" + shared_suffix
larger_id = "pack-spare-three"
older_id = "pack-older-a" + shared_suffix
other_older_id = "pack-older-b" + shared_suffix

with sync_playwright() as runner:
    browser = runner.chromium.launch()
    page = browser.new_page(
        viewport={"width": 1184, "height": 798}, locale="en-US", timezone_id="UTC",
    )
    page.set_default_timeout(6500)
    faults = []
    mutations = []
    page.on("pageerror", lambda error: faults.append(str(error)))

    def watch(route):
        request = route.request
        if not request.url.startswith(origin + "/"):
            faults.append("browser attempted an external request")
            return route.abort()
        if request.method == "POST" and request.url == origin + "/api/modpack-profiles":
            assert request.headers.get("x-csrf-token")
            body = request.post_data_json
            mutations.append(body)
        return route.continue_()

    def capture(name):
        if evidence_dir:
            path = Path(evidence_dir) / f"profile-cleanup-{name}.png"
            with path.open("xb") as image:
                image.write(page.screenshot(animations="disabled"))

    page.route("**/*", watch)
    page.goto(origin)
    profile = page.get_by_label("Active mod profile", exact=True)
    managed = page.locator("#profile-to-manage")
    advanced = page.get_by_role("button", name="Advanced Options", exact=True)
    panel = page.locator("#advanced-panel")
    backup = page.locator("#backup-profile")
    remove = page.locator("#remove-profile")
    restore = page.locator("#restore-profile-backup")
    backup_choice = page.locator("#profile-backup")
    status = page.locator("#profile-cleanup-status")
    confirm = page.locator("#remove-profile-dialog")
    preview = page.locator("#remove-profile-preview")
    confirm_remove = page.locator("#remove-profile-confirm")
    cancel_remove = page.locator("#remove-profile-cancel")
    older = backup_choice.locator(f"option[value='{older_id}']")
    other_older = backup_choice.locator(f"option[value='{other_older_id}']")

    expect(profile).to_have_value("pack-current")
    expect(profile).to_be_enabled()
    expect(advanced).to_have_attribute("aria-expanded", "false")
    expect(panel).to_be_hidden()
    expect(backup).to_be_hidden()
    expect(remove).to_be_hidden()
    expect(restore).to_be_hidden()
    for selector in ("#assistant-toggle", "#vault-settings-open"):
        expect(page.locator(selector)).to_be_hidden()
    expect(page.get_by_role("button", name="Create profile", exact=True)).to_be_visible()
    expect(page.get_by_role("button", name="Host a session", exact=True)).to_be_visible()
    expect(page.get_by_role("button", name="Join a session", exact=True)).to_be_visible()
    advanced.scroll_into_view_if_needed()
    capture("normal")

    advanced.focus()
    page.keyboard.press("Enter")
    expect(advanced).to_have_attribute("aria-expanded", "true")
    expect(panel).to_be_visible()
    managed.select_option("pack-current")
    expect(backup).to_be_enabled()
    expect(remove).to_be_disabled()
    expect(page.locator("#profile-remove-guidance")).to_contain_text("Activate another profile")
    managed.select_option("pack-other-active")
    expect(backup).to_be_enabled()
    expect(remove).to_be_disabled()
    expect(page.locator("#profile-remove-guidance")).to_contain_text("active on another installation")
    managed.select_option("pack-current")
    backup.click()
    expect(status).to_contain_text("Current profile")
    expect(status).to_contain_text(re.compile("backup|backed up", re.IGNORECASE))
    expect(backup_choice.locator("option").filter(has_text="Current profile")).to_have_count(1)
    assert [body["action"] for body in mutations] == ["backup"], mutations
    assert mutations[0]["id"] == "pack-current", mutations

    managed.select_option(larger_id)
    same_name_options = managed.locator("option").filter(has_text="Spare profile")
    expect(same_name_options).to_have_count(3)
    larger_label = managed.locator("option:checked").inner_text()
    assert larger_label == "Spare profile · 3 mods", larger_label
    remove.click()
    expect(confirm.get_by_role("heading")).to_have_text(f"Remove {larger_label}?")
    expect(confirm).to_contain_text("3 mods")
    expect(preview).to_contain_text("Map overlay")
    expect(preview).to_contain_text("Storage helper")
    expect(preview).to_contain_text("example", ignore_case=True)
    page.keyboard.press("Escape")
    expect(confirm).to_be_hidden()
    assert [body["action"] for body in mutations] == ["backup"], mutations

    managed.select_option(spare_id)
    picked_label = managed.locator("option:checked").inner_text()
    equal_count_label = managed.locator(f"option[value='{duplicate_id}']").inner_text()
    assert picked_label != equal_count_label
    for label in (picked_label, equal_count_label):
        assert re.fullmatch(r"Spare profile · 1 mod · ID .{1,12}", label), label
        assert shared_suffix not in label, label
    for source_id, label in ((spare_id, picked_label), (duplicate_id, equal_count_label), (larger_id, larger_label)):
        expect(profile.locator(f"option[value='{source_id}']")).to_have_text(label)
    expect(remove).to_be_enabled()
    expect(page.get_by_role("button", name="Play", exact=True)).to_be_enabled()
    remove.scroll_into_view_if_needed()
    capture("advanced")
    remove.click()
    expect(confirm).to_be_visible()
    expect(confirm.get_by_role("heading")).to_have_text(f"Remove {picked_label}?")
    expect(confirm).to_contain_text("1 mod")
    expect(preview).to_contain_text("Storage helper")
    expect(preview).not_to_contain_text("Map overlay")
    expect(confirm).to_contain_text("installed mods", ignore_case=True)
    expect(confirm).to_contain_text("game saves", ignore_case=True)
    expect(cancel_remove).to_be_focused()
    capture("confirm")
    page.keyboard.press("Escape")
    expect(confirm).to_be_hidden()
    expect(remove).to_be_focused()
    expect(same_name_options).to_have_count(3)
    assert [body["action"] for body in mutations] == ["backup"], mutations

    remove.click()
    with page.expect_response(
        lambda response: response.url == origin + "/api/modpack-profiles"
        and response.request.method == "POST"
    ) as removal:
        confirm_remove.click()
    backup_id = removal.value.json()["backup_id"]
    assert backup_id not in (older_id, other_older_id)
    expect(confirm).to_be_hidden()
    expect(status).to_contain_text("Removed Spare profile")
    expect(managed.locator(f"option[value='{spare_id}']")).to_have_count(0)
    expect(managed.locator(f"option[value='{duplicate_id}']")).to_have_count(1)
    expect(managed.locator(f"option[value='{larger_id}']")).to_have_count(1)
    expect(profile).to_have_value("pack-current")
    assert [(body["action"], body["id"]) for body in mutations] == [
        ("backup", "pack-current"), ("remove", spare_id)
    ], mutations
    assert mutations[-1]["confirm"] is True, mutations
    spare = backup_choice.locator(f"option[value='{backup_id}']")
    expect(spare).to_have_count(1)
    expect(older).to_contain_text("Jan 2, 2022")
    expect(other_older).to_contain_text("Jan 2, 2022")
    older_label = older.inner_text()
    other_older_label = other_older.inner_text()
    assert older_label != other_older_label
    for label in (older_label, other_older_label):
        assert "1 mod" in label and shared_suffix not in label, label
        assert 1 <= len(label.rsplit(" · ID ", 1)[-1]) <= 12, label
    backup_choice.select_option(backup_id)
    backup_label = backup_choice.locator("option:checked").inner_text()
    assert backup_label.startswith("Spare profile · ")
    assert backup_label != older.inner_text() and "Date unavailable" not in backup_label
    page.locator("#profile-restore-name").fill("Restored spare")
    restore.scroll_into_view_if_needed()
    capture("restore")
    restore.click()
    expect(status).to_contain_text("Restored spare")
    expect(managed.locator("option:checked")).to_contain_text("Restored spare")
    expect(profile).to_have_value("pack-current")
    assert [body["action"] for body in mutations] == ["backup", "remove", "restore_backup"], mutations
    assert mutations[-1]["id"] == backup_id, mutations
    assert mutations[-1]["name"] == "Restored spare", mutations

    page.set_viewport_size({"width": 720, "height": 520})
    restore.scroll_into_view_if_needed()
    assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    expect(restore).to_be_in_viewport()
    capture("small")

    restored_id = managed.input_value()
    assert restored_id not in ("pack-current", spare_id, duplicate_id, larger_id, "pack-other-active")
    page.get_by_role("button", name="Select restored profile", exact=True).click()
    expect(profile).to_have_value(restored_id)
    expect(profile).to_be_focused()
    expect(page.locator("#activate-profile")).to_be_enabled()
    assert [body["action"] for body in mutations] == ["backup", "remove", "restore_backup"], mutations
    profile.select_option("pack-current")

    discard = page.locator("#discard-profile-backup")
    discard.click()
    expect(confirm).to_contain_text(backup_label)
    expect(confirm).to_contain_text("1 mod")
    expect(cancel_remove).to_be_focused()
    capture("discard")
    page.keyboard.press("Escape")
    expect(confirm).to_be_hidden()
    expect(discard).to_be_focused()
    expect(spare).to_have_count(1)
    expect(older).to_have_count(1)
    expect(other_older).to_have_count(1)
    assert [body["action"] for body in mutations] == ["backup", "remove", "restore_backup"], mutations

    discard.click()
    expect(confirm).to_contain_text(backup_label)
    expect(cancel_remove).to_be_focused()
    confirm_remove.click()
    expect(confirm).to_be_hidden()
    expect(status).to_contain_text("Discarded the backup of Spare profile")
    expect(spare).to_have_count(0)
    expect(older).to_have_count(1)
    expect(other_older).to_have_count(1)
    expect(backup_choice.locator("option").filter(has_text="Current profile")).to_have_count(1)
    assert [body["action"] for body in mutations] == ["backup", "remove", "restore_backup", "discard_backup"], mutations
    assert mutations[-1]["confirm"] is True, mutations
    assert mutations[-1]["id"] == backup_id, mutations

    advanced.click()
    expect(panel).to_be_hidden()
    page.reload()
    expect(advanced).to_have_attribute("aria-expanded", "false")
    expect(profile).to_have_value("pack-current")
    expect(profile.locator("option").filter(has_text="Restored spare")).to_have_count(1)
    expect(profile.locator("option").filter(has_text="Spare profile")).to_have_count(2)
    assert not faults, faults
    browser.close()
