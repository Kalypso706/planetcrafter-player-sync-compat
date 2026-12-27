"""Lean first-run setup with a disposable installation and no external network."""

import os
import sys
from pathlib import Path
from playwright.sync_api import expect, sync_playwright

origin, root = sys.argv[1:]
with sync_playwright() as runner:
    browser = runner.chromium.launch()
    page = browser.new_page(viewport={"width": 1184, "height": 798})
    page.clock.install()
    page.set_default_timeout(10000)
    faults = []
    page.on("pageerror", lambda error: faults.append(type(error).__name__))

    def local(request):
        if not request.request.url.startswith(origin + "/"):
            faults.append("external request")
            return request.abort()
        return request.continue_()

    page.route("**/*", local)

    def poll_next():
        # Manager and game fixtures publish snapshots outside the page.
        # Run the desktop's next scheduled poll at each fixture boundary.
        # The requests, render path and assertions are the production ones.
        page.clock.fast_forward(1500)

    advanced_options = page.get_by_role("button", name="Advanced Options", exact=True)

    def open_advanced(multiplayer=False):
        if advanced_options.get_attribute("aria-expanded") != "true":
            advanced_options.click()
        if multiplayer:
            options = page.locator("summary", has_text="Multiplayer options")
            if not options.evaluate("(el) => el.parentElement.open"):
                options.click()

    def check_window_fit():
        # Allow for the native frame around the 1260 x 840 desktop window.
        original = page.viewport_size
        page.set_viewport_size({"width": 1260, "height": 800})
        overflow = page.evaluate("""() => [
            document.documentElement, ...document.querySelectorAll('.workspace > .card')
        ].map(el => [el.className || 'page', el.scrollWidth - el.clientWidth,
                      el.scrollHeight - el.clientHeight])""")
        assert all(x <= 1 and y <= 1 for _, x, y in overflow), overflow
        page.set_viewport_size(original)

    def clean_install(route):
        route.fulfill(json={"candidates": [{"path": "/Steam/The Planet Crafter",
                       "game_folder": True, "uninitialized": True, "manager": "unknown"}]})

    page.route(origin + "/api/setup", clean_install)
    page.goto(origin)
    expect(page.locator("#first-status")).to_contain_text("Steam installation uninitialized")
    check_window_fit()
    init_view = {"phase": "idle"}
    init_requests = []

    def initialize(route):
        if route.request.method == "POST":
            assert route.request.headers.get("x-csrf-token")
            body = route.request.post_data_json
            init_requests.append(body)
            if body["action"] == "cancel":
                assert body["generation"] == init_view["generation"]
                init_view.update(phase="cancelled", can_cancel=False, message="Session setup cancelled.")
            elif body["action"] == "host":
                init_view.update(role="host", mode="managed", phase="preparing", generation=f"job-{len(init_requests)}",
                                 can_cancel=True, message="Installing dependencies through the detected mod manager.")
            else:
                mode = "vanilla" if body.get("vanilla") else "managed"
                init_view.update(role="guest", mode=mode, phase="launching" if mode == "vanilla" else "preparing",
                                 generation=f"job-{len(init_requests)}", can_cancel=False,
                                 message="Starting Planet Crafter through Steam." if mode == "vanilla"
                                 else "Preparing the game setup.")
        route.fulfill(json={**init_view, "managers": ["r2modman", "vortex", "thunderstore"]})

    initialization_url = origin + "/api/initialization*"
    page.route(initialization_url, initialize)
    game_setup_state = {"desktop_update": {"current": "1.2.3", "build": "41"}}

    def setup_game_state(route):
        response = route.fetch()
        route.fulfill(response=response, json={**response.json(), **game_setup_state})

    state_path = origin + "/api/state"
    page.route(state_path, setup_game_state)
    page.reload()
    expect(page.locator("footer summary")).to_have_text("Desktop updates · 1.2.3 · Private build 41")
    assert not page.locator("footer details").evaluate("element => element.open")
    game_setup_state["desktop_update"] = {"current": "1.2.3"}
    poll_next()
    expect(page.locator("footer summary")).to_have_text("Desktop updates · 1.2.3")
    # A discovered folder is a suggestion. Only the player's edits defer restart.
    game_setup_state["desktop_update"].update(supported=True, enabled=True, status="ready", target="1.2.4")
    poll_next()
    page.locator("footer summary").click()
    expect(page.locator("#installation")).to_have_value("/Steam/The Planet Crafter")
    apply_update = page.locator("#update-apply")
    expect(apply_update).to_be_enabled()
    page.locator("#installation").fill("/custom target")
    expect(apply_update).to_be_disabled()
    expect(page.locator("#update-status")).to_contain_text("Discard setup edits")
    page.locator("#installation-options summary").click()
    poll_next()
    expect(apply_update).to_be_disabled()
    page.locator("#installation-options summary").click()
    page.locator("#discard-installation").click()
    expect(page.locator("#installation")).to_have_value("/Steam/The Planet Crafter")
    expect(apply_update).to_be_enabled()
    expect(page.locator("#discard-installation")).to_be_hidden()
    page.locator("footer summary").click()
    game_setup_state.pop("desktop_update")
    host_start = page.locator("#guest-session-host")
    guest_start = page.locator("#steam-guest-open")
    expect(host_start).to_be_enabled()
    expect(guest_start).to_be_enabled()
    host_start.click()
    expect(page.locator("#initialization-status")).to_contain_text("through the detected mod manager")
    expect(host_start).to_be_disabled()
    expect(guest_start).to_be_disabled()
    expect(page.locator("#session-start-actions")).to_be_hidden()
    expect(page.locator("#connect-installation")).to_be_disabled()
    host_start.dispatch_event("click")
    assert init_requests == [{"action": "host", "source": "manager"}], init_requests
    page.get_by_role("button", name="Cancel session setup").click()
    expect(page.locator("#initialization-status")).to_have_text("Session setup cancelled.")
    host_start.click()
    expect(page.locator("#initialization-status")).to_contain_text("through the detected mod manager")
    init_view.update(phase="blocked", can_cancel=False, message="The manager could not install a verified dependency.")
    poll_next()
    expect(page.locator("#initialization-status")).to_contain_text("could not install a verified dependency")
    for vanilla, ready in (
        (False, "When Steam setup is ready, choose Play Game in your friend’s Steam invitation."),
        (True, "Planet Crafter opened without mods. Once the main menu is visible, choose Play Game on your friend’s Steam invitation."),
    ):
        if vanilla:
            page.get_by_role("checkbox", name="Play without mods").check()
        guest_start.click()
        expect(page.locator("#initialization-status")).to_contain_text(
            "Starting Planet Crafter through Steam" if vanilla else "Preparing the game setup")
        expect(page.locator("#steam-guest-back")).to_be_hidden()
        expect(page.locator("#steam-guest-next")).not_to_contain_text("choose Play Game", ignore_case=True)
        page.locator("#steam-guest-open").dispatch_event("click")
        init_view.update(phase="guest-ready", message=ready)
        poll_next()
        expect(page.locator("#steam-guest-next")).to_have_text(ready)
        expect(page.locator("#initialization")).to_be_hidden()
        expect(page.locator("#steam-guest-setup")).to_be_hidden()
        expect(page.locator("#steam-launch-options")).to_be_hidden()
        expect(page.locator("#session-role")).to_contain_text("Unassigned")
        page.get_by_role("button", name="Back to multiplayer controls").click()
        expect(page.locator("#steam-guest-task")).to_be_hidden()
        expect(host_start).to_be_enabled()
        expect(guest_start).to_be_enabled()
        expect(page.locator("#initialization")).to_be_hidden()
    assert init_requests == [
        {"action": "host", "source": "manager"}, {"action": "cancel", "generation": "job-1"},
        {"action": "host", "source": "manager"}, {"action": "guest", "source": "manager"}, {"action": "guest", "vanilla": True},
    ], init_requests
    page.get_by_role("checkbox", name="Play without mods").uncheck()
    session_manager = page.get_by_label("Mod manager for this session")
    expect(session_manager).to_be_enabled()
    session_manager.select_option("thunderstore")
    host_start.click()
    expect(page.locator("#initialization-status")).to_contain_text("through the detected mod manager")
    assert init_requests[-1] == {"action": "host", "manager": "thunderstore", "source": "manager"}, init_requests
    page.unroute(initialization_url, initialize)
    page.unroute(state_path, setup_game_state)
    page.reload()
    page.click("#review-setup")
    expect(page.locator("#setup-help")).to_contain_text("Get BepInEx")
    page.unroute(origin + "/api/setup", clean_install)
    setup_requests = []
    provision = {"phase": "failed", "message": "Download temporarily unavailable.",
                 "components": [{"id": "bepinex", "installed": "5.4.18", "latest": "5.4.23", "status": "update"}]}

    def automatic_setup(route):
        if route.request.method == "POST":
            setup_requests.append(route.request.post_data_json)
            provision.update(phase="checking", message="Checking the latest releases.")
            route.fulfill(json={"ok": True})
            return
        route.fulfill(json={"provision": provision,
                            "candidates": [{"path": "/Steam/The Planet Crafter", "game_folder": True,
                                            "uninitialized": True, "manager": "unknown"}]})

    page.route(origin + "/api/setup", automatic_setup)
    page.goto(origin)
    expect(page.locator("#provision-message")).to_have_text("Download temporarily unavailable.")
    expect(page.locator("#provision-components")).to_contain_text("BepInEx · Installed 5.4.18 · Latest 5.4.23")
    expect(page.get_by_role("link", name="Get BepInEx")).to_have_count(0)
    page.get_by_role("button", name="Retry automatic setup").click()
    expect(page.locator("#provision-message")).to_have_text("Checking the latest releases.")
    assert setup_requests == [{"action": "provision"}], setup_requests
    page.unroute(origin + "/api/setup", automatic_setup)
    page.goto(origin)
    open_advanced()
    page.get_by_text("Diagnostics", exact=True).click()
    workflow_reports = page.get_by_role("checkbox", name="Share multiplayer workflow diagnostics")
    expect(workflow_reports).to_be_enabled()
    expect(workflow_reports).not_to_be_checked()
    game_reports = page.locator("#mod-report-counts")
    expect(game_reports).to_contain_text("0 in-game reports (0 with diagnostics) and 0 startup reports")

    def diagnostic_counts(route):
        response = route.fetch()
        counts = {"In-game reports acknowledged": 4, "Mod diagnostics acknowledged": 3,
                  "Startup mod diagnostics acknowledged": 2, "In-game report sends failed": 1,
                  "Mod diagnostics sends failed": 1, "Startup mod diagnostics sends failed": 1,
                  "Mod diagnostics rejected": 2, "Startup mod diagnostics discarded": 1}
        route.fulfill(response=response, json={**response.json(), "stats": [
            {"name": key, "count": value} for key, value in counts.items()]})

    page.route(state_path, diagnostic_counts)
    poll_next()
    expect(game_reports).to_contain_text("4 in-game reports (3 with diagnostics) and 2 startup reports")
    expect(game_reports).to_contain_text("Unconfirmed sends · 2. Blocked reports · 2. Discarded startup checks · 1.")
    expect(workflow_reports).not_to_be_checked()
    page.unroute(state_path, diagnostic_counts)
    poll_next()
    expect(game_reports).to_contain_text("0 in-game reports (0 with diagnostics)")
    workflow_reports.check()
    expect(page.locator("#workflow-reports-status")).to_have_text("0 reports acknowledged since Player Sync started.")
    page.reload()
    open_advanced()
    page.get_by_text("Diagnostics", exact=True).click()
    expect(workflow_reports).to_be_checked()
    workflow_reports.uncheck()
    expect(page.locator("#workflow-reports-status")).to_have_text("Sharing is off.")
    page.get_by_text("Diagnostics", exact=True).click()
    advanced_options.click()
    manager = page.locator("#manager")
    expect(manager).to_be_enabled()
    manager.select_option("manual")
    page.fill("#installation", root)
    page.click("#connect-installation")
    page.click("#create-profile")
    page.fill("#profile-name", "Trial")
    page.click("#save-profile")
    expect(page.locator("#guest-session-host")).to_be_enabled()
    check_window_fit()

    assistant = {"available": True, "enabled": False, "busy": False, "messages": []}
    assistant_requests = []
    assistant_path = origin + "/api/assistant"
    check_proposal = "a" * 32
    draft_proposal = "b" * 32
    clone_proposal = "c" * 32
    compared_profiles = {"id": "profile-00000001", "revision": "rev-1",
                         "other_id": "profile-00000002", "other_revision": "rev-2"}

    def assistant_route(route):
        status = 200
        if route.request.method == "POST":
            assert route.request.headers.get("x-csrf-token")
            body = route.request.post_data_json
            assistant_requests.append(body)
            if "enabled" in body:
                assistant["enabled"] = body["enabled"]
            elif "question" in body:
                assistant["messages"].append({"role": "user", "text": body["question"]})
                assistant["busy"] = True
                status = 202
            elif body.get("apply") == "check_dependencies":
                assert body["proposal"] == check_proposal
                assistant.pop("action")
                assistant.pop("proposal")
                assistant["busy"] = True
                status = 202
            elif body.get("apply") == "draft_profile":
                assert body == {"apply": "draft_profile", "proposal": draft_proposal, "name": "Test draft"}
                for key in ("action", "proposal", "draft"):
                    assistant.pop(key)
                assistant["busy"] = True
                status = 202
            elif body.get("apply") == "clone_profile":
                assert body == {"apply": "clone_profile", "proposal": clone_proposal, "name": "Assistant clone"}
                assistant["messages"].append({"role": "assistant", "text": "Saved Assistant clone as inactive."})
                for key in ("action", "proposal", "clone"):
                    assistant.pop(key)
            elif body == {"clear": True}:
                assistant.update(messages=[], busy=False)
            else:
                raise AssertionError(body)
        route.fulfill(status=status, json=assistant)

    page.route(assistant_path, assistant_route)
    open_advanced()
    assistant_toggle = page.locator("#assistant-toggle")
    assistant_toggle.click()
    expect(assistant_toggle).to_have_attribute("aria-expanded", "true")
    expect(page.locator("#assistant-title")).to_be_focused()
    expect(page.locator("#setup-title")).to_be_hidden()
    expect(host_start).to_be_visible()
    consent = page.get_by_role("checkbox", name="Enable AI chat and automatic analysis")
    question = page.get_by_role("textbox", name="Message", exact=True)
    send = page.get_by_role("button", name="Send", exact=True)
    expect(question).to_be_disabled()
    consent.check()
    expect(question).to_be_enabled()
    question.fill("é" * 601)
    send.click()
    expect(page.locator("#assistant-status")).to_have_text("Shorten your message to 1,200 UTF-8 bytes.")
    assert assistant_requests == [{"enabled": True}], assistant_requests
    question.fill("Why did my mods fail validation?")
    send.click()
    expect(page.locator("#assistant-log")).to_contain_text("Why did my mods fail validation?")
    expect(page.locator("#assistant-status")).to_have_text("Working…")
    expect(send).to_be_disabled()
    assistant["messages"].append({"role": "assistant", "text": "Check <em>dependencies</em> and review the result."})
    assistant.update(busy=False, action="check_dependencies", proposal=check_proposal)
    poll_next()
    check = page.get_by_role("button", name="Run dependency check")
    expect(check).to_be_enabled()
    expect(page.locator("#assistant-log")).to_contain_text("<em>dependencies</em>")
    expect(page.locator("#assistant-log em")).to_have_count(0)
    assert assistant_requests[-1] == {"question": "Why did my mods fail validation?"}
    check.click()
    expect(check).to_be_hidden()
    expect(page.locator("#assistant-status")).to_have_text("Working…")
    assistant["messages"].append({"role": "assistant", "text": "Dependency check finished."})
    assistant["busy"] = False
    poll_next()
    expect(page.locator("#assistant-log")).to_contain_text("Dependency check finished.")
    question.fill("Can you draft a pack?")
    send.click()
    expect(page.locator("#assistant-status")).to_have_text("Working…")
    assistant.update(busy=False, action="draft_profile", proposal=draft_proposal,
                     draft={"include": ["example"], "exclude": ["conflict"]})
    poll_next()
    expect(page.locator("#assistant-draft-include")).to_contain_text("example")
    expect(page.locator("#assistant-draft-exclude")).to_contain_text("conflict")
    save_draft = page.get_by_role("button", name="Save draft", exact=True)
    expect(save_draft).to_be_disabled()
    page.get_by_role("textbox", name="Draft name").fill("Test draft")
    save_draft.click()
    expect(save_draft).to_be_hidden()
    expect(page.locator("#assistant-status")).to_have_text("Working…")
    assistant["messages"].append({"role": "assistant", "text": "Saved Test draft."})
    assistant["busy"] = False
    poll_next()
    expect(page.locator("#assistant-log")).to_contain_text("Saved Test draft.")
    check_window_fit()
    question.focus()
    page.keyboard.press("Escape")
    expect(assistant_toggle).to_be_focused()
    expect(page.locator("#setup-title")).to_be_visible()
    assistant_toggle.click()
    expect(page.locator("#assistant-log")).to_contain_text("Why did my mods fail validation?")
    page.get_by_role("button", name="Clear conversation").click()
    expect(page.locator("#assistant-log")).to_be_empty()

    inventory_path = origin + "/api/profile-inventory"
    inventory = {"phase": "idle", "busy": False, "profiles": [], "warnings": []}
    inventory_requests = []
    vortex_profile_id = "profile-vortex"
    vortex_revision = "vortex-rev"
    prepared = {"id": vortex_profile_id, "revision": vortex_revision, "name": "Building",
                "phase": "ready", "can_play": True,
                "message": "Verified isolated copy. The Vortex profile was preserved.",
                "recovered": ["QuickStore.dll", "StorageCustomization.dll"]}
    local_profiles = [
        {"id": "profile-00000001", "name": "Workshop", "source": "r2modman", "manager": "r2modman",
         "revision": "rev-1", "evidence": "staged", "status": "ready", "cloneable": True, "file_count": 2,
         "packages": [{"id": "example", "name": "Example", "version": "1.2.0", "sha256": "a" * 64,
                       "manager_record": True},
                      {"id": "localmod", "name": "Local mod", "sha256": "b" * 64}]},
        {"id": "profile-00000002", "name": "Workshop", "source": "r2modman", "manager": "r2modman",
         "revision": "rev-2", "evidence": "manager", "status": "incomplete", "cloneable": False, "file_count": 0,
         "note": "Staged file evidence is unavailable.",
         "packages": [{"id": "other", "name": "Other mod", "version": "2.0", "disabled": True,
                       "manager_record": True}, {"id": "absent", "status": "missing", "manager_record": True}]},
    ]

    def inventory_route(route):
        status = 200
        if route.request.method == "POST":
            assert route.request.headers.get("x-csrf-token")
            body = route.request.post_data_json
            inventory_requests.append(body)
            status = 202
            if body == {"action": "refresh"}:
                inventory.update(phase="scanning", busy=True)
            elif body == {"action": "compare", **compared_profiles}:
                inventory.update(result="Compared the selected profiles.",
                                 plan={"ready": False, "entries": [{"id": "example", "status": "missing"}]})
            elif body == {"action": "validate", "id": "profile-00000001", "revision": "rev-1"}:
                inventory.update(result="The selected files match local deployment.",
                                 plan={"ready": True, "entries": []})
            elif body == {"action": "clone", "id": "profile-00000001", "revision": "rev-1",
                          "library_revision": "library-rev", "name": "Workshop copy"}:
                inventory.update(result="Saved Workshop copy as inactive.", plan=None)
            elif body == {"action": "validate", "id": vortex_profile_id, "revision": vortex_revision}:
                inventory.update(result="Verified the separate copy.", prepared=prepared.copy(), plan=None)
            elif body == {"action": "play", "id": vortex_profile_id, "revision": vortex_revision}:
                inventory.update(result="Steam received the isolated launch.",
                                 prepared={**prepared, "phase": "launching", "can_play": False,
                                           "message": "Waiting for the isolated launch."})
            else:
                raise AssertionError(body)
        route.fulfill(status=status, json=inventory)

    page.route(inventory_path, inventory_route)
    inventory_toggle = page.get_by_role("button", name="Profiles", exact=True)
    inventory_toggle.click()
    expect(inventory_toggle).to_have_attribute("aria-expanded", "true")
    expect(assistant_toggle).to_have_attribute("aria-expanded", "false")
    expect(page.get_by_role("heading", name="Profile inventory")).to_be_focused()
    page.get_by_role("button", name="Refresh profiles").click()
    expect(page.locator("#inventory-status")).to_have_text("Checking profile evidence…")
    inventory.update(phase="ready", busy=False, profiles=local_profiles, library_revision="library-rev",
                     warnings=["One manager profile is missing file evidence."])
    poll_next()
    primary = page.get_by_label("Profile to inspect")
    other_profile = page.get_by_label("Compare with", exact=True)
    expect(primary).to_have_value("profile-00000001")
    expect(primary.get_by_role("option")).to_have_text(["Workshop · r2modman · 00000001", "Workshop · r2modman · 00000002"])
    expect(page.locator("#inventory-evidence")).to_contain_text("Staged files")
    expect(page.locator("#inventory-evidence")).to_contain_text("2 DLLs identified · Manager packages: 1 enabled, 0 disabled")
    page.get_by_text("Inspect inventory", exact=True).click()
    expect(page.locator("#inventory-packages")).to_contain_text("SHA-256 " + "a" * 64)
    primary.select_option("profile-00000002")
    expect(page.locator("#inventory-note")).to_have_text("Staged file evidence is unavailable.")
    expect(page.locator("#inventory-evidence")).to_contain_text("DLL count unverified · Manager packages: 0 enabled, 1 disabled")
    expect(page.locator("#inventory-evidence")).to_contain_text("1 missing selection")
    expect(page.locator("#inventory-packages")).to_contain_text("Checksum unavailable")
    expect(page.get_by_text("Clone profile", exact=True)).to_be_hidden()
    primary.select_option("profile-00000001")
    other_profile.select_option("profile-00000002")
    page.get_by_role("button", name="Compare profiles").click()
    expect(page.locator("#inventory-plan")).to_contain_text("example · missing")
    page.get_by_role("button", name="Validate local files").click()
    expect(page.locator("#inventory-result")).to_have_text("The selected files match local deployment.")
    page.get_by_text("Clone profile", exact=True).click()
    page.get_by_role("textbox", name="Clone name").fill("Workshop copy")
    page.get_by_role("button", name="Save inactive clone").click()
    expect(page.locator("#inventory-result")).to_have_text("Saved Workshop copy as inactive.")
    expect(host_start).to_be_visible()
    page.get_by_text("Inspect inventory", exact=True).click()
    check_window_fit()

    state_path = origin + "/api/state"
    inventory_context = {"manager": "vortex"}

    def vortex_inventory_state(route):
        response = route.fetch()
        route.fulfill(response=response, json={**response.json(), **inventory_context})

    page.route(state_path, vortex_inventory_state)
    local_profiles.append({"id": vortex_profile_id, "name": "Building", "source": "vortex", "manager": "vortex",
                           "revision": vortex_revision, "active": True, "deployed": False, "evidence": "staged",
                           "status": "incomplete", "cloneable": False, "file_count": 1,
                           "packages": [{"id": "building", "name": "Building mod", "manager_record": True}]})
    poll_next()
    expect(primary.get_by_role("option", name="Building · Vortex · active", exact=True)).to_have_count(1)
    primary.select_option(vortex_profile_id)
    isolated_play = page.get_by_role("button", name="Play isolated copy", exact=True)
    expect(isolated_play).to_be_hidden()
    page.get_by_role("button", name="Validate and prepare copy").click()
    expect(isolated_play).to_be_enabled()
    expect(page.locator("#inventory-play-status")).to_contain_text("Vortex profile was preserved")
    expect(page.locator("#inventory-play-status")).to_contain_text("Recovered QuickStore.dll, StorageCustomization.dll.")
    assert inventory_requests[-1]["action"] == "validate"
    check_window_fit()
    primary.select_option("profile-00000001")
    expect(isolated_play).to_be_hidden()
    primary.select_option(vortex_profile_id)
    expect(isolated_play).to_be_visible()
    inventory["prepared"] = {**prepared, "revision": "old-vortex-rev"}
    poll_next()
    expect(isolated_play).to_be_hidden()
    inventory["prepared"] = prepared.copy()
    poll_next()
    expect(isolated_play).to_be_enabled()

    inventory_context.update(game_open=True, game_state="running")
    poll_next()
    expect(isolated_play).to_be_disabled()
    expect(page.locator("#inventory-play-status")).to_contain_text("Close Planet Crafter")
    inventory_context.update(game_open=False, game_state="closed")
    poll_next()
    expect(isolated_play).to_be_enabled()
    isolated_play.click()
    expect(page.locator("#inventory-result")).to_have_text("Steam received the isolated launch.")
    expect(isolated_play).to_be_disabled()
    page.unroute(state_path, vortex_inventory_state)
    primary.select_option("profile-00000001")
    other_profile.select_option("profile-00000002")
    page.get_by_role("button", name="Ask Assistant").click()
    expect(page.locator("#assistant-inventory-context")).to_contain_text("00000001")
    expect(page.locator("#assistant-inventory-context")).to_contain_text("00000002")
    expect(page.locator("#assistant-inventory-context")).to_contain_text("source-1")
    expect(page.locator("#assistant-inventory-context")).to_contain_text("source-2")
    expect(inventory_toggle).to_have_attribute("aria-expanded", "false")
    question.fill("Help me clone this profile.")
    send.click()
    expect(page.locator("#assistant-status")).to_have_text("Working…")
    assert assistant_requests[-1] == {"question": "Help me clone this profile.", "inventory": compared_profiles}
    assistant.update(busy=False, action="clone_profile", proposal=clone_proposal,
                     clone={"name": "Workshop", "manager": "r2modman", "packages": 1})
    poll_next()
    expect(page.locator("#assistant-draft-title")).to_have_text("Save an inactive copy of Workshop")
    page.get_by_role("textbox", name="Draft name").fill("Assistant clone")
    page.get_by_role("button", name="Save inactive clone").click()
    expect(page.locator("#assistant-log")).to_contain_text("Saved Assistant clone as inactive.")
    page.get_by_role("button", name="Remove profile context").click()
    expect(page.locator("#assistant-inventory")).to_be_hidden()
    consent.uncheck()
    expect(question).to_be_disabled()
    page.get_by_role("button", name="Close AI Assistant").click()
    page.unroute(assistant_path, assistant_route)
    page.unroute(inventory_path, inventory_route)

    launch_options = '"/opt/Player Sync/player-sync-steam" %command%'
    steam_setup = {"state": "waiting", "available": True, "options": launch_options}
    steam_setup_actions = []
    preparation = {"phase": "idle"}
    preparation_requests = []

    def read_preparation(route):
        preparation_requests.append(route.request.method)
        route.fulfill(json=preparation)

    def read_options(route):
        if route.request.method == "POST":
            assert route.request.headers.get("x-csrf-token")
            action = route.request.post_data_json["action"]
            steam_setup_actions.append(action)
            if action == "restore":
                steam_setup.update(state="disabled", can_restore=False, can_enable=True)
            elif action == "enable":
                steam_setup.update(state="waiting", can_restore=False, can_enable=False)
            else:
                raise AssertionError(action)
        route.fulfill(json=steam_setup)

    page.route(origin + "/api/preflight", read_preparation)
    page.route(origin + "/api/steam-launch-options", read_options)
    page.reload()
    open_advanced(multiplayer=True)
    expect(page.locator("#profile option:checked")).to_contain_text("Trial")
    expect(page.locator("#guest-session-host")).to_be_enabled()
    expect(page.get_by_role("button", name="Join with a code")).to_have_count(0)
    expect(page.locator("#play-role")).to_have_count(0)
    expect(page.locator("#session-role")).to_contain_text("Session role · Unassigned")
    expect(page.get_by_role("button", name="Play", exact=True)).to_be_enabled()
    advanced_options.click()
    page.get_by_role("button", name="Join a session", exact=True).click()
    expect(page.locator("#steam-launch-options")).to_be_visible()
    expect(page.locator("#steam-launch-options")).to_contain_text("Steam → Exit")
    expect(page.locator("#steam-launch-options-text")).to_be_hidden()
    expect(page.locator("#steam-guest-title")).to_be_focused()
    expect(page.locator("#advanced-panel")).to_be_hidden()
    expect(page.locator("#play")).to_be_hidden()
    expect(page.locator("#steam-guest-task")).to_be_visible()
    steam_setup.update(state="ready", can_restore=True)
    poll_next()
    expect(page.locator("#steam-launch-options-status")).to_have_text("Steam setup is ready.")
    open_advanced()
    page.locator("#steam-launch-options-advanced > summary").click()
    expect(page.locator("#steam-launch-options-value")).to_be_hidden()
    page.get_by_role("button", name="Undo automatic setup").click()
    expect(page.locator("#steam-launch-options-status")).to_contain_text("setup is off")
    expect(page.locator("#steam-launch-options-text")).to_have_value(launch_options)
    expect(page.locator("#steam-launch-options-advanced")).to_contain_text("Properties")
    page.get_by_role("button", name="Enable automatic setup").click()
    expect(page.locator("#steam-launch-options-status")).to_contain_text("Steam → Exit")
    assert steam_setup_actions == ["restore", "enable"]
    steam_setup.update(state="ready", can_restore=True)
    poll_next()
    expect(page.locator("#steam-launch-options-status")).to_have_text("Steam setup is ready.")
    advanced_options.click()
    preparation.update(phase="preparing", role="guest", generation="steam-invite")
    poll_next()
    expect(page.locator("#steam-launch-options")).to_be_hidden()
    expect(page.locator("#steam-guest-next")).to_contain_text("Planet Crafter opens when they’re ready")
    assert preparation_requests and set(preparation_requests) == {"GET"}
    preparation.update(phase="guestReady", autoJoin=True)
    poll_next()
    expect(page.locator("#steam-guest-next")).to_contain_text("You left the multiplayer world")
    preparation.update(phase="idle", role="", generation="")
    poll_next()
    page.locator("#steam-guest-back").click()
    expect(page.locator("#play")).to_be_enabled()
    page.unroute(origin + "/api/preflight", read_preparation)
    page.unroute(origin + "/api/steam-launch-options", read_options)
    init_view.clear()
    init_view["phase"] = "idle"
    page.route(initialization_url, initialize)
    page.reload()
    expect(page.locator("#profile option:checked")).to_contain_text("Trial")
    expect(session_manager).to_be_enabled()
    session_manager.select_option("vortex")
    host_start.click()
    expect(page.locator("#initialization-status")).to_contain_text("through the detected mod manager")
    assert init_requests[-1] == {"action": "host", "manager": "vortex", "source": "manager"}, init_requests
    page.unroute(initialization_url, initialize)
    page.reload()
    host_requests = []
    host_launch = {"phase": "idle"}

    def launch_host(route):
        body = route.request.post_data_json
        host_requests.append(body)
        assert route.request.headers.get("x-csrf-token")
        if body["action"] == "start":
            assert body["root"] == root and body["revision"] and body["profile"]
            host_launch.update(phase="checking", generation="host-1", can_cancel=True, manager="manual",
                               message="Checking your active profile.")
        else:
            assert body == {"action": "cancel", "generation": "host-1"}
            host_launch.update(phase="cancelled", can_cancel=False, message="Host launch cancelled.")
        route.fulfill(json=host_launch)

    def host_state(route):
        response = route.fetch()
        route.fulfill(response=response, json={**response.json(), "host_launch": host_launch})

    page.route(origin + "/api/host-launch", launch_host)
    page.route(origin + "/api/state", host_state)
    host = page.locator("#guest-session-host")
    host.click()
    expect(page.locator("#host-launch-status")).to_have_text("Checking your active profile.")
    expect(page.locator("#host-launch-manager")).to_contain_text("Manual installation")
    expect(host).to_be_disabled()
    expect(page.locator("#session-start-actions")).to_be_hidden()
    expect(page.locator("#local-launch-actions")).to_be_hidden()
    expect(page.locator("#guest-session-host-code")).to_have_count(0)
    expect(page.locator("#guest-session-join")).to_have_count(0)
    expect(page.locator("#play")).to_be_disabled()
    expect(page.locator("dialog[open]")).to_have_count(0)
    host.dispatch_event("click")
    assert len(host_requests) == 1
    page.get_by_role("button", name="Cancel host launch").click()
    expect(page.locator("#host-launch-status")).to_have_text("Host launch cancelled.")
    expect(host).to_be_enabled()
    host.click()
    expect(page.locator("#host-launch-status")).to_have_text("Checking your active profile.")
    host_launch.update(phase="failed", can_cancel=False, message="Deploy the active profile in your mod manager.",
                       plan={"ready": False, "entries": [{"id": "example", "label": "Example", "status": "missing"}]})
    poll_next()
    expect(page.locator("#host-launch-review")).to_contain_text("Example · missing")
    expect(page.locator("#host-launch-status")).to_have_text("Deploy the active profile in your mod manager.")
    expect(host).to_be_enabled()
    host_launch.update(phase="unverified", message="Game open, bridge unconfirmed.", plan=None)
    poll_next()
    expect(page.locator("#host-launch-status")).to_have_text("Game open, bridge unconfirmed.")
    assert [request["action"] for request in host_requests] == ["start", "cancel", "start"], host_requests

    init_view.update(role="host", mode="managed", phase="host-ready", generation="managed-host",
                     can_cancel=False, message="Initial host launch verified.")
    page.route(initialization_url, initialize)
    poll_next()
    expect(page.locator("#initialization-status")).to_contain_text("choose Invite friends")
    host_launch.update(phase="ready", message="Planet Crafter loaded the verified host profile.")
    poll_next()
    expect(page.locator("#host-launch-status")).to_contain_text("Open a multiplayer world")
    expect(page.locator("#initialization")).to_be_hidden()
    host_launch.update(phase="hosting", message="Planet Crafter confirmed the online host world.")
    poll_next()
    expect(page.locator("#host-launch-status")).to_contain_text("choose Invite friends")
    expect(page.locator("#initialization")).to_be_hidden()
    page.unroute(initialization_url, initialize)
    page.unroute(origin + "/api/host-launch", launch_host)
    page.unroute(origin + "/api/state", host_state)

    managed_setup = {
        "root": root, "manager": "vortex", "bepinex": True, "modconfmenu": True,
        "loader_target": "Windows x64", "available": True, "installed_matches": True,
        "f7_flags_verified": True, "f7_ownership": "external", "f7_path": "plugins/Local/PlayerSyncPlugin.dll",
        "f7_problem": "A mod manager tracks this bridge. Use that manager to update it.",
        "reason": "The matching Player Sync bridge is deployed.",
        "provision": {"phase": "manager", "message": "Vortex manages this deployment."},
    }
    unexpected_provision = []

    def vortex_setup(route):
        if route.request.method == "POST":
            unexpected_provision.append(route.request.post_data_json)
        route.fulfill(json=managed_setup)

    def vortex_state(route):
        response = route.fetch()
        route.fulfill(response=response, json={**response.json(), "manager": "vortex", "game_open": False,
                                               "game_state": "closed", "steam_invite_bridge": "closed"})

    page.route(origin + "/api/setup", vortex_setup)
    page.route(origin + "/api/state", vortex_state)
    page.reload()
    open_advanced()
    expect(page.locator("#setup-status")).to_contain_text("The matching Player Sync bridge is deployed.")
    readiness = page.locator("#steam-readiness")
    expect(readiness).to_be_empty()
    expect(page.locator("#first-setup")).to_be_hidden()
    retry = page.locator("#retry-provision")
    expect(retry).to_be_hidden()
    retry.dispatch_event("click")
    assert not unexpected_provision

    check_dependencies = page.get_by_role("button", name="Check dependencies")
    managed_setup.update(installed_matches=False, reason="Prepare the matching package to import in the selected manager.")
    check_dependencies.click()
    expect(readiness).to_have_text(managed_setup["reason"])
    managed_setup.update(loader_problem="Vortex could not verify the selected BepInEx loader.")
    check_dependencies.click()
    expect(readiness).to_have_text(managed_setup["loader_problem"])
    managed_setup.pop("loader_problem")
    managed_setup.update(installed_matches=True, f7_flags_verified=False, f7_problem="Could not verify pending imports.")
    check_dependencies.click()
    expect(readiness).to_have_text(managed_setup["f7_problem"])
    managed_setup.update(f7_flags_verified=True, root="/Other/BepInEx")
    check_dependencies.click()
    expect(page.locator("#setup-status")).to_contain_text("The saved installation changed.")
    expect(readiness).not_to_contain_text("Dependencies verified.")
    page.unroute(origin + "/api/setup", vortex_setup)
    page.unroute(origin + "/api/state", vortex_state)
    page.reload()
    launch_requests = []

    def launch(route):
        launch_requests.append(route.request.post_data_json)
        route.fulfill(json={"status": "checked", "message": "Launch check complete."})

    page.route(origin + "/api/launch", launch)
    open_advanced(multiplayer=True)
    page.get_by_role("button", name="Check launch").click()
    expect(page.locator("#launch-status")).to_have_text("Launch check complete.")
    assert launch_requests[-1]["dryRun"] and not launch_requests[-1]["guest"] and not launch_requests[-1]["play"]
    page.get_by_text("Optional Steam mod comparison").click()
    expect(page.get_by_role("button", name="Play and compare as guest")).to_have_count(0)
    page.get_by_role("button", name="Play and compare as host").click()
    assert not launch_requests[-1]["dryRun"] and not launch_requests[-1]["guest"] and launch_requests[-1]["play"]
    page.get_by_text("Optional Steam mod comparison").click()
    page.unroute(origin + "/api/launch", launch)
    legacy_bridge = {"id": "playersyncplugin", "version": "0.7.3", "sha256": "1" * 64, "role": "required",
                     "source_ref": "https://www.nexusmods.com/planetcrafter/mods/338", "label": "Player Sync"}
    old_gameplay = {"id": "example", "version": "1.0", "sha256": "2" * 64, "role": "optional",
                    "source_ref": "https://www.nexusmods.com/planetcrafter/mods/50", "label": "Example"}
    bridge = {**legacy_bridge, "version": "", "sha256": "3" * 64}
    new_deployed = {"id": "transferqueue", "version": "1.0", "sha256": "5" * 64, "role": "optional",
                    "source_ref": "https://www.nexusmods.com/planetcrafter/mods/51", "label": "Transfer queue"}
    profile = {"id": "review", "name": "Trial", "description": "Review existing pins", "items": [old_gameplay, legacy_bridge]}
    inactive = {"id": "inactive", "name": "Travel", "description": "Keep inactive", "items": [old_gameplay, legacy_bridge]}
    profile_fixture = {"active": profile, "profiles": [profile, inactive]}
    pins = []
    profile_writes = []
    verified_bridge = True
    review_manager = "manual"

    def bridge_setup(route):
        route.fulfill(json={"root": root, "manager": review_manager, "version": "1.0.0",
                            "installed_matches": verified_bridge, "bundle_sha256": bridge["sha256"],
                            "installed_sha256": bridge["sha256"], "f7_flags_verified": True,
                            "f7_path": "plugins/Local-PlayerSync/PlayerSyncPlugin.dll"})

    def review_installation(route):
        response = route.fetch()
        route.fulfill(response=response, json={**response.json(), "manager": review_manager})

    def refresh_profile(route):
        reply = {"ok": True, "revision": "fixture"}
        if route.request.method == "POST":
            body = route.request.post_data_json
            if body["action"] == "inventory":
                reply["items"] = [bridge, {**old_gameplay, "version": "2.0", "sha256": "4" * 64}, new_deployed]
            elif body["action"] == "save":
                profile_writes.append(("save", body.get("id")))
                pins.append(body["items"])
                if body.get("id"):
                    saved = next(item for item in profile_fixture["profiles"] if item["id"] == body["id"])
                    saved.update(name=body["name"], items=body["items"])
                else:
                    profile_fixture["profiles"].append({"id": "new", "name": body["name"], "items": body["items"]})
            elif body["action"] == "activate":
                profile_writes.append(("activate", body["id"]))
                profile_fixture["active"] = next(item for item in profile_fixture["profiles"] if item["id"] == body["id"])
            else:
                raise AssertionError(body)
        route.fulfill(json={**reply, **profile_fixture})

    def save_review(action):
        with page.expect_response(lambda response: response.url == origin + "/api/modpack-profiles"
                                  and response.request.method == "POST"
                                  and response.request.post_data_json["action"] == action):
            page.click("#save-profile")
        expect(page.locator("#profile-dialog")).to_be_hidden()

    def expect_profile_flow(source, destination):
        expect(page.locator("#profile-dialog .profile-flow strong")).to_have_text(["From", "To"])
        expect(page.locator("#profile-flow-source")).to_have_text(source)
        expect(page.locator("#profile-flow-destination")).to_have_text(destination)

    page.route(origin + "/api/setup", bridge_setup)
    page.route(origin + "/api/modpack-profiles", refresh_profile)
    page.route(state_path, review_installation)
    page.reload()
    open_advanced()
    select_review = page.locator("#profile-to-manage")
    active_picker = page.locator("#profile")
    review_installed = page.get_by_role("button", name="Review installed mods missing from this profile", exact=True)
    review_dialog = page.locator("#profile-dialog")
    review_save = page.locator("#save-profile")
    additions = page.locator("#profile-additions")
    added_items = page.locator("#profile-addition-items")
    saved_items = page.locator("#profile-items")
    select_review.select_option(profile["id"])
    review_installed.click()
    expect_profile_flow("Game installation on this PC", "Player Sync list “Trial”")
    pin = page.get_by_role("checkbox", name="Update Player Sync from 0.7.3 to 1.0.0 in this profile")
    expect(pin).to_be_visible()
    expect(pin).not_to_be_checked()
    expect(page.locator("#profile-additions-title")).to_have_text("1 mod to add")
    expect(added_items).to_be_visible()
    expect(added_items).to_contain_text("Transfer queue")
    expect(added_items).not_to_contain_text("Example")
    expect(saved_items).to_contain_text("Example")
    expect(saved_items).not_to_contain_text("Transfer queue")
    expect(review_save).to_have_text("Save and use updated list")
    assert not profile_writes
    page.keyboard.press("Escape")
    expect(review_dialog).to_be_hidden()
    expect(active_picker).to_have_value(profile["id"])
    assert not profile_writes

    review_installed.click()
    expect(pin).not_to_be_checked()
    save_review("activate")
    assert profile_writes == [("save", profile["id"]), ("activate", profile["id"])]
    assert {item["id"]: item for item in pins[-1]} == {
        item["id"]: item for item in [old_gameplay, legacy_bridge, new_deployed]
    }
    review_manager = "vortex"
    poll_next()
    expect(page.locator("#manager")).to_have_value("vortex")
    select_review.select_option(inactive["id"])
    review_installed.click()
    expect_profile_flow("Vortex on this PC", "Player Sync list “Travel”")
    expect(added_items).to_be_visible()
    expect(added_items).to_contain_text("Transfer queue")
    expect(review_save).to_have_text("Save profile changes")
    page.fill("#profile-name", "Travel updated")
    expect_profile_flow("Vortex on this PC", "Player Sync list “Travel updated”")
    save_review("save")
    poll_next()
    expect(active_picker).to_have_value(profile["id"])
    assert profile_writes == [("save", profile["id"]), ("activate", profile["id"]), ("save", inactive["id"])]
    assert inactive["name"] == "Travel updated"
    assert {item["id"]: item for item in pins[-1]} == {
        item["id"]: item for item in [old_gameplay, legacy_bridge, new_deployed]
    }

    select_review.select_option(profile["id"])
    review_installed.click()
    expect(pin).to_be_visible()
    expect(page.locator("#profile-scan")).to_have_text("No installed mods are missing from this profile.")
    expect(additions).to_be_hidden()
    expect(review_save).to_be_disabled()
    pin.check()
    expect(saved_items).to_contain_text("Player Sync · update to 1.0.0")
    verified_bridge = False
    page.click("#save-profile")
    expect(page.locator("#profile-error")).to_contain_text("verified Player Sync bridge or profile changed")
    assert len(pins) == 2
    verified_bridge = True
    save_review("activate")
    assert {item["id"]: item for item in pins[-1]} == {
        item["id"]: item for item in [
            old_gameplay, {**legacy_bridge, "version": "1.0.0", "sha256": bridge["sha256"]}, new_deployed,
        ]
    }
    page.click("#create-profile")
    expect_profile_flow("Vortex on this PC", "New Player Sync list")
    page.fill("#profile-name", "New profile")
    expect_profile_flow("Vortex on this PC", "Player Sync list “New profile”")
    expect(review_save).to_have_text("Save and activate")
    save_review("activate")
    assert profile_writes[-2:] == [("save", None), ("activate", "new")]
    assert next(item for item in pins[-1] if item["id"] == bridge["id"])["version"] == "1.0.0"
    page.unroute(origin + "/api/setup", bridge_setup)
    page.unroute(origin + "/api/modpack-profiles", refresh_profile)
    page.unroute(state_path, review_installation)
    page.reload()
    for width in (1184, 820):
        page.set_viewport_size({"width": width, "height": 798})
        assert page.evaluate("document.documentElement.scrollWidth <= innerWidth")
    if os.environ.get("PLAYER_SYNC_LEAN_SCREENSHOT"):
        path = Path(os.environ["PLAYER_SYNC_LEAN_SCREENSHOT"])
        with path.open("xb") as f:
            f.write(page.screenshot(full_page=True))
    # Simulate only the Steam and process states. Exercise the real Lean DOM
    # and capture the approval request without sharing files or opening Steam.
    observed = []
    invitation = {"ok": True, "phase": "idle"}
    game = {
        "game_open": False,
        "game_state": "closed",
        "steam_invite_bridge": "unverified",
        "steam_invite_world": "unknown",
        "session_compatibility": {"status": "missing"},
        "steam_launch_hint": {"phase": "confirmation", "pending_launch": True,
                              "preflight": "disabled", "preflight_message": "Steam Play uses its default route."},
    }

    def running(route):
        response = route.fetch()
        route.fulfill(response=response, json={**response.json(), "guest_session": invitation, **game})

    menu_installed = False

    def dependencies(route):
        route.fulfill(json={
            "root": root,
            "manager": "manual",
            "bepinex": True,
            "modconfmenu": menu_installed,
            "candidates": [{"path": "/Steam/The Planet Crafter", "game_folder": True,
                            "uninitialized": True, "manager": "unknown"}],
        })

    def session(route):
        if route.request.method == "POST":
            data = route.request.post_data_json
            observed.append(data)
            if data["action"] == "approve":
                invitation.update(phase="joining")
            elif data["action"] == "end":
                invitation.update(phase="ended")
        route.fulfill(json=invitation)

    page.route(origin + "/api/state", running)
    page.route(origin + "/api/guest-session", session)
    page.route(origin + "/api/setup", dependencies)
    page.reload()
    expect(page.locator("#steam-launch-status")).to_contain_text("Steam is waiting for your launch confirmation")
    expect(page.locator("#steam-guest-next")).to_contain_text("Choose Continue in Steam")
    expect(page.locator("#steam-launch-options")).to_be_hidden()
    expect(page.locator("#play")).to_be_hidden()
    expect(page.locator("#guest-session-host")).to_be_hidden()
    expect(page.locator("#steam-guest-back")).to_be_hidden()
    game.update(game_open=True, game_state="running")
    game["steam_launch_hint"] = {"phase": "requested"}
    poll_next()
    expect(page.locator("#steam-launch-status")).to_have_text("Steam received the launch request. Waiting for Planet Crafter.")
    expect(page.locator("#steam-launch-recovery")).to_be_hidden()
    game["steam_launch_hint"] = {"phase": "game_unverified"}
    poll_next()
    expect(page.locator("#steam-launch-status")).to_contain_text("Waiting for the game bridge")
    expect(page.locator("#steam-launch-recovery")).to_be_hidden()
    game["steam_launch_hint"] = {
        "phase": "game_unverified", "pending_launch": False,
        "message": "Keep Planet Crafter open. Player Sync is waiting for the game to confirm the Steam invitation.",
    }
    poll_next()
    expect(page.locator("#steam-launch-status")).to_contain_text("Keep Planet Crafter open.")
    expect(page.locator("#steam-launch-recovery")).to_be_hidden()
    expect(page.locator("#play")).to_be_hidden()
    game["steam_launch_hint"] = {"phase": "failed", "message": "The selected modded profile did not start."}
    poll_next()
    expect(page.locator("#steam-launch-status")).to_have_text("The selected modded profile did not start.")
    expect(page.locator("#steam-launch-recovery")).to_be_visible()
    expect(page.locator("#steam-launch-recovery")).to_contain_text("Close any temporary guest game normally")
    expect(page.locator("#steam-launch-recovery")).to_contain_text("fresh invitation from their open world")
    game["steam_launch_hint"] = {"phase": "expired"}
    poll_next()
    expect(page.locator("#steam-launch-status")).to_have_text("The Steam launch request expired.")
    expect(page.locator("#steam-launch-recovery")).to_be_visible()
    game["steam_launch_hint"] = {"phase": "bridge_verified", "message": "The bridge is ready."}
    poll_next()
    expect(page.locator("#steam-launch-status")).to_have_text("The bridge is ready.")
    expect(page.locator("#steam-launch-recovery")).to_be_hidden()
    game["steam_launch_hint"] = None
    poll_next()
    expect(page.locator("#steam-guest-task")).to_be_hidden()
    expect(page.locator("#first-status")).to_have_text("The selected installation needs setup before Steam synchronization.")
    expect(page.locator("#first-step")).to_contain_text("Add ModConfMenu")
    assert not observed
    menu_installed = True
    steam_host = page.get_by_role("button", name="Host via Steam")
    expect(steam_host).to_have_count(0)
    page.get_by_role("button", name="Check dependencies").click()
    expect(page.locator("#steam-readiness")).to_contain_text("Player Sync mod was not detected")
    page.get_by_text("Steam invitation help").click()
    expect(page.get_by_text("“No internet connection”", exact=False)).to_be_visible()
    game.update(steam_invite_bridge="ready", steam_invite_world="other",
                session_compatibility={"status": "stale"})
    poll_next()
    expect(page.locator("#steam-readiness")).to_contain_text("load a multiplayer world first")
    expect(page.locator("#first-setup")).to_be_hidden()
    expect(page.locator("#compatibility-warning")).to_be_hidden()
    expect(steam_host).to_have_count(0)
    game.update(steam_invite_world="hosting", steam_invite_refusal="native",
                lifecycle={"role": "host", "phase": "hosting", "source": "game", "admission": "unconfirmed"},
                session_compatibility={"status": "mismatch", "issues": [{"kind": "no-handshake"}]})
    poll_next()
    expect(page.locator("#session-role")).to_have_text("Session role · Host")
    expect(page.locator("#steam-host-refusal")).to_contain_text("before Player Sync compatibility checks")
    expect(page.locator("#compatibility-warning")).to_contain_text("Compatibility data missing")
    expect(page.locator("#compatibility-warning")).to_contain_text("Player Sync compatibility refusal")
    game.update(steam_invite_refusal="", session_compatibility={
        "status": "mismatch", "live": True, "issues": [{"kind": "hash", "id": "ExampleMod"}],
    })
    poll_next()
    expect(page.locator("#steam-host-refusal")).to_be_hidden()
    expect(page.locator("#compatibility-warning")).to_contain_text("Compatibility warning during play")
    expect(page.locator("#compatibility-warning")).to_contain_text("Different build")
    invitation.update(phase="steamConfirm", role="host", generation="offer1",
                      steamInvite=True, message="Review the requesting friend.")
    poll_next()
    expect(page.locator("#guest-session-details")).to_have_text("Review friend")
    page.locator("#guest-session-details").click()
    page.get_by_role("button", name="Share mods with this friend").click()
    expect(page.locator("#guest-session-details")).to_have_text("Session details")
    page.keyboard.press("Escape")
    page.locator("#guest-session-end").click()
    expect(page.locator("#guest-session-end")).to_be_hidden()
    assert observed == [{"action": "approve", "generation": "offer1"},
                        {"action": "end", "generation": "offer1"}], observed
    game.update(lifecycle={"role": "guest", "phase": "joining", "source": "game", "admission": "pending"})
    poll_next()
    expect(page.locator("#session-role")).to_have_text("Session role · Guest · Waiting to enter the world")
    game.update(lifecycle={"role": "guest", "phase": "connected", "source": "game", "admission": "connected"})
    poll_next()
    expect(page.locator("#session-role")).to_contain_text("Connected to the world · Host settings unverified")
    game.update(lifecycle={"role": "guest", "phase": "waiting", "source": "session", "admission": "pending"},
                session_compatibility={"status": "stale"})
    invitation.update(phase="waiting", role="guest", generation="guest-waiting", steamInvite=True,
                      message="Checking the Steam invitation with the host.")
    poll_next()
    guest_next = page.locator("#steam-guest-next")
    expect(guest_next).to_have_text(invitation["message"])
    expect(page.locator("#compatibility-warning")).to_be_hidden()
    expect(page.locator("#guest-session-status")).to_be_hidden()
    expect(page.locator("#steam-guest-back")).to_be_hidden()
    invitation.update(message="Steam invitation received. Waiting for the host to reply. Keep the game open. "
                              "If an earlier request is still waiting, the host can cancel that request in Session details.")
    poll_next()
    expect(guest_next).to_have_text(invitation["message"])
    expect(page.locator("#steam-launch-notice")).to_be_hidden()
    game.update(lifecycle={"role": "guest", "phase": "connected", "source": "game", "admission": "connected"},
                steam_launch_hint={"phase": "failed", "message": "The game invitation ended."})
    invitation.update(phase="ended", hostSettings={"count": 3, "status": "staged"},
                      message="Planet Crafter connected to a multiplayer world. "
                              "Player Sync ended the pending Steam invitation and left the game open.")
    poll_next()
    expect(guest_next).to_have_text("Planet Crafter is connected to a multiplayer world. "
                                  "The pending Steam invitation ended. You can keep playing.")
    expect(page.locator("#steam-guest-back")).to_be_visible()
    expect(page.locator("#guest-session-status")).to_be_hidden()
    expect(page.locator("#steam-launch-notice")).to_be_hidden()
    expect(page.locator("#steam-guest-progress")).to_be_hidden()
    expect(page.locator("#session-role")).to_contain_text("Host settings unverified")
    assert [request["action"] for request in observed] == ["approve", "end"], observed
    game.update(lifecycle={"role": "guest", "phase": "joining", "source": "game", "admission": "pending"},
                steam_launch_hint=None)
    invitation.update(phase="reviewing", role="guest", generation="guest-review", requiresShare=True, sharingDefault=False,
                      steamInvite=True, required=[{"id": "mismatch", "name": "RequiredMod.dll"}],
                      hostSettings={"count": 3, "status": "offered"})
    poll_next()
    expect(page.locator("#steam-guest-task")).to_be_visible()
    expect(page.locator("#steam-guest-next")).to_contain_text("Review mods in Player Sync")
    expect(page.locator("#play")).to_be_hidden()
    page.get_by_role("button", name="Review mods", exact=True).click()
    expect(page.get_by_text("RequiredMod.dll", exact=True)).to_be_visible()
    expect(page.locator("dialog[open]")).to_contain_text("The host is sharing settings for 3 mods.")
    approve = page.get_by_role("button", name="Approve and join")
    expect(approve).to_be_disabled()
    share = page.get_by_role("checkbox", name="Share loaded mod IDs", exact=False)
    expect(share).not_to_be_checked()
    share.check()
    expect(approve).to_be_enabled()
    approve.click()
    page.keyboard.press("Escape")
    assert observed[-1] == {"action": "approve", "generation": "guest-review", "uiIDs": [], "shareManifest": True}
    invitation.update(phase="syncing", message="Waiting for the main menu to verify host settings.",
                      cacheBytes=1024, downloadBytes=1024 * 1024)
    poll_next()
    expect(page.locator("#steam-guest-next")).to_have_text("Waiting for the main menu to verify host settings.")
    guest_progress = page.locator("#steam-guest-progress")
    expect(guest_progress).to_be_hidden()
    open_advanced()
    expect(guest_progress).to_be_visible()
    expect(guest_progress).to_have_text(
        "The host is sharing settings for 3 mods. · 1 KiB available in verified local files · 1.0 MiB downloaded")
    advanced_options.click()
    invitation.update(phase="joining", hostSettings={"count": 7, "status": "temporary"})
    poll_next()
    expect(page.locator("#steam-guest-next")).to_contain_text("Joining in the current game")
    expect(guest_progress).to_contain_text("Using host settings for 7 mods this session.")
    expect(page.locator("#play")).to_be_hidden()
    check_window_fit()
    invitation.update(phase="ready")
    poll_next()
    expect(page.locator("#steam-guest-next")).to_contain_text("No need to press Play again")
    expect(page.locator("#play")).to_be_hidden()
    expect(page.locator("#session-role")).to_have_text("Joining through Steam")
    pending_guest_writes = observed.copy()
    invitation.update(phase="running", hostSettings={"count": 3, "status": "staged", "stacking": True, "standaloneCraft": True})
    poll_next()
    expect(page.locator("#steam-guest-next")).to_have_text("Joining your friend’s world…")
    expect(guest_progress).to_be_hidden()
    expect(page.locator("#steam-launch-recovery")).to_be_hidden()
    expect(page.locator("#play")).to_be_hidden()
    expect(page.locator("#steam-guest-back")).to_be_hidden()
    expect(guest_progress).to_be_hidden()
    open_advanced()
    expect(guest_progress).to_contain_text("Host settings are ready for 3 mods.")
    advanced_options.click()
    invitation.update(phase="running", message="Joining your friend’s world…")
    poll_next()
    expect(page.locator("#steam-guest-next")).to_have_text("Joining your friend’s world…")
    assert observed == pending_guest_writes, observed
    check_window_fit()
    package_rows = [
        {"id": "fieldterminal", "name": "Field Terminal", "version": "1.1.0", "status": "needed",
         "reason": "missing", "archiveSize": 6, "archiveSHA256": "a" * 64,
         "sourceUrl": "https://www.nexusmods.com/planetcrafter/mods/220?tab=files"},
        {"id": "warningsounds", "name": "Warning Sounds", "version": "1.0.5", "status": "needed",
         "reason": "incomplete", "archiveSize": 6, "archiveSHA256": "b" * 64,
         "sourceUrl": "https://www.nexusmods.com/planetcrafter/mods/72?tab=files"},
        {"id": "savekeeper", "name": "SaveKeeper", "version": "1.0.0", "status": "needed",
         "reason": "missing", "archiveSize": 6, "archiveSHA256": "c" * 64, "localArchiveOnly": True},
    ]
    recovery = {"phase": "idle", "rows": package_rows}
    invitation.update(phase="failed", generation="package-review", packageRecovery=recovery)
    poll_next()
    package_panel = page.locator("#guest-package-recovery")
    expect(package_panel).to_be_visible()
    expect(package_panel).to_contain_text("Field Terminal 1.1.0")
    expect(package_panel).to_contain_text("Warning Sounds 1.0.5")
    expect(package_panel).to_contain_text("SaveKeeper 1.0.0")
    expect(package_panel).to_contain_text("Requires a matching local ZIP")
    expect(package_panel.get_by_role("link", name="Get Field Terminal on Nexus Mods")).to_have_attribute(
        "href", "https://www.nexusmods.com/planetcrafter/mods/220?tab=files")

    def recover_packages(route):
        assert route.request.headers["x-csrf-token"]
        body = route.request.post_data_json
        assert body["generation"] == "package-review"
        recovery["phase"] = {"start": "waiting", "cancel": "cancelled"}[body["action"]]
        route.fulfill(status=202, json=invitation)

    def import_package(route):
        assert route.request.headers["x-csrf-token"]
        assert route.request.headers["x-session-generation"] == "package-review"
        assert route.request.headers["x-package-id"] == "fieldterminal"
        assert route.request.post_data_buffer == b"sample"
        for row in package_rows:
            row["status"] = "verified"
        recovery["phase"] = "ready"
        route.fulfill(status=202, json=invitation)

    page.route(origin + "/api/guest-packages", recover_packages)
    page.route(origin + "/api/guest-packages/zip", import_package)
    get_missing = package_panel.get_by_role("button", name="Get missing mods")
    package_action_url = origin + "/api/guest-packages"
    with page.expect_response(lambda reply: reply.url == package_action_url and reply.request.method == "POST"):
        get_missing.click()
    poll_next()
    expect(package_panel).to_contain_text("Save the matching ZIP")
    with page.expect_response(lambda reply: reply.url == package_action_url and reply.request.method == "POST"):
        package_panel.get_by_role("button", name="Cancel package check").click()
    poll_next()
    expect(package_panel).to_contain_text("acquisition cancelled")
    for row in package_rows:
        row["localArchiveOnly"] = True
    poll_next()
    expect(package_panel.get_by_role("button", name="Check Downloads")).to_be_visible()
    expect(get_missing).to_be_hidden()
    choose = package_panel.get_by_role("button", name="Choose ZIP for Field Terminal")
    with page.expect_file_chooser() as opened:
        choose.click()
    with page.expect_response(lambda reply: reply.url == package_action_url + "/zip"
                              and reply.request.method == "POST"):
        opened.value.set_files({"name": "package.zip", "mimeType": "application/zip", "buffer": b"sample"})
    poll_next()
    expect(package_panel).to_contain_text("Packages verified")
    expect(package_panel).to_contain_text("fresh Steam invitation")
    expect(get_missing).to_be_hidden()
    invitation.update(phase="failed", retryPending=True, message="A new Steam invitation is waiting for cleanup.")
    poll_next()
    expect(package_panel).to_be_hidden()
    expect(page.locator("#steam-guest-next")).to_contain_text("A fresh Steam invitation is waiting")
    expect(page.locator("#steam-guest-back")).to_be_hidden()
    expect(page.locator("#steam-launch-recovery")).to_be_hidden()
    expect(page.locator("#steam-launch-status")).to_have_text("A new Steam invitation is waiting for cleanup.")
    invitation.update(phase="running", retryPending=False, generation="guest-verified", admission="connected",
                      hostSettings={"count": 1, "status": "matched"})
    poll_next()
    expect(page.locator("#steam-guest-next")).to_have_text("Planet Crafter entered the invited host’s world.")
    expect(guest_progress).to_contain_text("Your settings match the host for 1 mod.")
    game.update(lifecycle={"role": "guest", "phase": "connected", "source": "game", "admission": "connected"},
                session_compatibility={"status": "stale"})
    # An authenticated invitation can admit a guest with no settings to copy.
    # Keep the guest in the world without recommending another invitation.
    for status in ("matched", "staged"):
        invitation.update(hostSettings={"count": 0, "status": status})
        poll_next()
        expect(page.locator("#session-role")).to_have_text("Session role · Guest · Connected to the world")
        expect(guest_next).to_have_text("Planet Crafter entered the invited host’s world.")
        expect(guest_progress).not_to_contain_text("0 mods")
    for settings in (None, {"count": 0, "status": "offered"}, {"count": -1, "status": "matched"}):
        invitation.update(hostSettings=settings)
        poll_next()
        expect(page.locator("#session-role")).to_contain_text("Host settings unverified")
    invitation.update(hostSettings={"count": 0, "status": "matched"})
    verification_error = "The session inventory changed after the guest entered the world."
    invitation.update(phase="failed", admission="", retryPending=True, message=verification_error)
    poll_next()
    expect(page.locator("#steam-guest-next")).to_have_text(
        "Planet Crafter is connected to a multiplayer world. Player Sync could not verify this session.")
    expect(page.locator("#steam-launch-status")).to_have_text(verification_error)
    expect(page.locator("#session-role")).to_contain_text("Connected to the world · Session verification failed")
    expect(page.locator("#guest-session-status")).to_be_hidden()
    expect(page.locator("#steam-guest-back")).to_be_visible()
    expect(page.locator("#steam-launch-options")).to_be_hidden()
    expect(page.locator("#steam-guest-setup")).to_be_hidden()
    expect(page.locator("#steam-launch-recovery")).to_be_hidden()
    expect(page.locator("#steam-guest-progress")).to_be_hidden()
    expect(page.locator("#compatibility-warning")).to_be_hidden()
    invitation.update(retryPending=False)
    expect(package_panel).to_be_hidden()
    expect(page.locator("#steam-launch-recovery")).to_be_hidden()
    invitation.pop("packageRecovery")
    game.update(lifecycle={"role": "unassigned", "phase": "menu", "source": "game", "admission": "unconfirmed"})
    poll_next()
    expect(page.locator("#steam-guest-next")).to_have_text("This invitation did not confirm entry to the host’s world.")
    expect(page.locator("#steam-launch-recovery")).to_be_visible()

    # Returning after admitted play is distinct from a failed attempt. The
    # Steam log can still describe the ended launch as failed.
    writes_before_return = list(observed)
    profile_before_return = page.locator("#profile").input_value()
    invitation.update(phase="ended", generation="guest-verified", admission="disconnected",
                      returnedToMenu=True, message="The game invitation ended. Check Multiplayer session for details.")
    game["steam_launch_hint"] = {"phase": "failed", "pending_launch": False, "message": invitation["message"]}
    rejoin = "You left the multiplayer world. Ask your friend for a fresh Steam invitation to rejoin."
    poll_next()
    expect(page.locator("#steam-guest-next")).to_have_text(
        "You’re back at the main menu. Ask your friend for a fresh Steam invitation to rejoin.")
    expect(page.locator("#session-role")).to_have_text("Guest session ended")
    expect(page.locator("#steam-guest-back")).to_be_hidden()
    expect(page.locator("#steam-launch-options")).to_be_hidden()
    expect(page.locator("#steam-launch-notice")).to_be_hidden()
    expect(page.locator("#guest-return-status")).to_be_hidden()
    expect(page.locator("#compatibility-warning")).to_be_hidden()
    expect(page.locator("#play")).to_be_hidden()

    game.update(game_open=False, game_state="closed", lifecycle={"phase": "closed", "role": "unassigned"})
    poll_next()
    for reopen in (False, True):
        if reopen:
            page.reload()
        expect(page.locator("#guest-return-status")).to_have_text(rejoin)
        expect(page.locator("#guest-return-status")).to_be_visible()
        expect(page.locator("#steam-guest-task")).to_be_hidden()
        expect(page.locator("#steam-launch-recovery")).to_be_hidden()
        expect(page.locator("#guest-session-host")).to_be_enabled()
        expect(page.locator("#steam-guest-open")).to_be_enabled()
        expect(page.locator("#play")).to_be_enabled()
        expect(advanced_options).to_have_attribute("aria-expanded", "false")
        expect(page.locator("#profile")).to_have_value(profile_before_return)

    game["steam_launch_hint"] = {"phase": "confirmation", "pending_launch": True}
    poll_next()
    expect(page.locator("#session-role")).to_have_text("Joining through Steam")
    expect(page.locator("#steam-guest-next")).to_contain_text("Choose Continue in Steam")
    expect(page.locator("#guest-return-status")).to_be_hidden()
    expect(page.locator("#play")).to_be_hidden()
    invitation.pop("returnedToMenu")
    invitation.update(generation="fresh-guest-ticket", phase="waiting", admission="pending",
                      message="Checking the new invitation with your friend.")
    game.update(game_open=True, game_state="running", steam_launch_hint=None)
    poll_next()
    expect(page.locator("#steam-guest-next")).to_have_text(invitation["message"])
    invitation.update(phase="ended", admission="disconnected", message="Connection to the host was lost.")
    game.update(game_open=False, game_state="closed")
    poll_next()
    expect(page.locator("#steam-launch-status")).to_have_text(invitation["message"])
    expect(page.locator("#steam-launch-status")).to_have_class("field-error")
    expect(page.locator("#steam-launch-recovery")).to_be_visible()
    expect(page.locator("#steam-launch-recovery")).not_to_contain_text("Close any temporary guest game")
    assert observed == writes_before_return, observed

    game.update(game_open=True, game_state="running")
    game.update(lifecycle={"role": "guest", "phase": "connected", "source": "game", "admission": "connected"})
    invitation.update(phase="running")
    invitation.update(steamInvite=False, generation="guest-with-session-code", admission="",
                      hostSettings={"count": 3, "status": "staged"})
    poll_next()
    expect(page.locator("#session-role")).to_contain_text("Host settings are ready for 3 mods.")
    expect(page.locator("#session-role")).not_to_contain_text("Host settings unverified")
    assert not faults, faults
    browser.close()
