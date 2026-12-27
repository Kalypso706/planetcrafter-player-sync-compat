"""Exercise setup recovery in the real embedded desktop with mocked manager results."""

import os
import sys
from pathlib import Path
from urllib.parse import urlsplit

from playwright.sync_api import expect, sync_playwright


def manager_intent(role, manager, selection=""):
    body = {"action": role, "source": "manager", "manager": manager}
    if selection:
        body["selection"] = selection
    return body


class SetupFixture:
    def __init__(self, root, manager="vortex"):
        self.root = root
        self.manager = manager
        self.saved = False
        self.requests = []
        self.settings_writes = []
        self.exports = []
        self.view = {"phase": "idle"}
        self.complete = False
        self.faults = []
        self.candidates = [
            {"path": root, "manager": manager},
            {"path": root + "-thunderstore", "manager": "thunderstore"},
        ]

    def initialize(self, route):
        if route.request.method == "POST":
            body = route.request.post_data_json
            self.requests.append(body)
            self.complete = False
            self.view = {
                "role": body["action"], "phase": "checking",
                "generation": f"job-{len(self.requests)}",
                "can_cancel": True, "message": "Checking the Steam game and installed mod managers.",
            }
        elif self.complete and self.view["phase"] == "checking":
            self.finish_initialization()
        route.fulfill(json={**self.view, "managers": ["vortex", "thunderstore"]})

    def finish_initialization(self):
        chosen = self.requests[-1].get("manager")
        self.view.update(phase="blocked", can_cancel=False, mode="managed")
        if chosen == "thunderstore":
            self.view.update(recovery="use-vortex", message="Vortex owns this game's deployment.")
        else:
            self.view.update(
                manager="vortex", recovery="review-bridge",
                message="The deployed Player Sync bridge differs from the bundled build.",
            )

    def setup(self, route):
        if route.request.method == "POST":
            body = route.request.post_data_json
            self.exports.append(body)
            route.fulfill(json={
                "ok": True, "path": "C:/Downloads/PlayerSync-vortex.zip",
                "message": "Prepared the verified bridge ZIP.",
            })
            return
        route.fulfill(json=self.setup_view())

    def setup_view(self):
        response = {"candidates": self.candidates}
        if self.saved:
            response.update(
                root=self.root, manager=self.manager, version="1.1.6",
                bepinex=True, modconfmenu=True, f7_path="plugins/PlayerSyncPlugin.dll",
                installed_version="1.1.5", available=True, installed_matches=False,
                action="export", format="vortex", revision="fixture",
                reason="Prepare the matching package to import in Vortex.",
            )
        return response

    def handle(self, route, origin):
        request = route.request
        if not request.url.startswith(origin + "/"):
            self.faults.append("unexpected external request")
            route.abort()
            return
        path = urlsplit(request.url).path
        if request.method == "POST" and not request.headers.get("x-csrf-token"):
            self.faults.append(f"missing CSRF token for {path}")
            route.abort()
        elif path == "/api/initialization":
            self.initialize(route)
        elif path == "/api/setup":
            self.setup(route)
        elif path == "/api/settings" and request.method == "POST":
            body = request.post_data_json
            self.settings_writes.append((body.get("root"), body.get("manager")))
            if self.settings_writes != [(self.root, self.manager)]:
                self.faults.append("unexpected installation selection")
                route.abort()
                return
            response = route.fetch(max_redirects=0)
            self.saved = response.ok
            route.fulfill(response=response)
        elif path == "/api/suggestions":
            route.fulfill(json={"status": "idle"})
        elif request.method == "POST":
            self.faults.append(f"unexpected write to {path}")
            route.abort()
        else:
            route.continue_()


class VortexUpdateFixture(SetupFixture):
    messages = {
        "pending": "Vortex is updating the Player Sync bridge.",
        "blocked": "Vortex was busy. Finish the current task and retry the update.",
        "settled": "Vortex deployed the matching Player Sync bridge.",
    }

    def __init__(self, root, confirm_first=False):
        super().__init__(root)
        self.confirmed = not confirm_first
        self.updated = False
        self.profile_pins_need_finish = False
        self.finish_available = False
        self.updates = []
        self.rejections = []
        self.reject_next = False
        self.phase = ""
        self.hold_next_setup = False
        self.held_setup = None
        self.guest_session = None
        self.host_launch = None
        self.host_launches = []
        self.active_profile = None
        self.compatibility = None
        self.manager_selection = {
            "root": root, "manager": "vortex", "name": "Returning Vortex profile",
            "selection": "c" * 64, "status": "ready",
        }

    def update_view(self):
        message = self.messages[self.phase]
        if self.updates and self.updates[-1]["action"] == "confirm-vortex":
            message = {
                "pending": "Vortex is confirming the deployment.",
                "settled": "Vortex confirmed the deployment. The bridge can now be updated.",
            }.get(self.phase, message)
        if self.profile_pins_need_finish:
            return {"phase": self.phase, "message": {
                "blocked": "Vortex deployed the bridge but profile verification still needs attention.",
                "pending": "Finishing the saved Vortex profile update.",
            }.get(self.phase, message)}
        return {"phase": self.phase, "message": message}

    def next_action(self):
        if self.phase == "pending":
            return ""
        if self.updated:
            return "finish-vortex" if self.profile_pins_need_finish and self.finish_available else ""
        return "update-vortex" if self.confirmed else "confirm-vortex"

    def settle(self):
        self.phase = "settled"
        if self.updates[-1]["action"] == "confirm-vortex":
            self.confirmed = True
        else:
            self.updated = True
            self.profile_pins_need_finish = False

    def setup_view(self):
        response = super().setup_view()
        if not self.saved:
            return response
        action = self.next_action()
        reason = {
            "confirm-vortex": "Confirm your active Vortex deployment before reviewing the Player Sync bridge update.",
            "update-vortex": "Vortex can update the Player Sync bridge in your active profile.",
            "finish-vortex": "Vortex already updated the mod. Save that version in your active Player Sync profile.",
        }.get(action, "The matching Player Sync bridge is deployed." if self.updated else "Review the Vortex deployment.")
        response.update(
            action=action,
            revision=f"vortex-{len(self.updates)}-{len(self.rejections)}",
            reason=reason,
            installed_matches=self.updated,
            installed_version="1.1.6" if self.updated else "1.1.5",
            loader_target="Windows x64", f7_flags_verified=True, f7_ownership="external",
            f7_problem="A mod manager tracks this bridge. Use that manager to update it.",
            provision={"phase": "manager"},
        )
        if self.phase:
            response["vortex_update"] = self.update_view()
        if self.profile_pins_need_finish:
            response["bridge_update"] = {
                "status": "vortex-review", "message": "Review verification of the active Vortex profile.",
            }
        return response

    def setup(self, route):
        if route.request.method == "GET":
            if self.hold_next_setup:
                self.hold_next_setup = False
                self.held_setup = (route, self.setup_view())
                return
            super().setup(route)
            return
        body = route.request.post_data_json
        if body.get("action") not in {"confirm-vortex", "update-vortex", "finish-vortex"}:
            self.faults.append(f"unexpected setup action {body.get('action')}")
            route.abort()
            return
        expected = {
            "action": self.next_action(), "root": self.root,
            "manager": "vortex", "revision": self.setup_view()["revision"],
        }
        if body != expected:
            self.faults.append(f"duplicate or stale Vortex update request {body}")
            route.abort()
            return
        if self.reject_next:
            self.reject_next = False
            self.rejections.append(body)
            route.fulfill(status=409, json={
                "error": "Setup changed since review. Refresh setup and confirm the current action.",
            })
            return
        self.updates.append(body)
        self.phase = "pending"
        route.fulfill(status=202, json={
            "ok": True, "message": self.update_view()["message"], "vortex_update": self.update_view(),
        })

    def finish_initialization(self):
        if self.updated and not self.profile_pins_need_finish:
            guest = self.view["role"] == "guest"
            self.view.update(
                phase="guest-ready" if guest else "host-ready", can_cancel=False,
                manager="vortex", mode="managed",
                message="Set up Steam Launch Options once, then choose Play Game in your friend’s Steam invitation." if guest else
                "Open an online world and invite your friend.",
            )
        else:
            super().finish_initialization()

    def handle(self, route, origin):
        request = route.request
        path = urlsplit(request.url).path
        if request.url.startswith(origin + "/"):
            if path == "/api/state" and (self.saved or self.host_launch or self.guest_session or self.compatibility):
                original = route.fetch(max_redirects=0)
                state = original.json()
                state.update(host_launch=self.host_launch, guest_session=self.guest_session)
                if self.saved:
                    state["manager_selection"] = self.manager_selection
                if self.compatibility:
                    state["session_compatibility"] = self.compatibility
                route.fulfill(response=original, json=state)
                return
            if path == "/api/guest-session" and self.guest_session and request.method == "GET":
                route.fulfill(json=self.guest_session)
                return
            if path == "/api/modpack-profiles" and self.active_profile and request.method == "GET":
                route.fulfill(json={
                    "active": self.active_profile, "profiles": [self.active_profile], "revision": "returning-profile",
                })
                return
            if path == "/api/host-launch" and request.method == "POST":
                self.launch_host(route)
                return
        super().handle(route, origin)

    def launch_host(self, route):
        body = route.request.post_data_json
        expected = {
            "action": "start", "source": "manager", "root": self.root, "manager": "vortex",
            "selection": self.manager_selection["selection"],
        }
        if not route.request.headers.get("x-csrf-token") or body != expected or not self.updated:
            self.faults.append(f"unexpected Host start {body}")
            route.abort()
            return
        self.host_launches.append(body)
        self.host_launch = {
            "phase": "verifying", "generation": "current-host", "manager": "vortex",
            "message": "Waiting for the game bridge and loaded mod inventory.",
        }
        route.fulfill(json=self.host_launch)


class ManagerSelectionFixture(SetupFixture):
    def __init__(self, root):
        super().__init__(root)
        self.alpha = self.selection("Lantern workshop", "a")
        self.beta = self.selection("River expedition", "b")
        self.current = self.alpha
        self.loaded = None
        self.game_open = False
        self.host_launch = None
        self.guest_session = None
        self.steam_launch_hint = None
        self.host_attempts = []
        self.accepted_hosts = []
        self.launch_checks = []
        self.route_writes = []
        self.join_selections = []
        self.saved_list_active = False
        self.suggestions = None
        self.suggestion_decisions = []
        self.require_suggestion_review = False
        self.steam_route = {
            "state": "switch", "can_switch": True, "can_restore": True, "revision": "switch-route",
            "current_profile": self.alpha["name"], "selected_profile": self.beta["name"], "manager": "vortex",
            "message": "Steam Play uses Lantern workshop. Review the River expedition profile before joining.",
        }
        self.change_during_request = True
        self.local_profile = {"id": "pack-local", "name": "Saved Player Sync list", "items": []}

    def initialize(self, route):
        if route.request.method == "POST" and route.request.post_data_json.get("action") == "guest":
            body = route.request.post_data_json
            if body != manager_intent("guest", "vortex", self.current["selection"]):
                self.faults.append(f"unexpected managed Join request {body}")
                route.abort()
                return
            self.join_selections.append(self.current["selection"])
        super().initialize(route)

    def finish_initialization(self):
        if self.view.get("role") != "guest":
            super().finish_initialization()
            return
        self.view.update(phase="blocked", mode="managed", manager="vortex", can_cancel=False)
        if self.join_selections[-1] != self.current.get("selection"):
            self.view.update(
                recovery="review-deployment",
                message="The selected Vortex profile changed during Join preparation. Review the current profile and retry.",
            )
        elif self.require_suggestion_review:
            self.suggestions = {
                "status": "ready", "pending": 1, "launch_hold": "review", "deployment": {"status": "idle"},
                "rows": [{"kind": "patch", "id": "requiredfix", "key": "required-fix",
                          "name": "Required signed repair", "version": "2.0.0", "state": "pending"}],
            }
            self.view.update(
                recovery="review-suggestions",
                message="Review the required suggested repair before joining.",
            )
        elif self.steam_route["state"] == "switch":
            self.view.update(
                recovery="switch-steam-route",
                message="Steam Play still uses a different Vortex profile. Confirm the selected profile before joining.",
            )
        else:
            self.view.update(
                phase="guest-ready", selection=self.join_selections[-1],
                message="Choose Play Game on your friend’s Steam invitation.",
            )

    def selection(self, name, character):
        return {
            "root": self.root, "manager": "vortex", "name": name,
            "selection": character * 64, "status": "ready",
        }

    def setup_view(self):
        response = super().setup_view()
        if self.saved:
            response.update(
                action="", installed_matches=True, installed_version="1.1.6",
                loader_target="Windows x64", f7_flags_verified=True, f7_ownership="external",
                reason="The matching Player Sync bridge is deployed.",
                provision={"phase": "manager"},
            )
        return response

    def handle(self, route, origin):
        request = route.request
        path = urlsplit(request.url).path
        if request.url.startswith(origin + "/"):
            if path == "/api/state" and self.saved:
                original = route.fetch(max_redirects=0)
                state = original.json()
                hosting = self.game_open and self.host_launch and self.host_launch["phase"] == "ready"
                state.update(
                    manager_selection=self.current, manager_loaded_selection=self.loaded,
                    host_launch=self.host_launch, guest_session=self.guest_session,
                    steam_launch_hint=self.steam_launch_hint,
                    game_open=self.game_open, game_state="running" if self.game_open else "closed",
                    steam_invite_bridge="ready" if hosting else "closed",
                    steam_invite_world="hosting" if hosting else "unknown",
                )
                if hosting:
                    state["lifecycle"] = {"role": "host", "source": "game", "phase": "hosting"}
                if self.suggestions is not None:
                    state["suggestions"] = self.suggestions
                route.fulfill(response=original, json=state)
                return
            if path == "/api/suggestions" and self.suggestions is not None:
                if request.method == "POST":
                    body = request.post_data_json
                    if not request.headers.get("x-csrf-token"):
                        self.faults.append("suggestion action lacked CSRF protection")
                        route.abort()
                        return
                    if (body == {"action": "accepted", "key": "viewer-offer"} and
                            self.current == self.alpha and self.suggestions.get("launch_hold") == ""):
                        self.suggestion_decisions.append(body)
                        self.suggestions = {
                            **self.suggestions,
                            "launch_hold": "review",
                            "rows": [{**self.suggestions["rows"][0], "state": "accepted"}],
                        }
                    elif body == {"action": "skipped", "key": "required-fix"} and self.require_suggestion_review:
                        self.suggestion_decisions.append(body)
                        self.require_suggestion_review = False
                        self.suggestions = {"status": "ready", "pending": 0, "launch_hold": ""}
                    elif body != {"action": "refresh"}:
                        self.faults.append(f"unexpected suggestion action {body}")
                        route.abort()
                        return
                route.fulfill(json=self.suggestions)
                return
            if path == "/api/suggestions/install" and self.suggestions is not None:
                self.faults.append("a ZIP selected for the previous profile reached the installer")
                route.abort()
                return
            if path == "/api/guest-session" and self.guest_session and request.method == "GET":
                route.fulfill(json=self.guest_session)
                return
            if path == "/api/modpack-profiles" and request.method == "GET":
                route.fulfill(json={
                    "active": self.local_profile if self.saved_list_active else None,
                    "profiles": [self.local_profile], "revision": "saved-list-revision",
                })
                return
            if path == "/api/steam-route":
                self.handle_steam_route(route)
                return
            if path == "/api/host-launch" and request.method == "POST":
                self.request_host(route)
                return
            if path == "/api/launch" and request.method == "POST":
                body = request.post_data_json
                dry_run = body.get("dryRun")
                expected = {
                    "source": "manager", "root": self.root, "manager": "vortex",
                    "selection": self.current.get("selection"), "dryRun": dry_run,
                }
                if not request.headers.get("x-csrf-token") or body != expected or type(dry_run) is not bool:
                    self.faults.append(f"unexpected manager launch check {body}")
                    route.abort()
                    return
                self.launch_checks.append(body)
                route.fulfill(json={
                    "status": "checked" if dry_run else "blocked",
                    "message": "The selected Vortex profile is ready." if dry_run else "The monitor received Play for this Vortex profile.",
                })
                return
        super().handle(route, origin)

    def handle_steam_route(self, route):
        if route.request.method == "POST":
            body = route.request.post_data_json
            action = body.get("action")
            if (action not in {"switch", "restore"} or not self.steam_route.get("can_" + action)
                    or body != {"action": action, "revision": self.steam_route.get("revision")}
                    or not route.request.headers.get("x-csrf-token")):
                self.faults.append(f"unexpected Steam route action {body}")
                route.abort()
                return
            self.route_writes.append(body)
            if body["action"] == "switch":
                self.steam_route = {
                    "state": "enabled", "can_restore": True, "revision": "restore-route",
                    "message": "Steam Play now uses River expedition.",
                }
            else:
                self.steam_route = {"state": "ready", "message": "The original Steam Play launch options were restored."}
        route.fulfill(json=self.steam_route)

    def request_host(self, route):
        body = route.request.post_data_json
        self.host_attempts.append(body)
        expected = {
            "action": "start", "source": "manager",
            "root": self.root, "manager": "vortex", "selection": self.current.get("selection"),
        }
        if not route.request.headers.get("x-csrf-token") or body != expected or self.current["status"] != "ready":
            self.faults.append(f"unexpected manager Host request {body}")
            route.abort()
            return
        if self.change_during_request:
            self.change_during_request = False
            self.current = self.beta
            route.fulfill(status=409, json={"error": "The active Vortex profile changed. Review the current selection."})
            return
        self.accepted_hosts.append(body)
        self.host_launch = {
            "phase": "verifying", "generation": "manager-host", "manager": "vortex",
            "message": "Waiting for the game bridge and loaded mod inventory.",
        }
        route.fulfill(json=self.host_launch)


class AutomaticRepairFixture(SetupFixture):
    def __init__(self, root, manager):
        super().__init__(root, manager)
        self.automatic = manager == "vortex"
        self.verified = False
        self.selection = "a" * 64
        self.profile = "Lantern workshop"
        self.profile_status = "ready"
        self.profile_root = root
        self.deploy_intent = ""
        self.game_open = False
        self.host_launch = None
        self.loaded_selection = None

    def set_phase(self, phase, message, recovery=""):
        self.view.update(
            phase=phase, message=message, recovery=recovery,
            can_cancel=phase == "repairing",
        )

    def initialize(self, route):
        if route.request.method == "POST":
            body = route.request.post_data_json
            self.requests.append(body)
            role = body.get("action")
            if role == "cancel":
                if body != {"action": "cancel", "generation": self.view.get("generation")}:
                    self.faults.append("Cancellation did not use the active generation")
                    route.abort()
                    return
                self.set_phase("cancelled", "Session setup was cancelled.")
            elif body == manager_intent(role, self.manager, self.selection) and role in {"host", "guest"}:
                self.view = {
                    "role": role, "manager": self.manager, "mode": "managed", "root": self.root,
                    "selection": self.selection, "generation": f"repair-{len(self.requests)}",
                }
                if self.automatic:
                    self.set_phase("repairing", "Updating Player Sync for the selected profile.")
                elif self.verified:
                    self.set_phase("guest-ready", "Set up Steam Launch Options once, then choose Play Game in your friend’s Steam invitation.")
                else:
                    self.set_phase("blocked", "Install the Player Sync bridge bundled with this desktop.", "review-bridge")
            else:
                self.faults.append(f"Unexpected session request {body}")
                route.abort()
                return
        route.fulfill(json=self.view)

    def setup_view(self):
        response = super().setup_view()
        if self.saved:
            response.update(
                installed_matches=self.verified,
                installed_version="1.1.6" if self.verified else "1.1.5",
                f7_flags_verified=True, f7_ownership="external",
                action="" if self.verified or self.automatic else "export",
                format="vortex" if self.automatic else "thunderstore",
                automatic_repair=self.automatic and not self.verified,
                reason="The matching Player Sync bridge is deployed." if self.verified else
                    "A matching Player Sync bridge is required.",
            )
        return response

    def handle(self, route, origin):
        if route.request.url == origin + "/api/state" and self.saved:
            original = route.fetch(max_redirects=0)
            state = original.json()
            state.update(
                manager_selection={
                    "root": self.profile_root, "manager": self.manager, "name": self.profile,
                    "selection": self.selection, "status": self.profile_status, "deploy_intent": self.deploy_intent,
                },
                game_state="running" if self.game_open else "closed", game_open=self.game_open,
                host_launch=self.host_launch, manager_loaded_selection=self.loaded_selection,
            )
            route.fulfill(response=original, json=state)
            return
        super().handle(route, origin)


class VortexDeploymentFixture(AutomaticRepairFixture):
    def __init__(self, root):
        super().__init__(root, "vortex")
        self.automatic = False
        self.verified = True
        self.selection = ""
        self.profile_status = "deploying"
        self.deploy_intent = "a" * 64

    def setup_view(self):
        return {**super().setup_view(), "loader_target": "Windows x64"}

    def initialize(self, route):
        if route.request.method != "POST" or route.request.post_data_json.get("action") == "cancel":
            super().initialize(route)
            return
        body = route.request.post_data_json
        self.requests.append(body)
        role = body.get("action")
        expected = {**manager_intent(role, "vortex"), "deploy_intent": self.deploy_intent}
        if body != expected or role not in {"host", "guest"} or not self.deploy_intent or self.game_open:
            self.faults.append(f"Unsafe deployment request {body}")
            route.abort()
            return
        self.view = {
            "role": role, "manager": "vortex", "mode": "managed", "root": self.root,
            "deploy_intent": self.deploy_intent, "generation": f"deploy-{len(self.requests)}",
        }
        self.set_phase("repairing", f"Vortex is deploying {self.profile}.")
        route.fulfill(json=self.view)


def open_fixture(page, fixture, origin):
    page.route("**/*", lambda route: fixture.handle(route, origin))
    page.on("pageerror", lambda error: fixture.faults.append(type(error).__name__))
    page.goto(origin)


def wait_for_mutation(page, origin, endpoint, control, keyboard=False, action=None):
    with page.expect_response(lambda response: response.url == origin + endpoint
                              and response.request.method == "POST"
                              and (action is None or response.request.post_data_json.get("action") == action)):
        if keyboard:
            control.press("Enter")
        else:
            control.click()


def select_fixture_installation(page, fixture, origin, expected_status=None):
    open_fixture(page, fixture, origin)
    page.locator("#manager").select_option(fixture.manager)
    page.get_by_role("button", name="Find installations", exact=True).click()
    page.get_by_role("button", name="Use installation", exact=True).click()
    expect(page.locator("#manager-selection-label")).to_contain_text(fixture.profile)
    if expected_status:
        expect(page.locator("#manager-selection-status")).to_contain_text(expected_status)
    else:
        expected = "Vortex may restart." if fixture.automatic else "A matching Player Sync bridge is required."
        expect(page.locator("#steam-readiness")).to_contain_text(expected)


def exercise_automatic_repair(page, fixture, origin):
    select_fixture_installation(page, fixture, origin)
    page.set_viewport_size({"width": 720, "height": 640})
    host = page.get_by_role("button", name="Host a session", exact=True)
    guest = page.locator("#steam-guest-open")
    status = page.locator("#initialization-status")
    cancel = page.get_by_role("button", name="Cancel session setup", exact=True)
    retry = page.locator("#initialization-retry")

    expect(page.locator("#advanced-panel")).to_be_hidden()
    expect(page.locator("#initialization-update-vortex")).to_be_hidden()
    fixture.profile_status = "unavailable"
    page.reload()
    expect(page.locator("#steam-readiness")).to_contain_text("check the selected Vortex profile")
    expect(page.locator("#manager-selection-status")).to_have_text("")
    expect(page.locator("#manager-review-setup")).to_be_hidden()
    expect(host).to_be_enabled()
    expect(guest).to_be_enabled()
    fixture.profile_status = "ready"
    page.reload()
    expect(page.locator("#manager-selection-label")).to_contain_text(fixture.profile)
    assert fixture.requests == []
    wait_for_mutation(page, origin, "/api/initialization", host, keyboard=True)
    expect(status).to_have_text("Updating Player Sync for the selected profile.")
    expect(status).to_be_focused()
    expect(cancel).to_be_enabled()
    expect(retry).to_be_hidden()
    expect(page.locator("#session-start-actions")).to_be_hidden()
    expect(host).to_be_hidden()
    expect(guest).to_be_hidden()
    fixture.set_phase("repairing", "Quit Vortex to continue. Player Sync will reopen it after the update.")
    expect(status).to_contain_text("Quit Vortex to continue")
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1")

    # Reopening the UI watches the in-flight request. It cannot begin a second
    # operation or consume the same launch intent again.
    page.reload()
    expect(status).to_contain_text("Quit Vortex to continue")
    expect(cancel).to_be_enabled()
    assert fixture.requests == [manager_intent("host", "vortex", "a" * 64)]
    wait_for_mutation(page, origin, "/api/initialization", cancel, keyboard=True, action="cancel")
    expect(status).to_have_text("Session setup was cancelled.")
    expect(cancel).to_be_hidden()
    expect(host).to_be_enabled()
    assert fixture.requests[-1] == {"action": "cancel", "generation": "repair-1"}

    # Host and Join send one intent even if the backend later has to recheck
    # selection, upgrade the extension, deploy the bridge, and relaunch.
    wait_for_mutation(page, origin, "/api/initialization", guest, keyboard=True)
    expect(status).to_contain_text("Updating Player Sync")
    fixture.selection = "b" * 64
    fixture.profile = "River expedition"
    fixture.set_phase("blocked", "The selected Vortex profile changed. Review the current profile and retry.", "review-deployment")
    expect(status).to_contain_text("selected Vortex profile changed")
    expect(page.locator("#initialization-review")).to_be_visible()
    expect(page.locator("#steam-guest-next")).not_to_contain_text("Play Game")
    expect(retry).to_be_enabled()
    assert len(fixture.requests) == 3
    page.locator("#steam-guest-back").click()

    wait_for_mutation(page, origin, "/api/initialization", host, keyboard=True)
    expect(status).to_contain_text("Updating Player Sync")
    fixture.selection = "c" * 64
    fixture.verified = True
    fixture.view["selection"] = fixture.selection
    fixture.set_phase("launching", "Starting Planet Crafter through Steam.")
    expect(status).to_have_text("Starting Planet Crafter through Steam.")
    fixture.game_open = True
    fixture.set_phase("host-ready", "Open an online world and invite your friend.")
    expect(page.locator("#session-role")).to_have_text("Host · Waiting for a world")
    expect(cancel).to_be_hidden()
    expect(retry).to_be_hidden()
    expect(page.locator("#advanced-panel")).to_be_hidden()
    assert fixture.requests == [
        manager_intent("host", "vortex", "a" * 64),
        {"action": "cancel", "generation": "repair-1"},
        manager_intent("guest", "vortex", "a" * 64),
        manager_intent("host", "vortex", "b" * 64),
    ]
    assert not fixture.exports and not fixture.faults, fixture.faults


def exercise_manual_bridge_recheck(page, fixture, origin):
    select_fixture_installation(page, fixture, origin)
    guest = page.locator("#steam-guest-open")
    status = page.locator("#initialization-status")
    retry = page.locator("#initialization-retry")
    wait_for_mutation(page, origin, "/api/initialization", guest, keyboard=True)
    expect(status).to_contain_text("Install the Player Sync bridge")
    expect(status).to_have_class("field-error")
    page.locator("#initialization-review").press("Enter")
    check = page.get_by_role("button", name="Check dependencies", exact=True)
    expect(check).to_be_focused()
    check.press("Enter")
    expect(page.locator("#setup-status")).to_contain_text("Dependencies checked.")
    expect(status).to_contain_text("Install the Player Sync bridge")

    # Importing a mod changes the r2modman deployment token, but the guarded
    # profile still owns the same canonical BepInEx root.
    fixture.verified = True
    fixture.selection = "b" * 64
    expect(page.locator("#setup-status")).to_contain_text("The matching Player Sync bridge is deployed.")
    expect(status).to_contain_text("Install the Player Sync bridge")
    check.press("Enter")
    expect(page.locator("#setup-status")).to_contain_text("Dependencies checked.")
    expect(status).to_have_text("The matching Player Sync bridge is verified for this profile.")
    expect(status).not_to_have_class("field-error")
    expect(page.locator("#initialization-review")).to_be_hidden()
    expect(retry).to_be_enabled()
    assert fixture.requests == [manager_intent("guest", "r2modman", "a" * 64)]

    # A successful dependency check does not supersede unrelated launch errors.
    blocked = "This profile has an unexpected deployed plugin. Review its deployment."
    fixture.set_phase("blocked", blocked, "review-deployment")
    expect(status).to_have_text(blocked)
    check.press("Enter")
    expect(page.locator("#setup-status")).to_contain_text("Dependencies checked.")
    expect(status).to_have_text(blocked)
    expect(status).to_have_class("field-error")
    wait_for_mutation(page, origin, "/api/initialization", retry, keyboard=True)
    expect(page.locator("#steam-launch-options")).to_be_visible()
    assert fixture.requests == [
        manager_intent("guest", "r2modman", "a" * 64),
        manager_intent("guest", "r2modman", "b" * 64),
    ]
    assert not fixture.exports and not fixture.faults, fixture.faults


def exercise_vortex_deploy_intent(page, fixture, origin):
    label = "Host or Join will ask Vortex to deploy “Lantern workshop” on this PC before launching."
    select_fixture_installation(page, fixture, origin, label)
    host = page.get_by_role("button", name="Host a session", exact=True)
    join = page.locator("#steam-guest-open")
    status = page.locator("#initialization-status")
    selected = page.locator("#manager-selection-status")
    cancel = page.get_by_role("button", name="Cancel session setup", exact=True)
    retry = page.get_by_role("button", name="Retry hosting", exact=True)
    manual_action = page.locator("#initialization-update-vortex")

    expect(page.locator("#play")).to_be_disabled()
    expect(manual_action).to_be_hidden()
    expect(page.locator("#manager-review-setup")).to_be_hidden()
    assert fixture.requests == []

    # No intent while Vortex is busy, no intent for a different game
    # directory, and even a current intent cannot affect a running game.
    fixture.deploy_intent = ""
    expect(selected).to_contain_text("Finish deploying the selected profile")
    expect(host).to_be_disabled()
    expect(join).to_be_disabled()
    fixture.profile_root = fixture.root + "-other"
    fixture.profile = "Another game directory"
    fixture.deploy_intent = "b" * 64
    expect(page.locator("#manager-selection-label")).to_contain_text("Another game directory")
    expect(selected).not_to_contain_text("Host or Join will ask")
    expect(host).to_be_disabled()
    expect(join).to_be_disabled()
    fixture.profile_root = fixture.root
    fixture.profile = "Lantern workshop"
    fixture.verified = False
    fixture.deploy_intent = "e" * 64
    expect(page.locator("#steam-readiness")).to_contain_text("A matching Player Sync bridge is required.")
    expect(host).to_be_disabled()
    expect(join).to_be_disabled()
    fixture.game_open = True
    fixture.verified = True
    fixture.deploy_intent = "b" * 64
    expect(page.locator("#launch-status")).to_contain_text("Planet Crafter is running")
    expect(selected).not_to_contain_text("Host or Join will ask")
    expect(host).to_be_disabled()
    expect(join).to_be_disabled()
    assert fixture.requests == []

    # After the verified host returns to the menu, the next deployment
    # remains separate from the loaded profile and cannot start until exit.
    fixture.host_launch = {"phase": "ready", "generation": "running-host", "manager": "vortex"}
    fixture.loaded_selection = {
        "root": fixture.root, "manager": "vortex", "name": "Lantern workshop",
        "status": "ready", "selection": "f" * 64,
    }
    expect(page.locator("#session-role")).to_have_text("Host · Waiting for a world")
    expect(page.locator("#manager-loaded-label")).to_have_text("Loaded now · Vortex · Lantern workshop")
    expect(selected).to_have_text("")
    expect(host).to_be_hidden()
    expect(join).to_be_hidden()
    assert fixture.requests == []

    fixture.game_open = False
    fixture.host_launch = None
    fixture.loaded_selection = None
    expect(selected).to_have_text(label)
    wait_for_mutation(page, origin, "/api/initialization", host, keyboard=True)
    expect(status).to_have_text("Vortex is deploying Lantern workshop.")
    expect(cancel).to_be_enabled()
    expect(page.locator("#session-start-actions")).to_be_hidden()
    expect(manual_action).to_be_hidden()

    failed = "Vortex did not confirm deployment. Review the current profile and retry."
    fixture.set_phase("blocked", failed, "review-deployment")
    expect(status).to_contain_text(failed)
    expect(page.locator("#initialization-review")).to_be_visible()
    expect(retry).to_be_enabled()
    wait_for_mutation(page, origin, "/api/initialization", retry, keyboard=True)
    expect(cancel).to_be_enabled()
    wait_for_mutation(page, origin, "/api/initialization", cancel, keyboard=True, action="cancel")
    expect(status).to_have_text("Session setup was cancelled.")
    expect(host).to_be_enabled()

    wait_for_mutation(page, origin, "/api/initialization", host, keyboard=True)
    fixture.set_phase("blocked", failed, "review-deployment")
    expect(retry).to_be_enabled()
    fixture.deploy_intent = "c" * 64
    fixture.profile = "River expedition"
    expect(page.locator("#manager-selection-label")).to_contain_text("River expedition")
    expect(retry).to_be_disabled()
    expect(status).to_contain_text(failed)
    assert len(fixture.requests) == 4
    page.reload()
    expect(retry).to_be_disabled()
    expect(status).to_contain_text(failed)
    assert len(fixture.requests) == 4

    wait_for_mutation(page, origin, "/api/initialization", join, keyboard=True)
    expect(status).to_have_text("Vortex is deploying River expedition.")
    fixture.deploy_intent = ""
    fixture.selection = "d" * 64
    fixture.profile_status = "ready"
    fixture.game_open = True
    fixture.view["selection"] = fixture.selection
    fixture.set_phase("guest-ready", "Choose Play Game on your friend’s Steam invitation.")
    expect(page.locator("#steam-guest-next")).to_contain_text("choose Play Game")
    expect(cancel).to_be_hidden()
    expected_host = {**manager_intent("host", "vortex"), "deploy_intent": "b" * 64}
    assert fixture.requests == [
        expected_host, expected_host, {"action": "cancel", "generation": "deploy-2"}, expected_host,
        {**manager_intent("guest", "vortex"), "deploy_intent": "c" * 64},
    ]
    assert not fixture.exports and not fixture.faults, fixture.faults


def exercise_recovery(page, fixture, origin):
    open_fixture(page, fixture, origin)
    host = page.locator("#guest-session-host")
    guest = page.locator("#steam-guest-open")
    status = page.locator("#initialization-status")
    retry = page.locator("#initialization-retry")
    review = page.locator("#initialization-review")
    use_vortex = page.locator("#initialization-use-vortex")
    back = page.get_by_role("button", name="Back to multiplayer controls")
    steam_steps = page.locator("#steam-guest-next")
    session_manager = page.get_by_label("Mod manager for this session")
    setup_manager = page.locator("#manager")

    def start(control, keyboard=False):
        wait_for_mutation(page, origin, "/api/initialization", control, keyboard)

    # Host uses detection. It retains a prominent action when preparation stops.
    start(host)
    expect(status).to_contain_text("Checking")
    expect(host).to_be_disabled()
    expect(page.locator("#session-start-actions")).to_be_hidden()
    expect(retry).to_be_hidden()
    fixture.complete = True
    expect(status).to_contain_text("Player Sync bridge differs")
    expect(retry).to_contain_text("Retry hosting")
    expect(review).to_be_visible()
    expect(page.locator("#session-role")).not_to_contain_text("Checking the game installation")
    start(retry, keyboard=True)
    expect(status).to_contain_text("Checking")
    assert fixture.requests == [
        {"action": "host", "source": "manager"}, {"action": "host", "source": "manager"},
    ]
    fixture.complete = True
    expect(review).to_be_visible()

    # A draft selected for a session also appears in Game setup. Join keeps
    # that draft even while the session dropdown is hidden.
    session_manager.select_option("thunderstore")
    expect(setup_manager).to_have_value("thunderstore")
    start(guest)
    expect(status).to_contain_text("Checking")
    fixture.complete = True
    expect(use_vortex).to_be_visible()
    expect(status).to_contain_text("Vortex owns this game's deployment")
    expect(steam_steps).not_to_contain_text("Follow the session setup progress")
    assert fixture.requests[-1] == {"action": "guest", "source": "manager", "manager": "thunderstore"}
    assert fixture.settings_writes == []

    page.set_viewport_size({"width": 720, "height": 640})
    start(use_vortex, keyboard=True)
    expect(status).to_contain_text("Checking")
    assert fixture.requests[-1] == {"action": "guest", "source": "manager", "manager": "vortex"}
    expect(setup_manager).to_have_value("vortex")
    fixture.complete = True
    expect(review).to_be_visible()
    expect(retry).to_contain_text("Retry joining")
    with page.expect_response(lambda response: urlsplit(response.url).path == "/api/initialization"
                              and response.request.method == "GET"):
        expect(steam_steps).not_to_contain_text("Follow the session setup progress")
    expect(setup_manager).to_have_value("vortex")
    review.press("Enter")
    expect(page.locator("#installation-options")).to_have_attribute("open", "")
    assert page.evaluate("document.activeElement.closest('.card.setup') !== null")
    assert page.evaluate("document.documentElement.scrollWidth <= window.innerWidth + 1")
    back.click()
    expect(session_manager).to_have_value("vortex")
    expect(setup_manager).to_have_value("vortex")
    expect(page.locator("#initialization")).to_be_hidden()

    # Finding an installation does not inspect unsaved dependencies. The
    # check directs the player to the explicit save before offering the ZIP.
    page.get_by_role("button", name="Find installations").click()
    expect(page.locator("#installation")).to_have_value(fixture.root)
    check = page.get_by_role("button", name="Check dependencies", exact=True)
    check.click()
    expect(page.locator("#setup-status")).to_contain_text("Use installation")
    expect(page.get_by_role("button", name="Prepare import ZIP")).to_be_hidden()
    assert fixture.settings_writes == []
    assert fixture.exports == []

    page.get_by_role("button", name="Use installation", exact=True).click()
    expect(page.locator("#installation-status")).to_contain_text(fixture.root)
    check.click()
    setup_status = page.locator("#setup-status")
    expect(setup_status).to_contain_text("Dependencies checked.")
    expect(setup_status).to_contain_text("BepInEx found")
    expect(setup_status).to_contain_text("ModConfMenu found")
    expect(page.get_by_role("button", name="Prepare import ZIP")).to_be_visible()
    assert fixture.exports == []
    page.get_by_role("button", name="Prepare import ZIP").click()
    handoff = page.locator("#setup-handoff")
    expect(handoff).to_contain_text("Install From File")
    expect(handoff).to_contain_text("Disable the older Player Sync entry")
    expect(handoff).to_contain_text("deploy")
    assert fixture.exports == [{
        "action": "export", "root": fixture.root, "manager": "vortex", "revision": "fixture",
    }]
    assert fixture.requests == [
        {"action": "host", "source": "manager"}, {"action": "host", "source": "manager"},
        {"action": "guest", "source": "manager", "manager": "thunderstore"},
        {"action": "guest", "source": "manager", "manager": "vortex"},
    ]
    assert not fixture.faults, fixture.faults


def exercise_vortex_update(page, fixture, origin, confirm_first=False):
    page.clock.install()
    open_fixture(page, fixture, origin)
    guest = page.locator("#steam-guest-open")
    update_here = page.locator("#initialization-update-vortex")
    setup_action = page.locator("#setup-action")
    update_status = page.locator("#initialization-status")
    retry_join = page.get_by_role("button", name="Retry joining")
    check_dependencies = page.get_by_role("button", name="Check dependencies", exact=True)

    def single_action(label):
        expect(update_here).to_be_enabled()
        expect(update_here).to_have_text(label)
        expect(page.get_by_role("button", name=label, exact=True)).to_have_count(1)
        expect(setup_action).to_be_hidden()
        for status in (update_status, page.locator("#setup-status"), page.locator("#steam-readiness")):
            expect(status).not_to_contain_text("A mod manager tracks this bridge. Use that manager to update it.")

    page.get_by_label("Mod manager for this session").select_option("vortex")
    wait_for_mutation(page, origin, "/api/initialization", guest)
    fixture.complete = True
    page.locator("#initialization-review").click()
    page.get_by_role("button", name="Find installations").click()
    expect(update_here).to_be_hidden()
    assert not fixture.updates
    page.get_by_role("button", name="Use installation", exact=True).click()
    expect(page.locator("#installation-status")).to_contain_text(fixture.root)
    expect(update_here).to_be_enabled()
    assert not fixture.updates

    if confirm_first:
        single_action("Confirm Vortex deployment")
        wait_for_mutation(page, origin, "/api/setup", update_here, keyboard=True)
        expect(update_status).to_have_text("Vortex is confirming the deployment.")
        expect(update_status).to_be_focused()
        expect(page.locator("#play")).to_be_disabled()
        fixture.settle()
        expect(update_status).to_contain_text("Vortex can update the Player Sync bridge in your active profile.")
        expect(retry_join).to_be_hidden()
        single_action("Update through Vortex")
        assert [body["action"] for body in fixture.updates] == ["confirm-vortex"]

        # The manager changes after review. The monitor refuses the stale
        # action. Once checked again, the user can retry the current plan.
        fixture.reject_next = True
        wait_for_mutation(page, origin, "/api/setup", update_here)
        expect(update_status).to_contain_text("Setup changed since review")
        assert len(fixture.rejections) == 1 and len(fixture.updates) == 1
        expect(page.locator("#manager")).to_have_value("vortex")
        check_dependencies.click()
        expect(page.locator("#setup-status")).to_contain_text("Dependencies checked.")

    single_action("Update through Vortex")
    prior_updates = len(fixture.updates)

    # Preparation cannot start an update by itself. One explicit action is
    # enough, and Play and session retries stay blocked until Vortex settles.
    wait_for_mutation(page, origin, "/api/setup", update_here, keyboard=True)
    expect(update_status).to_have_text(fixture.messages["pending"])
    expect(update_status).to_be_focused()
    expect(page.locator("#play")).to_be_disabled()
    assert retry_join.is_hidden() or retry_join.is_disabled()
    assert setup_action.is_hidden() or setup_action.is_disabled()
    assert update_here.is_hidden() or update_here.is_disabled()
    assert len(fixture.updates) == prior_updates + 1 and len(fixture.requests) == 1

    fixture.phase = "blocked"
    expect(update_status).to_have_text(fixture.messages["blocked"])
    single_action("Update through Vortex")

    # A poll that started before the retry still holds the old blocked
    # receipt. Deliver it after the new update is already pending.
    fixture.hold_next_setup = True
    with page.expect_request(lambda request: request.url == origin + "/api/setup"
                             and request.method == "GET"):
        page.clock.fast_forward(17000)
    assert fixture.held_setup is not None
    wait_for_mutation(page, origin, "/api/setup", update_here)
    expect(update_status).to_have_text(fixture.messages["pending"])
    page.evaluate("""() => {
        window.observedVortexUpdates = [];
        const status = document.getElementById("initialization-status");
        new MutationObserver(() => window.observedVortexUpdates.push(status.textContent))
            .observe(status, { childList: true, subtree: true, characterData: true });
    }""")
    old_route, old_setup = fixture.held_setup
    assert old_setup["vortex_update"]["phase"] == "blocked"
    with page.expect_response(lambda response: response.headers.get("x-fixture-stale") == "1"):
        old_route.fulfill(json=old_setup, headers={"x-fixture-stale": "1"})
    extra_update = 0
    if confirm_first:
        # On-disk DLL parity can coexist with an unfinished managed profile.
        # The matching DLL alone must never permit a session retry.
        fixture.updated = True
        fixture.profile_pins_need_finish = True
        fixture.phase = "blocked"
        expect(update_status).to_contain_text("profile verification still needs attention")
        expect(update_status).not_to_contain_text("Vortex dependencies are verified")
        expect(page.locator("#steam-readiness")).not_to_contain_text("Dependencies verified")
        expect(retry_join).to_be_hidden()
        expect(update_here).to_be_hidden()
        expect(page.locator("#play")).to_be_disabled()
        assert len(fixture.requests) == 1
        fixture.finish_available = True
        check_dependencies.click()
        single_action("Finish profile update")
        wait_for_mutation(page, origin, "/api/setup", update_here, keyboard=True)
        expect(update_status).to_have_text("Finishing the saved Vortex profile update.")
        expect(update_status).to_be_focused()
        expect(retry_join).to_be_hidden()
        assert fixture.updates[-1]["action"] == "finish-vortex"
        extra_update = 1
    fixture.settle()
    expect(update_status).to_have_text(fixture.messages["settled"])
    assert fixture.messages["blocked"] not in page.evaluate("window.observedVortexUpdates")

    expect(retry_join).to_be_enabled()
    expect(page.get_by_role("button", name="Prepare import ZIP")).to_have_count(0)
    expect(page.locator("#setup-handoff")).to_be_hidden()
    assert len(fixture.updates) == prior_updates + 2 + extra_update and len(fixture.requests) == 1
    wait_for_mutation(page, origin, "/api/initialization", retry_join, keyboard=True)
    # A prior game's expired compatibility result cannot give a new player a
    # retry instruction before Steam has delivered any invitation.
    fixture.compatibility = {"status": "stale"}
    fixture.complete = True
    expect(page.locator("#steam-launch-options")).to_be_visible()
    page.locator("#steam-guest-back").click()
    expect(page.locator("#compatibility-warning")).to_be_hidden()
    assert fixture.requests == [
        manager_intent("guest", "vortex"),
        manager_intent("guest", "vortex", fixture.manager_selection["selection"]),
    ]
    if confirm_first:
        # A live invitation failure must remain visible after setup has
        # completed, even when an old Host failure is available.
        fixture.host_launch = {
            "phase": "failed", "generation": "old-host", "message": "A previous Host launch failed.",
        }
        fixture.guest_session = {
            "ok": True, "phase": "failed", "role": "guest", "generation": "live-guest",
            "steamInvite": True, "message": "The host needs a different required mod build.",
        }
        expect(page.locator("#steam-launch-status")).to_have_text(fixture.guest_session["message"])
        expect(page.locator("#steam-launch-status")).to_be_visible()
        expect(page.locator("#host-launch")).to_be_hidden()
        page.get_by_role("button", name="Back to multiplayer controls").click()
        fixture.compatibility = {"status": "stale"}
        warning = page.locator("#compatibility-warning")
        expect(warning).to_contain_text("An earlier compatibility report is out of date")

        # A returning player chooses Host after Vortex redeploys the old
        # bridge. The saved install can offer repair before starting a job.
        fixture.active_profile = {"id": "pack-returning", "name": "Returning profile", "items": []}
        fixture.updated = False
        fixture.phase = ""
        check_dependencies.click()
        single_action("Update through Vortex")
        page.clock.fast_forward(5500)
        expect(page.locator("#profile-status")).to_have_text(
            "Returning profile is selected for optional list-based tools. Host and Play follow your mod manager."
        )
        host = page.get_by_role("button", name="Host a session", exact=True)
        host.press("Enter")
        single_action("Update through Vortex")
        expect(update_here).to_be_focused()
        expect(page.locator("#host-launch")).to_be_hidden()
        assert len(fixture.requests) == 2
        assert not fixture.host_launches
        wait_for_mutation(page, origin, "/api/setup", update_here, keyboard=True)
        expect(update_status).to_have_text(fixture.messages["pending"])
        expect(page.locator("#steam-guest-task")).to_be_hidden()
        fixture.settle()
        retry_host = page.get_by_role("button", name="Retry hosting")
        wait_for_mutation(page, origin, "/api/host-launch", retry_host, keyboard=True)
        expect(page.locator("#host-launch-status")).to_have_text(fixture.host_launch["message"])
        expect(update_status).not_to_contain_text("Vortex deployed the matching Player Sync bridge")
        expect(page.locator("#steam-guest-task")).to_be_hidden()
        expect(page.locator("#steam-readiness")).to_be_empty()
        expect(warning).to_be_hidden()
        fixture.host_launch.update(phase="ready", message="Open an online world and invite your friend.")
        expect(page.locator("#host-launch-status")).to_contain_text("choose Invite friends")
        expect(page.locator("#initialization")).to_be_hidden()
        expect(page.locator("#steam-guest-task")).to_be_hidden()
        expect(warning).to_be_hidden()
        fixture.compatibility = {"status": "mismatch", "live": True, "issues": [{"kind": "hash", "id": "Example"}]}
        expect(warning).to_contain_text("Different build · Example")
        expect(warning).to_be_visible()
        assert len(fixture.host_launches) == 1 and len(fixture.requests) == 2
    assert fixture.exports == []
    assert not fixture.faults, fixture.faults


def check_suggestion_holds(page, fixture, origin):
    host = page.locator("#guest-session-host")
    guest = page.locator("#steam-guest-open")
    play = page.locator("#play")
    dialog = page.locator("#suggestion-dialog")
    review = page.locator("#launch-suggestions-review")
    optional = {
        "status": "ready", "pending": 1, "launch_hold": "", "deployment": {"status": "idle"},
        "rows": [{"kind": "mod", "id": "interplanetaryinventoryviewer", "key": "viewer-offer",
                  "name": "Interplanetary Inventory Viewer", "version": "1.0.0", "state": "pending"}],
    }

    fixture.suggestions = optional
    page.clock.fast_forward(1500)
    expect(review).to_be_visible()
    expect(review).to_have_text("Optional · Review Interplanetary Inventory Viewer")
    expect(dialog).to_be_hidden()
    for action in (host, guest, play):
        expect(action).to_be_enabled()
    wait_for_mutation(page, origin, "/api/launch", play, keyboard=True)
    expect(page.locator("#launch-status")).to_contain_text("The monitor received Play for this Vortex profile.")
    expect(dialog).to_be_hidden()
    assert [request["dryRun"] for request in fixture.launch_checks] == [False]

    # A required review still blocks launch. A background suggestion check
    # with no hold then clears it, without needing the customer to dismiss it.
    fixture.suggestions = {**optional, "launch_hold": "review"}
    page.clock.fast_forward(1500)
    for action in (host, guest, play):
        expect(action).to_be_disabled()
    fixture.suggestions = {"status": "checking", "pending": 0, "launch_hold": ""}
    page.clock.fast_forward(1500)
    for action in (host, guest, play):
        expect(action).to_be_enabled()
    expect(dialog).to_be_hidden()

    fixture.suggestions = {"status": "ready", "pending": 0, "launch_hold": "deploying",
                           "deployment": {"status": "deploying", "message": "Deploying the reviewed update."}}
    page.clock.fast_forward(1500)
    for action in (host, guest, play):
        expect(action).to_be_disabled()

    fixture.suggestions = optional
    page.clock.fast_forward(1500)
    for action in (host, guest, play):
        expect(action).to_be_enabled()
    expect(review).to_be_enabled()
    review.press("Enter")
    expect(dialog).to_be_visible()
    expect(dialog.get_by_role("heading", name="Interplanetary Inventory Viewer 1.0.0", exact=True)).to_be_visible()
    expect(dialog).to_contain_text("Install Viewer adds this mod to Vortex profile “Lantern workshop”")
    expect(dialog).to_contain_text("It stays installed for future launches.")
    expect(dialog).to_contain_text("Accept saves your choice.")
    expect(dialog).to_contain_text("An accepted offer pauses launches from Player Sync")
    expect(dialog).not_to_contain_text(fixture.local_profile["name"])
    page.keyboard.press("Escape")
    expect(dialog).to_be_hidden()
    assert fixture.suggestion_decisions == []

    # Accept persists the choice. Installation has its own action and
    # must use the profile visible when the player opens the ZIP picker.
    review.press("Enter")
    expect(dialog).to_be_visible()
    # Deliver the previous native close event after the dialog reopens.
    # The new review must still accept the keyboard action.
    dialog.dispatch_event("close")
    wait_for_mutation(
        page, origin, "/api/suggestions", dialog.get_by_role("button", name="Accept", exact=True),
        keyboard=True, action="accepted",
    )
    expect(dialog.get_by_role("button", name="Install Viewer", exact=True)).to_be_enabled()
    assert fixture.suggestion_decisions == [{"action": "accepted", "key": "viewer-offer"}]
    for action in (host, guest, play):
        expect(action).to_be_disabled()
    with page.expect_file_chooser() as picker:
        dialog.get_by_role("button", name="Install from Nexus ZIP", exact=True).click()
    fixture.current = fixture.beta
    fixture.suggestions = {
        **optional,
        "rows": [{**optional["rows"][0], "key": "river-viewer-offer"}],
    }
    page.clock.fast_forward(1500)
    expect(dialog).to_contain_text("Vortex profile “River expedition”")
    expect(dialog).not_to_contain_text("Vortex profile “Lantern workshop”")
    picker.value.set_files({"name": "viewer.zip", "mimeType": "application/zip", "buffer": b"fixture"})
    expect(page.locator("#suggestion-feedback")).to_contain_text("Review the current installation")
    expect(dialog.get_by_role("button", name="Accept", exact=True)).to_be_enabled()
    assert fixture.suggestion_decisions == [{"action": "accepted", "key": "viewer-offer"}]
    assert fixture.faults == []

    fixture.current = {**fixture.beta, "status": "deploying", "selection": ""}
    page.clock.fast_forward(1500)
    expect(dialog).to_contain_text("Player Sync asks Vortex to confirm this profile’s deployment before installing.")
    expect(dialog.get_by_role("button", name="Accept", exact=True)).to_be_enabled()
    fixture.current = {**fixture.beta, "status": "unavailable", "selection": ""}
    page.clock.fast_forward(1500)
    expect(dialog).not_to_contain_text("Vortex profile “River expedition”")
    expect(dialog.get_by_role("button", name="Accept", exact=True)).to_be_disabled()
    expect(dialog.get_by_role("button", name="Skip", exact=True)).to_be_enabled()
    page.keyboard.press("Escape")
    expect(dialog).to_be_hidden()
    fixture.current = fixture.alpha
    fixture.suggestions = {"status": "ready", "pending": 0, "launch_hold": ""}
    page.clock.fast_forward(1500)
    expect(host).to_be_enabled()


def exercise_first_managed_join(page, fixture, origin):
    page.clock.install()
    fixture.saved_list_active = True
    fixture.local_profile.update(
        name="Retired manually saved list",
        items=[{"id": "oldinventory", "version": "0.9.0", "sha256": "7" * 64, "role": "required"}],
    )
    open_fixture(page, fixture, origin)
    page.locator("#manager").select_option("vortex")
    page.get_by_role("button", name="Find installations").click()
    page.get_by_role("button", name="Use installation", exact=True).click()
    selected = page.locator("#manager-selection-label")
    expect(selected).to_contain_text(fixture.alpha["name"])

    advanced = page.get_by_role("button", name="Advanced Options", exact=True)
    advanced.press("Enter")
    saved = page.get_by_label("Saved Player Sync list", exact=True)
    expect(saved).to_have_value(fixture.local_profile["id"])
    expect(page.locator("#profile-status")).to_contain_text("Retired manually saved list")
    advanced.press("Enter")
    expect(saved).to_be_hidden()
    join = page.locator("#steam-guest-open")
    fixture.current = {
        "root": fixture.root, "manager": "vortex", "name": fixture.alpha["name"],
        "status": "deploying", "message": "Wait for the active Vortex profile to finish deploying.",
    }
    page.clock.fast_forward(1500)
    expect(page.locator("#manager-selection-status")).to_contain_text("finish deploying")
    expect(join).to_be_disabled()
    assert fixture.requests == []
    fixture.current = fixture.beta
    page.clock.fast_forward(1500)
    expect(selected).to_contain_text(fixture.beta["name"])
    expect(page.get_by_role("button", name="Share host mods", exact=True)).to_have_count(0)
    join.press("Enter")
    expect(page.locator("#steam-launch-options")).to_be_visible()
    expect(page.locator("#steam-guest-title")).to_be_focused()
    expect(page.locator("#steam-guest-task")).to_be_visible()
    expect(page.locator("#steam-route")).to_have_count(0)
    expect(page.locator("#play")).to_be_disabled()
    expect(advanced).to_have_attribute("aria-expanded", "false")
    page.locator("#steam-guest-back").click()
    expect(page.locator("#steam-launch-options")).to_be_hidden()
    expect(join).to_be_focused()
    assert fixture.settings_writes == [(fixture.root, "vortex")]
    assert not fixture.requests and not fixture.route_writes
    assert not fixture.launch_checks and not fixture.host_attempts
    assert not fixture.exports and not fixture.faults, fixture.faults


def exercise_manager_selection(page, fixture, origin):
    page.clock.install()
    open_fixture(page, fixture, origin)
    host = page.get_by_role("button", name="Host a session", exact=True)
    guest = page.locator("#steam-guest-open")
    selected = page.locator("#manager-selection-label")
    loaded = page.locator("#manager-loaded-label")
    advanced = page.get_by_role("button", name="Advanced Options", exact=True)
    profile = page.locator("#profile")
    evidence = os.getenv("PLAYER_SYNC_MANAGER_SELECTION_SCREENSHOTS")

    def capture(name):
        if evidence:
            with (Path(evidence) / f"manager-selection-{name}.png").open("xb") as image:
                image.write(page.screenshot(animations="disabled"))

    page.locator("#manager").select_option("vortex")
    page.get_by_role("button", name="Find installations").click()
    page.get_by_role("button", name="Use installation", exact=True).click()
    expect(selected).to_contain_text(fixture.alpha["name"])
    expect(selected).to_be_visible()
    expect(loaded).not_to_contain_text(fixture.alpha["name"])
    expect(profile).to_be_hidden()
    expect(page.locator("#create-profile")).to_be_hidden()
    expect(page.locator("#profile-to-manage")).to_be_hidden()
    expect(page.locator("#inventory-toggle")).to_be_hidden()
    expect(page.locator("#steam-presence")).to_be_hidden()
    expect(page.locator("#advanced-panel #profile")).to_have_count(1)
    expect(page.locator("#steam-readiness")).not_to_contain_text("Activate a profile before hosting")
    expect(advanced).to_have_attribute("aria-expanded", "false")
    check_suggestion_holds(page, fixture, origin)
    # A player clicking where Join was must never launch Host after closing setup.
    choices = (host, guest)
    before_setup = [button.bounding_box() for button in choices]
    advanced.press("Enter")
    expect(advanced).to_have_attribute("aria-expanded", "true")
    assert [button.bounding_box() for button in choices] == before_setup
    expect(profile).to_be_visible()
    expect(page.locator("#inventory-toggle")).to_be_visible()
    expect(page.locator("#guest-session-statistics")).to_be_hidden()
    check_launch = page.get_by_role("button", name="Check launch", exact=True)
    wait_for_mutation(page, origin, "/api/launch", check_launch, keyboard=True)
    expect(page.locator("#launch-status")).to_contain_text("The selected Vortex profile is ready.")
    assert [request["dryRun"] for request in fixture.launch_checks] == [False, True]
    advanced.press("Enter")
    expect(profile).to_be_hidden()
    expect(advanced).to_be_focused()
    assert [button.bounding_box() for button in choices] == before_setup

    # Same game directory, new active Vortex profile. A request bound to
    # the old manager selection may be rejected, and cannot start the game.
    wait_for_mutation(page, origin, "/api/host-launch", host, keyboard=True)
    expect(page.locator("#host-launch-status")).to_contain_text("The active Vortex profile changed.")
    assert fixture.accepted_hosts == []
    page.clock.fast_forward(1500)
    expect(selected).to_contain_text(fixture.beta["name"])
    expect(selected).not_to_contain_text(fixture.alpha["name"])
    assert fixture.settings_writes == [(fixture.root, "vortex")]
    assert len(fixture.host_attempts) == 1
    assert fixture.requests == []

    # The player changes the active profile in Vortex again, then starts
    # one Host. That launch binds to the current manager evidence.
    fixture.current = fixture.alpha
    page.clock.fast_forward(1500)
    expect(selected).to_contain_text(fixture.alpha["name"])
    wait_for_mutation(page, origin, "/api/host-launch", host, keyboard=True)
    assert len(fixture.accepted_hosts) == 1
    assert fixture.accepted_hosts[0]["selection"] == fixture.alpha["selection"]
    expect(page.locator("#suggestion-dialog")).to_be_hidden()
    expect(page.locator("#host-launch-status")).to_contain_text("Waiting for the game bridge")
    expect(page.locator("#steam-guest-task")).to_be_hidden()
    expect(page.locator("#steam-route")).to_have_count(0)
    expect(page.locator("#session-start-actions")).to_be_hidden()
    expect(page.locator("#local-launch-actions")).to_be_hidden()
    expect(page.locator("#steam-invitation-help")).to_be_hidden()
    expect(page.locator("#guest-package-recovery")).to_be_hidden()
    expect(page.locator("#profile-to-manage")).to_be_hidden()
    fixture.game_open = True
    fixture.loaded = fixture.alpha
    fixture.current = fixture.beta
    fixture.host_launch.update(phase="ready", message="Open an online world and invite your friend.")
    page.clock.fast_forward(1500)
    expect(selected).to_contain_text(fixture.beta["name"])
    expect(loaded).to_contain_text(fixture.alpha["name"])
    expect(loaded).to_be_visible()
    expect(loaded).not_to_contain_text(fixture.beta["name"])
    expect(page.locator("#steam-guest-task")).to_be_hidden()
    expect(host).to_have_count(0)
    expect(guest).to_be_hidden()
    expect(page.get_by_role("button", name="Game running", exact=True)).to_have_count(0)
    expect(profile).to_be_hidden()
    expect(page.locator("#steam-readiness")).not_to_contain_text("activate a host profile", ignore_case=True)
    capture("host")
    advanced.press("Enter")
    expect(page.locator("#advanced-guest-details")).to_be_hidden()
    advanced.press("Enter")
    assert fixture.route_writes == []

    # A connector problem must not claim the last profile is still selected.
    # The separate process-bound loaded history retains its verified name.
    fixture.current = {"root": fixture.root, "manager": "vortex", "status": "unavailable",
                       "message": "Open Vortex and deploy a Planet Crafter profile."}
    page.clock.fast_forward(1500)
    expect(page.locator("#manager-selection-status")).to_contain_text("Open Vortex")
    expect(selected).not_to_contain_text(fixture.beta["name"])
    expect(selected).not_to_contain_text(fixture.local_profile["name"])
    expect(loaded).to_contain_text(fixture.alpha["name"])
    expect(page.locator("#guest-session-host")).to_be_disabled()

    fixture.game_open = False
    fixture.host_launch = None
    fixture.loaded = None
    page.clock.fast_forward(1500)
    expect(loaded).to_be_hidden()
    expect(host).to_be_disabled()
    fixture.current = fixture.beta
    page.clock.fast_forward(1500)
    expect(loaded).not_to_contain_text(fixture.alpha["name"])
    expect(guest).to_be_enabled()
    guest.press("Enter")
    expect(page.locator("#steam-launch-options")).to_be_visible()
    expect(page.locator("#steam-guest-task")).to_be_visible()
    expect(page.locator("#suggestion-dialog")).to_be_hidden()
    expect(page.locator("#host-launch")).to_be_hidden()
    expect(page.locator("#steam-route")).to_have_count(0)
    assert fixture.route_writes == []
    page.locator("#steam-guest-back").click()
    expect(page.locator("#steam-launch-options")).to_be_hidden()

    # Accept a Steam invitation while the app is parked. The workspace
    # follows this real invitation state even without a desktop Join click.
    fixture.steam_launch_hint = {"phase": "requested", "pending_launch": True}
    page.clock.fast_forward(1500)
    expect(page.locator("#session-role")).to_have_text("Joining through Steam")
    expect(page.locator("#steam-guest-task")).to_be_visible()
    expect(page.locator("#steam-route")).to_have_count(0)
    fixture.guest_session = {
        "ok": True, "phase": "syncing", "role": "guest", "generation": "guest-joining",
        "steamInvite": True, "message": "Checking the host’s required mods.",
        "cacheBytes": 1024, "downloadBytes": 1024 * 1024,
    }
    page.clock.fast_forward(1500)
    expect(page.locator("#steam-guest-next")).to_contain_text("Checking the host")
    expect(page.locator("#session-role")).to_have_text("Joining through Steam")
    expect(page.locator("#guest-session-status")).to_be_hidden()
    expect(page.locator("#steam-route")).to_have_count(0)
    expect(page.locator("#steam-route-status")).to_have_count(0)
    expect(page.get_by_text("1 KiB", exact=False)).to_be_hidden()
    expect(page.get_by_text("1.0 MiB", exact=False)).to_be_hidden()
    capture("guest")
    advanced.press("Enter")
    expect(advanced).to_have_attribute("aria-expanded", "true")
    guest_details = page.locator("#advanced-panel #advanced-guest-details")
    expect(guest_details.get_by_role("heading", name="Guest files and history", exact=True)).to_be_visible()
    expect(guest_details.get_by_text("Guest session history", exact=True)).to_be_visible()
    expect(guest_details.locator("#profile-selection-controls")).to_have_count(0)
    expect(page.get_by_label("Saved Player Sync list", exact=True)).to_be_visible()
    expect(page.locator("#advanced-panel").get_by_text("1 KiB", exact=False)).to_be_visible()
    expect(page.locator("#advanced-panel").get_by_text("1.0 MiB", exact=False)).to_be_visible()
    capture("guest-advanced")
    assert len(fixture.host_attempts) == 2 and len(fixture.accepted_hosts) == 1
    assert not fixture.requests and not fixture.route_writes
    assert not fixture.exports
    assert not fixture.faults, fixture.faults


origin, root, scenario = sys.argv[1:]
with sync_playwright() as runner:
    browser = runner.chromium.launch()
    page = browser.new_page(viewport={"width": 1184, "height": 798})
    page.set_default_timeout(7000)
    if scenario == "manager-selection":
        exercise_manager_selection(page, ManagerSelectionFixture(root), origin)
    elif scenario == "managed-join":
        exercise_first_managed_join(page, ManagerSelectionFixture(root), origin)
    elif scenario in {"vortex-update", "vortex-confirm"}:
        confirm_first = scenario == "vortex-confirm"
        exercise_vortex_update(page, VortexUpdateFixture(root, confirm_first), origin, confirm_first)
    elif scenario == "automatic-repair":
        exercise_automatic_repair(page, AutomaticRepairFixture(root, "vortex"), origin)
    elif scenario == "manual-bridge-recheck":
        exercise_manual_bridge_recheck(page, AutomaticRepairFixture(root, "r2modman"), origin)
    elif scenario == "vortex-deploy-intent":
        exercise_vortex_deploy_intent(page, VortexDeploymentFixture(root), origin)
    else:
        exercise_recovery(page, SetupFixture(root), origin)
    browser.close()
